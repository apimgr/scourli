package app

import (
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestPGPAuthorizationRequiresPresentedOperatorToken(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Token = "operator-token"

	if pgpAuthorizedWithPrivilege(cfg, "", false) {
		t.Fatal("PGP authorization succeeded without an interactively presented token")
	}
	if pgpAuthorizedWithPrivilege(cfg, "wrong-token", false) {
		t.Fatal("PGP authorization succeeded with an invalid token")
	}
	if !pgpAuthorizedWithPrivilege(cfg, "operator-token", false) {
		t.Fatal("PGP authorization rejected the configured operator token")
	}
	if !pgpAuthorizedWithPrivilege(cfg, "", true) {
		t.Fatal("PGP authorization rejected root")
	}
}
