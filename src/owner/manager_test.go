package owner

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"testing"

	"github.com/apimgr/scourli/src/database"
	"github.com/google/uuid"
)

func TestLegacyIntegerTokenIDsUsePublicIDForOwnerOperations(t *testing.T) {
	ctx := context.Background()
	dm, err := database.NewDatabaseManager(&database.DatabaseConfig{
		Driver:  "sqlite",
		DataDir: filepath.Join(t.TempDir(), "db"),
		MaxOpen: 2,
		MaxIdle: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dm.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	legacy := `CREATE TABLE api_tokens (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		token_hash TEXT UNIQUE NOT NULL,
		token_prefix TEXT NOT NULL,
		active INTEGER DEFAULT 1,
		expires_at INTEGER,
		created_at INTEGER,
		owner_id TEXT,
		kind TEXT NOT NULL,
		token_enc TEXT NOT NULL,
		rotated_at INTEGER,
		last_used_at INTEGER,
		revoked_at INTEGER,
		revoked_reason TEXT
	)`
	if _, err := dm.ServerDB().Exec(ctx, legacy); err != nil {
		t.Fatalf("create legacy owner-token table: %v", err)
	}
	if err := database.InitSchema(ctx, dm); err != nil {
		t.Fatalf("migrate legacy owner-token table: %v", err)
	}
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	manager, err := NewManagerWithDB(dm.ServerDB(), key, 5)
	if err != nil {
		t.Fatalf("create owner manager: %v", err)
	}
	identity, token, err := manager.Issue(ctx)
	if err != nil {
		t.Fatalf("issue owner token: %v", err)
	}
	parsed, err := uuid.Parse(identity.TokenID)
	if err != nil || parsed.Version() != 7 {
		t.Fatalf("public token id = %q, want UUIDv7 (parse error %v)", identity.TokenID, err)
	}
	var databaseID int64
	var storedPublicID string
	if err := dm.ServerDB().QueryRow(ctx, `SELECT id, public_id FROM api_tokens WHERE owner_id = ?`, identity.OwnerID).Scan(&databaseID, &storedPublicID); err != nil {
		t.Fatalf("read stored owner token: %v", err)
	}
	if databaseID < 1 || storedPublicID != identity.TokenID {
		t.Fatalf("stored key/public id = %d / %q, want an integer key and %q", databaseID, storedPublicID, identity.TokenID)
	}
	resolved, err := manager.ResolveReadOnly(ctx, token)
	if err != nil || resolved.TokenID != identity.TokenID {
		t.Fatalf("resolve owner token = %#v, %v; want public id %q", resolved, err, identity.TokenID)
	}
	listed, err := manager.List(ctx, identity)
	if err != nil || len(listed) != 1 || listed[0].ID != identity.TokenID {
		t.Fatalf("list owner tokens = %#v, %v; want public id %q", listed, err, identity.TokenID)
	}
}

func TestScopeAllows(t *testing.T) {
	tests := []struct {
		actual   string
		required string
		want     bool
	}{
		{actual: ScopeRead, required: ScopeRead, want: true},
		{actual: ScopeRead, required: ScopeReadWrite, want: false},
		{actual: ScopeReadWrite, required: ScopeRead, want: true},
		{actual: ScopeReadWrite, required: ScopeReadWrite, want: true},
		{actual: ScopeReadWrite, required: ScopeGlobal, want: false},
		{actual: ScopeGlobal, required: ScopeRead, want: true},
		{actual: ScopeGlobal, required: ScopeReadWrite, want: true},
		{actual: ScopeGlobal, required: ScopeGlobal, want: true},
		{actual: "unknown", required: ScopeRead, want: false},
		{actual: ScopeGlobal, required: "unknown", want: false},
	}
	for _, test := range tests {
		if got := ScopeAllows(test.actual, test.required); got != test.want {
			t.Errorf("ScopeAllows(%q, %q) = %t, want %t", test.actual, test.required, got, test.want)
		}
	}
}
