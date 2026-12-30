package owner

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/database"
	"github.com/google/uuid"
)

var (
	ErrInvalidToken      = errors.New("invalid owner token")
	ErrNotFound          = errors.New("owner token not found")
	ErrForbidden         = errors.New("primary owner token required")
	ErrInsufficientScope = errors.New("owner token scope is insufficient")
	ErrTokenLimit        = errors.New("linked token limit reached")
	ErrDuplicate         = errors.New("linked token name already exists")
	ErrConfirmation      = errors.New("owner token confirmation did not match")
)

const tokenAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

const (
	ScopeRead      = "read"
	ScopeReadWrite = "read-write"
	ScopeGlobal    = "global"
)

type Identity struct {
	OwnerID string
	TokenID string
	Kind    string
	Scope   string
	Prefix  string
	Last4   string
}

type Token struct {
	ID         string
	Kind       string
	Scope      string
	Name       string
	Prefix     string
	Last4      string
	CreatedAt  time.Time
	RotatedAt  *time.Time
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
	RevokedAt  *time.Time
}

const SystemOwnerID = "system"

// OperatorIdentity returns the reserved system-owner identity when token is the
// configured operator credential. The comparison uses fixed-size SHA-256 hashes.
func OperatorIdentity(token, configured string) (Identity, bool) {
	if !validOperatorToken(token) || !validOperatorToken(configured) {
		return Identity{}, false
	}
	presented, expected := tokenHash(token), tokenHash(configured)
	if subtle.ConstantTimeCompare([]byte(presented), []byte(expected)) != 1 {
		return Identity{}, false
	}
	return Identity{OwnerID: SystemOwnerID, TokenID: SystemOwnerID, Kind: "operator", Scope: ScopeGlobal, Prefix: token[:12], Last4: token[len(token)-4:]}, true
}

func validOperatorToken(token string) bool {
	if len(token) != 36 || !strings.HasPrefix(token, "adm_") {
		return false
	}
	for _, c := range token[4:] {
		if !strings.ContainsRune(tokenAlphabet, c) {
			return false
		}
	}
	return true
}

// OwnerRevocationCounts describes rows removed when an owner revokes the primary token.
type OwnerRevocationCounts struct {
	Tokens    int64
	Resources int64
}

type Manager struct {
	db            database.Reader
	table         string
	tokenIDColumn string
	owners        string
	audit         string
	key           []byte
	maxLinked     int
	clock         func() time.Time
	writer        *database.DB
}

// MaxLinked returns the configured maximum number of active linked tokens per owner.
func (m *Manager) MaxLinked() int {
	return m.maxLinked
}

func newManager(db database.Reader, table, owners, audit, encryptionKey string, maxLinked int) (*Manager, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encryptionKey))
	if err != nil || len(key) != 32 {
		return nil, errors.New("owner tokens require a base64-encoded 32-byte encryption key")
	}
	if maxLinked < 1 {
		maxLinked = 25
	}
	manager := &Manager{db: db, table: table, owners: owners, audit: audit, key: key, maxLinked: maxLinked, clock: time.Now}
	return manager, nil
}

func NewManagerWithDB(db *database.DB, encryptionKey string, maxLinked int) (*Manager, error) {
	if db == nil {
		return nil, errors.New("owner token database is unavailable")
	}
	tokenIDColumn, err := database.OwnerTokenPublicIDColumn(context.Background(), db)
	if err != nil {
		return nil, fmt.Errorf("resolve owner token public identifier: %w", err)
	}
	manager, err := newManager(
		db.Read(context.Background()),
		database.ServerTableName(db, "api_tokens"),
		database.ServerTableName(db, "owners"),
		database.ServerTableName(db, "audit_log"),
		encryptionKey,
		maxLinked,
	)
	if err == nil {
		manager.tokenIDColumn = tokenIDColumn
		manager.writer = db
	}
	return manager, err
}

func (m *Manager) withWrite(ctx context.Context, fn func(database.Tx) error) error {
	if m.writer != nil {
		return m.writer.Write(ctx, fn)
	}
	return errors.New("owner write store unavailable")
}

func (m *Manager) execWrite(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	var result sql.Result
	err := m.withWrite(ctx, func(tx database.Tx) error {
		var err error
		result, err = database.ExecContext(ctx, tx, query, args...)
		return err
	})
	return result, err
}

func (m *Manager) Issue(ctx context.Context) (identity Identity, plaintext string, err error) {
	return m.IssueWithSource(ctx, "issue")
}

// EnsureSystemOwner creates the reserved owner row if it is absent.
func (m *Manager) EnsureSystemOwner(ctx context.Context) error {
	var exists bool
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT EXISTS(SELECT 1 FROM `+m.owners+` WHERE id = ?)`, SystemOwnerID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	now := m.clock().Unix()
	_, err := m.execWrite(ctx, `INSERT INTO `+m.owners+` (id, created_at, last_seen_at) VALUES (?, ?, ?)`, SystemOwnerID, now, now)
	if err != nil {
		var present bool
		if checkErr := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT EXISTS(SELECT 1 FROM `+m.owners+` WHERE id = ?)`, SystemOwnerID).Scan(&present); checkErr == nil && present {
			return nil
		}
	}
	return err
}

// IssueWithSource creates a primary token and records the issuing workflow in
// the same durable transaction as the owner, credential, and audit event.
func (m *Manager) IssueWithSource(ctx context.Context, source string) (identity Identity, plaintext string, err error) {
	ownerID := uuid.NewString()
	token, err := newToken()
	if err != nil {
		return Identity{}, "", err
	}
	hash := tokenHash(token)
	enc, err := m.encrypt(token)
	if err != nil {
		return Identity{}, "", err
	}
	now := m.clock().Unix()
	id, err := uuid.NewV7()
	if err != nil {
		return Identity{}, "", err
	}
	err = m.withWrite(ctx, func(tx database.Tx) error {
		if _, err := database.ExecContext(ctx, tx, `INSERT INTO `+m.owners+` (id, created_at, last_seen_at) VALUES (?, ?, ?)`, ownerID, now, now); err != nil {
			return err
		}
		if _, err := database.ExecContext(ctx, tx, `INSERT INTO `+m.table+` (`+m.tokenIDColumn+`, name, token_hash, token_prefix, token_last4, owner_id, kind, scope, token_enc, created_at) VALUES (?, 'primary', ?, ?, ?, ?, 'primary', 'global', ?, ?)`, id.String(), hash, token[:12], token[len(token)-4:], ownerID, enc, now); err != nil {
			return err
		}
		details, err := json.Marshal(map[string]string{"token_prefix": token[:12], "source": source})
		if err != nil {
			return err
		}
		_, err = database.ExecContext(ctx, tx, `INSERT INTO `+m.audit+` (id, timestamp, actor_type, actor_id, action, resource_type, resource_id, details) VALUES (?, ?, 'owner', ?, 'token.created', 'api_token', ?, ?)`, uuid.NewString(), now, ownerID, token[:12], string(details))
		return err
	})
	if err != nil {
		return Identity{}, "", err
	}
	identity = Identity{OwnerID: ownerID, TokenID: id.String(), Kind: "primary", Scope: ScopeGlobal, Prefix: token[:12]}
	return identity, token, nil
}

func (m *Manager) Resolve(ctx context.Context, token string) (Identity, error) {
	return m.resolve(ctx, token, true)
}

// ResolveReadOnly validates a token without updating last-used or owner-seen timestamps.
func (m *Manager) ResolveReadOnly(ctx context.Context, token string) (Identity, error) {
	return m.resolve(ctx, token, false)
}

// HasStoredTokenPrefix reports whether a well-formed owner token shares its
// first eight characters with any stored token prefix, including revoked rows.
func (m *Manager) HasStoredTokenPrefix(ctx context.Context, token string) (bool, error) {
	if !validToken(token) {
		return false, nil
	}
	pattern := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(token[:8]) + "%"
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery,
		`SELECT token_prefix FROM `+m.table+` WHERE token_prefix LIKE ? ESCAPE '!'`, pattern)
	if err != nil {
		return false, err
	}
	found := false
	for rows.Next() {
		var storedPrefix string
		if err := rows.Scan(&storedPrefix); err != nil {
			if closeErr := rows.Close(); closeErr != nil {
				return false, errors.Join(err, fmt.Errorf("close owner-token prefix rows: %w", closeErr))
			}
			return false, err
		}
		if len(storedPrefix) != 12 || !validToken(storedPrefix+strings.Repeat("A", 24)) {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(storedPrefix[:8]), []byte(token[:8])) == 1 {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		if closeErr := rows.Close(); closeErr != nil {
			return false, errors.Join(err, fmt.Errorf("close owner-token prefix rows: %w", closeErr))
		}
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	return found, nil
}

func (m *Manager) resolve(ctx context.Context, token string, touch bool) (Identity, error) {
	if !validToken(token) {
		return Identity{}, ErrInvalidToken
	}
	hash := tokenHash(token)
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutComplexQuery, `SELECT t.`+m.tokenIDColumn+`, t.owner_id, t.kind, t.scope, t.token_prefix, t.token_hash, t.expires_at, t.last_used_at, o.last_seen_at FROM `+m.table+` t JOIN `+m.owners+` o ON o.id = t.owner_id WHERE t.token_prefix = ? AND t.revoked_at IS NULL AND t.owner_id IS NOT NULL`, token[:12])
	if err != nil {
		return Identity{}, err
	}
	var identity Identity
	var expiry sql.NullInt64
	var lastUsed, ownerLastSeen sql.NullInt64
	matched := false
	for rows.Next() {
		var id Identity
		var storedHash string
		var expires sql.NullInt64
		var tokenLastUsed, lastSeen sql.NullInt64
		if err := rows.Scan(&id.TokenID, &id.OwnerID, &id.Kind, &id.Scope, &id.Prefix, &storedHash, &expires, &tokenLastUsed, &lastSeen); err != nil {
			if closeErr := rows.Close(); closeErr != nil {
				return Identity{}, errors.Join(err, fmt.Errorf("close owner-token rows: %w", closeErr))
			}
			return Identity{}, err
		}
		equal := subtle.ConstantTimeCompare([]byte(hash), []byte(storedHash))
		if equal == 1 && id.OwnerID != "" {
			identity, expiry, lastUsed, ownerLastSeen, matched = id, expires, tokenLastUsed, lastSeen, true
		}
	}
	if err := rows.Err(); err != nil {
		if closeErr := rows.Close(); closeErr != nil {
			return Identity{}, errors.Join(err, fmt.Errorf("close owner-token rows: %w", closeErr))
		}
		return Identity{}, err
	}
	if err := rows.Close(); err != nil {
		return Identity{}, err
	}
	if !matched || (expiry.Valid && expiry.Int64 <= m.clock().Unix()) {
		return Identity{}, ErrInvalidToken
	}
	switch identity.Kind {
	case "primary":
		if identity.Scope != ScopeGlobal {
			return Identity{}, ErrInvalidToken
		}
	case "linked":
		if identity.Scope != ScopeRead && identity.Scope != ScopeReadWrite {
			return Identity{}, ErrInvalidToken
		}
	default:
		return Identity{}, ErrInvalidToken
	}
	now := m.clock().Unix()
	if touch && (!lastUsed.Valid || lastUsed.Int64 <= now-300 || !ownerLastSeen.Valid || ownerLastSeen.Int64 <= now-300) {
		if err := m.withWrite(ctx, func(tx database.Tx) error {
			if !lastUsed.Valid || lastUsed.Int64 <= now-300 {
				if _, err := database.ExecContext(ctx, tx, `UPDATE `+m.table+` SET last_used_at = ? WHERE `+m.tokenIDColumn+` = ? AND (last_used_at IS NULL OR last_used_at <= ?)`, now, identity.TokenID, now-300); err != nil {
					return err
				}
			}
			if !ownerLastSeen.Valid || ownerLastSeen.Int64 <= now-300 {
				if _, err := database.ExecContext(ctx, tx, `UPDATE `+m.owners+` SET last_seen_at = ? WHERE id = ? AND last_seen_at <= ?`, now, identity.OwnerID, now-300); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return Identity{}, err
		}
	}
	return identity, nil
}

func (m *Manager) IssueOrResolve(ctx context.Context, token string) (Identity, string, error) {
	if token != "" {
		if identity, err := m.Resolve(ctx, token); err == nil {
			return identity, "", nil
		} else if !errors.Is(err, ErrInvalidToken) {
			return Identity{}, "", err
		}
	}
	return m.IssueWithSource(ctx, "resource")
}

// ScopeAllows reports whether an owner-token scope grants the requested access.
func ScopeAllows(actual, required string) bool {
	if actual == ScopeGlobal {
		return required == ScopeRead || required == ScopeReadWrite || required == ScopeGlobal
	}
	switch required {
	case ScopeRead:
		return actual == ScopeRead || actual == ScopeReadWrite
	case ScopeReadWrite:
		return actual == ScopeReadWrite
	case ScopeGlobal:
		return false
	default:
		return false
	}
}

func (m *Manager) List(ctx context.Context, identity Identity) (items []Token, err error) {
	if !ScopeAllows(identity.Scope, ScopeGlobal) {
		return nil, ErrInsufficientScope
	}
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT `+m.tokenIDColumn+`, kind, scope, COALESCE(name, ''), token_prefix, token_last4, created_at, rotated_at, last_used_at, expires_at, revoked_at FROM `+m.table+` WHERE owner_id = ? ORDER BY kind, `+m.tokenIDColumn, identity.OwnerID)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close owner-token list rows: %w", closeErr))
		}
	}()
	items = make([]Token, 0)
	for rows.Next() {
		var item Token
		var created int64
		var rotated, lastUsed, expires, revoked sql.NullInt64
		if err := rows.Scan(&item.ID, &item.Kind, &item.Scope, &item.Name, &item.Prefix, &item.Last4, &created, &rotated, &lastUsed, &expires, &revoked); err != nil {
			return nil, err
		}
		item.CreatedAt = time.Unix(created, 0).UTC()
		item.RotatedAt = unixTime(rotated)
		item.LastUsedAt = unixTime(lastUsed)
		item.ExpiresAt = unixTime(expires)
		item.RevokedAt = unixTime(revoked)
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListForIdentity adds the operator token as a synthetic primary token for the
// system owner. The credential remains in secrets.yml and is never persisted.
func (m *Manager) ListForIdentity(ctx context.Context, identity Identity) ([]Token, error) {
	items, err := m.List(ctx, identity)
	if err != nil || identity.OwnerID != SystemOwnerID || identity.Kind != "operator" {
		return items, err
	}
	var created int64
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT created_at FROM `+m.owners+` WHERE id = ?`, SystemOwnerID).Scan(&created); err != nil {
		return nil, err
	}
	primary := Token{ID: SystemOwnerID, Kind: "primary", Scope: ScopeGlobal, Name: "primary", Prefix: identity.Prefix, Last4: identity.Last4, CreatedAt: time.Unix(created, 0).UTC()}
	return append([]Token{primary}, items...), nil
}

func (m *Manager) ActiveCounts(ctx context.Context) (map[string]int, error) {
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT kind, COUNT(*) FROM `+m.table+` WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?) GROUP BY kind`, m.clock().Unix())
	if err != nil {
		return nil, err
	}
	counts := map[string]int{"primary": 0, "linked": 0}
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			return nil, err
		}
		if kind == "primary" || kind == "linked" {
			counts[kind] = count
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return counts, nil
}

func (m *Manager) Reveal(ctx context.Context, identity Identity, tokenID string) (string, error) {
	if !ScopeAllows(identity.Scope, ScopeGlobal) {
		return "", ErrInsufficientScope
	}
	if tokenID == SystemOwnerID && identity.OwnerID == SystemOwnerID {
		return "", ErrForbidden
	}
	var encrypted string
	err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT token_enc FROM `+m.table+` WHERE `+m.tokenIDColumn+` = ? AND owner_id = ? AND revoked_at IS NULL`, tokenID, identity.OwnerID).Scan(&encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	token, err := m.decrypt(encrypted)
	if err != nil {
		return "", err
	}
	if err := m.Audit(ctx, identity, "token.revealed"); err != nil {
		return "", err
	}
	return token, nil
}

// Mask returns a presentation-only token string; list responses never include encrypted or raw token values.
func (m *Manager) Mask(ctx context.Context, identity Identity, tokenID string) (string, error) {
	if !ScopeAllows(identity.Scope, ScopeGlobal) {
		return "", ErrInsufficientScope
	}
	if identity.Kind == "operator" && identity.OwnerID == SystemOwnerID && tokenID == SystemOwnerID {
		return "adm_••••••••••••••••••••••••••••" + identity.Last4, nil
	}
	var prefix, last4 string
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT token_prefix, token_last4 FROM `+m.table+` WHERE `+m.tokenIDColumn+` = ? AND owner_id = ?`, tokenID, identity.OwnerID).Scan(&prefix, &last4); errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	} else if err != nil {
		return "", err
	}
	if len(last4) != 4 {
		return "", errors.New("owner token last-four metadata is unavailable")
	}
	if !strings.HasPrefix(prefix, "own_") {
		return "", ErrInvalidToken
	}
	return "own_••••••••••••••••••••••••••••" + last4, nil
}

// BackfillTokenLast4 derives display metadata from encrypted credentials after
// any pending encryption-key rotation has completed. It never stores plaintext.
func (m *Manager) BackfillTokenLast4(ctx context.Context) (int, error) {
	rows, err := database.QueryContext(ctx, m.db, database.TimeoutBulk, `SELECT `+m.tokenIDColumn+`, token_enc FROM `+m.table+` WHERE owner_id IS NOT NULL AND token_last4 = '' AND token_enc <> '' ORDER BY `+m.tokenIDColumn)
	if err != nil {
		return 0, fmt.Errorf("read owner token metadata to backfill last four: %w", err)
	}
	type rowData struct{ id, encrypted string }
	var pending []rowData
	for rows.Next() {
		var row rowData
		if err := rows.Scan(&row.id, &row.encrypted); err != nil {
			return 0, errors.Join(err, rows.Close())
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		return 0, errors.Join(err, rows.Close())
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	updated := 0
	for _, row := range pending {
		token, err := m.decrypt(row.encrypted)
		if err != nil {
			return updated, fmt.Errorf("decrypt owner token metadata for row %s: %w", row.id, err)
		}
		if !validToken(token) {
			return updated, fmt.Errorf("owner token metadata for row %s is invalid", row.id)
		}
		result, err := m.execWrite(ctx, `UPDATE `+m.table+` SET token_last4 = ? WHERE `+m.tokenIDColumn+` = ? AND token_last4 = ''`, token[len(token)-4:], row.id)
		if err != nil {
			return updated, fmt.Errorf("write owner token metadata for row %s: %w", row.id, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return updated, fmt.Errorf("read owner token metadata write result for row %s: %w", row.id, err)
		}
		updated += int(affected)
	}
	return updated, nil
}

func (m *Manager) Rotate(ctx context.Context, identity Identity, tokenID string) (string, error) {
	if !ScopeAllows(identity.Scope, ScopeGlobal) {
		return "", ErrInsufficientScope
	}
	if tokenID == SystemOwnerID && identity.OwnerID == SystemOwnerID {
		return "", ErrForbidden
	}
	token, err := newToken()
	if err != nil {
		return "", err
	}
	encrypted, err := m.encrypt(token)
	if err != nil {
		return "", err
	}
	res, err := m.execWrite(ctx, `UPDATE `+m.table+` SET token_hash = ?, token_prefix = ?, token_last4 = ?, token_enc = ?, rotated_at = ?, last_used_at = NULL WHERE `+m.tokenIDColumn+` = ? AND owner_id = ? AND revoked_at IS NULL`, tokenHash(token), token[:12], token[len(token)-4:], encrypted, m.clock().Unix(), tokenID, identity.OwnerID)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", ErrNotFound
	}
	if err := m.Audit(ctx, Identity{OwnerID: identity.OwnerID, TokenID: tokenID, Kind: identity.Kind, Prefix: token[:12]}, "token.rotated"); err != nil {
		return "", err
	}
	return token, nil
}

func (m *Manager) CreateLinked(ctx context.Context, identity Identity, name string, expiry *time.Time) (string, string, error) {
	return m.CreateLinkedWithScope(ctx, identity, name, ScopeReadWrite, expiry)
}

// CreateLinkedWithScope creates a linked token with the requested permission scope.
func (m *Manager) CreateLinkedWithScope(ctx context.Context, identity Identity, name, scope string, expiry *time.Time) (string, string, error) {
	if !ScopeAllows(identity.Scope, ScopeGlobal) {
		return "", "", ErrInsufficientScope
	}
	if scope != ScopeRead && scope != ScopeReadWrite {
		return "", "", errors.New("token scope must be read or read-write")
	}
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 64 {
		return "", "", errors.New("token name must be 1–64 characters")
	}
	var count int
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT COUNT(*) FROM `+m.table+` WHERE owner_id = ? AND kind = 'linked' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`, identity.OwnerID, m.clock().Unix()).Scan(&count); err != nil {
		return "", "", err
	}
	if count >= m.maxLinked {
		return "", "", ErrTokenLimit
	}
	token, err := newToken()
	if err != nil {
		return "", "", err
	}
	encrypted, err := m.encrypt(token)
	if err != nil {
		return "", "", err
	}
	var expiryValue interface{}
	if expiry != nil {
		expiryValue = expiry.Unix()
	}
	id, err := uuid.NewV7()
	if err != nil {
		return "", "", err
	}
	_, err = m.execWrite(ctx, `INSERT INTO `+m.table+` (`+m.tokenIDColumn+`, name, token_hash, token_prefix, token_last4, owner_id, kind, scope, token_enc, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, 'linked', ?, ?, ?, ?)`, id.String(), name, tokenHash(token), token[:12], token[len(token)-4:], identity.OwnerID, scope, encrypted, m.clock().Unix(), expiryValue)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return "", "", ErrDuplicate
		}
		return "", "", err
	}
	if err := m.Audit(ctx, Identity{OwnerID: identity.OwnerID, TokenID: id.String(), Kind: "linked", Scope: scope, Prefix: token[:12]}, "token.created"); err != nil {
		return "", "", err
	}
	return id.String(), token, nil
}

func (m *Manager) UpdateLinked(ctx context.Context, identity Identity, tokenID string, name string, expiry *time.Time) error {
	if !ScopeAllows(identity.Scope, ScopeGlobal) {
		return ErrInsufficientScope
	}
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 64 {
		return errors.New("token name must be 1–64 characters")
	}
	var expiryValue interface{}
	if expiry != nil {
		expiryValue = expiry.Unix()
	}
	res, err := m.execWrite(ctx, `UPDATE `+m.table+` SET name = ?, expires_at = ? WHERE `+m.tokenIDColumn+` = ? AND owner_id = ? AND kind = 'linked' AND revoked_at IS NULL`, name, expiryValue, tokenID, identity.OwnerID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return ErrDuplicate
		}
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return m.Audit(ctx, identity, "token.updated")
}

// Audit records a credential-management action without ever storing the raw token.
func (m *Manager) Audit(ctx context.Context, identity Identity, action string) error {
	return m.AuditResource(ctx, identity, action, "api_token", identity.Prefix)
}

func (m *Manager) AuditResource(ctx context.Context, identity Identity, action, resourceType, resourceID string) error {
	actorType := "owner"
	actorID := identity.OwnerID
	if identity.Kind == "operator" || identity.OwnerID == SystemOwnerID {
		actorType = "operator"
		actorID = "operator"
		if identity.Kind == "linked" && identity.OwnerID == SystemOwnerID {
			actorID = "operator:" + identity.Prefix
		}
	}
	details, err := json.Marshal(map[string]string{"token_prefix": identity.Prefix, "owner_id": identity.OwnerID})
	if err != nil {
		return err
	}
	_, err = m.execWrite(ctx, `INSERT INTO `+m.audit+` (id, timestamp, actor_type, actor_id, action, resource_type, resource_id, details) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, uuid.NewString(), m.clock().Unix(), actorType, actorID, action, resourceType, resourceID, string(details))
	return err
}

func (m *Manager) RevokeLinked(ctx context.Context, identity Identity, tokenID string) error {
	if !ScopeAllows(identity.Scope, ScopeGlobal) {
		return ErrInsufficientScope
	}
	var prefix string
	if err := database.QueryRowContext(ctx, m.db, database.TimeoutSimpleQuery, `SELECT token_prefix FROM `+m.table+` WHERE `+m.tokenIDColumn+` = ? AND owner_id = ? AND kind = 'linked' AND revoked_at IS NULL`, tokenID, identity.OwnerID).Scan(&prefix); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	res, err := m.execWrite(ctx, `UPDATE `+m.table+` SET revoked_at = ?, revoked_reason = 'owner_revoked' WHERE `+m.tokenIDColumn+` = ? AND owner_id = ? AND kind = 'linked' AND revoked_at IS NULL`, m.clock().Unix(), tokenID, identity.OwnerID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return m.Audit(ctx, Identity{OwnerID: identity.OwnerID, TokenID: tokenID, Kind: identity.Kind, Prefix: prefix}, "token.revoked")
}

// RevokeOwner atomically deletes an owner's resources and credentials after
// verifying the primary token's last four characters.
func (m *Manager) RevokeOwner(ctx context.Context, identity Identity, confirmation, source string) (OwnerRevocationCounts, error) {
	var counts OwnerRevocationCounts
	if !ScopeAllows(identity.Scope, ScopeGlobal) {
		return counts, ErrInsufficientScope
	}
	if identity.Kind == "operator" || identity.OwnerID == SystemOwnerID {
		return counts, ErrForbidden
	}
	err := m.withWrite(ctx, func(tx database.Tx) error {
		var last4 string
		if err := database.QueryRowContext(ctx, tx, database.TimeoutSimpleQuery, `SELECT token_last4 FROM `+m.table+` WHERE `+m.tokenIDColumn+` = ? AND owner_id = ? AND kind = 'primary' AND revoked_at IS NULL`, identity.TokenID, identity.OwnerID).Scan(&last4); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if len(confirmation) != len(last4) || subtle.ConstantTimeCompare([]byte(confirmation), []byte(last4)) != 1 {
			return ErrConfirmation
		}
		alerts := database.ServerTableName(m.writer, "search_alerts")
		results := database.ServerTableName(m.writer, "search_alert_results")
		for query, target := range map[string]*int64{
			`SELECT COUNT(*) FROM ` + m.table + ` WHERE owner_id = ?`: &counts.Tokens,
			`SELECT COUNT(*) FROM ` + alerts + ` WHERE owner_id = ?`:  &counts.Resources,
		} {
			if err := database.QueryRowContext(ctx, tx, database.TimeoutSimpleQuery, query, identity.OwnerID).Scan(target); err != nil {
				return err
			}
		}
		var resultCount int64
		if err := database.QueryRowContext(ctx, tx, database.TimeoutComplexQuery, `SELECT COUNT(*) FROM `+results+` WHERE alert_id IN (SELECT id FROM `+alerts+` WHERE owner_id = ?)`, identity.OwnerID).Scan(&resultCount); err != nil {
			return err
		}
		counts.Resources += resultCount
		if _, err := database.ExecContext(ctx, tx, `DELETE FROM `+results+` WHERE alert_id IN (SELECT id FROM `+alerts+` WHERE owner_id = ?)`, identity.OwnerID); err != nil {
			return err
		}
		if _, err := database.ExecContext(ctx, tx, `DELETE FROM `+alerts+` WHERE owner_id = ?`, identity.OwnerID); err != nil {
			return err
		}
		if _, err := database.ExecContext(ctx, tx, `DELETE FROM `+m.table+` WHERE owner_id = ?`, identity.OwnerID); err != nil {
			return err
		}
		deleted, err := database.ExecContext(ctx, tx, `DELETE FROM `+m.owners+` WHERE id = ?`, identity.OwnerID)
		if err != nil {
			return err
		}
		if affected, err := deleted.RowsAffected(); err != nil {
			return err
		} else if affected != 1 {
			return ErrNotFound
		}
		details, err := json.Marshal(map[string]interface{}{"scope": "owner", "tokens_deleted": counts.Tokens, "resources_deleted": counts.Resources, "source": source})
		if err != nil {
			return err
		}
		_, err = database.ExecContext(ctx, tx, `INSERT INTO `+m.audit+` (id, timestamp, actor_type, actor_id, action, resource_type, resource_id, details) VALUES (?, ?, 'owner', ?, 'token.revoked', 'owner', ?, ?)`, uuid.NewString(), m.clock().Unix(), identity.OwnerID, identity.OwnerID, string(details))
		return err
	})
	return counts, err
}

func (m *Manager) Restore(ctx context.Context, token string, operatorToken ...string) (Identity, error) {
	if len(operatorToken) > 0 {
		if identity, ok := OperatorIdentity(token, operatorToken[0]); ok {
			if err := m.Audit(ctx, identity, "token.restored"); err != nil {
				return Identity{}, err
			}
			return identity, nil
		}
	}
	id, err := m.Resolve(ctx, token)
	if err != nil || id.Kind != "primary" {
		return Identity{}, ErrInvalidToken
	}
	if err := m.Audit(ctx, id, "token.restored"); err != nil {
		return Identity{}, err
	}
	return id, nil
}

func validToken(token string) bool {
	if len(token) != 36 || (!strings.HasPrefix(token, "own_") && !strings.HasPrefix(token, "tok_")) {
		return false
	}
	for _, c := range token[4:] {
		if !strings.ContainsRune(tokenAlphabet, c) {
			return false
		}
	}
	return true
}

func newToken() (string, error) {
	var b strings.Builder
	b.Grow(36)
	b.WriteString("own_")
	for b.Len() < 36 {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(tokenAlphabet))))
		if err != nil {
			return "", err
		}
		b.WriteByte(tokenAlphabet[n.Int64()])
	}
	return b.String(), nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func unixTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0).UTC()
	return &t
}

func (m *Manager) encrypt(token string) (string, error) {
	block, err := aes.NewCipher(m.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(token), nil)
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (m *Manager) decrypt(encrypted string) (string, error) {
	sealed, err := base64.RawStdEncoding.DecodeString(encrypted)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(m.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(sealed) < gcm.NonceSize() {
		return "", fmt.Errorf("encrypted owner token is truncated")
	}
	nonce, ciphertext := sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}
