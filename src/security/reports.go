package security

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/apimgr/scourli/src/database"
)

// EnsurePreviousEncryptionKey returns the canonical encrypted grace key when it
// is present and unexpired.
func EnsurePreviousEncryptionKey(ctx context.Context, db *database.DB, currentKey string) (string, time.Time, error) {
	if db == nil || currentKey == "" {
		return "", time.Time{}, fmt.Errorf("encryption key metadata requires the database and active key")
	}
	previousRow, err := database.GetSecret(ctx, db, database.SecretEncryptionKeyPrevious)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	untilRow, err := database.GetSecret(ctx, db, database.SecretEncryptionKeyPreviousUntil)
	if err != nil {
		return "", time.Time{}, err
	}
	until, err := time.Parse(time.RFC3339, strings.TrimSpace(untilRow.Value))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("parse previous encryption key expiry")
	}
	previous, err := DecryptAESGCM(currentKey, previousRow.Value)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("previous encryption key cannot be unwrapped")
	}
	if !time.Now().UTC().Before(until) {
		return "", until, nil
	}
	return string(previous), until, nil
}

// StorePreviousEncryptionKey stores the previous key wrapped by currentKey
// and its grace expiry in app_secrets in one transaction.
func StorePreviousEncryptionKey(ctx context.Context, db *database.DB, currentKey, previousKey, expires string) error {
	wrapped, err := EncryptAESGCM(currentKey, []byte(previousKey))
	if err != nil {
		return fmt.Errorf("wrap previous encryption key: %w", err)
	}
	table := database.ServerTableName(db, "app_secrets")
	return db.Write(ctx, func(tx database.Tx) error {
		for _, item := range []struct{ name, value string }{{database.SecretEncryptionKeyPrevious, wrapped}, {database.SecretEncryptionKeyPreviousUntil, expires}} {
			if _, err := database.ExecContext(ctx, tx, fmt.Sprintf(`INSERT INTO %s (name,value,updated_at) VALUES (?,?,strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now')) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, table), item.name, item.value); err != nil {
				return fmt.Errorf("store %s: %w", item.name, err)
			}
		}
		return nil
	})
}

// ReencryptAESReportData resumes AES report-body and contact rotation in
// bounded, restartable batches. PGP report bodies are intentionally untouched.
func ReencryptAESReportData(ctx context.Context, db *database.DB, currentKey, previousKey string) (int, error) {
	if db == nil || currentKey == "" {
		return 0, fmt.Errorf("security report database and current key are required")
	}
	table := database.ServerTableName(db, "security_reports")
	var cursor string
	total := 0
	for {
		var pending []struct {
			id            string
			body, contact []byte
			alg           string
		}
		err := db.Write(ctx, func(tx database.Tx) error {
			rows, err := database.QueryContext(ctx, tx, database.TimeoutBulk, fmt.Sprintf(`SELECT tracking_id,body_enc,body_alg,contact_enc FROM %s WHERE tracking_id>? AND (body_alg=? OR contact_enc IS NOT NULL) ORDER BY tracking_id LIMIT 500`, table), cursor, EncryptionMethodAESGCM)
			if err != nil {
				return err
			}
			for rows.Next() {
				var item struct {
					id            string
					body, contact []byte
					alg           string
				}
				if err := rows.Scan(&item.id, &item.body, &item.alg, &item.contact); err != nil {
					return errors.Join(err, rows.Close())
				}
				pending = append(pending, item)
			}
			if err := rows.Err(); err != nil {
				return errors.Join(err, rows.Close())
			}
			return rows.Close()
		})
		if err != nil {
			return total, fmt.Errorf("read security report ciphertext batch: %w", err)
		}
		if len(pending) == 0 {
			return total, nil
		}
		err = db.Write(ctx, func(tx database.Tx) error {
			for _, item := range pending {
				cursor = item.id
				body := item.body
				if item.alg == EncryptionMethodAESGCM && len(body) > 0 {
					_, decErr := DecryptAESGCM(currentKey, string(body))
					if decErr != nil {
						if previousKey == "" {
							return fmt.Errorf("security.decrypt_failed table=security_reports row=%s field=body", item.id)
						}
						plain, decErr := DecryptAESGCM(previousKey, string(body))
						if decErr != nil {
							return fmt.Errorf("security.decrypt_failed table=security_reports row=%s field=body", item.id)
						}
						encoded, encErr := EncryptAESGCM(currentKey, plain)
						if encErr != nil {
							return fmt.Errorf("re-encrypt security report %s body: %w", item.id, encErr)
						}
						body = []byte(encoded)
					}
				}
				contact := item.contact
				if len(contact) > 0 {
					_, currentErr := DecryptAESGCM(currentKey, string(contact))
					if currentErr != nil {
						if previousKey == "" {
							return fmt.Errorf("security.decrypt_failed table=security_reports row=%s field=contact_enc", item.id)
						}
						plain, decErr := DecryptAESGCM(previousKey, string(contact))
						if decErr != nil {
							return fmt.Errorf("security.decrypt_failed table=security_reports row=%s field=contact_enc", item.id)
						}
						encoded, encErr := EncryptAESGCM(currentKey, plain)
						if encErr != nil {
							return fmt.Errorf("re-encrypt security report %s contact: %w", item.id, encErr)
						}
						contact = []byte(encoded)
					}
				}
				if bytes.Equal(body, item.body) && bytes.Equal(contact, item.contact) {
					continue
				}
				result, err := database.ExecContext(ctx, tx, fmt.Sprintf("UPDATE %s SET body_enc=?,contact_enc=?,updated_at=CURRENT_TIMESTAMP WHERE tracking_id=? AND body_enc=? AND COALESCE(contact_enc,X'')=COALESCE(?,X'')", table), body, nullableReportCipher(contact), item.id, item.body, nullableReportCipher(item.contact))
				if err != nil {
					return fmt.Errorf("update security report %s: %w", item.id, err)
				}
				count, err := result.RowsAffected()
				if err != nil {
					return err
				}
				if count != 1 {
					return fmt.Errorf("security report %s changed during encryption rotation", item.id)
				}
				total++
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		if len(pending) < 500 {
			return total, nil
		}
	}
}

func nullableReportCipher(value []byte) interface{} {
	if len(value) == 0 {
		return nil
	}
	return value
}

// TrackingIDPrefix is the fixed prefix for coordinated-disclosure tracking
// ids per AI.md PART 11 Submission Flow step 2.
const TrackingIDPrefix = "sec_"

// TrackingIDRandomHexChars is the number of random hex characters appended
// to TrackingIDPrefix.
const TrackingIDRandomHexChars = 16

// ReportTokenExpiryAfterClose is how long a researcher's status-page token
// stays valid after the report is closed, per AI.md PART 11 Public Pages
// table ("expires after the report is closed for 30 days").
const ReportTokenExpiryAfterClose = 30 * 24 * time.Hour

// EncryptionMethodPGP and EncryptionMethodAESGCM identify how a report body
// was encrypted at rest, stored in {prefix}security_reports.body_alg.
const (
	EncryptionMethodPGP    = "pgp"
	EncryptionMethodAESGCM = "aes-256-gcm"
)

// Report holds the fields of a coordinated-disclosure security report,
// per AI.md PART 11 "Security-mode form fields" table.
type Report struct {
	TrackingID         string
	IDWindow           int64
	Severity           string
	Component          string
	BodyEnc            []byte
	BodyAlg            string
	ContactEnc         []byte
	ResearcherLanguage string
	CreditPref         string
	CreditName         string
	ResearcherComment  string
	DisclosureDate     *time.Time
	CVERequested       bool
	TokenHash          string
	Summary            string
}

// GenerateTrackingID allocates a new "sec_" + 16 random hex character
// tracking id per AI.md PART 11 Submission Flow step 2.
func GenerateTrackingID() (string, error) {
	buf := make([]byte, TrackingIDRandomHexChars/2)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate tracking id: %w", err)
	}
	return TrackingIDPrefix + hex.EncodeToString(buf), nil
}

// GenerateReportToken creates a one-shot researcher status-page token and
// its SHA-256 hash. The raw token is emailed to the researcher and never
// persisted; only the hash is stored in report_token_hash.
func GenerateReportToken() (rawToken, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate report token: %w", err)
	}
	rawToken = hex.EncodeToString(buf)
	sum := sha256.Sum256([]byte(rawToken))
	hash = hex.EncodeToString(sum[:])
	return rawToken, hash, nil
}

// HashReportToken hashes a researcher-supplied token for comparison against
// the stored report_token_hash.
func HashReportToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

// ReportTokenMatches compares a submitted token with its stored SHA-256 hash.
func ReportTokenMatches(rawToken, storedHash string) bool {
	stored, err := hex.DecodeString(storedHash)
	if err != nil || len(stored) != sha256.Size {
		return false
	}
	presented := sha256.Sum256([]byte(rawToken))
	return subtle.ConstantTimeCompare(presented[:], stored) == 1
}

// InsertReport persists a new security report row into {prefix}security_reports.
// The report body must already be encrypted (see EncryptMessageToArmoredKey /
// EncryptAESGCM) — plaintext is never written to disk, per AI.md PART 11.
func InsertReport(ctx context.Context, db *database.DB, report Report) error {
	table := database.ServerTableName(db, "security_reports")
	query := fmt.Sprintf("INSERT INTO %s (tracking_id, id_window, severity, component, body_enc, body_alg, contact_enc, researcher_language, credit_pref, credit_name, researcher_comment, disclosure_date, cve_requested, token_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", table)
	_, err := db.Exec(ctx, query,
		report.TrackingID, report.IDWindow, report.Severity, report.Component,
		report.BodyEnc, report.BodyAlg, report.ContactEnc, report.ResearcherLanguage, report.CreditPref,
		report.CreditName, report.ResearcherComment, report.DisclosureDate,
		boolToInt(report.CVERequested), report.TokenHash)
	if err != nil {
		return fmt.Errorf("insert security report: %w", err)
	}
	return nil
}

// ReencryptPGPReportBodiesTx moves every PGP-encrypted report body to newPublic
// inside the caller's key-rotation transaction. Contact ciphertext is AES-GCM
// and is intentionally untouched.
func ReencryptPGPReportBodiesTx(ctx context.Context, tx database.Tx, db *database.DB, oldKey *openpgp.Entity, newPublic string) (int, error) {
	table := database.ServerTableName(db, "security_reports")
	rows, err := database.QueryContext(ctx, tx, database.TimeoutBulk, fmt.Sprintf("SELECT tracking_id, body_enc FROM %s WHERE body_alg = ?", table), EncryptionMethodPGP)
	if err != nil {
		return 0, fmt.Errorf("select PGP security report bodies: %w", err)
	}
	type pending struct {
		trackingID string
		body       string
	}
	updates := make([]pending, 0)
	for rows.Next() {
		var item pending
		var encrypted []byte
		if err := rows.Scan(&item.trackingID, &encrypted); err != nil {
			return 0, errors.Join(fmt.Errorf("read PGP security report body: %w", err), rows.Close())
		}
		plaintext, err := DecryptArmoredMessage(oldKey, string(encrypted))
		if err != nil {
			return 0, errors.Join(fmt.Errorf("decrypt security report %s: %w", item.trackingID, err), rows.Close())
		}
		item.body, err = EncryptMessageToArmoredKey(newPublic, plaintext)
		if err != nil {
			return 0, errors.Join(fmt.Errorf("re-encrypt security report %s: %w", item.trackingID, err), rows.Close())
		}
		updates = append(updates, item)
	}
	if err := rows.Err(); err != nil {
		return 0, errors.Join(fmt.Errorf("iterate PGP security report bodies: %w", err), rows.Close())
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close PGP security report rows: %w", err)
	}
	for _, item := range updates {
		query := fmt.Sprintf("UPDATE %s SET body_enc = ?, updated_at = CURRENT_TIMESTAMP WHERE tracking_id = ? AND body_alg = ?", table)
		if _, err := database.ExecContext(ctx, tx, query, []byte(item.body), item.trackingID, EncryptionMethodPGP); err != nil {
			return 0, fmt.Errorf("update PGP security report %s: %w", item.trackingID, err)
		}
	}
	return len(updates), nil
}

// ReportStatus is the researcher-visible status of a report per AI.md
// PART 11 Public Pages table.
type ReportStatus struct {
	TrackingID        string
	Status            string
	ResearcherComment string
	DisclosureDate    string
	ReportTokenHash   string
	ClosedAt          *time.Time
	LastAccessDate    string
}

// LookupReportStatus fetches the researcher-visible status fields for a
// tracking id, for the "/server/security/report/{tracking_id}" status page.
// Returns (nil, nil) if no report exists with that tracking id.
func LookupReportStatus(ctx context.Context, db *database.DB, trackingID string) (*ReportStatus, error) {
	table := database.ServerTableName(db, "security_reports")
	query := fmt.Sprintf("SELECT tracking_id, status, COALESCE(researcher_comment, ''), COALESCE(disclosure_date, ''), token_hash, closed_at, token_last_used FROM %s WHERE tracking_id = ?", table)
	row := db.QueryRow(ctx, query, trackingID)

	var status ReportStatus
	var closedAt, lastAccessDate *string
	if err := row.Scan(&status.TrackingID, &status.Status, &status.ResearcherComment, &status.DisclosureDate, &status.ReportTokenHash, &closedAt, &lastAccessDate); err != nil {
		return nil, err
	}
	if lastAccessDate != nil {
		status.LastAccessDate = strings.TrimSpace(*lastAccessDate)
		if len(status.LastAccessDate) >= len("2006-01-02") {
			date := status.LastAccessDate[:len("2006-01-02")]
			if _, err := time.Parse("2006-01-02", date); err == nil {
				status.LastAccessDate = date
			}
		}
	}
	if closedAt != nil && *closedAt != "" {
		if parsed, err := time.Parse(time.RFC3339, *closedAt); err == nil {
			status.ClosedAt = &parsed
		} else if parsed, err := time.Parse("2006-01-02 15:04:05", *closedAt); err == nil {
			status.ClosedAt = &parsed
		}
	}
	return &status, nil
}

// RecordReportStatusAccess permits one successful researcher status lookup
// per UTC calendar day, atomically across concurrent requests.
func RecordReportStatusAccess(ctx context.Context, db *database.DB, trackingID, accessDate string) (bool, error) {
	table := database.ServerTableName(db, "security_reports")
	query := fmt.Sprintf("UPDATE %s SET token_last_used = ? WHERE tracking_id = ? AND (token_last_used IS NULL OR DATE(token_last_used) <> DATE(?))", table)
	result, err := db.Exec(ctx, query, accessDate, trackingID, accessDate)
	if err != nil {
		return false, fmt.Errorf("record security report status access: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read security report status access result: %w", err)
	}
	return count == 1, nil
}

// DeleteClosedReportsBefore removes only closed reports older than cutoff,
// committing at most 500 rows per transaction and yielding between batches.
func DeleteClosedReportsBefore(ctx context.Context, db *database.DB, cutoff time.Time) (int64, error) {
	if db == nil {
		return 0, fmt.Errorf("security report database is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	table := database.ServerTableName(db, "security_reports")
	var total int64
	for {
		var deleted int64
		err := db.Write(ctx, func(tx database.Tx) error {
			query := fmt.Sprintf("DELETE FROM %s WHERE tracking_id IN (SELECT tracking_id FROM %s WHERE closed_at IS NOT NULL AND datetime(closed_at) < datetime(?) ORDER BY closed_at LIMIT 500)", table, table)
			result, err := database.ExecContext(ctx, tx, query, cutoff.UTC().Format(time.RFC3339))
			if err != nil {
				return fmt.Errorf("delete expired security reports: %w", err)
			}
			deleted, err = result.RowsAffected()
			return err
		})
		if err != nil {
			return total, err
		}
		total += deleted
		if deleted < 500 {
			return total, nil
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return total, ctx.Err()
		case <-timer.C:
		}
	}
}

// TokenExpired reports whether a report's one-shot status-page token has
// expired: 30 days after the report was closed, per AI.md PART 11.
func (rs *ReportStatus) TokenExpired(now time.Time) bool {
	if rs.ClosedAt == nil {
		return false
	}
	return now.After(rs.ClosedAt.Add(ReportTokenExpiryAfterClose))
}

// boolToInt converts a bool to the 0/1 form used by the cve_requested column.
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
