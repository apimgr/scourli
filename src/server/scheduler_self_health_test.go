package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
)

func TestCheckSelfHealthUsesBoundLoopbackListener(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/search"+version.APIPrefix+"/server/healthz" {
					t.Errorf("request path = %q", r.URL.Path)
				}
				w.WriteHeader(status)
			}))
			defer server.Close()

			cfg := config.DefaultServerConfig()
			cfg.Server.BaseURL = "https://public.example/search"
			s := &Server{
				config:           cfg,
				httpServerReload: &reloadableHTTPServer{listener: server.Listener},
				httpServer:       &http.Server{},
			}
			err := s.checkSelfHealth(context.Background())
			if status == http.StatusOK || status == http.StatusServiceUnavailable {
				if err != nil {
					t.Fatalf("checkSelfHealth() error = %v", err)
				}
			} else if err == nil {
				t.Fatal("checkSelfHealth() accepted an unexpected status")
			}
		})
	}
}

func TestScheduledFailureEmailRepeatTracker(t *testing.T) {
	var tracker scheduledFailureEmailTracker
	now := time.Now()
	if !tracker.allow("task", now) {
		t.Fatal("first failure email was suppressed")
	}
	if tracker.allow("task", now.Add(scheduledFailureEmailRepeat-time.Nanosecond)) {
		t.Fatal("repeat failure email was allowed inside 24 hours")
	}
	if !tracker.allow("task", now.Add(scheduledFailureEmailRepeat)) {
		t.Fatal("failure email was suppressed after 24 hours")
	}
	tracker.reset("task")
	if !tracker.allow("task", now.Add(time.Minute)) {
		t.Fatal("success reset did not allow a new failure email")
	}
}

func TestScheduledDatasetFailureThreshold(t *testing.T) {
	var tracker scheduledDatasetFailureTracker
	for want := 1; want <= 3; want++ {
		got, shouldEmail := tracker.shouldEmail("geoip_update")
		if got != want || shouldEmail != (want == 3) {
			t.Fatalf("failure %d: count/email = %d/%t, want %d/%t", want, got, shouldEmail, want, want == 3)
		}
	}
	tracker.reset("geoip_update")
	if got, shouldEmail := tracker.shouldEmail("geoip_update"); got != 1 || shouldEmail {
		t.Fatalf("failure count after success reset = %d, want 1", got)
	}
	if got, shouldEmail := tracker.shouldEmail("blocklist_update"); got != 1 || shouldEmail {
		t.Fatalf("separate task failure count = %d, want 1", got)
	}
}

func TestScheduledFailureDetailsAreTaskScoped(t *testing.T) {
	server := &Server{}
	backupDetails := scheduledTaskFailureDetails{BackupFilename: "daily.tar.gz", BackupError: "verification failed"}
	sslDetails := scheduledTaskFailureDetails{SSLDomain: "search.example", SSLError: "renewal failed", SSLDaysLeft: 4}
	server.setScheduledFailureDetails("backup_daily", backupDetails)
	server.setScheduledFailureDetails("ssl_renewal", sslDetails)

	gotBackup, ok := server.takeScheduledFailureDetails("backup_daily")
	if !ok || gotBackup != backupDetails {
		t.Fatalf("backup failure details = (%+v, %t), want (%+v, true)", gotBackup, ok, backupDetails)
	}
	if _, ok := server.takeScheduledFailureDetails("backup_daily"); ok {
		t.Fatal("backup failure details were not consumed")
	}
	gotSSL, ok := server.takeScheduledFailureDetails("ssl_renewal")
	if !ok || gotSSL != sslDetails {
		t.Fatalf("SSL failure details = (%+v, %t), want (%+v, true)", gotSSL, ok, sslDetails)
	}
}
