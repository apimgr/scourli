package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/search/engine"
	"github.com/cretz/bine/control"
	"golang.org/x/net/proxy"
)

// findTorBinary finds the Tor binary using config, PATH, or common locations
// Per AI.md PART 31: Tor binary discovery priority:
// 1) Config setting (explicit path)
// 2) PATH search (exec.LookPath)
// 3) Common locations (/usr/bin/tor, /usr/local/bin/tor, etc.)
func findTorBinary(configPath string) string {
	// 1) Config setting takes priority
	if configPath != "" {
		if _, err := os.Stat(configPath); err == nil {
			return configPath
		}
		slog.Info("Tor configured binary not found", "path", configPath)
	}

	// 2) Search PATH
	if path, err := lookPath("tor"); err == nil {
		return path
	}

	// 3) Common locations per AI.md PART 31
	commonLocations := []string{
		"/usr/bin/tor",
		"/usr/local/bin/tor",
		// macOS MacPorts
		"/opt/local/bin/tor",
		// macOS Homebrew (Apple Silicon)
		"/opt/homebrew/bin/tor",
		// macOS Homebrew (Intel)
		"/usr/local/opt/tor/bin/tor",
		// Ubuntu Snap
		"/snap/bin/tor",
	}

	for _, loc := range commonLocations {
		if _, err := statFile(loc); err == nil {
			return loc
		}
	}

	// Not found
	return ""
}

// lookPath searches for an executable in PATH
// Wrapper for exec.LookPath to enable testing
var lookPath = func(file string) (string, error) {
	return exec.LookPath(file)
}

// statFile checks file existence in common binary locations
// Wrapper for os.Stat to enable testing
var statFile = os.Stat

var onionAddressPattern = regexp.MustCompile(`^[a-z2-7]{56}\.onion$`)

// TorService manages an app-owned Tor process with bine's control protocol.
// per AI.md PART 31: TOR HIDDEN SERVICE (NON-NEGOTIABLE)
// Server binary fully owns and controls the Tor process lifecycle.
type TorService struct {
	config    *config.ServerConfig
	process   *torProcess
	ctrl      *control.Conn
	eventCtrl *control.Conn
	events    chan control.Event
	eventDone chan error
	// .onion address (without .onion suffix)
	serviceID     string
	dialer        proxy.ContextDialer
	running       bool
	onionAddr     string
	mu            sync.RWMutex
	statusQueryMu sync.Mutex
	startupWG     sync.WaitGroup
	ctx           context.Context
	cancel        context.CancelFunc
	dataDir       string
	configDir     string
	// Dedicated PROXY-protocol loopback listener the hidden service targets
	backend *torBackend
	// Runtime-allocated port the backend listener binds; never the clearnet port
	backendPort  int
	backendReady chan<- int
	// Last startup failure, surfaced as status "error:{message}"
	lastError         string
	starting          atomic.Bool
	addressLogged     atomic.Bool
	eventFailed       atomic.Bool
	recoveryExhausted atomic.Bool
	restartRequested  atomic.Bool
	monitorStarted    atomic.Bool
}

// NewTorService creates a new Tor service manager
func NewTorService(cfg *config.ServerConfig) *TorService {
	ctx, cancel := context.WithCancel(context.Background())
	requireTor := cfg != nil && cfg.Server.Tor.UseNetwork
	engine.SetTorOutboundDialer(nil, requireTor)
	if cfg != nil {
		// Detection is synchronous so health reports "starting" immediately
		// instead of racing the asynchronous Tor bootstrap and reporting
		// "disabled" for an installed Tor binary.
		cfg.Server.Tor.Enabled = findTorBinary(cfg.Server.Tor.Binary) != ""
	}
	return &TorService{
		config:    cfg,
		ctx:       ctx,
		cancel:    cancel,
		dataDir:   filepath.Join(config.GetDataDir(), "tor"),
		configDir: filepath.Join(config.GetConfigDir(), "tor"),
	}
}

// Available reports whether a Tor binary can be discovered using the configured
// path, PATH, or the standard installation locations.
func (t *TorService) IsTorServiceAvailable() bool {
	return t != nil && t.config != nil && findTorBinary(t.config.Server.Tor.Binary) != ""
}

// ensureTorDirs creates all required Tor directories with proper permissions
// Per AI.md PART 31: Server binary owns all Tor files
func (t *TorService) ensureTorDirs() error {
	dirs := []string{
		// {data_dir}/tor/
		t.dataDir,
		// {data_dir}/tor/site/ for hidden service keys
		filepath.Join(t.dataDir, "site"),
		// {data_dir}/tor/vanity/ for vanity candidate key directories
		filepath.Join(t.dataDir, "vanity"),
		// {config_dir}/tor/ for torrc
		t.configDir,
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
		if err := enforceTorPrivate(dir, 0o700); err != nil {
			return fmt.Errorf("secure tor dir %s: %w", dir, err)
		}
	}

	return nil
}

func enforceTorPrivate(path string, mode os.FileMode) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != mode {
		if err := os.Chmod(path, mode); err != nil {
			if !errors.Is(err, fs.ErrPermission) || info.Mode().Perm()&0o077 != 0 {
				return fmt.Errorf("chmod: %w", err)
			}
		}
	}
	if info.IsDir() {
		probe, err := os.CreateTemp(path, ".probe-*")
		if err != nil {
			return fmt.Errorf("directory is not writable: %w", err)
		}
		name := probe.Name()
		if err := probe.Close(); err != nil {
			return errors.Join(err, os.Remove(name))
		}
		return os.Remove(name)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("file is not usable: %w", err)
	}
	return f.Close()
}

// getTorConfig generates torrc content per AI.md PART 31.
// The hidden service is DECLARED IN torrc (HiddenServiceDir + HiddenServicePort),
// never created with ADD_ONION, so the keys stay on disk in Tor's own format and
// HiddenServiceExportCircuitID can be enabled. torrc is derived state: it is
// regenerated on every startup from TorConfig plus the current backend port.
//
// PORT DETECTION: All ports use runtime detection via "auto" - never saved/hardcoded
// - SocksPort: Controlled via torrc (auto or 0)
// - ControlPort: TCP 127.0.0.1:auto, discovered from Tor's control_port file
//
// NEVER uses default Tor ports (9050, 9051) - runtime auto ports only
func (t *TorService) getTorConfig() string {
	cfg := &t.config.Server.Tor

	// All OSes use localhost TCP auto port per AI.md PART 31:
	// the server discovers the runtime port from Tor's control_port file.
	// "Never hardcode a control port — let Tor choose a free localhost port at runtime"
	// NEVER use default port 9051 — runtime detection only
	controlConfig := "ControlPort 127.0.0.1:auto"

	// SocksPort per AI.md PART 31:
	// - "SocksPort 127.0.0.1:auto" if outbound enabled (UseNetwork)
	// - "SocksPort 0" if outbound disabled (hidden service only)
	var socksConfig string
	if cfg.UseNetwork {
		// Enable SOCKS for outbound — bound to loopback, runtime port, never 9050
		socksConfig = "SocksPort 127.0.0.1:auto\nSocksPolicy accept 127.0.0.1\nSocksPolicy reject *"
	} else {
		// Disabled - hidden service only
		socksConfig = "SocksPort 0"
	}

	// SafeLogging
	safeLogging := "1"
	if !cfg.SafeLogging {
		safeLogging = "0"
	}

	// Bandwidth settings with defaults
	bandwidthRate := cfg.BandwidthRate
	if bandwidthRate == "" {
		bandwidthRate = "1 MB"
	}
	bandwidthBurst := cfg.BandwidthBurst
	if bandwidthBurst == "" {
		bandwidthBurst = "2 MB"
	}
	maxCircuits := cfg.MaxCircuits
	if maxCircuits <= 0 {
		maxCircuits = 32
	}
	circuitTimeout := cfg.CircuitTimeout
	if circuitTimeout <= 0 {
		circuitTimeout = 60
	}
	maxStreams := cfg.MaxStreamsPerCircuit
	if maxStreams <= 0 {
		maxStreams = 100
	}
	introPoints := cfg.NumIntroPoints
	if introPoints <= 0 {
		introPoints = 3
	}
	closeOnLimit := 0
	if cfg.CloseCircuitOnStreamLimit {
		closeOnLimit = 1
	}

	// Monthly bandwidth accounting (if not "unlimited")
	var accountingConfig string
	if cfg.MaxMonthlyBandwidth != "" && cfg.MaxMonthlyBandwidth != "unlimited" {
		accountingConfig = fmt.Sprintf(`
# Monthly bandwidth limit
AccountingStart month 1 00:00
AccountingMax %s`, cfg.MaxMonthlyBandwidth)
	}

	// Hidden service declaration per AI.md PART 31. The service targets the
	// dedicated PROXY-protocol backend listener — NEVER the clearnet port — and
	// exports the rendezvous circuit ID in HAProxy PROXY v1 format.
	virtualPort := cfg.VirtualPort
	if virtualPort == 0 {
		virtualPort = 80
	}
	hiddenService := fmt.Sprintf(`HiddenServiceDir %s
HiddenServiceVersion 3
HiddenServiceNumIntroductionPoints %d
HiddenServiceMaxStreams %d
HiddenServiceMaxStreamsCloseCircuit %d
HiddenServicePort %d 127.0.0.1:%d
HiddenServiceExportCircuitID haproxy`,
		filepath.Join(t.dataDir, "site"), introPoints, maxStreams, closeOnLimit, virtualPort, t.backendPort)

	pidFile := fmt.Sprintf("PidFile %s", filepath.Join(t.dataDir, "tor.pid"))

	return fmt.Sprintf(`# ============================================================
# Tor Configuration - Generated by server binary
# Per AI.md PART 31: TOR HIDDEN SERVICE
# ============================================================

# SOCKS port for outbound connections (0 = disabled, auto = runtime port)
# NEVER uses default port 9050 - runtime detection only
%s

# Control connection per AI.md PART 31:
# - All OSes: TCP on 127.0.0.1:auto (localhost only, never hardcoded)
# NEVER uses default ports 9050/9051
%s

DataDirectory %s
ControlPortWriteToFile %s
CookieAuthentication 1
DisableNetwork 1
__OwningControllerProcess %d

# Security Hardening
SafeLogging %s
MaxCircuitDirtiness 600
MaxClientCircuitsPending %d
LearnCircuitBuildTimeout 0
CircuitBuildTimeout %d

# Bandwidth limits per second
BandwidthRate %s
BandwidthBurst %s
%s

# Disable unused features - not a relay or exit
ExitRelay 0
ExitPolicy reject *:*
ORPort 0
DirPort 0
PublishServerDescriptor 0

# Process id file per AI.md PART 31 storage layout
%s

# Hidden service (declared in torrc, never ADD_ONION) per AI.md PART 31
%s

# Guard-discovery-attack defense (vanguards-lite) per AI.md PART 31 - built into
# Tor >= 0.4.7; keep enabled, never disable
VanguardsLiteEnabled 1

# Never trade anonymity for speed — full three-hop circuits always
HiddenServiceSingleHopMode 0

# Faster startup
FetchDirInfoEarly 1
FetchDirInfoExtraEarly 1

# Reduce memory usage
DisableDebuggerAttachment 1
	`, socksConfig, controlConfig,
		filepath.Join(t.dataDir), filepath.Join(t.dataDir, "control_port"), os.Getpid(), safeLogging,
		maxCircuits, circuitTimeout, bandwidthRate, bandwidthBurst, accountingConfig, pidFile, hiddenService)
}

// readOnionHostname waits for Tor to publish {data_dir}/tor/site/hostname and
// returns the address without the .onion suffix. Tor creates the file during
// startup, so a short bounded poll covers the gap between process start and the
// key material landing on disk.
func (t *TorService) readOnionHostname(ctx context.Context) (string, error) {
	hostPath := filepath.Join(t.dataDir, "site", "hostname")
	remaining := 30 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		remaining = time.Until(deadline)
	}
	if remaining <= 0 {
		return "", fmt.Errorf("tor bootstrap deadline expired before hostname publication")
	}
	deadline := time.NewTimer(remaining)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		data, err := os.ReadFile(hostPath)
		if err == nil {
			host := strings.TrimSpace(string(data))
			if onionAddressPattern.MatchString(host) {
				return strings.TrimSuffix(host, ".onion"), nil
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("hostname file %s was not published before bootstrap deadline: %w", hostPath, ctx.Err())
		case <-t.ctx.Done():
			return "", t.ctx.Err()
		case <-deadline.C:
			return "", fmt.Errorf("hostname file %s was not published within the remaining bootstrap budget", hostPath)
		case <-ticker.C:
		}
	}
}

func (t *TorService) bootstrapTor(ctx context.Context) error {
	events := make(chan control.Event, 32)
	if t.eventCtrl == nil {
		return fmt.Errorf("tor event control connection is unavailable")
	}
	if err := t.eventCtrl.AddEventListener(events, control.EventCodeStatusClient, control.EventCodeHSDesc); err != nil {
		return fmt.Errorf("subscribe to Tor startup events: %w", err)
	}
	t.events = events
	t.eventDone = make(chan error, 1)
	t.eventFailed.Store(false)
	go func() {
		err := t.eventCtrl.HandleEvents(t.ctx)
		t.eventFailed.Store(true)
		t.eventDone <- err
	}()
	if err := t.ctrl.SetConf(control.NewKeyVal("DisableNetwork", "0")); err != nil {
		return fmt.Errorf("enable Tor network: %w", err)
	}
	if info, err := t.ctrl.GetInfo("status/bootstrap-phase"); err == nil && len(info) > 0 && strings.Contains(info[0].Val, "PROGRESS=100") {
		return nil
	}
	slowTimer := time.NewTimer(30 * time.Second)
	defer slowTimer.Stop()
	connectingLogged := false
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("tor bootstrap timeout: %w", ctx.Err())
		case err := <-t.eventDone:
			return fmt.Errorf("tor control event stream stopped: %w", err)
		case <-slowTimer.C:
			if !connectingLogged {
				slog.Info("Tor: connecting")
				connectingLogged = true
			}
		case event := <-events:
			status, ok := event.(*control.StatusEvent)
			if !ok || status.Type != control.EventCodeStatusClient || status.Action != "BOOTSTRAP" {
				continue
			}
			if status.Severity == "WARN" || status.Severity == "ERR" {
				slog.Debug("Tor bootstrap warning", "reason", status.Arguments["REASON"])
				continue
			}
			if status.Arguments["PROGRESS"] == "100" {
				return nil
			}
		}
	}
}

type contextSOCKSDialer struct{ proxy.Dialer }

func (d contextSOCKSDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	type result struct {
		conn net.Conn
		err  error
	}
	resultCh := make(chan result, 1)
	go func() {
		conn, err := d.Dial(network, address)
		select {
		case resultCh <- result{conn: conn, err: err}:
		case <-ctx.Done():
			if conn != nil {
				_ = conn.Close()
			}
		}
	}()
	select {
	case result := <-resultCh:
		return result.conn, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t *TorService) newSOCKSDialer() (proxy.ContextDialer, error) {
	values, err := t.ctrl.GetInfo("net/listeners/socks")
	if err != nil {
		return nil, fmt.Errorf("read Tor SOCKS listener: %w", err)
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("tor did not report a SOCKS listener")
	}
	addresses := make([]string, 0, len(values))
	for _, value := range values {
		addresses = append(addresses, value.Val)
	}
	address, err := firstLoopbackSOCKSListener(addresses)
	if err != nil {
		return nil, err
	}
	dialer, err := proxy.SOCKS5("tcp", address, nil, nil)
	if err != nil {
		return nil, err
	}
	return contextSOCKSDialer{Dialer: dialer}, nil
}

func firstLoopbackSOCKSListener(addresses []string) (string, error) {
	if len(addresses) == 0 {
		return "", fmt.Errorf("tor did not report a SOCKS listener")
	}
	first := ""
	for _, rawAddress := range addresses {
		address := strings.TrimSpace(rawAddress)
		if strings.HasPrefix(address, "unix:") {
			return "", fmt.Errorf("tor SOCKS listener must use loopback TCP")
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return "", fmt.Errorf("invalid Tor SOCKS listener")
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("tor SOCKS listener is not loopback")
		}
		if first == "" {
			first = address
		}
	}
	return first, nil
}

// StartTorService starts the app-owned Tor process and its hidden service.
// Per AI.md PART 31: "Auto-enabled if tor binary is installed - no enable flag needed".
// A failure is recorded so status can report error:{message} per PART 31.
func (t *TorService) StartTorService() error {
	t.startupWG.Add(1)
	defer t.startupWG.Done()
	t.starting.Store(true)
	defer t.starting.Store(false)
	err := t.startTorProcess()
	t.mu.Lock()
	if err != nil {
		t.lastError = err.Error()
		if t.backend != nil {
			if closeErr := t.backend.Close(); closeErr != nil {
				slog.Warn("failed to close Tor backend after startup failure", "error", closeErr)
			}
			t.backend = nil
			t.backendPort = 0
		}
		t.dialer = nil
		engine.SetTorOutboundDialer(nil, t.config != nil && t.config.Server.Tor.UseNetwork)
	}
	t.mu.Unlock()
	if err != nil {
		slog.Warn("Tor startup failed; clearnet service remains available", "err", err)
	}
	return err
}

// StartTorServiceAsync starts Tor and reports the backend port as soon as it
// is bound, while network bootstrap continues in the background.
func (t *TorService) StartTorServiceAsync() (<-chan int, <-chan error) {
	backendReady := make(chan int, 1)
	done := make(chan error, 1)
	finished := make(chan struct{})
	t.mu.Lock()
	t.backendReady = backendReady
	t.mu.Unlock()
	go t.logAddressWhenAvailable(finished)
	go func() {
		done <- t.StartTorService()
		close(finished)
		t.mu.Lock()
		t.backendReady = nil
		t.mu.Unlock()
	}()
	return backendReady, done
}

// startTorProcess performs the actual startup sequence.
func (t *TorService) startTorProcess() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.running {
		return nil
	}

	torConfig := &t.config.Server.Tor
	engine.SetTorOutboundDialer(nil, torConfig.UseNetwork)

	// Per AI.md PART 31: Find Tor binary first - auto-enable if found
	torBinary := findTorBinary(torConfig.Binary)
	if torBinary == "" {
		// Per AI.md PART 31: "NOT FOUND: Log INFO, disable Tor features, continue without Tor"
		slog.Info("Tor binary not found, hidden service disabled")
		// Not an error - Tor is optional
		return nil
	}

	torConfig.Enabled = true
	slog.Info("Tor binary found", "path", torBinary)

	// Create directories with proper permissions
	if err := t.ensureTorDirs(); err != nil {
		return fmt.Errorf("failed to create tor directories: %w", err)
	}

	// Per AI.md PART 31: the hidden service targets a DEDICATED backend listener
	// on a runtime-allocated loopback port that speaks PROXY protocol, never the
	// clearnet port. The port is allocated only once the Tor binary is found.
	if t.backend == nil {
		port := config.GetRandomPort()
		backend, err := newTorBackend(port, fmt.Sprintf("127.0.0.1:%d", t.config.Server.Port))
		if err != nil {
			return err
		}
		t.backend = backend
		t.backendPort = port
		if t.backendReady != nil {
			select {
			case t.backendReady <- port:
			default:
			}
		}
	}

	torrcPath := filepath.Join(t.configDir, "torrc")

	// Per AI.md PART 31: regenerate torrc every startup — it is derived state
	// from TorConfig plus the current backend port, never hand-edited state.
	if err := os.WriteFile(torrcPath, []byte(t.getTorConfig()), 0o600); err != nil {
		return fmt.Errorf("failed to write torrc: %w", err)
	}
	if err := enforceTorPrivate(torrcPath, 0o600); err != nil {
		return fmt.Errorf("secure torrc: %w", err)
	}
	slog.Info("Tor wrote torrc", "path", torrcPath)

	// Start Tor directly; bine is used only for its authenticated control protocol.
	controlPortPath := filepath.Join(t.dataDir, "control_port")
	startupTimeout := time.Duration(torConfig.StartupTimeout) * time.Second
	if startupTimeout <= 0 {
		startupTimeout = 60 * time.Second
	}
	session, err := authenticateTorProcessWithRetry(t.dataDir, func() (*torProcess, *lockedBuffer, string, error) {
		if err := os.Remove(controlPortPath); err != nil && !os.IsNotExist(err) {
			return nil, nil, "", fmt.Errorf("remove stale Tor control port file: %w", err)
		}
		output := &lockedBuffer{}
		process, err := startTorCommand(torBinary, torrcPath, output, filepath.Join(config.GetLogDir(), "tor.log"))
		if err != nil {
			return nil, nil, "", fmt.Errorf("start tor process: %w", err)
		}
		t.process = process
		controlAddress, waitErr := waitControlPort(t.ctx, process, output, controlPortPath, startupTimeout)
		if waitErr != nil {
			_ = stopTorProcess(process, nil, nil)
			t.process = nil
			return nil, nil, "", fmt.Errorf("%w (torrc %s)", waitErr, torrcPath)
		}
		return process, output, controlAddress, nil
	}, func(address string) (*control.Conn, error) {
		return dialControl(t.ctx, address)
	})
	if err != nil {
		t.process = nil
		t.ctrl = nil
		t.eventCtrl = nil
		return err
	}
	process := session.process
	t.process, t.ctrl, t.eventCtrl = session.process, session.ctrl, session.eventCtrl

	// Wait for Tor to bootstrap after subscribing to its control events.
	bootstrapTimeout := time.Duration(torConfig.BootstrapTimeout) * time.Second
	if bootstrapTimeout <= 0 {
		bootstrapTimeout = 3 * time.Minute
	}
	bootstrapCtx, cancelBootstrap := context.WithTimeout(t.ctx, bootstrapTimeout)
	defer cancelBootstrap()
	if err := t.bootstrapTor(bootstrapCtx); err != nil {
		t.cleanupFailedTorProcess(process)
		return fmt.Errorf("failed to connect to tor network (timeout %v): %w", bootstrapTimeout, err)
	}

	// The hidden service is declared in torrc, so Tor itself writes the keys and
	// the hostname file into {data_dir}/tor/site/. Read the published address
	// back from disk rather than from an ADD_ONION response.
	serviceID, err := t.readOnionHostname(bootstrapCtx)
	if err != nil {
		t.cleanupFailedTorProcess(process)
		return fmt.Errorf("failed to read hidden service hostname: %w", err)
	}
	t.waitForDescriptorUpload(serviceID)

	for path, mode := range map[string]os.FileMode{
		torrcPath:                                                 0o600,
		filepath.Join(t.dataDir, "control_port"):                  0o600,
		filepath.Join(t.dataDir, "tor.pid"):                       0o600,
		filepath.Join(t.dataDir, "site", "hs_ed25519_secret_key"): 0o600,
		filepath.Join(t.dataDir, "site", "hs_ed25519_public_key"): 0o600,
		filepath.Join(t.dataDir, "site", "hostname"):              0o600,
		filepath.Join(config.GetLogDir(), "tor.log"):              0o600,
	} {
		if err := enforceTorPrivate(path, mode); err != nil {
			t.cleanupFailedTorProcess(process)
			return fmt.Errorf("secure Tor file %s: %w", path, err)
		}
	}
	t.serviceID = serviceID
	t.onionAddr = serviceID + ".onion"
	t.running = true
	t.lastError = ""

	// Initialize outbound dialer if enabled
	if torConfig.UseNetwork {
		dialer, err := t.newSOCKSDialer()
		if err != nil {
			engine.SetTorOutboundDialer(nil, true)
			slog.Warn("Tor outbound dialer failed", "err", err)
		} else {
			t.dialer = dialer
			engine.SetTorOutboundDialer(dialer, true)
		}
	} else {
		engine.SetTorOutboundDialer(nil, false)
	}

	// Synchronous restarts log immediately; the asynchronous server startup
	// gives its banner five seconds to show an already-published address.
	if t.backendReady == nil {
		t.logAddressOnce(t.onionAddr)
	}

	// A single monitor loop survives process restarts and follows the current
	// control connection, avoiding duplicate supervisors after recovery.
	if t.monitorStarted.CompareAndSwap(false, true) {
		go t.monitorTor()
	}

	return nil
}

func (t *TorService) cleanupFailedTorProcess(process *torProcess) {
	if err := stopTorProcess(process, t.ctrl, t.eventCtrl); err != nil {
		slog.Warn("failed to stop Tor process after startup failure", "error", err)
	}
	t.ctrl = nil
	t.eventCtrl = nil
	t.events = nil
	t.eventDone = nil
	t.eventFailed.Store(false)
	t.process = nil
}

func (t *TorService) waitForDescriptorUpload(address string) {
	if !waitForDescriptorUploadEvents(t.ctx, t.events, t.eventDone, address, 60*time.Second, func(reason string) {
		slog.Warn("Tor hidden service descriptor upload failed", "reason", reason)
	}) {
		slog.Warn("Tor hidden service descriptor upload is still pending", "onion_address", address+".onion")
	}
}

// Stop stops the Tor hidden service
func (t *TorService) StopTorService() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.running {
		return nil
	}

	if t.process != nil {
		if err := stopTorProcess(t.process, t.ctrl, t.eventCtrl); err != nil {
			slog.Warn("Tor error closing process", "err", err)
		}
		t.process = nil
	}
	if t.ctrl != nil {
		t.ctrl = nil
	}
	t.eventCtrl = nil
	t.events = nil
	t.eventDone = nil

	if t.backend != nil {
		if err := t.backend.Close(); err != nil {
			slog.Warn("Tor error closing backend listener", "err", err)
		}
		t.backend = nil
		t.backendPort = 0
	}

	t.dialer = nil
	engine.SetTorOutboundDialer(nil, t.config != nil && t.config.Server.Tor.UseNetwork)
	t.running = false
	t.onionAddr = ""
	t.serviceID = ""
	slog.Info("Tor service stopped")
	return nil
}

// CircuitID returns the tor:{circuit_id} token for a request whose RemoteAddr is
// remoteAddr, or "" when the request did not arrive over the hidden service.
// Per AI.md PART 31 the token is opaque — it is never an IP and never
// deanonymizing — and is what logs, audit trails, and rate limiting key on.
func (t *TorService) CircuitID(remoteAddr string) string {
	t.mu.RLock()
	backend := t.backend
	t.mu.RUnlock()

	if backend == nil {
		return ""
	}
	return backend.CircuitID(remoteAddr)
}

// BackendPort returns the loopback port the dedicated PROXY-protocol listener is
// bound to, or 0 when Tor is not running.
func (t *TorService) BackendPort() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.backendPort
}

// Restart stops and starts Tor (used for config changes, recovery)
func (t *TorService) RestartTorService() error {
	t.recoveryExhausted.Store(false)
	return t.restartTorService()
}

// RequestRestart starts service recovery in the manager's lifecycle context
// and returns immediately so scheduled work does not wait for Tor bootstrap.
func (t *TorService) RequestRestart() bool {
	if t == nil || t.ctx == nil || t.ctx.Err() != nil || !t.restartRequested.CompareAndSwap(false, true) {
		return false
	}
	go func() {
		defer t.restartRequested.Store(false)
		if t.ctx.Err() != nil {
			return
		}
		if err := t.RestartTorService(); err != nil && t.ctx.Err() == nil {
			slog.Error("scheduled Tor recovery failed", "err", err)
		}
	}()
	return true
}

func (t *TorService) restartTorService() error {
	if err := t.StopTorService(); err != nil {
		return err
	}
	return t.StartTorService()
}

// RecoveryExhausted reports whether runtime-loss recovery used all of its
// bounded attempts. The scheduled health task must not restart Tor afterward.
func (t *TorService) RecoveryExhausted() bool {
	return t != nil && t.recoveryExhausted.Load()
}

func (t *TorService) recoverRuntimeLoss(trigger string) {
	if t.recoveryExhausted.Load() {
		return
	}
	if retryTorRuntimeLoss(t.ctx, waitForTorRetry, func() error {
		return t.restartTorService()
	}, func(attempt int, err error) {
		slog.Warn("Tor runtime recovery attempt failed", "trigger", trigger, "attempt", attempt, "err", err)
	}) {
		return
	}
	if t.ctx.Err() == nil {
		t.recoveryExhausted.Store(true)
		slog.Error("Tor remains unavailable after three runtime recovery attempts", "trigger", trigger)
	}
}

// IsRunning returns whether Tor is running
func (t *TorService) IsRunning() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.running
}

// IsStarting reports whether Tor is currently bootstrapping.
func (t *TorService) IsStarting() bool { return t != nil && t.starting.Load() }

// GetOnionAddress returns the .onion address
func (t *TorService) GetOnionAddress() string {
	if t.IsStarting() {
		return t.readOnionAddressFromDisk()
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.onionAddr
}

func (t *TorService) logAddressWhenAvailable(finished <-chan struct{}) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if address := t.readOnionAddressFromDisk(); address != "" {
			t.logAddressAfterBannerWindow(address)
			return
		}
		select {
		case <-finished:
			if address := t.readOnionAddressFromDisk(); address != "" {
				t.logAddressAfterBannerWindow(address)
			}
			return
		case <-t.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (t *TorService) logAddressAfterBannerWindow(address string) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
		t.logAddressOnce(address)
	case <-t.ctx.Done():
	}
}

// MarkAddressDisplayed prevents a later startup log when the banner showed it.
func (t *TorService) MarkAddressDisplayed() {
	t.addressLogged.Store(true)
}

func (t *TorService) logAddressOnce(address string) {
	if address != "" && t.addressLogged.CompareAndSwap(false, true) {
		slog.Info("Tor hidden service address available", "onion_address", address)
	}
}

func (t *TorService) readOnionAddressFromDisk() string {
	data, err := os.ReadFile(filepath.Join(t.dataDir, "site", "hostname"))
	if err != nil {
		return ""
	}
	address := strings.TrimSpace(string(data))
	if !onionAddressPattern.MatchString(address) {
		return ""
	}
	return address
}

// GetHTTPClient returns an HTTP client, optionally routed through Tor
// Per AI.md PART 31: useTor: true = route through Tor, false = direct
func (t *TorService) GetHTTPClient(useTor bool) *http.Client {
	if !useTor {
		return commonhttputil.RetryingClient(&http.Client{Timeout: 30 * time.Second})
	}
	t.mu.RLock()
	dialer := t.dialer
	t.mu.RUnlock()

	if dialer == nil {
		return commonhttputil.RetryingClient(&http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, fmt.Errorf("tor outbound routing is enabled but unavailable")
			}},
		})
	}

	// Route through Tor network
	return commonhttputil.RetryingClient(&http.Client{
		// Tor is slower
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			DialContext: dialer.DialContext,
		},
	})
}

// OutboundEnabled returns true if Tor outbound connections are available
func (t *TorService) OutboundEnabled() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.dialer != nil
}

// RegenerateAddress discards the current hidden service identity and lets Tor
// mint a new one. Per AI.md PART 31 this is destructive and irreversible: the
// old .onion address can never be recovered once its keys are deleted.
func (t *TorService) RegenerateAddress() (string, error) {
	t.mu.RLock()
	running := t.running
	t.mu.RUnlock()

	if !running {
		return "", fmt.Errorf("tor service is not running")
	}

	if err := t.StopTorService(); err != nil {
		return "", fmt.Errorf("stop tor: %w", err)
	}

	// Removing the whole site directory forces Tor to generate a fresh keypair
	// and hostname on the next start.
	if err := os.RemoveAll(filepath.Join(t.dataDir, "site")); err != nil {
		return "", fmt.Errorf("remove hidden service keys: %w", err)
	}
	t.addressLogged.Store(false)

	if err := t.StartTorService(); err != nil {
		return "", fmt.Errorf("start tor with new keys: %w", err)
	}

	addr := t.GetOnionAddress()
	slog.Info("Tor new hidden service address", "onion_address", addr)
	return addr, nil
}

// monitorTor monitors the Tor process and restarts if it crashes
func (t *TorService) monitorTor() {
	t.monitorTorWithInterval(30 * time.Second)
}

// monitorTorWithInterval is the testable form of monitorTor — accepts a configurable ticker interval.
func (t *TorService) monitorTorWithInterval(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-t.ctx.Done():
			return
		case <-ticker.C:
			t.mu.RLock()
			running := t.running
			controlConn := t.ctrl
			t.mu.RUnlock()

			if !running || controlConn == nil {
				continue
			}
			t.mu.RLock()
			eventDone := t.eventDone
			t.mu.RUnlock()
			if eventDone != nil || t.eventFailed.Load() {
				select {
				case eventErr := <-eventDone:
					slog.Warn("Tor control event stream lost, restarting", "err", eventErr)
					t.recoverRuntimeLoss("control event stream loss")
					continue
				default:
					if t.eventFailed.Load() {
						slog.Warn("Tor control event stream lost, restarting")
						t.recoverRuntimeLoss("control event stream loss")
						continue
					}
				}
			}

			// Check if Tor is still responsive via control connection
			if _, err := controlConn.GetInfo("version"); err != nil {
				slog.Warn("Tor process unresponsive, restarting", "err", err)
				t.recoverRuntimeLoss("control connection loss")
			}
		}
	}
}

// GetTorStatus returns detailed Tor status information
func (t *TorService) GetTorStatus() map[string]interface{} {
	t.mu.RLock()
	defer t.mu.RUnlock()

	status := map[string]interface{}{
		"enabled":       t.config.Server.Tor.Enabled,
		"running":       t.running,
		"onion_address": t.onionAddr,
		// Per AI.md PART 31 healthz exposes the address as features.tor.hostname
		"hostname":     t.onionAddr,
		"backend_port": t.backendPort,
	}

	if t.running && t.ctrl != nil {
		// Get Tor version
		if version, err := t.ctrl.GetInfo("version"); err == nil {
			status["version"] = version
		}

		// Get circuit status
		if circuits, err := t.ctrl.GetInfo("circuit-status"); err == nil {
			status["circuits"] = circuits
		}

		// Per AI.md PART 31: status is "healthy" or "error:{short message}"
		status["status"] = "healthy"
		status["outbound_enabled"] = t.dialer != nil
	} else if t.lastError != "" {
		status["status"] = "error:" + t.lastError
	} else {
		status["status"] = ""
	}

	return status
}

// Shutdown gracefully shuts down the Tor service
func (t *TorService) Shutdown() {
	if t.IsStarting() {
		t.cancel()
		t.startupWG.Wait()
		return
	}
	if err := t.StopTorService(); err != nil {
		slog.Warn("failed to stop Tor service", "error", err)
	}
	t.cancel()
}

// ExportKeys exports the current Tor hidden service keys
// Per AI.md PART 31: Key import/export for external vanity addresses
func (t *TorService) ExportKeys() ([]byte, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()

	if !t.running {
		return nil, fmt.Errorf("tor service is not running")
	}

	keyPath := filepath.Join(t.dataDir, "site", "hs_ed25519_secret_key")
	data, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read keys: %w", err)
	}

	return data, nil
}

// ImportKeys imports external Tor hidden service keys
// Per AI.md PART 31: Key import/export for external vanity addresses
func (t *TorService) ImportKeys(privateKey []byte) (string, error) {
	if len(privateKey) == 0 {
		return "", fmt.Errorf("private key is empty")
	}

	// Normalize whatever the operator supplied (Tor's own secret key file, a raw
	// expanded key, or a seed) into the three on-disk files Tor expects, then
	// reuse the same swap path a vanity candidate takes.
	expanded, pub, address, err := parseTorKeyMaterial(privateKey)
	if err != nil {
		return "", fmt.Errorf("import keys: %w", err)
	}

	staging := filepath.Join(t.dataDir, "vanity", ".import")
	if err := os.RemoveAll(staging); err != nil {
		return "", fmt.Errorf("remove previous Tor key staging directory: %w", err)
	}
	if err := writeTorKeyDir(staging, expanded, pub, address); err != nil {
		return "", err
	}
	defer func() {
		if err := os.RemoveAll(staging); err != nil {
			slog.Warn("failed to remove Tor key staging directory", "error", err)
		}
	}()

	applied, err := t.applyKeyDir(staging, address)
	if err != nil {
		return "", err
	}

	slog.Info("Tor imported external keys", "onion_address", applied)
	return applied, nil
}
