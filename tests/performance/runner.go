package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type report struct {
	RunType               string            `json:"run_type"`
	StartedAt             time.Time         `json:"started_at"`
	FinishedAt            time.Time         `json:"finished_at"`
	TargetConnections     int               `json:"target_connections"`
	BaselineConnections   int               `json:"baseline_connections"`
	SoakTargetConnections int               `json:"soak_target_connections"`
	RampPerSecond         int               `json:"ramp_per_second"`
	RequestInterval       float64           `json:"request_interval_seconds"`
	MinimumInterval       float64           `json:"minimum_request_interval_seconds"`
	MaximumInterval       float64           `json:"maximum_request_interval_seconds"`
	EstimatedRequestRate  float64           `json:"estimated_health_requests_per_second"`
	WarmupDuration        float64           `json:"warmup_duration_seconds"`
	ResourceSampleSeconds int               `json:"resource_sample_interval_seconds"`
	Attempts              int64             `json:"connection_attempts"`
	SuccessfulConnections int64             `json:"successful_connections"`
	ActiveAtEnd           int64             `json:"active_connections_at_end"`
	DroppedConnections    int64             `json:"dropped_connections"`
	ValidResponses        uint64            `json:"valid_responses"`
	FailedResponses       uint64            `json:"failed_responses"`
	FailureKinds          map[string]uint64 `json:"failure_kinds,omitempty"`
	BaselineSamples       int               `json:"baseline_samples"`
	BaselineP99Millis     float64           `json:"baseline_p99_ms"`
	HoldSamples           int               `json:"hold_samples"`
	HoldP99Millis         float64           `json:"hold_p99_ms"`
	HoldDurationSeconds   float64           `json:"hold_duration_seconds"`
	HoldActiveConnections int64             `json:"hold_active_connections"`
	SoakActiveConnections int64             `json:"soak_active_connections"`
	SoakRampComplete      bool              `json:"soak_ramp_complete"`
	SoakRampDuration      float64           `json:"soak_ramp_duration_seconds"`
	SoakWarmupDuration    float64           `json:"soak_warmup_duration_seconds"`
	SoakRequestRate       float64           `json:"soak_health_requests_per_second"`
	SoakSamples           int               `json:"soak_samples"`
	SoakP99Millis         float64           `json:"soak_p99_ms"`
	SoakDurationSeconds   float64           `json:"soak_duration_seconds"`
	PeakRSSBytes          uint64            `json:"peak_rss_bytes"`
	OpenFilesAtEnd        uint64            `json:"open_files_at_end"`
	GoroutinesAtEnd       int               `json:"goroutines_at_end"`
	SourceAddresses       []string          `json:"source_addresses"`
	Host                  hostSnapshot      `json:"shared_host"`
	SameHost              bool              `json:"server_and_generator_share_host"`
	ResourceSamples       []resourceSample  `json:"resource_samples"`
	ResourcesStable       bool              `json:"resources_stable"`
	ResourceFailure       string            `json:"resource_failure,omitempty"`
	FirstFailure          string            `json:"first_failure,omitempty"`
}

type hostSnapshot struct {
	CPUCount                    int               `json:"cpu_count"`
	MemoryTotalBytes            uint64            `json:"memory_total_bytes"`
	MemoryAvailBytes            uint64            `json:"memory_available_bytes"`
	KernelConnections           map[string]string `json:"kernel_connection_settings"`
	GeneratorNetworkConnections map[string]string `json:"generator_network_settings"`
}

type processSnapshot struct {
	RSSBytes     uint64 `json:"resident_memory_bytes"`
	OpenFDs      uint64 `json:"open_descriptors"`
	Threads      uint64 `json:"threads"`
	Goroutines   int    `json:"goroutines,omitempty"`
	StartTicks   uint64 `json:"process_start_ticks"`
	SoftNoFile   string `json:"soft_nofile_limit"`
	HardNoFile   string `json:"hard_nofile_limit"`
	CgroupMemory string `json:"cgroup_memory_limit"`
	CgroupCPU    string `json:"cgroup_cpu_limit"`
}

type resourceSample struct {
	At        time.Time       `json:"at"`
	Elapsed   float64         `json:"elapsed_seconds"`
	Server    processSnapshot `json:"server"`
	Generator processSnapshot `json:"generator"`
}

type sampleSet struct {
	mu     sync.Mutex
	values []int64
}

func (s *sampleSet) add(duration time.Duration) {
	s.mu.Lock()
	s.values = append(s.values, duration.Nanoseconds())
	s.mu.Unlock()
}

func (s *sampleSet) percentile(p float64) (int, float64) {
	s.mu.Lock()
	values := append([]int64(nil), s.values...)
	s.mu.Unlock()
	if len(values) == 0 {
		return 0, 0
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	index := int(float64(len(values)-1) * p)
	return len(values), float64(values[index]) / float64(time.Millisecond)
}

type counters struct {
	active     atomic.Int64
	successful atomic.Int64
	dropped    atomic.Int64
	verified   atomic.Int64
	valid      atomic.Uint64
	failed     atomic.Uint64
	attempts   atomic.Int64
	failureMu  sync.Mutex
	failureMap map[string]uint64
}

func (counts *counters) recordFailure(stage string, err error) {
	counts.failureMu.Lock()
	if counts.failureMap == nil {
		counts.failureMap = make(map[string]uint64)
	}
	counts.failureMap[stage+"."+classifyFailure(err)]++
	counts.failureMu.Unlock()
}

func (counts *counters) failureKinds() map[string]uint64 {
	counts.failureMu.Lock()
	defer counts.failureMu.Unlock()
	kinds := make(map[string]uint64, len(counts.failureMap))
	for kind, count := range counts.failureMap {
		kinds[kind] = count
	}
	return kinds
}

func classifyFailure(err error) string {
	if err == nil {
		return "unknown"
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return "timeout"
	}
	switch {
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return "source_port_exhaustion"
	case errors.Is(err, syscall.EMFILE), errors.Is(err, syscall.ENFILE):
		return "file_descriptor_exhaustion"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "connection_reset"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	case strings.HasPrefix(err.Error(), "health endpoint returned HTTP "):
		return "http_status"
	case strings.HasPrefix(err.Error(), "decode health response:"):
		return "invalid_json"
	case strings.Contains(err.Error(), "did not preserve HTTP/1.1 keep-alive"):
		return "keep_alive_rejected"
	default:
		return "other"
	}
}

func main() {
	var (
		target       = flag.Int("connections", 500000, "total connections for this generator")
		baseline     = flag.Int("baseline", 5000, "connections used for baseline latency")
		rate         = flag.Int("ramp-per-second", 5000, "maximum new connection attempts per second")
		hold         = flag.Duration("hold", 3*time.Minute, "full-target hold duration")
		soak         = flag.Duration("soak", 2*time.Minute, "post-hold steady-load soak duration")
		soakOnly     = flag.Bool("soak-only", false, "run an explicitly requested long soak without the capacity hold")
		baselineHold = flag.Duration("baseline-hold", time.Minute, "baseline measurement duration")
		interval     = flag.Duration("request-interval", 30*time.Second, "health request interval, with 50 percent jitter")
		idleTimeout  = flag.Duration("idle-timeout", 120*time.Second, "configured server idle timeout")
		warmup       = flag.Duration("warmup", 18*time.Second, "full-target warm-up before latency/resource measurements")
		timeout      = flag.Duration("request-timeout", 10*time.Second, "per-request deadline")
		serverPID    = flag.Int("server-pid", 0, "server process host PID, from docker top")
		hostProcRoot = flag.String("host-proc-root", "/host/proc", "read-only host /proc mount")
		cgroupRoot   = flag.String("host-cgroup-root", "/host/sys/fs/cgroup", "read-only host cgroup mount")
		kernelPath   = flag.String("host-kernel-settings", "", "JSON kernel settings collected from the host network namespace")
		urlValue     = flag.String("url", "http://10.247.64.1:64580/server/healthz", "existing production health endpoint")
		ipsValue     = flag.String("source-ips", "", "comma-separated local source addresses")
		reportPath   = flag.String("report", "", "absolute JSON report path outside the checkout")
		startAt      = flag.String("start-at", "", "optional RFC3339Nano start time shared by coordinated generators")
	)
	flag.Parse()
	if *target < 100 || *baseline < 1 || *baseline >= *target || *target%100 != 0 || *baseline != *target/100 || *rate < 1 || *rate > 5000 || *interval <= 0 || *idleTimeout <= 0 || *interval >= *idleTimeout/3 || *warmup < 0 || *hold <= *warmup || *soak <= 0 || *serverPID < 1 {
		fatalf("invalid load parameters")
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		fatalf("get working directory: %v", err)
	}
	projectTempDir := os.Getenv("PROJECT_TMP_DIR")
	if projectTempDir == "" {
		fatalf("PROJECT_TMP_DIR is required for the report")
	}
	projectTempDir, err = filepath.Abs(projectTempDir)
	if err != nil {
		fatalf("resolve project temp directory: %v", err)
	}
	reportAbsolute, err := filepath.Abs(*reportPath)
	if err != nil {
		fatalf("resolve report path: %v", err)
	}
	internalName := os.Getenv("INTERNAL_NAME")
	if !filepath.IsAbs(*reportPath) || !filepath.IsAbs(*kernelPath) || internalName == "" || pathWithin(workingDirectory, projectTempDir) || !validReportPath(projectTempDir, internalName, reportAbsolute) || !pathWithin(filepath.Dir(reportAbsolute), filepath.Clean(*kernelPath)) {
		fatalf("report must be inside a unique runs/{internal_name}-XXXXXX directory under PROJECT_TMP_DIR and outside the checkout")
	}
	host, err := readHostSnapshot(*hostProcRoot)
	if err != nil {
		fatalf("read host resources: %v", err)
	}
	host.KernelConnections, err = readKernelSettings(*kernelPath)
	if err != nil {
		fatalf("read host network settings: %v", err)
	}
	serverSnapshot, err := readProcessSnapshot(*hostProcRoot, *cgroupRoot, *serverPID, 0)
	if err != nil {
		fatalf("read server process resources: %v", err)
	}
	generatorPID, err := hostProcessID(*hostProcRoot)
	if err != nil {
		fatalf("read generator host PID: %v", err)
	}
	generatorSnapshot, err := readProcessSnapshot(*hostProcRoot, *cgroupRoot, generatorPID, runtime.NumGoroutine())
	if err != nil {
		fatalf("read generator process resources: %v", err)
	}
	if *serverPID == generatorPID || serverSnapshot.StartTicks == generatorSnapshot.StartTicks {
		fatalf("server and generator must be separate processes")
	}
	parsedURL, err := http.NewRequest(http.MethodGet, *urlValue, nil)
	if err != nil {
		fatalf("invalid URL: %v", err)
	}
	addresses := splitAddresses(*ipsValue)
	if len(addresses) == 0 {
		fatalf("at least one source IP is required")
	}
	seenAddresses := make(map[string]struct{}, len(addresses))
	for index, value := range addresses {
		parsedAddress := net.ParseIP(value)
		if parsedAddress == nil {
			fatalf("invalid source IP %q", value)
		}
		canonicalAddress := parsedAddress.String()
		if _, exists := seenAddresses[canonicalAddress]; exists {
			fatalf("duplicate source IP %q", canonicalAddress)
		}
		seenAddresses[canonicalAddress] = struct{}{}
		addresses[index] = canonicalAddress
	}
	if *target/len(addresses) > 28000 {
		fatalf("%d connections per source address exceeds the conservative ephemeral-port budget", *target/len(addresses))
	}
	if *target%len(addresses) != 0 {
		fatalf("connection target must divide evenly across source addresses")
	}
	endpoint := parsedURL.URL
	if endpoint.Scheme != "http" || endpoint.Path != "/server/healthz" || endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.User != nil {
		fatalf("this acceptance runner requires the existing /server/healthz HTTP endpoint without URL credentials or query")
	}
	address := endpoint.Host
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(address, "80")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if *startAt != "" {
		start, err := time.Parse(time.RFC3339Nano, *startAt)
		if err != nil {
			fatalf("invalid start-at time: %v", err)
		}
		if delay := time.Until(start); delay > 0 {
			time.Sleep(delay)
		}
	}

	started := time.Now()
	var counts counters
	var baselineSamples, holdSamples, soakSamples sampleSet
	var baselineEnd atomic.Int64
	var measurementStart atomic.Int64
	var holdEnd atomic.Int64
	var soakStart atomic.Int64
	var workers sync.WaitGroup
	var holdCheckWorkers sync.WaitGroup
	var holdVerified atomic.Int64
	closeRequests := make([]chan struct{}, *target)
	holdCheckRequests := make([]chan struct{}, *target)
	finish := make(chan struct{})
	soakTarget := *target / 10
	perConnection := func(sourceIP string, holdCheckRequest, closeRequest <-chan struct{}, opened chan<- struct{}) {
		defer workers.Done()
		holdCheckPending := false
		defer func() {
			if holdCheckPending {
				holdCheckWorkers.Done()
			}
		}()
		dialer := net.Dialer{Timeout: *timeout, KeepAlive: 30 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(sourceIP)}}
		connection, err := dialer.DialContext(ctx, "tcp", address)
		if err != nil {
			counts.failed.Add(1)
			counts.recordFailure("dial", err)
			opened <- struct{}{}
			return
		}
		reader := bufio.NewReaderSize(connection, 4096)
		if err := makeRequest(connection, reader, parsedURL, *timeout, &counts, &baselineSamples, &holdSamples, &soakSamples, &baselineEnd, &measurementStart, &holdEnd, &soakStart, 1); err != nil {
			counts.failed.Add(1)
			counts.recordFailure("initial", err)
			opened <- struct{}{}
			_ = connection.Close()
			return
		}
		counts.successful.Add(1)
		counts.active.Add(1)
		holdCheckWorkers.Add(1)
		holdCheckPending = true
		lastSuccess := time.Now()
		opened <- struct{}{}
		requestNumber := 1
		for {
			delay := *interval/2 + time.Duration(rand.Int64N(int64(*interval)))
			timer := time.NewTimer(delay)
			select {
			case <-holdCheckRequest:
				timer.Stop()
				established := connectionEstablished(connection, reader)
				if established {
					holdVerified.Add(1)
				} else {
					counts.active.Add(-1)
					counts.dropped.Add(1)
					_ = connection.Close()
				}
				holdCheckPending = false
				holdCheckWorkers.Done()
				if !established {
					return
				}
				holdCheckRequest = nil
			case <-closeRequest:
				timer.Stop()
				counts.active.Add(-1)
				_ = connection.Close()
				return
			case <-finish:
				timer.Stop()
				if time.Since(lastSuccess) <= *interval*3/2 && connectionEstablished(connection, reader) {
					counts.verified.Add(1)
				}
				_ = connection.Close()
				return
			case <-ctx.Done():
				timer.Stop()
				_ = connection.Close()
				return
			case <-timer.C:
			}
			requestNumber++
			if err := makeRequest(connection, reader, parsedURL, *timeout, &counts, &baselineSamples, &holdSamples, &soakSamples, &baselineEnd, &measurementStart, &holdEnd, &soakStart, requestNumber); err != nil {
				counts.dropped.Add(1)
				counts.recordFailure("keepalive", err)
				counts.active.Add(-1)
				_ = connection.Close()
				return
			}
			lastSuccess = time.Now()
		}
	}

	openConnections := func(count int, offset int) {
		if count == 0 {
			return
		}
		step := time.Second / time.Duration(*rate)
		nextAllowed := time.Now()
		opened := make(chan struct{}, count)
		for index := 0; index < count; index++ {
			if wait := time.Until(nextAllowed); wait > 0 {
				time.Sleep(wait)
			}
			launchAt := time.Now()
			connectionIndex := offset + index
			ip := addresses[connectionIndex%len(addresses)]
			closeRequests[connectionIndex] = make(chan struct{})
			holdCheckRequests[connectionIndex] = make(chan struct{})
			counts.attempts.Add(1)
			workers.Add(1)
			go perConnection(ip, holdCheckRequests[connectionIndex], closeRequests[connectionIndex], opened)
			nextAllowed = launchAt.Add(step)
		}
		for index := 0; index < count; index++ {
			<-opened
		}
	}

	baselineEnd.Store(started.Add(*baselineHold).UnixNano())
	openConnections(*baseline, 0)
	if remaining := time.Until(time.Unix(0, baselineEnd.Load())); remaining > 0 {
		time.Sleep(remaining)
	}
	openConnections(*target-*baseline, *baseline)
	fullStart := time.Now()
	measurementStart.Store(fullStart.Add(*warmup).UnixNano())
	if *soakOnly {
		holdEnd.Store(fullStart.UnixNano())
	} else {
		holdEnd.Store(fullStart.Add(*hold).UnixNano())
	}
	var resourceSamples, holdResourceSamples []resourceSample
	var resourceFailure string
	appendResourceSample := func(target *[]resourceSample) {
		if resourceFailure != "" {
			return
		}
		sample, sampleErr := collectResourceSample(*hostProcRoot, *cgroupRoot, *serverPID, fullStart)
		if sampleErr != nil {
			resourceFailure = sampleErr.Error()
			return
		}
		resourceSamples = append(resourceSamples, sample)
		*target = append(*target, sample)
	}
	holdBaselineCaptured := false
	var holdFinished time.Time
	if *soakOnly {
		holdFinished = fullStart
	} else {
		holdTimer := time.NewTimer(*hold)
		holdWarmupTimer := time.NewTimer(*warmup)
		holdSampleTicker := time.NewTicker(30 * time.Second)
		for holdFinished.IsZero() {
			select {
			case <-holdWarmupTimer.C:
				appendResourceSample(&holdResourceSamples)
				holdBaselineCaptured = true
			case <-holdSampleTicker.C:
				if holdBaselineCaptured {
					appendResourceSample(&holdResourceSamples)
				}
			case <-holdTimer.C:
				holdFinished = time.Now()
				if !holdBaselineCaptured {
					appendResourceSample(&holdResourceSamples)
					holdBaselineCaptured = true
				} else {
					appendResourceSample(&holdResourceSamples)
				}
			}
		}
		holdWarmupTimer.Stop()
		holdSampleTicker.Stop()
	}
	holdEnd.Store(holdFinished.UnixNano())
	holdActive := int64(0)
	if !*soakOnly {
		for index := 0; index < *target; index++ {
			if holdCheckRequests[index] != nil {
				close(holdCheckRequests[index])
			}
		}
		holdCheckWorkers.Wait()
		holdActive = holdVerified.Load()
	}
	soakPhaseStarted := time.Now()
	closeExcessConnections(closeRequests, soakTarget, *rate, time.Sleep)
	downscaleDeadline := time.NewTimer(30 * time.Second)
	downscaleTicker := time.NewTicker(100 * time.Millisecond)
	var soakRampFailure string
downscaleLoop:
	for counts.active.Load() > int64(soakTarget) {
		select {
		case <-downscaleTicker.C:
		case <-downscaleDeadline.C:
			soakRampFailure = fmt.Sprintf("could not reach the %d-connection soak target within 30 seconds", soakTarget)
			break downscaleLoop
		}
	}
	downscaleTicker.Stop()
	if !downscaleDeadline.Stop() {
		select {
		case <-downscaleDeadline.C:
		default:
		}
	}
	soakStartedAt := time.Now()
	soakWarmup := *soak / 10
	soakMeasurementStart := soakStartedAt.Add(soakWarmup)
	soakTimer := time.NewTimer(*soak)
	soakWarmupTimer := time.NewTimer(soakWarmup)
	soakSampleTicker := time.NewTicker(30 * time.Second)
	var soakResourceSamples []resourceSample
	soakBaselineCaptured := false
	soakFinished := time.Time{}
	for soakFinished.IsZero() {
		select {
		case <-soakWarmupTimer.C:
			soakStart.Store(soakMeasurementStart.UnixNano())
			appendResourceSample(&soakResourceSamples)
			soakBaselineCaptured = true
		case <-soakSampleTicker.C:
			if soakBaselineCaptured {
				appendResourceSample(&soakResourceSamples)
			}
		case <-soakTimer.C:
			soakFinished = time.Now()
			if !soakBaselineCaptured {
				soakStart.Store(soakMeasurementStart.UnixNano())
				appendResourceSample(&soakResourceSamples)
				soakBaselineCaptured = true
			} else {
				appendResourceSample(&soakResourceSamples)
			}
		}
	}
	soakWarmupTimer.Stop()
	soakSampleTicker.Stop()
	peakRSS, openFilesAtEnd, goroutinesAtEnd := processPeaks()
	close(finish)
	workers.Wait()
	soakActive := counts.verified.Load()
	cancel()

	baseCount, baseP99 := baselineSamples.percentile(0.99)
	holdCount, holdP99 := holdSamples.percentile(0.99)
	soakCount, soakP99 := soakSamples.percentile(0.99)
	holdResourcesStable := true
	holdStabilityFailure := ""
	if !*soakOnly {
		holdResourcesStable, holdStabilityFailure = checkResourceStability(holdResourceSamples, serverSnapshot.StartTicks, generatorSnapshot.StartTicks)
	}
	soakResourcesStable, soakStabilityFailure := checkResourceStability(soakResourceSamples, serverSnapshot.StartTicks, generatorSnapshot.StartTicks)
	resourcesStable := holdResourcesStable && soakResourcesStable
	if resourceFailure == "" && !holdResourcesStable {
		resourceFailure = "connection-check phase: " + holdStabilityFailure
	}
	if resourceFailure == "" && !soakResourcesStable {
		resourceFailure = "steady-load soak phase: " + soakStabilityFailure
	}
	finished := time.Now()
	runType := "acceptance"
	if *soakOnly {
		runType = "long-soak"
	}
	result := report{
		RunType:               runType,
		StartedAt:             started.UTC(),
		FinishedAt:            finished.UTC(),
		TargetConnections:     *target,
		BaselineConnections:   *baseline,
		SoakTargetConnections: soakTarget,
		RampPerSecond:         *rate,
		RequestInterval:       (*interval).Seconds(),
		MinimumInterval:       (*interval / 2).Seconds(),
		MaximumInterval:       float64((*interval*3/2 - 1).Nanoseconds()) / float64(time.Second),
		EstimatedRequestRate:  float64(*target) / (*interval).Seconds(),
		WarmupDuration:        (*warmup).Seconds(),
		ResourceSampleSeconds: 30,
		Attempts:              counts.attempts.Load(),
		SuccessfulConnections: counts.successful.Load(),
		ActiveAtEnd:           holdActive,
		DroppedConnections:    counts.dropped.Load(),
		ValidResponses:        counts.valid.Load(),
		FailedResponses:       counts.failed.Load(),
		FailureKinds:          counts.failureKinds(),
		BaselineSamples:       baseCount,
		BaselineP99Millis:     baseP99,
		HoldSamples:           holdCount,
		HoldP99Millis:         holdP99,
		HoldDurationSeconds:   max(0, holdFinished.Sub(fullStart).Seconds()),
		HoldActiveConnections: holdActive,
		SoakActiveConnections: soakActive,
		SoakRampComplete:      soakRampFailure == "",
		SoakRampDuration:      soakStartedAt.Sub(soakPhaseStarted).Seconds(),
		SoakWarmupDuration:    soakWarmup.Seconds(),
		SoakRequestRate:       float64(soakTarget) / (*interval).Seconds(),
		SoakSamples:           soakCount,
		SoakP99Millis:         soakP99,
		SoakDurationSeconds:   soakFinished.Sub(soakStartedAt).Seconds(),
		PeakRSSBytes:          peakRSS,
		OpenFilesAtEnd:        openFilesAtEnd,
		GoroutinesAtEnd:       goroutinesAtEnd,
		SourceAddresses:       addresses,
		Host:                  host,
		SameHost:              true,
		ResourceSamples:       resourceSamples,
		ResourcesStable:       resourcesStable && resourceFailure == "",
		ResourceFailure:       resourceFailure,
	}
	switch {
	case !*soakOnly && !connectionThresholdMet(result.ActiveAtEnd, *target):
		result.FirstFailure = "connection capacity or response validity"
	case !*soakOnly && (result.BaselineSamples == 0 || result.HoldSamples == 0 || result.BaselineP99Millis == 0 || result.HoldP99Millis > 2*result.BaselineP99Millis):
		result.FirstFailure = "p99 latency"
	case soakRampFailure != "":
		result.FirstFailure = "steady-load soak ramp: " + soakRampFailure
	case soakCount == 0 || !connectionThresholdMet(result.SoakActiveConnections, soakTarget):
		result.FirstFailure = "steady-load soak connection count or response validity"
	case !result.ResourcesStable:
		result.FirstFailure = "resource stability: " + result.ResourceFailure
	}
	if err := writeReport(*reportPath, result); err != nil {
		fatalf("write report: %v", err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fatalf("write stdout report: %v", err)
	}
	if result.FirstFailure != "" {
		fatalf("performance acceptance failed first criterion %q", result.FirstFailure)
	}
}

func makeRequest(connection net.Conn, reader *bufio.Reader, endpoint *http.Request, timeout time.Duration, counts *counters, baselineSamples, holdSamples, soakSamples *sampleSet, baselineEnd, measurementStart, holdEnd, soakStart *atomic.Int64, requestNumber int) error {
	if err := connection.SetDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	request := &http.Request{Method: http.MethodGet, URL: endpoint.URL, Host: endpoint.URL.Host, Header: make(http.Header), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "AI.md-performance-acceptance/1.0")
	request.Header.Set("Connection", "keep-alive")
	started := time.Now()
	requestAt := started.UnixNano()
	if err := request.Write(connection); err != nil {
		return err
	}
	response, err := http.ReadResponse(reader, request)
	if err != nil {
		return err
	}
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 64*1024+1))
	closeErr := response.Body.Close()
	if readErr != nil {
		return readErr
	}
	if len(body) > 64*1024 {
		return fmt.Errorf("health response exceeded 64 KiB")
	}
	var health struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		return fmt.Errorf("decode health response: %w", err)
	}
	if closeErr != nil {
		return closeErr
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("health endpoint returned HTTP %d", response.StatusCode)
	}
	if response.ProtoMajor != 1 || response.ProtoMinor != 1 || response.Close {
		return fmt.Errorf("health endpoint did not preserve HTTP/1.1 keep-alive")
	}
	if health.Status == "" {
		return fmt.Errorf("health endpoint returned no status")
	}
	counts.valid.Add(1)
	latency := time.Since(started)
	if requestAt < baselineEnd.Load() {
		baselineSamples.add(latency)
	} else if measurementStart.Load() != 0 && requestAt >= measurementStart.Load() && requestAt < holdEnd.Load() && requestNumber%10 == 0 {
		holdSamples.add(latency)
	}
	if soakStart.Load() != 0 && requestAt >= soakStart.Load() {
		soakSamples.add(latency)
	}
	return nil
}

func connectionThresholdMet(active int64, target int) bool {
	minimum := (int64(target)*999 + 999) / 1000
	return active >= minimum
}

func closeExcessConnections(requests []chan struct{}, keep, maxPerSecond int, wait func(time.Duration)) {
	for index := keep; index < len(requests); index++ {
		if requests[index] != nil {
			close(requests[index])
		}
		if (index-keep+1)%maxPerSecond == 0 && index+1 < len(requests) {
			wait(time.Second)
		}
	}
}

func connectionEstablished(connection net.Conn, reader *bufio.Reader) bool {
	if err := connection.SetReadDeadline(time.Now()); err != nil {
		return false
	}
	_, err := reader.Peek(1)
	_ = connection.SetReadDeadline(time.Time{})
	if err == nil {
		return false
	}
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		return true
	}
	return false
}

func splitAddresses(value string) []string {
	var result []string
	for _, address := range strings.Split(value, ",") {
		address = strings.TrimSpace(address)
		if address != "" {
			result = append(result, address)
		}
	}
	return result
}

func pathWithin(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func validReportPath(projectTempDir, internalName, reportPath string) bool {
	runsDir := filepath.Join(projectTempDir, "runs")
	reportDir := filepath.Dir(reportPath)
	if filepath.Dir(reportDir) != runsDir {
		return false
	}
	name := filepath.Base(reportDir)
	prefix := internalName + "-"
	if !strings.HasPrefix(name, prefix) || len(name) != len(prefix)+6 {
		return false
	}
	for _, char := range name[len(prefix):] {
		if (char < '0' || char > '9') && (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') {
			return false
		}
	}
	return true
}

func readHostSnapshot(procRoot string) (hostSnapshot, error) {
	cpuInfo, err := os.ReadFile(filepath.Join(procRoot, "cpuinfo"))
	if err != nil {
		return hostSnapshot{}, err
	}
	cpuCount := 0
	scanner := bufio.NewScanner(strings.NewReader(string(cpuInfo)))
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "processor") {
			cpuCount++
		}
	}
	if err := scanner.Err(); err != nil {
		return hostSnapshot{}, err
	}
	if cpuCount == 0 {
		return hostSnapshot{}, errors.New("host CPU count is unavailable")
	}

	memInfo, err := os.ReadFile(filepath.Join(procRoot, "meminfo"))
	if err != nil {
		return hostSnapshot{}, err
	}
	var memoryTotal, memoryAvailable uint64
	scanner = bufio.NewScanner(strings.NewReader(string(memInfo)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		value, parseErr := strconv.ParseUint(fields[1], 10, 64)
		if parseErr != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			memoryTotal = value * 1024
		case "MemAvailable:":
			memoryAvailable = value * 1024
		}
	}
	if err := scanner.Err(); err != nil {
		return hostSnapshot{}, err
	}
	if memoryTotal == 0 || memoryAvailable == 0 {
		return hostSnapshot{}, errors.New("host memory capacity is unavailable")
	}

	settings := map[string]string{
		"nf_conntrack_count":  "sys/net/netfilter/nf_conntrack_count",
		"nf_conntrack_max":    "sys/net/netfilter/nf_conntrack_max",
		"ip_local_port_range": "sys/net/ipv4/ip_local_port_range",
		"tcp_max_syn_backlog": "sys/net/ipv4/tcp_max_syn_backlog",
		"somaxconn":           "sys/net/core/somaxconn",
		"netdev_max_backlog":  "sys/net/core/netdev_max_backlog",
		"file_max":            "sys/fs/file-max",
		"nr_open":             "sys/fs/nr_open",
	}
	for name, relativePath := range settings {
		value, err := os.ReadFile(filepath.Join(procRoot, "sys", strings.TrimPrefix(relativePath, "sys/")))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				settings[name] = "unavailable in generator network namespace"
				continue
			}
			return hostSnapshot{}, fmt.Errorf("read host kernel setting %s: %w", name, err)
		}
		settings[name] = strings.TrimSpace(string(value))
	}
	return hostSnapshot{
		CPUCount:                    cpuCount,
		MemoryTotalBytes:            memoryTotal,
		MemoryAvailBytes:            memoryAvailable,
		GeneratorNetworkConnections: settings,
	}, nil
}

func readKernelSettings(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var settings map[string]string
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("decode settings: %w", err)
	}
	for _, name := range []string{
		"nf_conntrack_count", "nf_conntrack_max", "ip_local_port_range", "tcp_max_syn_backlog",
		"somaxconn", "netdev_max_backlog", "file_max", "nr_open",
	} {
		if strings.TrimSpace(settings[name]) == "" {
			return nil, fmt.Errorf("host kernel setting %s is missing", name)
		}
	}
	return settings, nil
}

func hostProcessID(procRoot string) (int, error) {
	value, err := os.Readlink(filepath.Join(procRoot, "self"))
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(filepath.Base(value))
	if err != nil || pid < 1 {
		return 0, fmt.Errorf("invalid host /proc/self link %q", value)
	}
	return pid, nil
}

func readProcessSnapshot(procRoot, cgroupRoot string, pid, goroutines int) (processSnapshot, error) {
	processDir := filepath.Join(procRoot, strconv.Itoa(pid))
	status, err := os.ReadFile(filepath.Join(processDir, "status"))
	if err != nil {
		return processSnapshot{}, err
	}
	snapshot := processSnapshot{Goroutines: goroutines}
	for _, line := range strings.Split(string(status), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, parseErr := strconv.ParseUint(fields[1], 10, 64)
		if parseErr != nil {
			continue
		}
		switch fields[0] {
		case "VmRSS:":
			snapshot.RSSBytes = value * 1024
		case "Threads:":
			snapshot.Threads = value
		}
	}
	if snapshot.RSSBytes == 0 || snapshot.Threads == 0 {
		return processSnapshot{}, errors.New("process RSS or thread count is unavailable")
	}
	limits, err := os.ReadFile(filepath.Join(processDir, "limits"))
	if err != nil {
		return processSnapshot{}, err
	}
	for _, line := range strings.Split(string(limits), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "Max open files") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return processSnapshot{}, errors.New("process open-file limits are malformed")
		}
		snapshot.SoftNoFile = fields[len(fields)-3]
		snapshot.HardNoFile = fields[len(fields)-2]
		break
	}
	if snapshot.SoftNoFile == "" || snapshot.HardNoFile == "" {
		return processSnapshot{}, errors.New("process open-file limits are unavailable")
	}
	snapshot.OpenFDs, err = countDirectoryEntries(filepath.Join(processDir, "fd"))
	if err != nil {
		return processSnapshot{}, err
	}
	stat, err := os.ReadFile(filepath.Join(processDir, "stat"))
	if err != nil {
		return processSnapshot{}, err
	}
	closeParen := strings.LastIndexByte(string(stat), ')')
	if closeParen < 0 {
		return processSnapshot{}, errors.New("process stat record is malformed")
	}
	statFields := strings.Fields(string(stat[closeParen+1:]))
	if len(statFields) <= 19 {
		return processSnapshot{}, errors.New("process start time is unavailable")
	}
	snapshot.StartTicks, err = strconv.ParseUint(statFields[19], 10, 64)
	if err != nil {
		return processSnapshot{}, fmt.Errorf("parse process start time: %w", err)
	}
	snapshot.CgroupMemory, snapshot.CgroupCPU, err = readCgroupLimits(processDir, cgroupRoot)
	if err != nil {
		return processSnapshot{}, err
	}
	return snapshot, nil
}

func countDirectoryEntries(path string) (count uint64, err error) {
	directory, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() {
		if closeErr := directory.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()
	for {
		entries, readErr := directory.ReadDir(1024)
		count += uint64(len(entries))
		if errors.Is(readErr, io.EOF) {
			return count, nil
		}
		if readErr != nil {
			return 0, readErr
		}
	}
}

func readCgroupLimits(processDir, cgroupRoot string) (string, string, error) {
	data, err := os.ReadFile(filepath.Join(processDir, "cgroup"))
	if err != nil {
		return "", "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "0::") {
			continue
		}
		relative := strings.TrimPrefix(line, "0::")
		directory := filepath.Clean(filepath.Join(cgroupRoot, strings.TrimPrefix(relative, "/")))
		if !pathWithin(cgroupRoot, directory) {
			return "", "", errors.New("process cgroup path escapes the host cgroup mount")
		}
		memory, err := os.ReadFile(filepath.Join(directory, "memory.max"))
		if err != nil {
			return "", "", err
		}
		cpu, err := os.ReadFile(filepath.Join(directory, "cpu.max"))
		if err != nil {
			return "", "", err
		}
		cpuFields := strings.Fields(string(cpu))
		if len(cpuFields) != 2 {
			return "", "", errors.New("process CPU cgroup limit is malformed")
		}
		cpuLimit := "unlimited"
		if cpuFields[0] != "max" {
			quota, quotaErr := strconv.ParseFloat(cpuFields[0], 64)
			period, periodErr := strconv.ParseFloat(cpuFields[1], 64)
			if quotaErr != nil || periodErr != nil || period <= 0 {
				return "", "", errors.New("process CPU cgroup limit is invalid")
			}
			cpuLimit = strconv.FormatFloat(quota/period, 'f', 2, 64)
		}
		return strings.TrimSpace(string(memory)), cpuLimit, nil
	}
	return "", "", errors.New("unified host cgroup v2 limits are unavailable")
}

func collectResourceSample(procRoot, cgroupRoot string, serverPID int, started time.Time) (resourceSample, error) {
	generatorPID, err := hostProcessID(procRoot)
	if err != nil {
		return resourceSample{}, err
	}
	server, err := readProcessSnapshot(procRoot, cgroupRoot, serverPID, 0)
	if err != nil {
		return resourceSample{}, fmt.Errorf("server: %w", err)
	}
	generator, err := readProcessSnapshot(procRoot, cgroupRoot, generatorPID, runtime.NumGoroutine())
	if err != nil {
		return resourceSample{}, fmt.Errorf("generator: %w", err)
	}
	now := time.Now()
	return resourceSample{At: now.UTC(), Elapsed: now.Sub(started).Seconds(), Server: server, Generator: generator}, nil
}

func checkResourceStability(samples []resourceSample, serverStart, generatorStart uint64) (bool, string) {
	if len(samples) < 2 {
		return false, "fewer than two resource samples were captured"
	}
	serverBase := samples[0].Server
	generatorBase := samples[0].Generator
	for index, sample := range samples {
		if sample.Server.StartTicks != serverStart {
			return false, "server process restarted or exited"
		}
		if sample.Generator.StartTicks != generatorStart {
			return false, "generator process restarted or exited"
		}
		if !withinTenPercent(serverBase.RSSBytes, sample.Server.RSSBytes) {
			return false, "server resident memory exceeded 10% of warm-up value"
		}
		if !withinTenPercent(serverBase.OpenFDs, sample.Server.OpenFDs) {
			return false, "server open descriptors exceeded 10% of warm-up value"
		}
		if !withinTenPercent(serverBase.Threads, sample.Server.Threads) {
			return false, "server threads exceeded 10% of warm-up value"
		}
		if !withinTenPercent(generatorBase.RSSBytes, sample.Generator.RSSBytes) {
			return false, "generator resident memory exceeded 10% of warm-up value"
		}
		if !withinTenPercent(generatorBase.OpenFDs, sample.Generator.OpenFDs) {
			return false, "generator open descriptors exceeded 10% of warm-up value"
		}
		if !withinTenPercent(generatorBase.Threads, sample.Generator.Threads) {
			return false, "generator threads exceeded 10% of warm-up value"
		}
		if !withinTenPercent(uint64(generatorBase.Goroutines), uint64(sample.Generator.Goroutines)) {
			return false, "generator goroutines exceeded 10% of warm-up value"
		}
		_ = index
	}
	if risingTrend(samples, func(sample resourceSample) uint64 { return sample.Server.RSSBytes }) {
		return false, "server resident memory has a rising trend"
	}
	if risingTrend(samples, func(sample resourceSample) uint64 { return sample.Server.OpenFDs }) {
		return false, "server open descriptors have a rising trend"
	}
	if risingTrend(samples, func(sample resourceSample) uint64 { return sample.Server.Threads }) {
		return false, "server threads have a rising trend"
	}
	if risingTrend(samples, func(sample resourceSample) uint64 { return sample.Generator.RSSBytes }) {
		return false, "generator resident memory has a rising trend"
	}
	if risingTrend(samples, func(sample resourceSample) uint64 { return sample.Generator.OpenFDs }) {
		return false, "generator open descriptors have a rising trend"
	}
	if risingTrend(samples, func(sample resourceSample) uint64 { return sample.Generator.Threads }) {
		return false, "generator threads have a rising trend"
	}
	if risingTrend(samples, func(sample resourceSample) uint64 { return uint64(sample.Generator.Goroutines) }) {
		return false, "generator goroutines have a rising trend"
	}
	return true, ""
}

func withinTenPercent(baseline, current uint64) bool {
	if baseline == 0 {
		return current == 0
	}
	difference := float64(baseline) - float64(current)
	if difference < 0 {
		difference = -difference
	}
	return difference <= float64(baseline)*0.1
}

func risingTrend(samples []resourceSample, value func(resourceSample) uint64) bool {
	if len(samples) < 3 {
		return false
	}
	// Ignore early settling and test the latter half for continued growth.
	start := len(samples) / 2
	recent := samples[start:]
	if len(recent) < 3 {
		recent = samples[len(samples)-3:]
	}
	var sumX, sumY, sumXX, sumXY float64
	for index, sample := range recent {
		x := float64(index)
		y := float64(value(sample))
		sumX += x
		sumY += y
		sumXX += x * x
		sumXY += x * y
	}
	n := float64(len(recent))
	denominator := n*sumXX - sumX*sumX
	if denominator == 0 {
		return false
	}
	slope := (n*sumXY - sumX*sumY) / denominator
	predictedIncrease := slope * float64(len(recent)-1)
	baseline := float64(value(recent[0]))
	return predictedIncrease > baseline*0.01
}

func processPeaks() (rss, openFiles uint64, goroutines int) {
	goroutines = runtime.NumGoroutine()
	if status, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(status), "\n") {
			if strings.HasPrefix(line, "VmHWM:") {
				fields := strings.Fields(line)
				if len(fields) > 1 {
					value, _ := strconv.ParseUint(fields[1], 10, 64)
					rss = value * 1024
				}
			}
		}
	}
	if files, err := os.ReadDir("/proc/self/fd"); err == nil {
		openFiles = uint64(len(files))
	}
	return rss, openFiles, goroutines
}

func writeReport(path string, value report) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil && filepath.Dir(path) != "." {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}

func fatalf(format string, arguments ...any) {
	_, _ = fmt.Fprintf(os.Stderr, format+"\n", arguments...)
	os.Exit(1)
}
