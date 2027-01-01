package owner

import (
	"context"
	"encoding/base64"
	"path/filepath"
	"testing"

	"github.com/apimgr/scourli/src/database"
)

func TestEnsureSystemOwnerAndOperatorPrimaryListing(t *testing.T) {
	ctx := context.Background()
	dm, err := database.NewDatabaseManager(&database.DatabaseConfig{
		Driver: "sqlite", DataDir: filepath.Join(t.TempDir(), "db"), MaxOpen: 2, MaxIdle: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dm.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	if err := database.InitSchema(ctx, dm); err != nil {
		t.Fatalf("initialize owner-token schema: %v", err)
	}
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	manager, err := NewManagerWithDB(dm.ServerDB(), key, 5)
	if err != nil {
		t.Fatalf("create owner manager: %v", err)
	}
	if err := manager.EnsureSystemOwner(ctx); err != nil {
		t.Fatalf("create system owner: %v", err)
	}
	if err := manager.EnsureSystemOwner(ctx); err != nil {
		t.Fatalf("repeat system-owner initialization: %v", err)
	}
	var owners, storedAdminTokens int
	if err := dm.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM owners WHERE id = ?`, SystemOwnerID).Scan(&owners); err != nil {
		t.Fatalf("count system-owner rows: %v", err)
	}
	if err := dm.ServerDB().QueryRow(ctx, `SELECT COUNT(*) FROM api_tokens WHERE token_prefix LIKE 'adm_%'`).Scan(&storedAdminTokens); err != nil {
		t.Fatalf("count stored operator tokens: %v", err)
	}
	if owners != 1 || storedAdminTokens != 0 {
		t.Fatalf("system owners = %d, stored operator tokens = %d; want 1 and 0", owners, storedAdminTokens)
	}
	operatorToken := "adm_" + "Abcdefgh23456789Abcdefgh23456789"
	identity, ok := OperatorIdentity(operatorToken, operatorToken)
	if !ok || identity.OwnerID != SystemOwnerID || identity.Kind != "operator" || identity.Scope != ScopeGlobal {
		t.Fatalf("operator identity = %#v, %t", identity, ok)
	}
	if restored, err := manager.Restore(ctx, operatorToken, operatorToken); err != nil || restored != identity {
		t.Fatalf("restore operator token = %#v, %v; want %#v", restored, err, identity)
	}
	if _, err := manager.Resolve(ctx, operatorToken); err != ErrInvalidToken {
		t.Fatalf("database resolution of operator token error = %v; want ErrInvalidToken", err)
	}
	_, linkedToken, err := manager.CreateLinkedWithScope(ctx, identity, "automation", ScopeReadWrite, nil)
	if err != nil {
		t.Fatalf("create system-owner linked token: %v", err)
	}
	listed, err := manager.ListForIdentity(ctx, identity)
	if err != nil || len(listed) != 2 {
		t.Fatalf("system-owner token list = %#v, %v; want synthetic primary and linked token", listed, err)
	}
	if listed[0].ID != SystemOwnerID || listed[0].Prefix != operatorToken[:12] || listed[0].Last4 != operatorToken[len(operatorToken)-4:] || listed[1].Kind != "linked" {
		t.Fatalf("system-owner tokens = %#v; want masked operator primary and linked token", listed)
	}
	linkedIdentity, err := manager.ResolveReadOnly(ctx, linkedToken)
	if err != nil || linkedIdentity.OwnerID != SystemOwnerID || linkedIdentity.Scope != ScopeReadWrite {
		t.Fatalf("resolve system-owner linked token = %#v, %v", linkedIdentity, err)
	}
}

func TestHasStoredTokenPrefixRequiresWellFormedMatchingToken(t *testing.T) {
	ctx := context.Background()
	dm, err := database.NewDatabaseManager(&database.DatabaseConfig{
		Driver: "sqlite", DataDir: filepath.Join(t.TempDir(), "db"), MaxOpen: 2, MaxIdle: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.InitSchema(ctx, dm); err != nil {
		t.Fatalf("initialize owner-token schema: %v", err)
	}
	t.Cleanup(func() {
		if err := dm.Close(); err != nil {
			t.Errorf("close database manager: %v", err)
		}
	})
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	manager, err := NewManagerWithDB(dm.ServerDB(), key, 5)
	if err != nil {
		t.Fatalf("create owner manager: %v", err)
	}
	_, token, err := manager.Issue(ctx)
	if err != nil {
		t.Fatalf("issue owner token: %v", err)
	}
	if found, err := manager.HasStoredTokenPrefix(ctx, token); err != nil || !found {
		t.Fatalf("stored token prefix found = %t, error = %v; want true, nil", found, err)
	}
	if _, err := dm.ServerDB().Exec(ctx, `UPDATE api_tokens SET token_prefix = ? WHERE token_hash = ?`, token[:8]+"!!!!", tokenHash(token)); err != nil {
		t.Fatalf("replace stored prefix with malformed value: %v", err)
	}
	if found, err := manager.HasStoredTokenPrefix(ctx, token); err != nil || found {
		t.Fatalf("malformed stored token prefix found = %t, error = %v; want false, nil", found, err)
	}
	mutated := []byte(token)
	if mutated[4] == '0' {
		mutated[4] = '1'
	} else {
		mutated[4] = '0'
	}
	if found, err := manager.HasStoredTokenPrefix(ctx, string(mutated)); err != nil || found {
		t.Fatalf("unmatched token prefix found = %t, error = %v; want false, nil", found, err)
	}
	if found, err := manager.HasStoredTokenPrefix(ctx, "malformed"); err != nil || found {
		t.Fatalf("malformed token prefix found = %t, error = %v; want false, nil", found, err)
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
