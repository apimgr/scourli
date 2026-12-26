package security

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestCVEManager_Update_CISA exercises the full Update path with a mock HTTP
// server returning CISA KEV catalog JSON. Verifies entries are parsed and stored.
func TestCVEManager_Update_CISA(t *testing.T) {
	cisaBody := `{
		"title": "CISA KEV",
		"catalogVersion": "2024.01",
		"dateReleased": "2024-01-01",
		"vulnerabilities": [
			{
				"cveID": "CVE-2024-1001",
				"vendorProject": "Acme",
				"product": "Widget",
				"vulnerabilityName": "Remote Code Execution",
				"dateAdded": "2024-01-01",
				"shortDescription": "Allows remote code execution via crafted input"
			}
		]
	}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(cisaBody))
	}))
	defer srv.Close()

	sources := []CVESource{
		{Name: "cisa_known_exploited", URL: srv.URL + "/cve.json"},
	}
	mgr := NewCVEManager(t.TempDir(), sources)
	mgr.client = &http.Client{}

	if err := mgr.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	if mgr.Count() != 1 {
		t.Errorf("Count() = %d, want 1", mgr.Count())
	}

	entry, ok := mgr.Lookup("CVE-2024-1001")
	if !ok {
		t.Fatal("CVE-2024-1001 not found after update")
	}
	if entry.Description != "Allows remote code execution via crafted input" {
		t.Errorf("Description = %q, want %q", entry.Description, "Allows remote code execution via crafted input")
	}
	if entry.Severity != "HIGH" {
		t.Errorf("Severity = %q, want HIGH", entry.Severity)
	}

	if mgr.LastSync().IsZero() {
		t.Error("LastSync() should not be zero after successful update")
	}
}

func TestCVEManagerSnapshotReadsDuringUpdate(t *testing.T) {
	requestStarted := make(chan struct{}, 1)
	releaseRequest := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseRequest) }) }
	defer release()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestStarted <- struct{}{}
		<-releaseRequest
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"vulnerabilities":[]}`)); err != nil {
			t.Errorf("write CVE response: %v", err)
		}
	}))
	defer server.Close()

	manager := NewCVEManager(t.TempDir(), []CVESource{{Name: "cisa_known_exploited", URL: server.URL}})
	manager.client = &http.Client{}
	updateDone := make(chan error, 1)
	go func() { updateDone <- manager.UpdateCVEData(context.Background()) }()

	select {
	case <-requestStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("CVE update did not reach the test server")
	}

	snapshotDone := make(chan struct{})
	go func() {
		_ = manager.Count()
		_ = manager.LastSync()
		close(snapshotDone)
	}()
	select {
	case <-snapshotDone:
	case <-time.After(time.Second):
		release()
		<-updateDone
		t.Fatal("CVE snapshot reads blocked while an update was fetching data")
	}

	release()
	if err := <-updateDone; err != nil {
		t.Fatalf("Update() error = %v", err)
	}
}

// TestCVEManager_Update_GenericJSON exercises the Update path with a non-CISA
// source that returns a generic CVE entry array.
func TestCVEManager_Update_GenericJSON(t *testing.T) {
	genericBody := `[
		{"id": "CVE-2024-2001", "description": "Integer overflow"},
		{"id": "CVE-2024-2002", "description": "Use after free"}
	]`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(genericBody))
	}))
	defer srv.Close()

	sources := []CVESource{
		{Name: "custom_source", URL: srv.URL + "/cve.json"},
	}
	mgr := NewCVEManager(t.TempDir(), sources)
	mgr.client = &http.Client{}

	if err := mgr.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	if mgr.Count() != 2 {
		t.Errorf("Count() = %d, want 2", mgr.Count())
	}
}

// TestCVEManager_Update_SourceFails verifies that source failures are surfaced
// so the scheduler records an unsuccessful refresh.
func TestCVEManager_Update_SourceFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	sources := []CVESource{
		{Name: "bad_source", URL: srv.URL + "/cve.json"},
	}
	mgr := NewCVEManager(t.TempDir(), sources)
	mgr.client = &http.Client{}

	if err := mgr.UpdateCVEData(context.Background()); err == nil {
		t.Error("Update() error = nil, want source failure")
	}

	if mgr.Count() != 0 {
		t.Errorf("Count() = %d, want 0 (no data downloaded)", mgr.Count())
	}
}

func TestCVEManager_TransientRefreshFailureDegradesAndKeepsLastGoodCopy(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(`[{"id":"CVE-2026-34567","description":"cached record"}]`))
	}))
	defer server.Close()

	manager := NewCVEManager(t.TempDir(), []CVESource{{Name: "custom_source", URL: server.URL + "/cve.json"}})
	manager.client = &http.Client{}
	if err := manager.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("initial UpdateCVEData() error = %v", err)
	}
	status = http.StatusInternalServerError
	if err := manager.UpdateCVEData(context.Background()); err == nil {
		t.Fatal("UpdateCVEData() succeeded after HTTP 500")
	}
	if manager.Count() != 1 {
		t.Fatalf("CVE count after transient failure = %d, want retained record", manager.Count())
	}
	if got := manager.SourceHealthState("custom_source"); got != "degraded" {
		t.Fatalf("source health after transient failure = %q, want degraded", got)
	}
}

// TestCVEManager_Update_HTTP404 verifies that a 404 response from a CVE source
// is reported to the scheduler.
func TestCVEManager_Update_HTTP404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	sources := []CVESource{
		{Name: "missing_source", URL: srv.URL + "/missing.json"},
	}
	mgr := NewCVEManager(t.TempDir(), sources)
	mgr.client = &http.Client{}

	if err := mgr.UpdateCVEData(context.Background()); err == nil {
		t.Error("Update() error = nil, want HTTP failure")
	}
	if !mgr.SourceGone("missing_source") {
		t.Fatal("HTTP 404 source was not reported as permanently gone")
	}
}

func TestCVEManager_PermanentSourceFailureKeepsLastGoodRecords(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(`[{"id":"CVE-2026-12345","description":"cached record"}]`))
	}))
	defer server.Close()

	mgr := NewCVEManager(t.TempDir(), []CVESource{{Name: "custom_source", URL: server.URL + "/cve.json"}})
	mgr.client = &http.Client{}
	if err := mgr.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("initial UpdateCVEData() error = %v", err)
	}
	status = http.StatusGone
	if err := mgr.UpdateCVEData(context.Background()); err == nil {
		t.Fatal("UpdateCVEData() succeeded after HTTP 410")
	}
	if mgr.Count() != 1 {
		t.Fatalf("CVE count after permanent failure = %d, want retained record", mgr.Count())
	}
	if !mgr.SourceGone("custom_source") {
		t.Fatal("HTTP 410 source was not reported as permanently gone")
	}
}

// TestCVEManager_Update_WritesFileToDisk verifies that downloaded CVE data is
// persisted to the configured data directory.
func TestCVEManager_Update_WritesFileToDisk(t *testing.T) {
	cisaBody := `{"vulnerabilities": [
		{"cveID": "CVE-2024-3001", "shortDescription": "Test"}
	]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(cisaBody))
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	sources := []CVESource{
		{Name: "cisa_known_exploited", URL: srv.URL + "/cve.json"},
	}
	mgr := NewCVEManager(tmpDir, sources)
	mgr.client = &http.Client{}

	if err := mgr.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	expectedFile := filepath.Join(tmpDir, "security", "cve", "cisa_known_exploited.json")
	if _, err := os.Stat(expectedFile); os.IsNotExist(err) {
		t.Errorf("expected CVE file %s to exist after update", expectedFile)
	}
}

// TestCVEManager_Update_MultipleSources verifies that entries from several
// sources are merged into the single in-memory map.
func TestCVEManager_Update_MultipleSources(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			w.Write([]byte(`[{"id": "CVE-2024-4001", "description": "A"}]`))
		case "/b":
			w.Write([]byte(`[{"id": "CVE-2024-4002", "description": "B"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sources := []CVESource{
		{Name: "src_a", URL: srv.URL + "/a"},
		{Name: "src_b", URL: srv.URL + "/b"},
	}
	mgr := NewCVEManager(t.TempDir(), sources)
	mgr.client = &http.Client{}

	if err := mgr.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	if mgr.Count() != 2 {
		t.Errorf("Count() = %d, want 2", mgr.Count())
	}
}

// TestCVEManager_Update_ContextCanceled verifies that a pre-canceled context
// causes Update to abort with an error before contacting any source.
func TestCVEManager_Update_ContextCanceled(t *testing.T) {
	contacted := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted = true
		w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	sources := []CVESource{
		{Name: "unreachable", URL: srv.URL + "/cve.json"},
	}
	mgr := NewCVEManager(t.TempDir(), sources)
	mgr.client = &http.Client{}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := mgr.UpdateCVEData(ctx)
	if err == nil {
		t.Error("Update() should return error when context is canceled")
	}

	if contacted {
		t.Error("Update() should not contact any source when context is pre-canceled")
	}
}

// TestCVEManager_parseCISA_InvalidJSON verifies that malformed JSON in a CISA
// feed returns 0 entries without panicking.
func TestCVEManager_parseCISA_InvalidJSON(t *testing.T) {
	mgr := NewCVEManager("/tmp/test", []CVESource{})

	count := mgr.parseCISA([]byte("this is not json {{{"))
	if count != 0 {
		t.Errorf("parseCISA(invalid JSON) = %d, want 0", count)
	}
}

// TestCVEManager_parseCISA_DuplicateCVE verifies that updating an existing CVE
// is counted as 0 new entries but still updates the stored description.
func TestCVEManager_parseCISA_DuplicateCVE(t *testing.T) {
	mgr := NewCVEManager("/tmp/test", []CVESource{})

	firstJSON := `{"vulnerabilities": [
		{"cveID": "CVE-2024-0001", "shortDescription": "Original description"}
	]}`

	count := mgr.parseCISA([]byte(firstJSON))
	if count != 1 {
		t.Errorf("first parseCISA() = %d, want 1", count)
	}

	// Second parse with same ID — should be 0 new entries.
	secondJSON := `{"vulnerabilities": [
		{"cveID": "CVE-2024-0001", "shortDescription": "Updated description"}
	]}`

	count = mgr.parseCISA([]byte(secondJSON))
	if count != 0 {
		t.Errorf("second parseCISA() = %d, want 0 (duplicate, not new)", count)
	}

	// Description should be updated to the new value.
	entry, ok := mgr.Lookup("CVE-2024-0001")
	if !ok {
		t.Fatal("CVE-2024-0001 not found")
	}
	if entry.Description != "Updated description" {
		t.Errorf("Description = %q, want %q", entry.Description, "Updated description")
	}
}

// TestCVEManager_parseSource_DefaultCase verifies that parseSource routes
// unrecognized source names to parseGenericJSON.
func TestCVEManager_parseSource_DefaultCase(t *testing.T) {
	mgr := NewCVEManager("/tmp/test", []CVESource{})

	data := []byte(`[{"id": "CVE-2024-9999", "description": "Generic"}]`)
	count, err := mgr.parseSource("some_unknown_source", data)
	if err != nil {
		t.Fatalf("parseSource() error = %v", err)
	}
	if count != 1 {
		t.Errorf("parseSource() = %d, want 1", count)
	}
}

// TestCVEManager_parseGenericJSON_EmptyID verifies that entries with empty IDs
// are skipped.
func TestCVEManager_parseGenericJSON_EmptyID(t *testing.T) {
	mgr := NewCVEManager("/tmp/test", []CVESource{})

	data := []byte(`[
		{"id": "", "description": "no ID entry"},
		{"id": "CVE-2024-1111", "description": "valid entry"}
	]`)
	count := mgr.parseGenericJSON(data)
	if count != 1 {
		t.Errorf("parseGenericJSON() = %d, want 1 (empty ID must be skipped)", count)
	}

	_, ok := mgr.Lookup("")
	if ok {
		t.Error("empty-ID entry should not be stored")
	}
}

// TestCVEManager_parseGenericJSON_DuplicateID verifies that updating an existing
// entry counts as 0 new entries.
func TestCVEManager_parseGenericJSON_DuplicateID(t *testing.T) {
	mgr := NewCVEManager("/tmp/test", []CVESource{})

	firstData := []byte(`[{"id": "CVE-2024-5555", "description": "First"}]`)
	count := mgr.parseGenericJSON(firstData)
	if count != 1 {
		t.Errorf("first parseGenericJSON() = %d, want 1", count)
	}

	secondData := []byte(`[{"id": "CVE-2024-5555", "description": "Second"}]`)
	count = mgr.parseGenericJSON(secondData)
	if count != 0 {
		t.Errorf("second parseGenericJSON() = %d, want 0 (duplicate)", count)
	}
}

// TestCVEManager_LoadFromDisk_SkipsNonJSON verifies that non-.json files in the
// CVE directory are silently skipped during LoadFromDisk.
func TestCVEManager_LoadFromDisk_SkipsNonJSON(t *testing.T) {
	tmpDir := t.TempDir()
	cveDir := filepath.Join(tmpDir, "security", "cve")
	if err := os.MkdirAll(cveDir, 0750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Write a .txt file that should be ignored.
	if err := os.WriteFile(filepath.Join(cveDir, "notes.txt"), []byte("some text"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Write a valid .json file.
	cisaJSON := `{"vulnerabilities": [{"cveID": "CVE-2024-0042", "shortDescription": "Test"}]}`
	if err := os.WriteFile(filepath.Join(cveDir, "cisa_known_exploited.json"), []byte(cisaJSON), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	mgr := NewCVEManager(tmpDir, []CVESource{})
	if err := mgr.LoadFromDisk(); err != nil {
		t.Fatalf("LoadFromDisk() error = %v", err)
	}

	if mgr.Count() != 1 {
		t.Errorf("Count() = %d, want 1 (only .json files should load)", mgr.Count())
	}
}

// TestCVEManager_Search_MatchesAffected verifies that Search matches against
// the Affected field when the keyword isn't in the description.
func TestCVEManager_Search_NoKeywordMatch(t *testing.T) {
	mgr := NewCVEManager("/tmp/test", []CVESource{})
	mgr.entries["CVE-2024-7777"] = CVEEntry{
		ID:          "CVE-2024-7777",
		Description: "Memory corruption issue",
		Affected:    []string{"vendor/targetapp"},
	}

	results := mgr.Search("targetapp")
	if len(results) != 1 {
		t.Errorf("Search(\"targetapp\") = %d results, want 1", len(results))
	}

	results = mgr.Search("xyzzy_no_match")
	if len(results) != 0 {
		t.Errorf("Search(\"xyzzy_no_match\") = %d results, want 0", len(results))
	}
}

// TestCVEManager_Update_LargeResponse verifies that the download path works for
// multi-entry JSON responses (exercises the 100MiB read-limit code path).
func TestCVEManager_Update_LargeResponse(t *testing.T) {
	body := `[
		{"id": "CVE-2024-1001", "description": "a"},
		{"id": "CVE-2024-1002", "description": "b"},
		{"id": "CVE-2024-1003", "description": "c"}
	]`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(body))
	}))
	defer srv.Close()

	sources := []CVESource{
		{Name: "bulk_source", URL: srv.URL + "/bulk.json"},
	}
	mgr := NewCVEManager(t.TempDir(), sources)
	mgr.client = &http.Client{}

	if err := mgr.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if mgr.Count() != 3 {
		t.Errorf("Count() = %d, want 3", mgr.Count())
	}
}

func TestCVEManager_Update_InvalidFeedPreservesCachedFile(t *testing.T) {
	dataDir := t.TempDir()
	cveDir := filepath.Join(dataDir, "security", "cve")
	if err := os.MkdirAll(cveDir, 0750); err != nil {
		t.Fatal(err)
	}
	cached := filepath.Join(cveDir, "custom_source.json")
	old := []byte(`[{"id":"CVE-2024-9001","description":"last known good"}]`)
	if err := os.WriteFile(cached, old, 0600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<html>upstream error</html>`))
	}))
	defer srv.Close()
	mgr := NewCVEManager(dataDir, []CVESource{{Name: "custom_source", URL: srv.URL}})
	mgr.client = srv.Client()
	if err := mgr.UpdateCVEData(context.Background()); err == nil {
		t.Fatal("Update() error = nil, want invalid feed error")
	}
	got, err := os.ReadFile(cached)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(old) {
		t.Fatalf("cached data replaced: got %q, want %q", got, old)
	}
}

func TestCVEManager_Update_RejectsUnsafeSourceName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unsafe source should not make a request")
	}))
	defer srv.Close()
	mgr := NewCVEManager(t.TempDir(), []CVESource{{Name: "../escape", URL: srv.URL}})
	mgr.client = srv.Client()
	if err := mgr.UpdateCVEData(context.Background()); err == nil {
		t.Fatal("Update() error = nil, want invalid source error")
	}
}
