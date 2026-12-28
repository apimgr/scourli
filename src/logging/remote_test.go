package logging

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateLokiOptions(t *testing.T) {
	valid := LokiRemoteOptions{
		Enabled:       true,
		PushURL:       "https://logs.example.test/loki/api/v1/push",
		AuthType:      "bearer",
		BearerToken:   "token-value",
		Service:       "scourli",
		BatchSize:     1,
		FlushInterval: time.Second,
		QueueCapacity: 1,
	}
	if err := validateLokiOptions(valid); err != nil {
		t.Fatalf("valid Loki options rejected: %v", err)
	}
	for _, pushURL := range []string{
		"https://logs.example.test/api/v1/push",
		"https://user:" + "password" + "@logs.example.test/loki/api/v1/push",
		"https://logs.example.test/loki/api/v1/push?token=secret",
	} {
		options := valid
		options.PushURL = pushURL
		if err := validateLokiOptions(options); err == nil {
			t.Errorf("validateLokiOptions(%q) succeeded", pushURL)
		}
	}
	valid.BearerToken = ""
	if err := validateLokiOptions(valid); err == nil {
		t.Fatal("bearer authentication without a token succeeded")
	}
}

func TestLokiDeliveryStatusLifecycle(t *testing.T) {
	status := (&RemoteDispatcher{}).LokiStatus()
	if status.Enabled || status.State != "disabled" || status.QueueDepth != 0 || status.LastSuccessAt != nil || status.LastFailureCode != nil {
		t.Fatalf("disabled Loki status = %#v", status)
	}

	dispatcher, err := NewRemoteDispatcher(RemoteOptions{Loki: LokiRemoteOptions{
		Enabled: true, PushURL: "http://127.0.0.1:3100/loki/api/v1/push", Service: "scourli",
		BatchSize: 1, FlushInterval: time.Hour, QueueCapacity: 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer dispatcher.Close()
	if status = dispatcher.LokiStatus(); !status.Enabled || status.State != "idle" || status.LastSuccessAt != nil {
		t.Fatalf("initial Loki status = %#v", status)
	}
	dispatcher.lokiPending.Store(2)
	if status = dispatcher.LokiStatus(); status.QueueDepth != 2 {
		t.Fatalf("queued Loki status = %#v, want depth 2", status)
	}
	dispatcher.lokiPending.Store(0)
	dispatcher.setLokiSending()
	if status = dispatcher.LokiStatus(); status.State != "sending" {
		t.Fatalf("sending Loki status = %#v", status)
	}
	success := time.Now().UTC()
	dispatcher.setLokiSuccess(success)
	dispatcher.setLokiFailure("http_error")
	status = dispatcher.LokiStatus()
	if status.State != "error" || status.LastFailureCode == nil || *status.LastFailureCode != "http_error" || status.LastSuccessAt == nil || !status.LastSuccessAt.Equal(success) {
		t.Fatalf("failed Loki status = %#v", status)
	}
}

func TestRemoteLokiDeliveryRedactsSecretsAndUsesLowCardinalityLabels(t *testing.T) {
	requests := make(chan lokiPushRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/loki/api/v1/push" {
			t.Errorf("request path = %q", request.URL.Path)
		}
		if request.Header.Get("X-Scope-OrgID") != "tenant-a" {
			t.Errorf("tenant header = %q", request.Header.Get("X-Scope-OrgID"))
		}
		var payload lokiPushRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode Loki payload: %v", err)
		}
		requests <- payload
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dispatcher, err := NewRemoteDispatcher(RemoteOptions{
		Loki: LokiRemoteOptions{
			Enabled:       true,
			PushURL:       server.URL + "/loki/api/v1/push",
			TenantID:      "tenant-a",
			AuthType:      "bearer",
			BearerToken:   "remote-auth-token",
			Service:       "scourli",
			Environment:   "test",
			BatchSize:     1,
			FlushInterval: time.Hour,
			QueueCapacity: 4,
		},
		Secrets: []string{"configured-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{
		"password=passvalue configured-secret Authorization: Bearer authvalue Bearer raw-token ",
		"https://user:", "pass", "@example.test/path",
	}, "")
	dispatcher.Enqueue("server", "WARN", time.Unix(10, 20), input)
	dispatcher.Close()
	payload := <-requests
	if len(payload.Streams) != 1 || len(payload.Streams[0].Values) != 1 {
		t.Fatalf("unexpected Loki payload: %#v", payload)
	}
	stream := payload.Streams[0]
	if stream.Stream["service"] != "scourli" || stream.Stream["environment"] != "test" || stream.Stream["level"] != "warn" {
		t.Fatalf("unexpected labels: %#v", stream.Stream)
	}
	for key := range stream.Stream {
		if key == "ip" || key == "path" || key == "request_id" || key == "user_id" {
			t.Errorf("high-cardinality label %q was added", key)
		}
	}
	line := stream.Values[0][1]
	for _, secret := range []string{"passvalue", "configured-secret", "authvalue", "remote-auth-token", "raw-token", "user:pass@"} {
		if strings.Contains(line, secret) {
			t.Errorf("remote line leaked %q: %s", secret, line)
		}
	}
	if !strings.Contains(line, "password=[redacted]") || !strings.Contains(line, "Authorization: Bearer [redacted]") {
		t.Errorf("redacted markers missing: %s", line)
	}
}

func TestRemoteLokiCloseCancelsStalledDeliveryAndCountsDroppedEvents(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}))
	defer server.Close()
	dispatcher, err := NewRemoteDispatcher(RemoteOptions{Loki: LokiRemoteOptions{
		Enabled:       true,
		PushURL:       server.URL + "/loki/api/v1/push",
		Service:       "scourli",
		BatchSize:     1,
		FlushInterval: time.Hour,
		QueueCapacity: 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	dispatcher.Enqueue("server", "info", time.Now(), "in-flight")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("Loki request did not start")
	}
	dispatcher.Enqueue("server", "info", time.Now(), "queued")
	previousTimeout := remoteShutdownTimeout
	remoteShutdownTimeout = 25 * time.Millisecond
	t.Cleanup(func() { remoteShutdownTimeout = previousTimeout })
	droppedBefore := RemoteDroppedEvents("loki")
	startedAt := time.Now()
	dispatcher.Close()
	close(release)
	if elapsed := time.Since(startedAt); elapsed > time.Second {
		t.Fatalf("Close waited %s for a stalled collector", elapsed)
	}
	if dropped := RemoteDroppedEvents("loki") - droppedBefore; dropped != 2 {
		t.Errorf("dropped events during shutdown = %d, want in-flight and queued events", dropped)
	}
}

func TestManagerForwardsServerEventsAsynchronously(t *testing.T) {
	requestReceived := make(chan lokiPushRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload lokiPushRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("decode Loki payload: %v", err)
		}
		requestReceived <- payload
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	manager := NewManager(t.TempDir())
	if err := manager.ConfigureRemote(RemoteOptions{Loki: LokiRemoteOptions{
		Enabled:       true,
		PushURL:       server.URL + "/loki/api/v1/push",
		Service:       "scourli",
		BatchSize:     1,
		FlushInterval: time.Hour,
		QueueCapacity: 4,
	}}); err != nil {
		t.Fatal(err)
	}
	manager.Server().Info("remote integration event", map[string]interface{}{"request_id": "high-cardinality-value"})
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	payload := <-requestReceived
	if len(payload.Streams) != 1 || payload.Streams[0].Stream["kind"] != "server" {
		t.Fatalf("unexpected forwarded server event: %#v", payload)
	}
	if _, ok := payload.Streams[0].Stream["request_id"]; ok {
		t.Fatal("request ID was used as a Loki label")
	}
	if !strings.Contains(payload.Streams[0].Values[0][1], "remote integration event") {
		t.Fatal("server event message was not forwarded")
	}
}

func TestRemoteDebugForwardingIsIndependentPerSink(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		lokiDebug   bool
		syslogDebug bool
		wantLoki    bool
		wantSyslog  bool
	}{
		{name: "Loki only", lokiDebug: true, wantLoki: true},
		{name: "syslog only", syslogDebug: true, wantSyslog: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var lokiRequests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				lokiRequests.Add(1)
				writer.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			listener, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := listener.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			dispatcher, err := NewRemoteDispatcher(RemoteOptions{
				Loki: LokiRemoteOptions{
					Enabled:       true,
					ForwardDebug:  testCase.lokiDebug,
					PushURL:       server.URL + "/loki/api/v1/push",
					Service:       "scourli",
					BatchSize:     1,
					FlushInterval: time.Hour,
					QueueCapacity: 4,
				},
				Syslog: SyslogRemoteOptions{
					Enabled:      true,
					ForwardDebug: testCase.syslogDebug,
					Address:      listener.LocalAddr().String(),
					Transport:    "udp",
					AppName:      "scourli",
					Facility:     "user",
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			dispatcher.Enqueue("debug", "debug", time.Now(), "independent debug event")
			dispatcher.Close()
			if got := lokiRequests.Load() > 0; got != testCase.wantLoki {
				t.Errorf("Loki received debug event = %t, want %t", got, testCase.wantLoki)
			}
			buffer := make([]byte, 2048)
			_, _, readErr := listener.ReadFrom(buffer)
			gotSyslog := readErr == nil
			if gotSyslog != testCase.wantSyslog {
				t.Errorf("syslog received debug event = %t, want %t (read error: %v)", gotSyslog, testCase.wantSyslog, readErr)
			}
		})
	}
}

func TestFormatRFC5424(t *testing.T) {
	timestamp := time.Date(2026, 11, 30, 12, 34, 56, 123000000, time.UTC)
	message, err := formatRFC5424("user", "error", "host.example", "search", timestamp, "event\nwith line")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(message, "<11>1 2026-11-30T12:34:56.123Z host.example search ") {
		t.Errorf("RFC 5424 header = %q", message)
	}
	if strings.ContainsAny(message, "\r\n") {
		t.Errorf("RFC 5424 event contains line separators: %q", message)
	}
	if _, err := formatRFC5424("invalid", "error", "host", "search", timestamp, "event"); err == nil {
		t.Fatal("invalid facility succeeded")
	}
}

func TestRemoteSyslogTLSRejectsEscapingPathsAndLooseClientKeys(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.MkdirAll(sslDir, 0o700); err != nil {
		t.Fatal(err)
	}
	options := RemoteOptions{Syslog: SyslogRemoteOptions{
		Enabled:    true,
		Address:    "localhost:6514",
		Transport:  "tls",
		AppName:    "scourli",
		Facility:   "user",
		VerifyPeer: true,
		CAFile:     "../server.yml",
		ConfigDir:  configDir,
	}}
	if _, err := NewRemoteDispatcher(options); err == nil || !strings.Contains(err.Error(), "relative to config_dir/ssl") {
		t.Fatalf("TLS path traversal error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(sslDir, "loose.key"), []byte("key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readSyslogClientKey(configDir, "loose.key"); err == nil || !strings.Contains(err.Error(), "mode 0600") {
		t.Fatalf("loose client key error = %v", err)
	}
}

func TestRemoteSyslogTCPUsesOctetCounting(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan string, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			received <- ""
			return
		}
		defer connection.Close()
		line, _ := io.ReadAll(io.LimitReader(connection, 2048))
		received <- string(line)
	}()
	dispatcher, err := NewRemoteDispatcher(RemoteOptions{Syslog: SyslogRemoteOptions{
		Enabled:   true,
		Address:   listener.Addr().String(),
		Transport: "tcp",
		AppName:   "scourli",
		Facility:  "user",
	}})
	if err != nil {
		t.Fatal(err)
	}
	dispatcher.Enqueue("security", "warning", time.Now(), "blocked request")
	dispatcher.Close()
	line := <-received
	separator := strings.IndexByte(line, ' ')
	if separator < 1 || line[separator+1] != '<' {
		t.Fatalf("TCP syslog frame is not octet-counted: %q", line)
	}
	if line[:separator] != strconv.Itoa(len(line[separator+1:])) {
		t.Errorf("octet count %q does not match payload length %d", line[:separator], len(line[separator+1:]))
	}
}

func TestRemoteSyslogUDPUsesOneRFC5424DatagramAndDefaultPort(t *testing.T) {
	listener, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dispatcher, err := NewRemoteDispatcher(RemoteOptions{Syslog: SyslogRemoteOptions{
		Enabled:   true,
		Address:   listener.LocalAddr().String(),
		Transport: "udp",
		AppName:   "scourli",
		Facility:  "user",
	}})
	if err != nil {
		t.Fatal(err)
	}
	dispatcher.Enqueue("security", "warning", time.Now(), "blocked request")
	dispatcher.Close()
	_ = listener.SetReadDeadline(time.Now().Add(time.Second))
	buffer := make([]byte, 2048)
	count, _, err := listener.ReadFrom(buffer)
	if err != nil {
		t.Fatalf("read syslog datagram: %v", err)
	}
	message := string(buffer[:count])
	if !strings.HasPrefix(message, "<12>1 ") || !strings.HasSuffix(message, "blocked request") {
		t.Fatalf("unexpected RFC 5424 datagram: %q", message)
	}
	defaultPort, err := NewRemoteDispatcher(RemoteOptions{Syslog: SyslogRemoteOptions{
		Enabled:   true,
		Address:   "127.0.0.1",
		Transport: "udp",
		AppName:   "scourli",
		Facility:  "user",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := defaultPort.options.Syslog.Address; got != "127.0.0.1:514" {
		t.Errorf("default UDP syslog address = %q, want 127.0.0.1:514", got)
	}
	defaultPort.Close()
}

func TestRemoteSyslogUnixSockets(t *testing.T) {
	t.Run("datagram", func(t *testing.T) {
		address := unixSyslogTestSocket(t)
		listener, err := net.ListenPacket("unixgram", address)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		dispatcher, err := NewRemoteDispatcher(RemoteOptions{Syslog: SyslogRemoteOptions{
			Enabled: true, Address: address, Transport: "udp", AppName: "scourli", Facility: "user",
		}})
		if err != nil {
			t.Fatal(err)
		}
		dispatcher.Enqueue("security", "warning", time.Now(), "socket datagram")
		dispatcher.Close()
		_ = listener.SetReadDeadline(time.Now().Add(time.Second))
		buffer := make([]byte, 2048)
		count, _, err := listener.ReadFrom(buffer)
		if err != nil {
			t.Fatalf("read Unix syslog datagram: %v", err)
		}
		if got := string(buffer[:count]); !strings.HasPrefix(got, "<12>1 ") || !strings.HasSuffix(got, "socket datagram") {
			t.Fatalf("unexpected Unix syslog datagram: %q", got)
		}
	})

	t.Run("stream", func(t *testing.T) {
		address := unixSyslogTestSocket(t)
		listener, err := net.Listen("unix", address)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		received := make(chan string, 1)
		go func() {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				received <- ""
				return
			}
			defer connection.Close()
			line, _ := io.ReadAll(io.LimitReader(connection, 2048))
			received <- string(line)
		}()
		dispatcher, err := NewRemoteDispatcher(RemoteOptions{Syslog: SyslogRemoteOptions{
			Enabled: true, Address: address, Transport: "tcp", AppName: "scourli", Facility: "user",
		}})
		if err != nil {
			t.Fatal(err)
		}
		dispatcher.Enqueue("security", "warning", time.Now(), "socket stream")
		dispatcher.Close()
		line := <-received
		separator := strings.IndexByte(line, ' ')
		if separator < 1 || separator+1 >= len(line) || line[separator+1] != '<' {
			t.Fatalf("Unix TCP syslog frame is not octet-counted: %q", line)
		}
		if line[:separator] != strconv.Itoa(len(line[separator+1:])) {
			t.Fatalf("Unix TCP octet count does not match payload length: %q", line)
		}
	})

	t.Run("TLS rejects socket", func(t *testing.T) {
		_, err := NewRemoteDispatcher(RemoteOptions{Syslog: SyslogRemoteOptions{
			Enabled: true, Address: filepath.Join(t.TempDir(), "syslog.sock"),
			Transport: "tls", AppName: "scourli", Facility: "user",
		}})
		if err == nil || !strings.Contains(err.Error(), "does not support Unix socket paths") {
			t.Fatalf("TLS Unix socket error = %v", err)
		}
	})
}

func unixSyslogTestSocket(t *testing.T) string {
	t.Helper()
	root := os.TempDir()
	if projectTemp := os.Getenv("PROJECT_TMP_DIR"); projectTemp != "" {
		root = filepath.Join(projectTemp, "runs")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "search-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove Unix syslog socket test directory: %v", err)
		}
	})
	return filepath.Join(dir, "syslog.sock")
}

func TestRemoteLokiDropsNewestWhenBoundedQueueIsFull(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if requests.Add(1) == 1 {
			started <- struct{}{}
			<-release
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dispatcher, err := NewRemoteDispatcher(RemoteOptions{Loki: LokiRemoteOptions{
		Enabled:       true,
		PushURL:       server.URL + "/loki/api/v1/push",
		Service:       "scourli",
		BatchSize:     1,
		FlushInterval: time.Hour,
		QueueCapacity: 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	dispatcher.Enqueue("server", "info", time.Now(), "first")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first event did not reach the Loki worker")
	}
	dispatcher.Enqueue("server", "info", time.Now(), "queued")
	before := RemoteDroppedEvents("loki")
	startedAt := time.Now()
	dispatcher.Enqueue("server", "info", time.Now(), "newest")
	if elapsed := time.Since(startedAt); elapsed > 100*time.Millisecond {
		t.Fatalf("enqueue blocked for %s while remote delivery stalled", elapsed)
	}
	if got := RemoteDroppedEvents("loki"); got != before+1 {
		t.Fatalf("dropped events = %d, want %d", got, before+1)
	}
	close(release)
	dispatcher.Close()
	if got := requests.Load(); got != 2 {
		t.Fatalf("Loki requests = %d, want first and queued events only", got)
	}
}

func TestRemoteLokiRetriesTransientServerErrors(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if requests.Add(1) < 3 {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dispatcher, err := NewRemoteDispatcher(RemoteOptions{Loki: LokiRemoteOptions{
		Enabled:       true,
		PushURL:       server.URL + "/loki/api/v1/push",
		Service:       "scourli",
		BatchSize:     1,
		FlushInterval: time.Hour,
		QueueCapacity: 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	dispatcher.Enqueue("server", "info", time.Now(), "event")
	dispatcher.Close()
	if got := requests.Load(); got != 3 {
		t.Fatalf("Loki requests = %d, want 3 after two transient failures", got)
	}
}
