package cmd

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/scourli/src/client/clicfg"

	searchapi "github.com/apimgr/scourli/src/api"
	"github.com/apimgr/scourli/src/client/api"
)

// Tests for statusCmd

func TestStatusCmdUse(t *testing.T) {
	if statusCmd.Use != "status" {
		t.Errorf("statusCmd.Use = %q, want 'status'", statusCmd.Use)
	}
}

func TestStatusCmdShort(t *testing.T) {
	if statusCmd.Short == "" {
		t.Error("statusCmd.Short should not be empty")
	}
}

func TestStatusCmdLong(t *testing.T) {
	if statusCmd.Long == "" {
		t.Error("statusCmd.Long should not be empty")
	}
}

// Test status command is registered

func TestStatusCommandRegistered(t *testing.T) {
	found := false
	for _, cmd := range rootCmd.Commands() {
		if cmd.Use == "status" {
			found = true
			break
		}
	}

	if !found {
		t.Error("status command should be registered with rootCmd")
	}
}

// Tests for runStatus - note: these tests need to handle os.Exit behavior

func TestRunStatusHealthy(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == searchapi.APIPrefix+"/server/healthz" {
			// Per AI.md PART 14: Wrapped response format
			json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
				Status:  "healthy",
				Version: "1.0.0",
				Uptime:  "24h",
				Checks: map[string]interface{}{
					"database": "ok",
					"cache":    "ok",
				},
			}})
		} else {
			json.NewEncoder(w).Encode(map[string]interface{}{})
		}
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	// Note: runStatus calls os.Exit on unhealthy, so we need to be careful
	// For healthy status, it should not exit
	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() healthy error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusHealthyJSON(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:  "ok",
			Version: "2.0.0",
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "json"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() JSON error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusWithUptime(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:  "healthy",
			Version: "1.0.0",
			Uptime:  "72h30m",
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() with uptime error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusWithChecks(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:  "healthy",
			Version: "1.0.0",
			Checks: map[string]interface{}{
				"database": "healthy",
				"cache":    "healthy",
				"search":   "healthy",
			},
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() with checks error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusNoVersion(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status: "ok",
			// No version
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() no version error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusNoUptime(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:  "healthy",
			Version: "1.0.0",
			// No uptime
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() no uptime error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusNoChecks(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:  "healthy",
			Version: "1.0.0",
			// No checks
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() no checks error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusInitClientError(t *testing.T) {
	clicfg.Reset()
	server = ""
	apiClient = nil
	// Clear env and compiled default so that no server is found
	t.Setenv("SCOURLI_SERVER_PRIMARY", "")
	savedSite := OfficialSite
	OfficialSite = ""
	defer func() { OfficialSite = savedSite }()

	err := runStatus()

	if err == nil {
		t.Error("runStatus() should return error when no server configured")
	}
}

func TestRunStatusConnectionFailurePreservesConnectionExitCode(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serverURL := testServer.URL
	testServer.Close()
	apiClient = api.NewClient(serverURL, "", 1)
	output = "json"
	t.Cleanup(func() {
		apiClient = nil
		output = ""
	})

	err := runStatus()
	if !errors.Is(err, api.ErrConnection) {
		t.Fatalf("runStatus() error = %v, want connection error", err)
	}
	if code := ExitCodeForError(err); code != 69 {
		t.Fatalf("connection exit code = %d, want 69", code)
	}
}

// Tests for the status command's run function

func TestStatusCmdRunE(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:  "healthy",
			Version: "1.0.0",
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := statusCmd.run([]string{})

	if err != nil {
		t.Fatalf("statusCmd.run() error = %v", err)
	}

	server = ""
	output = ""
}

// Tests for output format variations

func TestRunStatusOutputFormats(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:    "healthy",
			Version:   "1.0.0",
			Uptime:    "1h",
			Timestamp: "2024-01-01T00:00:00Z",
			Checks: map[string]interface{}{
				"db": "ok",
			},
		}})
	}))
	defer testServer.Close()

	formats := []string{"table", "json", "plain"}

	for _, format := range formats {
		t.Run(format, func(t *testing.T) {
			clicfg.Reset()
			server = testServer.URL
			apiClient = nil
			output = format

			err := runStatus()

			if err != nil {
				t.Fatalf("runStatus() with format %q error = %v", format, err)
			}
		})
	}

	server = ""
	output = ""
}

// Tests for response time measurement

func TestRunStatusResponseTime(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status: "healthy",
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	// Response time is measured but not directly testable without capturing output
	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() error = %v", err)
	}

	server = ""
	output = ""
}

// Tests for status values

func TestRunStatusOkStatus(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status: "ok",
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() with 'ok' status error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusHealthyStatus(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status: "healthy",
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() with 'healthy' status error = %v", err)
	}

	server = ""
	output = ""
}

func TestRunStatusUnavailableHealthResponse(t *testing.T) {
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		if err := json.NewEncoder(w).Encode(api.HealthResponse{
			Status: "unhealthy",
			Checks: map[string]interface{}{"database": "error"},
		}); err != nil {
			t.Errorf("encode health response: %v", err)
		}
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = api.NewClient(testServer.URL, "", 30)
	output = "json"
	t.Cleanup(func() {
		server = ""
		apiClient = nil
		output = ""
	})

	err := runStatus()
	if !errors.Is(err, ErrUnhealthy) {
		t.Fatalf("runStatus() error = %v, want ErrUnhealthy after rendering the 503 health body", err)
	}
}

// Tests for existing client

func TestRunStatusExistingClient(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status: "healthy",
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	// Pre-initialize client
	apiClient = api.NewClient(testServer.URL, "", 30)
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() with existing client error = %v", err)
	}

	apiClient = nil
	output = ""
}

// Tests for multiple health checks display

func TestRunStatusMultipleChecks(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:  "healthy",
			Version: "1.0.0",
			Checks: map[string]interface{}{
				"database":  "connected",
				"cache":     "ready",
				"search":    "indexing",
				"email":     "configured",
				"storage":   "available",
				"scheduler": "running",
				"auth":      "enabled",
			},
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "table"

	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() with multiple checks error = %v", err)
	}

	server = ""
	output = ""
}

// Tests for JSON output structure

func TestRunStatusJSONOutput(t *testing.T) {
	testServer := httptest.NewServer(projectDiscoveryHandler(func(w http.ResponseWriter, r *http.Request) {
		// Per AI.md PART 14: Wrapped response format
		json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": api.HealthResponse{
			Status:  "healthy",
			Version: "1.0.0",
			Uptime:  "1h30m",
			Checks: map[string]interface{}{
				"db": "ok",
			},
		}})
	}))
	defer testServer.Close()

	clicfg.Reset()
	server = testServer.URL
	apiClient = nil
	output = "json"

	// JSON output includes response_time, status, version, uptime, checks
	err := runStatus()

	if err != nil {
		t.Fatalf("runStatus() JSON output error = %v", err)
	}

	server = ""
	output = ""
}
