package security

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func nvdTestFeed(id, description string) []byte {
	return []byte(fmt.Sprintf(`{"vulnerabilities":[{"cve":{"id":%q,"published":"2024-01-01T00:00:00.000","lastModified":"2024-01-02T00:00:00.000","descriptions":[{"lang":"en","value":%q}]}}]}`, id, description))
}

func nvdTestGzip(data []byte) []byte {
	var output bytes.Buffer
	w := gzip.NewWriter(&output)
	_, _ = w.Write(data)
	_ = w.Close()
	return output.Bytes()
}

func nvdTestMeta(data []byte) string {
	digest := sha256.Sum256(data)
	compressed := nvdTestGzip(data)
	return fmt.Sprintf("lastModifiedDate: 2024-01-02T00:00:00Z\nsize: %d\nzipSize: %d\ngzSize: %d\nsha256: %x\n", len(data), len(compressed), len(compressed), digest)
}

func TestCVEManagerNVDFeedsFullSyncAndReload(t *testing.T) {
	modified := nvdTestFeed("CVE-2024-0002", "modified record")
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/nvdcve-2.0-"), ".meta")
		name = strings.TrimSuffix(name, ".json.gz")
		if strings.HasSuffix(r.URL.Path, ".meta") {
			feed := modified
			if name != "modified" {
				feed = nvdTestFeed("CVE-2024-0001", "year record")
			}
			_, _ = fmt.Fprint(w, nvdTestMeta(feed))
			return
		}
		if !strings.HasSuffix(r.URL.Path, ".json.gz") {
			t.Errorf("unexpected NVD path %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if name == "modified" {
			_, _ = w.Write(nvdTestGzip(modified))
			return
		}
		_, _ = w.Write(nvdTestGzip(nvdTestFeed("CVE-2024-0001", "year record")))
	}))
	defer server.Close()

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	securityDir := filepath.Join(root, "security")
	manager := NewCVEManagerWithSecurityDir(dataDir, securityDir, []CVESource{{Name: "nvd", URL: server.URL}})
	manager.client = server.Client()
	if err := manager.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("initial NVD feed sync: %v", err)
	}
	if manager.Count() != 2 {
		t.Fatalf("NVD record count = %d, want 2", manager.Count())
	}
	if entry, ok := manager.Lookup("CVE-2024-0002"); !ok || entry.Description != "modified record" {
		t.Fatalf("modified feed record = %#v, found %v", entry, ok)
	}
	cachePath := filepath.Join(manager.cveCacheDir(), "nvd.json")
	data, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read NVD cache: %v", err)
	}
	if len(data) == 0 || data[0] != '[' || !bytes.Contains(data, []byte(`"id":"CVE-`)) || bytes.Contains(data, []byte(`"last_updated"`)) {
		t.Fatalf("NVD cache is not an array of feed cve records: %s", data)
	}
	reloaded := NewCVEManagerWithSecurityDir(manager.dataDir, manager.securityDataDir(), []CVESource{{Name: "nvd", URL: server.URL}})
	if err := reloaded.LoadFromDisk(); err != nil {
		t.Fatalf("reload NVD cache: %v", err)
	}
	if reloaded.Count() != 2 || reloaded.LastSync().IsZero() {
		t.Fatalf("reloaded NVD state = count %d, last sync %v", reloaded.Count(), reloaded.LastSync())
	}
	feedDir := filepath.Join(securityDir, "cve", "feeds")
	staged, err := filepath.Glob(filepath.Join(feedDir, ".nvd-feed-*.tmp"))
	if err != nil || len(staged) != 0 {
		t.Fatalf("NVD feed directory retained staged files: entries=%v err=%v", staged, err)
	}
	firstRequests := requests
	if err := manager.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("unchanged NVD feed sync: %v", err)
	}
	if requests-firstRequests != 1 {
		t.Fatalf("unchanged sync made %d requests, want one modified metadata check and no feed download", requests-firstRequests)
	}
}

func TestCVEManagerNVDChecksumFailurePreservesGoodCacheAndResumes(t *testing.T) {
	status := http.StatusOK
	badChecksum := false
	feed := nvdTestFeed("CVE-2024-0101", "stable")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".meta") {
			meta := nvdTestMeta(feed)
			if badChecksum {
				meta = strings.Replace(meta, fmt.Sprintf("%x", sha256.Sum256(feed)), strings.Repeat("0", 64), 1)
			}
			_, _ = fmt.Fprint(w, meta)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write(nvdTestGzip(feed))
	}))
	defer server.Close()
	manager := NewCVEManager(t.TempDir(), []CVESource{{Name: "nvd", URL: server.URL}})
	manager.client = server.Client()
	if err := manager.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("initial NVD feed sync: %v", err)
	}
	cachePath := filepath.Join(manager.dataDir, "security", "cve", "nvd.json")
	before, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(manager.cveCacheDir(), ".last_updated")
	markerBefore, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	manager.lastSync = time.Now().UTC().Add(-24 * time.Hour)
	badChecksum = true
	if err := manager.UpdateCVEData(context.Background()); err == nil {
		t.Fatal("NVD checksum mismatch succeeded")
	}
	after, err := os.ReadFile(cachePath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("checksum failure changed last-good cache: err=%v", err)
	}
	markerAfter, err := os.ReadFile(markerPath)
	if err != nil || !bytes.Equal(markerBefore, markerAfter) {
		t.Fatalf("checksum failure changed NVD freshness marker: err=%v", err)
	}
	badChecksum = false
	if err := manager.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("NVD retry did not resume: %v", err)
	}
}

func TestCVEManagerNVDConfigurationFailureDoesNotRetry(t *testing.T) {
	status := http.StatusOK
	requests := 0
	feed := nvdTestFeed("CVE-2024-0201", "stable")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".meta") {
			_, _ = fmt.Fprint(w, nvdTestMeta(feed))
			return
		}
		_, _ = w.Write(nvdTestGzip(feed))
	}))
	defer server.Close()
	manager := NewCVEManager(t.TempDir(), []CVESource{{Name: "nvd", URL: server.URL}})
	manager.client = server.Client()
	if err := manager.UpdateCVEData(context.Background()); err != nil {
		t.Fatalf("initial NVD feed sync: %v", err)
	}
	status = http.StatusForbidden
	before := requests
	if err := manager.UpdateCVEData(context.Background()); err == nil {
		t.Fatal("NVD update succeeded after HTTP 403")
	}
	if requests-before != 1 {
		t.Fatalf("HTTP 403 caused %d requests, want one non-retried request", requests-before)
	}
	if manager.Count() != 1 {
		t.Fatalf("HTTP 403 changed cached records: %d", manager.Count())
	}
}

func TestNormalizeNVDTimestamp(t *testing.T) {
	for _, test := range []struct {
		value string
		want  string
		ok    bool
	}{
		{value: "1988-10-01T04:00:00.000", want: "1988-10-01T04:00:00Z", ok: true},
		{value: "2024-01-01T03:00:00+03:00", want: "2024-01-01T00:00:00Z", ok: true},
		{value: "invalid", ok: false},
	} {
		got, ok := normalizeNVDTimestamp(test.value)
		if got != test.want || ok != test.ok {
			t.Errorf("normalizeNVDTimestamp(%q) = (%q, %t), want (%q, %t)", test.value, got, ok, test.want, test.ok)
		}
	}
}
