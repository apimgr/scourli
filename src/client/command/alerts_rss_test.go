package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/apimgr/scourli/src/client/api"
	"github.com/apimgr/scourli/src/common/urlutil"
	"github.com/apimgr/scourli/src/common/version"
)

func TestRunAlertRSSPrintsPrivateFeed(t *testing.T) {
	const rssToken = "rss-token-secret"
	const feed = "<?xml version=\"1.0\"?><rss><channel><title>Private alert</title></channel></rss>"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantPath := version.APIPrefix + "/alerts/" + urlutil.EncodePathSegment(rssToken) + "/rss"
		if r.URL.EscapedPath() != wantPath {
			t.Errorf("escaped path = %q, want %q", r.URL.EscapedPath(), wantPath)
		}
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		if _, err := w.Write([]byte(feed)); err != nil {
			t.Errorf("write RSS response: %v", err)
		}
	}))
	defer server.Close()

	previousClient := apiClient
	apiClient = api.NewClient(server.URL, "", 30)
	defer func() { apiClient = previousClient }()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stdout pipe: %v", err)
	}
	previousStdout := os.Stdout
	os.Stdout = writer
	commandErr := runAlertRSS([]string{rssToken})
	closeErr := writer.Close()
	os.Stdout = previousStdout
	defer reader.Close()
	if closeErr != nil {
		t.Fatalf("close captured stdout: %v", closeErr)
	}
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	if commandErr != nil {
		t.Fatalf("runAlertRSS() error = %v", commandErr)
	}
	if string(output) != feed {
		t.Fatalf("runAlertRSS() output = %q, want raw XML feed %q", output, feed)
	}
}

func TestRunAlertRSSRequiresExactlyOneToken(t *testing.T) {
	for _, args := range [][]string{nil, []string{"rss-token", "extra"}} {
		if err := runAlertRSS(args); err == nil {
			t.Errorf("runAlertRSS(%q) error = nil, want usage error", args)
		} else if ExitCodeForError(err) != 2 {
			t.Errorf("runAlertRSS(%q) exit code = %d, want 2", args, ExitCodeForError(err))
		}
	}
}
