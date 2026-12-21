package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type timeoutFailure struct{}

func (timeoutFailure) Error() string   { return "network deadline exceeded" }
func (timeoutFailure) Timeout() bool   { return true }
func (timeoutFailure) Temporary() bool { return true }

func TestClassifyFailure(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "source port exhaustion", err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.EADDRNOTAVAIL}, want: "source_port_exhaustion"},
		{name: "file descriptor exhaustion", err: syscall.EMFILE, want: "file_descriptor_exhaustion"},
		{name: "timeout", err: timeoutFailure{}, want: "timeout"},
		{name: "http status", err: errors.New("health endpoint returned HTTP 503"), want: "http_status"},
		{name: "unexpected eof", err: io.EOF, want: "unexpected_eof"},
		{name: "other", err: errors.New("unexpected failure"), want: "other"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := classifyFailure(test.err); got != test.want {
				t.Fatalf("classifyFailure() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMakeRequestUsesExistingHealthPathAndCountsValidResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/server/healthz" {
			t.Errorf("path = %q, want /server/healthz", r.URL.Path)
		}
		if r.ProtoMajor != 1 || r.ProtoMinor != 1 {
			t.Errorf("protocol = %s, want HTTP/1.1", r.Proto)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	endpoint, err := http.NewRequest(http.MethodGet, server.URL+"/server/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1")}}).DialContext(context.Background(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	var counts counters
	var baseline, hold, soak sampleSet
	var baselineEnd, measurementStart, holdEnd, soakStart atomic.Int64
	baselineEnd.Store(time.Now().Add(time.Minute).UnixNano())
	if err := makeRequest(connection, bufio.NewReader(connection), endpoint, time.Second, &counts, &baseline, &hold, &soak, &baselineEnd, &measurementStart, &holdEnd, &soakStart, 1); err != nil {
		t.Fatalf("makeRequest() error = %v", err)
	}
	if got := counts.valid.Load(); got != 1 {
		t.Fatalf("valid response count = %d, want 1", got)
	}
	if got, _ := baseline.percentile(0.99); got != 1 {
		t.Fatalf("baseline sample count = %d, want 1", got)
	}
}

func TestMakeRequestSeparatesHoldAndSoakLatency(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	endpoint, err := http.NewRequest(http.MethodGet, server.URL+"/server/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	var counts counters
	var baseline, hold, soak sampleSet
	var baselineEnd, measurementStart, holdEnd, soakStart atomic.Int64
	before := time.Now().Add(-time.Minute).UnixNano()
	baselineEnd.Store(before)
	measurementStart.Store(before)
	holdEnd.Store(time.Now().Add(time.Minute).UnixNano())
	if err := makeRequest(connection, bufio.NewReader(connection), endpoint, time.Second, &counts, &baseline, &hold, &soak, &baselineEnd, &measurementStart, &holdEnd, &soakStart, 10); err != nil {
		t.Fatalf("hold makeRequest() error = %v", err)
	}
	if got, _ := hold.percentile(0.99); got != 1 {
		t.Fatalf("hold sample count = %d, want 1", got)
	}

	holdEnd.Store(time.Now().Add(-time.Minute).UnixNano())
	soakStart.Store(time.Now().Add(-time.Minute).UnixNano())
	if err := makeRequest(connection, bufio.NewReader(connection), endpoint, time.Second, &counts, &baseline, &hold, &soak, &baselineEnd, &measurementStart, &holdEnd, &soakStart, 1); err != nil {
		t.Fatalf("soak makeRequest() error = %v", err)
	}
	if got, _ := soak.percentile(0.99); got != 1 {
		t.Fatalf("soak sample count = %d, want 1", got)
	}
	if got, _ := hold.percentile(0.99); got != 1 {
		t.Fatalf("hold sample count after soak = %d, want 1", got)
	}
}

func TestMakeRequestUsesStartTimeForHoldLatency(t *testing.T) {
	requestReceived := make(chan struct{})
	allowResponse := make(chan struct{})
	responseReleased := false
	releaseResponse := func() {
		if !responseReleased {
			close(allowResponse)
			responseReleased = true
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(requestReceived)
		<-allowResponse
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()
	defer releaseResponse()

	endpoint, err := http.NewRequest(http.MethodGet, server.URL+"/server/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	var counts counters
	var baseline, hold, soak sampleSet
	var baselineEnd, measurementStart, holdEnd, soakStart atomic.Int64
	before := time.Now().Add(-time.Minute).UnixNano()
	baselineEnd.Store(before)
	measurementStart.Store(before)
	holdEndAt := time.Now().Add(4 * time.Second)
	holdEnd.Store(holdEndAt.UnixNano())
	requestDone := make(chan error, 1)
	go func() {
		requestDone <- makeRequest(connection, bufio.NewReader(connection), endpoint, 6*time.Second, &counts, &baseline, &hold, &soak, &baselineEnd, &measurementStart, &holdEnd, &soakStart, 10)
	}()
	select {
	case <-requestReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive the hold request")
	}
	if remaining := time.Until(holdEndAt); remaining > 0 {
		time.Sleep(remaining)
	}
	releaseResponse()
	if err := <-requestDone; err != nil {
		t.Fatalf("makeRequest() error = %v", err)
	}
	if got, _ := hold.percentile(0.99); got != 1 {
		t.Fatalf("hold sample count = %d, want 1 for a request completed after holdEnd", got)
	}
}

func TestConnectionThresholdMatchesAIContract(t *testing.T) {
	tests := []struct {
		active int64
		want   bool
	}{
		{active: 499500, want: true},
		{active: 499499, want: false},
	}
	for _, test := range tests {
		if got := connectionThresholdMet(test.active, 500000); got != test.want {
			t.Errorf("connectionThresholdMet(%d, 500000) = %t, want %t", test.active, got, test.want)
		}
	}
}

func TestCloseExcessConnectionsUsesBoundedSteps(t *testing.T) {
	requests := make([]chan struct{}, 7)
	for index := range requests {
		requests[index] = make(chan struct{})
	}
	var waits []time.Duration
	closeExcessConnections(requests, 2, 2, func(duration time.Duration) {
		waits = append(waits, duration)
	})
	if len(waits) != 2 || waits[0] != time.Second || waits[1] != time.Second {
		t.Fatalf("ramp waits = %v, want two one-second waits for groups of two", waits)
	}
	for index, request := range requests {
		select {
		case <-request:
			if index < 2 {
				t.Errorf("soak connection %d was closed", index)
			}
		default:
			if index >= 2 {
				t.Errorf("excess connection %d was not closed", index)
			}
		}
	}
}

func TestMakeRequestRejectsHealthResponsesWithoutStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"checks":{}}`))
	}))
	defer server.Close()

	endpoint, err := http.NewRequest(http.MethodGet, server.URL+"/server/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	var counts counters
	var baseline, hold, soak sampleSet
	var baselineEnd, measurementStart, holdEnd, soakStart atomic.Int64
	baselineEnd.Store(time.Now().Add(time.Minute).UnixNano())
	if err := makeRequest(connection, bufio.NewReader(connection), endpoint, time.Second, &counts, &baseline, &hold, &soak, &baselineEnd, &measurementStart, &holdEnd, &soakStart, 1); err == nil {
		t.Fatal("makeRequest() accepted a health response without a status")
	}
}

func TestConnectionEstablishedDetectsPeerClose(t *testing.T) {
	client, peer := net.Pipe()
	defer client.Close()
	reader := bufio.NewReader(client)
	if !connectionEstablished(client, reader) {
		t.Fatal("connectionEstablished() rejected an open connection")
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	if connectionEstablished(client, reader) {
		t.Fatal("connectionEstablished() accepted a closed connection")
	}
}

func TestPathWithin(t *testing.T) {
	if !pathWithin("/tmp/scourli", "/tmp/scourli/runs/run/report.json") {
		t.Fatal("pathWithin() rejected a path inside the project temp root")
	}
	if pathWithin("/tmp/scourli", "/tmp/scourli-old/report.json") {
		t.Fatal("pathWithin() accepted a sibling path")
	}
}

func TestReadKernelSettingsRequiresEveryHostValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kernel-settings.json")
	complete := `{"nf_conntrack_count":"1","nf_conntrack_max":"524288","ip_local_port_range":"32768 60999","tcp_max_syn_backlog":"4096","somaxconn":"65535","netdev_max_backlog":"1000","file_max":"2097152","nr_open":"1073741816"}`
	if err := os.WriteFile(path, []byte(complete), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := readKernelSettings(path)
	if err != nil {
		t.Fatalf("readKernelSettings() error = %v", err)
	}
	if settings["somaxconn"] != "65535" {
		t.Fatalf("somaxconn = %q, want host network namespace value", settings["somaxconn"])
	}
	if err := os.WriteFile(path, []byte(`{"somaxconn":"65535"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readKernelSettings(path); err == nil {
		t.Fatal("readKernelSettings() accepted an incomplete host snapshot")
	}
}

func TestRisingTrendIgnoresSettlingBeforePlateau(t *testing.T) {
	samples := []resourceSample{{Server: processSnapshot{RSSBytes: 100}}, {Server: processSnapshot{RSSBytes: 130}}, {Server: processSnapshot{RSSBytes: 130}}, {Server: processSnapshot{RSSBytes: 130}}, {Server: processSnapshot{RSSBytes: 130}}, {Server: processSnapshot{RSSBytes: 130}}}
	if risingTrend(samples, func(sample resourceSample) uint64 { return sample.Server.RSSBytes }) {
		t.Fatal("risingTrend() reported startup settling followed by a plateau")
	}
}

func TestRisingTrendDetectsSustainedLateGrowth(t *testing.T) {
	samples := []resourceSample{{Server: processSnapshot{RSSBytes: 100}}, {Server: processSnapshot{RSSBytes: 100}}, {Server: processSnapshot{RSSBytes: 100}}, {Server: processSnapshot{RSSBytes: 110}}, {Server: processSnapshot{RSSBytes: 120}}, {Server: processSnapshot{RSSBytes: 130}}}
	if !risingTrend(samples, func(sample resourceSample) uint64 { return sample.Server.RSSBytes }) {
		t.Fatal("risingTrend() missed sustained growth in the latter half")
	}
}

func TestManualPerformanceAcceptance(t *testing.T) {
	if os.Getenv("RUN_MANUAL_PERFORMANCE") != "1" {
		t.Skip("manual performance acceptance is opt-in")
	}
	runner := os.Getenv("PERF_RUNNER_BINARY")
	if runner == "" {
		t.Fatal("PERF_RUNNER_BINARY is required")
	}
	arguments := strings.Fields(os.Getenv("PERF_RUNNER_ARGS"))
	if len(arguments) == 0 {
		t.Fatal("PERF_RUNNER_ARGS is required")
	}
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("manual performance test requires a bounded go test timeout")
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(-30*time.Second))
	defer cancel()
	if time.Until(deadline) <= 30*time.Second {
		t.Fatal("go test timeout must leave at least 30 seconds for runner cleanup")
	}
	output, err := exec.CommandContext(ctx, runner, arguments...).CombinedOutput()
	t.Logf("performance runner output: %s", output)
	if err != nil {
		if ctx.Err() != nil {
			t.Fatalf("performance acceptance process was stopped before its test deadline: %v", ctx.Err())
		}
		t.Fatalf("performance acceptance failed: %v", err)
	}
}
