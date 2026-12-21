package database

import (
	"strings"
	"testing"
)

func TestRegisterMySQLTLSConfigUsesScourliName(t *testing.T) {
	name, err := registerMySQLTLSConfig("database.example", &DatabaseConfig{SSLMode: "require"})
	if err != nil {
		t.Fatalf("registerMySQLTLSConfig: %v", err)
	}
	if !strings.HasPrefix(name, "scourli-") {
		t.Fatalf("TLS config name = %q, want scourli-*", name)
	}
}
