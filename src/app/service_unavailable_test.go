package app

import (
	"bytes"
	"strings"
	"testing"
)

func TestReportNoUserServiceAvailable(t *testing.T) {
	var stderr bytes.Buffer
	if code := reportNoUserServiceAvailable(&stderr, "scourli"); code != 0 {
		t.Fatalf("reportNoUserServiceAvailable() code = %d, want 0", code)
	}
	if output := stderr.String(); !strings.Contains(output, serverCLITf("server_cli.main.no_user_service_available", "binary", "scourli")) {
		t.Fatalf("stderr = %q, want localized unavailable-service guidance", output)
	}
}
