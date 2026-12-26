package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// SecretInstallation is the root secret every other derived key hangs off.
// AI.md PART 11 "Cryptographic Keys".
const SecretInstallation = "installation_secret"

// SecretCookieSigning signs session cookies (HMAC-SHA256).
// AI.md PART 11 "Other Project-Level Secrets": auto-rotated every 90 days,
// previous value valid for 7 days.
const SecretCookieSigning = "cookie_signing_key"

// SecretCSRFToken is the HMAC base for CSRF tokens.
// AI.md PART 11 "Other Project-Level Secrets": auto-rotated every 180 days.
const SecretCSRFToken = "csrf_token_secret"

// SecretDNSValidatedAt names the server-maintained timestamp for the last
// successful DNS-01 certificate issuance or renewal.
const SecretDNSValidatedAt = "dns_validated_at"

// Encryption-key grace rows are wrapped with the active AES key and stored in
// app_secrets rather than in server.yml or secrets.yml.
const (
	SecretEncryptionKeyPrevious        = "encryption_key_previous"
	SecretEncryptionKeyPreviousUntil   = "encryption_key_previous_until"
	SecretEncryptionKeyRotationPending = "encryption_key_rotation_pending"
)

// secretLength is the mandated size of every app_secrets value: 32 bytes
// (256 bits) of crypto/rand, stored base64-encoded.
const secretLength = 32

const csrfSecretRotationInterval = 180 * 24 * time.Hour

// secretGrace is how long a rotated-out secret stays valid so in-flight
// HMACs (security_id URLs, signed cookies) still validate: 7 days.
const secretGrace = 7 * 24 * time.Hour

// AppSecret is one row of the app_secrets table.
// Values are base64-encoded and MUST never be logged or returned by an API.
type AppSecret struct {
	Name              string    `json:"name"`
	Value             string    `json:"value"`
	UpdatedAt         string    `json:"updated_at"`
	PreviousValue     string    `json:"-"`
	PreviousExpiresAt time.Time `json:"-"`
}

// ExportAppSecrets returns every persisted app_secrets row without applying
// runtime expiry filtering, so backups preserve active rotation grace state.
func ExportAppSecrets(ctx context.Context, db *DB) (secrets []AppSecret, err error) {
	table := ServerTableName(db, "app_secrets")
	rows, err := db.Query(ctx, fmt.Sprintf(`SELECT name, value, updated_at FROM %s ORDER BY name`, table))
	if err != nil {
		return nil, fmt.Errorf("export app secrets: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var secret AppSecret
		if err := rows.Scan(&secret.Name, &secret.Value, &secret.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan app secret backup row: %w", err)
		}
		secrets = append(secrets, secret)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read app secrets for backup: %w", err)
	}
	return secrets, nil
}

// ImportAppSecrets writes backup rows transactionally. When onlyIfEmpty is
// true, the operation is a no-op if the destination already has any rows.
func ImportAppSecrets(ctx context.Context, db *DB, secrets []AppSecret, onlyIfEmpty bool) error {
	if db == nil {
		return fmt.Errorf("import app secrets: database is nil")
	}
	return WithTransaction(ctx, db, func(tx Tx) error {
		return importAppSecretsTx(ctx, tx, db, secrets, onlyIfEmpty)
	})
}

func importAppSecretsTx(ctx context.Context, tx Tx, db *DB, secrets []AppSecret, onlyIfEmpty bool) error {
	if db == nil || tx == nil {
		return fmt.Errorf("import app secrets: database transaction is nil")
	}
	table := ServerTableName(db, "app_secrets")
	if onlyIfEmpty {
		var count int
		if err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&count); err != nil {
			return fmt.Errorf("check destination app secrets: %w", err)
		}
		if count > 0 {
			return nil
		}
	}
	query := fmt.Sprintf(`INSERT INTO %s (name, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, table)
	for _, secret := range secrets {
		if secret.Name == "" || secret.Value == "" {
			return fmt.Errorf("import app secrets: backup contains an empty name or value")
		}
		updatedAt := secret.UpdatedAt
		if updatedAt == "" {
			updatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if _, err := tx.ExecContext(ctx, query, secret.Name, secret.Value, updatedAt); err != nil {
			return fmt.Errorf("restore app secret row: %w", err)
		}
	}
	return nil
}

// generateSecret returns a new 32-byte crypto/rand secret, base64-encoded.
func generateSecret() (string, error) {
	buf := make([]byte, secretLength)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("failed to generate secret: %w", err)
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}

// GetSecret loads one app_secrets row. It returns sql.ErrNoRows when the
// secret has not been generated yet.
func GetSecret(ctx context.Context, db *DB, name string) (*AppSecret, error) {
	table := ServerTableName(db, "app_secrets")
	query := fmt.Sprintf(`SELECT name, value, updated_at FROM %s WHERE name = ?`, table)
	var secret AppSecret
	row := db.QueryRow(ctx, query, name)
	if err := row.Scan(&secret.Name, &secret.Value, &secret.UpdatedAt); err != nil {
		return nil, err
	}
	var previousUntil string
	if err := db.QueryRow(ctx, fmt.Sprintf(`SELECT value FROM %s WHERE name = ?`, table), name+"_previous_until").Scan(&previousUntil); err == nil {
		secret.PreviousExpiresAt, err = parseSecretTimestamp(sql.NullString{String: previousUntil, Valid: true})
		if err != nil {
			return nil, fmt.Errorf("parse previous expiry for %s: %w", name, err)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err := db.QueryRow(ctx, fmt.Sprintf(`SELECT value FROM %s WHERE name = ?`, table), name+"_previous").Scan(&secret.PreviousValue); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// A previous value past its grace window is no longer valid material.
	if secret.PreviousValue != "" && !secret.PreviousExpiresAt.IsZero() &&
		time.Now().After(secret.PreviousExpiresAt) {
		secret.PreviousValue = ""
	}
	return &secret, nil
}

func parseSecretTimestamp(value sql.NullString) (time.Time, error) {
	if !value.Valid || value.String == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	} {
		if parsed, err := time.Parse(layout, value.String); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp format")
}

// SetAppSecretValue stores a non-key app_secrets value such as a validation
// timestamp without generating or exposing secret material.
func SetAppSecretValue(ctx context.Context, db *DB, name, value string) error {
	table := ServerTableName(db, "app_secrets")
	query := fmt.Sprintf(`INSERT INTO %s (name, value, updated_at)
		VALUES (?, ?, strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now'))
		ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, table)
	if _, err := db.Exec(ctx, query, name, value); err != nil {
		return fmt.Errorf("store %s: %w", name, err)
	}
	return nil
}

// DeleteAppSecretValue removes an optional app_secrets value.
func DeleteAppSecretValue(ctx context.Context, db *DB, name string) error {
	table := ServerTableName(db, "app_secrets")
	if _, err := db.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE name = ?`, table), name); err != nil {
		return fmt.Errorf("delete %s: %w", name, err)
	}
	return nil
}

// EnsureSecret returns the named secret, generating and persisting a new
// 32-byte value on first call. AI.md PART 11: "Generated on first start,
// before any user-visible operation."
func EnsureSecret(ctx context.Context, db *DB, name string) (*AppSecret, error) {
	secret, err := GetSecret(ctx, db, name)
	if err == nil {
		return secret, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	value, err := generateSecret()
	if err != nil {
		return nil, err
	}

	table := ServerTableName(db, "app_secrets")
	insert := fmt.Sprintf(`INSERT INTO %s (name, value, updated_at)
		VALUES (?, ?, strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', 'now'))
		ON CONFLICT(name) DO NOTHING`, table)
	if _, err := db.Exec(ctx, insert, name, value); err != nil {
		return nil, fmt.Errorf("failed to store %s: %w", name, err)
	}

	// Re-read so a concurrent generator's value wins consistently for every
	// caller rather than each returning its own losing candidate.
	return GetSecret(ctx, db, name)
}

// EnsureCSRFSecret initializes or automatically rotates the CSRF HMAC secret.
// Rotation is triggered by server-token regeneration or the 180-day age limit.
func EnsureCSRFSecret(ctx context.Context, db *DB, now time.Time, serverTokenRegenerated bool) (*AppSecret, error) {
	if db == nil {
		return nil, fmt.Errorf("ensure CSRF secret: database is nil")
	}
	secret, err := GetSecret(ctx, db, SecretCSRFToken)
	if errors.Is(err, sql.ErrNoRows) {
		return EnsureSecret(ctx, db, SecretCSRFToken)
	}
	if err != nil {
		return nil, fmt.Errorf("read CSRF secret: %w", err)
	}
	updatedAt, err := parseSecretTimestamp(sql.NullString{String: secret.UpdatedAt, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("parse CSRF secret timestamp: %w", err)
	}
	if !serverTokenRegenerated && now.UTC().Sub(updatedAt) < csrfSecretRotationInterval {
		return secret, nil
	}
	value, err := generateSecret()
	if err != nil {
		return nil, fmt.Errorf("generate CSRF secret: %w", err)
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	table := ServerTableName(db, "app_secrets")
	result, err := db.Exec(ctx, fmt.Sprintf(`UPDATE %s SET value = ?, updated_at = ? WHERE name = ? AND updated_at = ?`, table), value, stamp, SecretCSRFToken, secret.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("rotate CSRF secret: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("check CSRF secret rotation: %w", err)
	}
	if changed == 0 {
		secret, err = GetSecret(ctx, db, SecretCSRFToken)
		if err != nil {
			return nil, fmt.Errorf("reload concurrently rotated CSRF secret: %w", err)
		}
		return secret, nil
	}
	secret, err = GetSecret(ctx, db, SecretCSRFToken)
	if err != nil {
		return nil, fmt.Errorf("read rotated CSRF secret: %w", err)
	}
	return secret, nil
}

// RotateSecret generates a new value for the named secret and keeps the
// prior value valid for the grace window so in-flight HMACs still verify.
// The new secret is returned; the caller is responsible for the audit log
// entry (AI.md PART 11 "Secret Rotation").
func RotateSecret(ctx context.Context, db *DB, name string) (*AppSecret, error) {
	value, err := generateSecret()
	if err != nil {
		return nil, err
	}
	return RotateSecretTo(ctx, db, name, value)
}

// SecretRotationResult describes an age-based secret rotation check.
type SecretRotationResult struct {
	Secret           *AppSecret
	Rotated          bool
	TimestampWarning string
}

// RotateSecretIfDue rotates a secret once its updated_at timestamp reaches
// maxAge. An unparseable timestamp is treated as due and returned for one
// caller warning; it never turns a bad timestamp into a recurring task error.
func RotateSecretIfDue(ctx context.Context, db *DB, name string, now time.Time, maxAge time.Duration) (SecretRotationResult, error) {
	if db == nil {
		return SecretRotationResult{}, fmt.Errorf("rotate %s: database is nil", name)
	}
	if name == "" || maxAge <= 0 {
		return SecretRotationResult{}, fmt.Errorf("rotate secret: name and positive maximum age are required")
	}
	secret, err := GetSecret(ctx, db, name)
	if err != nil {
		return SecretRotationResult{}, fmt.Errorf("read %s: %w", name, err)
	}
	if secret.PreviousValue != "" {
		return SecretRotationResult{Secret: secret}, nil
	}
	updatedAt, parseErr := parseSecretTimestamp(sql.NullString{String: secret.UpdatedAt, Valid: true})
	if parseErr == nil && updatedAt.IsZero() {
		parseErr = fmt.Errorf("timestamp is empty")
	}
	if parseErr == nil && now.UTC().Sub(updatedAt) < maxAge {
		return SecretRotationResult{Secret: secret}, nil
	}
	result := SecretRotationResult{}
	if parseErr != nil {
		result.TimestampWarning = fmt.Sprintf("%s updated_at %q is unparseable; rotating because age cannot be proven", name, secret.UpdatedAt)
	}
	rotated, err := RotateSecret(ctx, db, name)
	if err != nil {
		return result, fmt.Errorf("rotate %s: %w", name, err)
	}
	result.Secret = rotated
	result.Rotated = true
	return result, nil
}

// RotateSecretTo stores the supplied new value and its previous-value rows in
// one transaction. Callers that must re-encrypt dependent material can use
// the same value for both operations.
func RotateSecretTo(ctx context.Context, db *DB, name, value string) (*AppSecret, error) {
	if value == "" {
		return nil, fmt.Errorf("failed to rotate %s: new value is empty", name)
	}
	current, err := EnsureSecret(ctx, db, name)
	if err != nil {
		return nil, err
	}
	if current.PreviousValue != "" && time.Now().UTC().Before(current.PreviousExpiresAt) {
		return nil, fmt.Errorf("failed to rotate %s: previous secret is still within its grace period", name)
	}

	table := ServerTableName(db, "app_secrets")
	until := time.Now().UTC().Add(secretGrace).Format(time.RFC3339Nano)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if err := WithTransaction(ctx, db, func(tx Tx) error {
		if db.IsRemote() && db.IsDegraded() {
			return fmt.Errorf("remote database is degraded")
		}
		for rowName, rowValue := range map[string]string{name + "_previous": current.Value, name + "_previous_until": until} {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, table), rowName, rowValue, stamp); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET value = ?, updated_at = ? WHERE name = ?`, table), value, stamp, name)
		if err == nil {
			if count, countErr := result.RowsAffected(); countErr != nil {
				return countErr
			} else if count != 1 {
				return sql.ErrNoRows
			}
		}
		return err
	}); err != nil {
		return nil, fmt.Errorf("failed to rotate %s: %w", name, err)
	}
	return GetSecret(ctx, db, name)
}
