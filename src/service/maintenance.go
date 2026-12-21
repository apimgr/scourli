package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
)

// MaintenanceMode represents the current maintenance state
// Per AI.md PART 6: Maintenance Mode (NON-NEGOTIABLE)
type MaintenanceMode int

const (
	// MaintenanceModeNormal is normal operation
	MaintenanceModeNormal MaintenanceMode = iota
	// MaintenanceModeDegraded is reduced functionality (some services unavailable)
	MaintenanceModeDegraded
	// MaintenanceModeActive is full maintenance mode (read-only, limited access)
	MaintenanceModeActive
	// MaintenanceModeRecovery is recovery mode (attempting to repair)
	MaintenanceModeRecovery
	// MaintenanceModeEmergency is emergency mode (critical failure, minimal functionality)
	MaintenanceModeEmergency
)

// String returns the string representation of the maintenance mode
func (m MaintenanceMode) String() string {
	switch m {
	case MaintenanceModeNormal:
		return "normal"
	case MaintenanceModeDegraded:
		return "degraded"
	case MaintenanceModeActive:
		return "maintenance"
	case MaintenanceModeRecovery:
		return "recovery"
	case MaintenanceModeEmergency:
		return "emergency"
	default:
		return "unknown"
	}
}

// HealthStatus represents the health of a system component
type HealthStatus struct {
	Component   string    `json:"component"`
	Healthy     bool      `json:"healthy"`
	Message     string    `json:"message,omitempty"`
	LastCheck   time.Time `json:"last_check"`
	LastHealthy time.Time `json:"last_healthy,omitempty"`
	ErrorCount  int       `json:"error_count"`
}

// MaintenanceService manages maintenance mode and self-healing
// Per AI.md PART 6: Maintenance Mode (NON-NEGOTIABLE)
type MaintenanceService struct {
	config       *config.ServerConfig
	mode         int32
	mu           sync.RWMutex
	health       map[string]*HealthStatus
	ctx          context.Context
	cancel       context.CancelFunc
	running      bool
	message      string
	scheduledEnd time.Time
	callbacks    []func(MaintenanceMode)
	// done signals that the healthMonitor goroutine has exited
	done chan struct{}

	// Database connections for health checks
	serverDBCheck func(ctx context.Context) error
	usersDBCheck  func(ctx context.Context) error

	// fileWriteDir is the data directory used for the write-ability health check
	fileWriteDir string

	// Recovery functions
	recoveryFuncs map[string]func(ctx context.Context) error
}

// NewMaintenanceService creates a new maintenance service
func NewMaintenanceService(cfg *config.ServerConfig) *MaintenanceService {
	ctx, cancel := context.WithCancel(context.Background())
	return &MaintenanceService{
		config:        cfg,
		mode:          int32(MaintenanceModeNormal),
		health:        make(map[string]*HealthStatus),
		ctx:           ctx,
		cancel:        cancel,
		done:          make(chan struct{}),
		recoveryFuncs: make(map[string]func(ctx context.Context) error),
	}
}

// Start starts the maintenance service monitoring
func (m *MaintenanceService) StartMaintenanceService() error {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return nil
	}
	m.running = true
	m.mu.Unlock()

	slog.Info("Maintenance service started")

	// Initialize health status for known components
	m.initializeHealthStatus()

	// Start health monitoring goroutine
	go m.healthMonitor()

	return nil
}

// Stop stops the maintenance service
func (m *MaintenanceService) StopMaintenanceService() {
	m.mu.Lock()
	wasRunning := m.running
	m.running = false
	m.mu.Unlock()

	if !wasRunning {
		return
	}

	// Signal shutdown
	m.cancel()
	// Wait for healthMonitor goroutine to exit
	<-m.done
	slog.Info("Maintenance service stopped")
}

// initializeHealthStatus initializes health tracking for components
func (m *MaintenanceService) initializeHealthStatus() {
	m.mu.Lock()
	defer m.mu.Unlock()

	// file_write and server_db/users_db are the two critical components per PART 6
	components := []string{"server_db", "users_db", "file_write", "cache", "tor", "scheduler"}
	now := time.Now()

	for _, comp := range components {
		m.health[comp] = &HealthStatus{
			Component:   comp,
			Healthy:     true,
			LastCheck:   now,
			LastHealthy: now,
			ErrorCount:  0,
		}
	}
}

// healthMonitor continuously monitors system health using the default 30-second interval.
func (m *MaintenanceService) healthMonitor() {
	m.healthMonitorWithInterval(30 * time.Second)
}

// healthMonitorWithInterval monitors system health at a configurable interval.
// Extracted from healthMonitor to allow fast-tick testing without waiting 30 seconds.
func (m *MaintenanceService) healthMonitorWithInterval(interval time.Duration) {
	defer close(m.done)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Initial check — but only if context isn't already cancelled
	select {
	case <-m.ctx.Done():
		return
	default:
		m.performHealthChecks()
	}

	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.performHealthChecks()
			m.evaluateSystemHealth()
			m.attemptRecovery()
		}
	}
}

// performHealthChecks checks all system components
func (m *MaintenanceService) performHealthChecks() {
	ctx, cancel := context.WithTimeout(m.ctx, 10*time.Second)
	defer cancel()

	// Check server database (critical — triggers maintenance on failure)
	if m.serverDBCheck != nil {
		m.checkComponent(ctx, "server_db", m.serverDBCheck)
	}

	// Check users database (critical — triggers maintenance on failure)
	if m.usersDBCheck != nil {
		m.checkComponent(ctx, "users_db", m.usersDBCheck)
	}

	// Check file-write ability (critical — triggers maintenance on failure per PART 6)
	m.checkComponent(ctx, "file_write", func(_ context.Context) error {
		return m.checkFileWrite()
	})
}

// checkFileWrite verifies that the data directory is writable by writing a temp file
func (m *MaintenanceService) checkFileWrite() error {
	m.mu.RLock()
	dir := m.fileWriteDir
	m.mu.RUnlock()

	if dir == "" {
		dir = os.TempDir()
	}

	tmpFile := filepath.Join(dir, ".search_write_check")
	if err := os.WriteFile(tmpFile, []byte("ok"), 0600); err != nil {
		return fmt.Errorf("cannot write files in data directory: %w", err)
	}

	// Remove probe file; log but do not fail on cleanup error
	if err := os.Remove(tmpFile); err != nil {
		slog.Warn("Failed to remove write-check probe", "err", err)
	}

	return nil
}

// SetFileWriteDir sets the directory used for the write-ability health check
func (m *MaintenanceService) SetFileWriteDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fileWriteDir = dir
}

// checkComponent checks a single component and updates its health status
func (m *MaintenanceService) checkComponent(ctx context.Context, name string, check func(context.Context) error) {
	// Run the check without holding the lock — check functions may need their own
	// locks (e.g., checkFileWrite uses RLock to read fileWriteDir)
	err := check(ctx)

	// Now update the status under the lock
	m.mu.Lock()
	defer m.mu.Unlock()

	status, exists := m.health[name]
	if !exists {
		status = &HealthStatus{Component: name}
		m.health[name] = status
	}

	status.LastCheck = time.Now()

	if err != nil {
		status.Healthy = false
		status.Message = err.Error()
		status.ErrorCount++
		slog.Warn("Component unhealthy", "component", name, "err", err)
	} else {
		status.Healthy = true
		status.Message = ""
		status.LastHealthy = time.Now()
		status.ErrorCount = 0
	}
}

// evaluateSystemHealth evaluates overall system health and adjusts mode.
// Per AI.md PART 6: only two critical failures trigger maintenance — database
// connection failure and cannot-write-files. All other unhealthy components are
// logged and self-heal without changing the public-facing mode.
func (m *MaintenanceService) evaluateSystemHealth() {
	m.mu.RLock()
	var criticalUnhealthy bool
	var criticalReason string

	for name, status := range m.health {
		if !status.Healthy {
			switch name {
			case "server_db", "users_db", "file_write":
				criticalUnhealthy = true
				criticalReason = name + ": " + status.Message
			default:
				// Non-critical — log and allow self-healing; never change public mode
				slog.Info("Non-critical component unhealthy, self-healing", "component", name, "message", status.Message)
			}
		}
	}
	m.mu.RUnlock()

	currentMode := MaintenanceMode(atomic.LoadInt32(&m.mode))

	// Only a critical failure triggers MaintenanceModeEmergency; recovery clears it back to Normal
	if criticalUnhealthy {
		if currentMode != MaintenanceModeActive && currentMode != MaintenanceModeEmergency {
			m.SetMaintenanceMode(MaintenanceModeEmergency, criticalReason)
		}
		return
	}

	// All critical components are healthy; exit emergency mode if we were in it
	if currentMode == MaintenanceModeEmergency {
		m.SetMaintenanceMode(MaintenanceModeNormal, "")
	}
}

// attemptRecovery attempts to recover unhealthy components
func (m *MaintenanceService) attemptRecovery() {
	m.mu.RLock()
	unhealthyComponents := make([]string, 0)
	for name, status := range m.health {
		if !status.Healthy && status.ErrorCount >= 3 {
			unhealthyComponents = append(unhealthyComponents, name)
		}
	}
	m.mu.RUnlock()

	if len(unhealthyComponents) == 0 {
		return
	}

	// Enter recovery mode
	previousMode := MaintenanceMode(atomic.LoadInt32(&m.mode))
	if previousMode != MaintenanceModeRecovery {
		m.SetMaintenanceMode(MaintenanceModeRecovery, "Attempting automatic recovery")
	}

	ctx, cancel := context.WithTimeout(m.ctx, 60*time.Second)
	defer cancel()

	for _, comp := range unhealthyComponents {
		if recoveryFunc, exists := m.recoveryFuncs[comp]; exists {
			slog.Info("Attempting recovery", "component", comp)
			if err := recoveryFunc(ctx); err != nil {
				slog.Error("Recovery failed", "component", comp, "err", err)
			} else {
				slog.Info("Recovery successful", "component", comp)
				m.mu.Lock()
				if status, exists := m.health[comp]; exists {
					status.ErrorCount = 0
				}
				m.mu.Unlock()
			}
		}
	}

	// Re-evaluate after recovery attempts
	m.performHealthChecks()
	m.evaluateSystemHealth()
}

// SetMaintenanceMode sets the maintenance mode.
func (m *MaintenanceService) SetMaintenanceMode(maintenanceMode MaintenanceMode, message string) {
	oldMode := MaintenanceMode(atomic.SwapInt32(&m.mode, int32(maintenanceMode)))

	m.mu.Lock()
	m.message = message
	m.mu.Unlock()

	if oldMode != maintenanceMode {
		slog.Info("Maintenance mode changed", "old_mode", oldMode.String(), "new_mode", maintenanceMode.String())

		// Notify callbacks
		m.mu.RLock()
		callbacks := m.callbacks
		m.mu.RUnlock()

		for _, cb := range callbacks {
			if cb != nil {
				go cb(maintenanceMode)
			}
		}
	}
}

// GetMaintenanceMode returns the current maintenance mode.
func (m *MaintenanceService) GetMaintenanceMode() MaintenanceMode {
	return MaintenanceMode(atomic.LoadInt32(&m.mode))
}

// GetMessage returns the current maintenance message
func (m *MaintenanceService) GetMessage() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.message
}

// IsMaintenanceMaintenanceModeNormal reports whether maintenance mode is normal.
func (m *MaintenanceService) IsMaintenanceMaintenanceModeNormal() bool {
	return m.GetMaintenanceMode() == MaintenanceModeNormal
}

// IsMaintenanceMaintenanceModeDegraded reports whether maintenance mode is degraded.
func (m *MaintenanceService) IsMaintenanceMaintenanceModeDegraded() bool {
	return m.GetMaintenanceMode() == MaintenanceModeDegraded
}

// IsMaintenanceModeActive reports whether maintenance mode is active.
func (m *MaintenanceService) IsMaintenanceModeActive() bool {
	return m.GetMaintenanceMode() == MaintenanceModeActive
}

// EnableMaintenance enables maintenance mode
func (m *MaintenanceService) EnableMaintenance(message string, duration time.Duration) {
	m.SetMaintenanceMode(MaintenanceModeActive, message)

	m.mu.Lock()
	if duration > 0 {
		m.scheduledEnd = time.Now().Add(duration)
	} else {
		m.scheduledEnd = time.Time{}
	}
	m.mu.Unlock()

	// Schedule automatic exit from maintenance mode
	if duration > 0 {
		go func() {
			select {
			case <-m.ctx.Done():
				return
			case <-time.After(duration):
				if m.GetMaintenanceMode() == MaintenanceModeActive {
					m.DisableMaintenance()
				}
			}
		}()
	}
}

// DisableMaintenance disables maintenance mode
func (m *MaintenanceService) DisableMaintenance() {
	m.mu.Lock()
	m.scheduledEnd = time.Time{}
	m.mu.Unlock()

	m.SetMaintenanceMode(MaintenanceModeNormal, "")
	slog.Info("Maintenance mode disabled")
}

// GetScheduledEnd returns when maintenance is scheduled to end
func (m *MaintenanceService) GetScheduledEnd() time.Time {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.scheduledEnd
}

// RegisterCallback registers a callback for mode changes
func (m *MaintenanceService) RegisterCallback(cb func(MaintenanceMode)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.callbacks = append(m.callbacks, cb)
}

// SetDatabaseChecks sets the database check functions
func (m *MaintenanceService) SetDatabaseChecks(serverCheck, usersCheck func(ctx context.Context) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.serverDBCheck = serverCheck
	m.usersDBCheck = usersCheck
}

// RegisterRecoveryFunc registers a recovery function for a component
func (m *MaintenanceService) RegisterRecoveryFunc(component string, fn func(ctx context.Context) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recoveryFuncs[component] = fn
}

// GetHealthStatus returns the health status of all components
func (m *MaintenanceService) GetHealthStatus() map[string]*HealthStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make(map[string]*HealthStatus)
	for k, v := range m.health {
		// Return a copy
		result[k] = &HealthStatus{
			Component:   v.Component,
			Healthy:     v.Healthy,
			Message:     v.Message,
			LastCheck:   v.LastCheck,
			LastHealthy: v.LastHealthy,
			ErrorCount:  v.ErrorCount,
		}
	}
	return result
}

// GetStatus returns the full maintenance status
func (m *MaintenanceService) GetStatus() map[string]interface{} {
	maintenanceMode := m.GetMaintenanceMode()

	m.mu.RLock()
	defer m.mu.RUnlock()

	status := map[string]interface{}{
		"mode":          maintenanceMode.String(),
		"message":       m.message,
		"scheduled_end": m.scheduledEnd,
		"health":        m.health,
	}

	return status
}

// CheckDatabaseIntegrity checks database integrity and attempts repair if needed
// Per AI.md PART 6: Database corruption handling
func (m *MaintenanceService) CheckDatabaseIntegrity(db database.Reader) error {
	if db == nil {
		return fmt.Errorf("database read store unavailable")
	}
	ctx, cancel := context.WithTimeout(m.ctx, 120*time.Second)
	defer cancel()

	// Run SQLite integrity check
	rows, err := database.QueryContext(ctx, db, 120*time.Second, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("failed to run integrity check: %w", err)
	}
	var issues []string
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			return errors.Join(fmt.Errorf("failed to scan integrity result: %w", err), rows.Close())
		}
		if result != "ok" {
			issues = append(issues, result)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("failed to read integrity results: %w", err)
	}

	if len(issues) > 0 {
		slog.Warn("Database integrity issues found", "issues", issues)
		return fmt.Errorf("database integrity issues: %v", issues)
	}

	return nil
}

// GracefulDegradation provides fallback behavior when services are unavailable
// Per AI.md PART 6: Graceful degradation
type GracefulDegradation struct {
	mu               sync.RWMutex
	degradedFeatures map[string]bool
	fallbacks        map[string]func() interface{}
}

// NewGracefulDegradation creates a new graceful degradation handler
func NewGracefulDegradation() *GracefulDegradation {
	return &GracefulDegradation{
		degradedFeatures: make(map[string]bool),
		fallbacks:        make(map[string]func() interface{}),
	}
}

// MarkDegraded marks a feature as degraded
func (g *GracefulDegradation) MarkDegraded(feature string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.degradedFeatures[feature] = true
	slog.Info("Feature marked as degraded", "feature", feature)
}

// MarkHealthy marks a feature as healthy
func (g *GracefulDegradation) MarkHealthy(feature string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.degradedFeatures, feature)
	slog.Info("Feature marked as healthy", "feature", feature)
}

// IsFeatureDegraded reports whether a feature is degraded.
func (g *GracefulDegradation) IsFeatureDegraded(feature string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.degradedFeatures[feature]
}

// RegisterFallback registers a fallback function for a feature
func (g *GracefulDegradation) RegisterFallback(feature string, fallback func() interface{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fallbacks[feature] = fallback
}

// GetFallback returns the fallback value for a degraded feature
func (g *GracefulDegradation) GetFallback(feature string) interface{} {
	g.mu.RLock()
	fallback, exists := g.fallbacks[feature]
	g.mu.RUnlock()

	if exists {
		return fallback()
	}
	return nil
}

// Execute executes a function with graceful degradation
func (g *GracefulDegradation) Execute(feature string, fn func() (interface{}, error)) (interface{}, error) {
	if g.IsFeatureDegraded(feature) {
		if fallback := g.GetFallback(feature); fallback != nil {
			return fallback, nil
		}
		return nil, fmt.Errorf("feature %s is degraded and no fallback available", feature)
	}

	result, err := fn()
	if err != nil {
		// Mark as degraded after failure
		g.MarkDegraded(feature)
		if fallback := g.GetFallback(feature); fallback != nil {
			return fallback, nil
		}
		return nil, err
	}

	return result, nil
}

// GetDegradedFeatures returns a list of currently degraded features
func (g *GracefulDegradation) GetDegradedFeatures() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()

	features := make([]string, 0, len(g.degradedFeatures))
	for f := range g.degradedFeatures {
		features = append(features, f)
	}
	return features
}
