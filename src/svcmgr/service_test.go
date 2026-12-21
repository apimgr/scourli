package svcmgr

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/apimgr/scourli/src/config"
)

func TestNewServiceManager(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	if sm == nil {
		t.Fatal("NewServiceManager() returned nil")
	}
	if sm.config != cfg {
		t.Error("Config not set correctly")
	}
}

func TestNewServiceManagerNilConfig(t *testing.T) {
	sm := NewServiceManager(nil)
	if sm == nil {
		t.Fatal("NewServiceManager(nil) returned nil")
	}
}

func TestServiceManagerRenderTemplate(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	tmpl := "Hello, {{.Name}}!"
	data := map[string]string{"Name": "World"}

	result, err := sm.renderTemplate(tmpl, data)
	if err != nil {
		t.Fatalf("renderTemplate() error = %v", err)
	}
	if result != "Hello, World!" {
		t.Errorf("renderTemplate() = %q, want %q", result, "Hello, World!")
	}
}

func TestServiceManagerRenderTemplateError(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	tmpl := "Hello, {{.Name"
	data := map[string]string{"Name": "World"}

	_, err := sm.renderTemplate(tmpl, data)
	if err == nil {
		t.Error("renderTemplate() should fail with invalid template")
	}
}

func TestGetServiceStatus(t *testing.T) {
	status := GetServiceStatus()
	if status == "" {
		t.Error("GetServiceStatus() returned empty string")
	}
	// Should contain "Service status:"
	if !contains(status, "Service status:") {
		t.Errorf("GetServiceStatus() = %q, should contain 'Service status:'", status)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsHelper(s, substr))
}

func containsHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// Maintenance tests

func TestServiceManagerRenderTemplateWithMap(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	tmpl := "User: {{.User}}, Binary: {{.Binary}}"
	data := map[string]string{
		"User":   "scourli",
		"Binary": "/usr/local/bin/scourli",
	}

	result, err := sm.renderTemplate(tmpl, data)
	if err != nil {
		t.Fatalf("renderTemplate() error = %v", err)
	}

	expected := "User: scourli, Binary: /usr/local/bin/scourli"
	if result != expected {
		t.Errorf("renderTemplate() = %q, want %q", result, expected)
	}
}

func TestServiceManagerStartStopRestart(t *testing.T) {
	// These operations require root and actual service management
	// We just test they don't panic when called
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// Start should fail without privileges
	err := sm.StartAllServices()
	if err == nil && os.Geteuid() != 0 {
		t.Log("Start() succeeded unexpectedly")
	}

	// Stop should fail without privileges
	err = sm.StopAllServices()
	if err == nil && os.Geteuid() != 0 {
		t.Log("Stop() succeeded unexpectedly")
	}

	// Restart should fail without privileges
	err = sm.RestartAllServices()
	if err == nil && os.Geteuid() != 0 {
		t.Log("Restart() succeeded unexpectedly")
	}
}

func TestServiceManagerEnableDisable(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// These require root
	err := sm.Enable()
	// Expected to fail without root
	_ = err

	err = sm.Disable()
	// Expected to fail without root
	_ = err
}

func TestServiceManagerReload(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// Reload requires root
	err := sm.Reload()
	// Expected to fail without root
	_ = err
}

func TestRunCommandError(t *testing.T) {
	err := runCommand("nonexistent_command_12345", "arg1", "arg2")
	if err == nil {
		t.Error("runCommand() should fail for non-existent command")
	}
}

func TestShellCommandQuotesArgumentsForSafeCopying(t *testing.T) {
	got := shellCommand("systemctl", "start", "service name", "operator's unit")
	want := `'systemctl' 'start' 'service name' 'operator'"'"'s unit'`
	if got != want {
		t.Fatalf("shellCommand() = %q, want %q", got, want)
	}
}

func TestAppendToFileNewFile(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "append-test-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	filePath := filepath.Join(tempDir, "newfile.txt")
	content := "test content\n"

	err = appendToFile(filePath, content)
	if err != nil {
		t.Fatalf("appendToFile() error = %v", err)
	}

	// Verify content
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatalf("Failed to read file: %v", err)
	}

	if string(data) != content {
		t.Errorf("File content = %q, want %q", string(data), content)
	}
}

func TestAppendToFileExistingFile(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "append-test-")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	filePath := filepath.Join(tempDir, "existing.txt")
	os.WriteFile(filePath, []byte("existing\n"), 0644)

	err = appendToFile(filePath, "appended\n")
	if err != nil {
		t.Fatalf("appendToFile() error = %v", err)
	}

	data, _ := os.ReadFile(filePath)
	expected := "existing\nappended\n"
	if string(data) != expected {
		t.Errorf("File content = %q, want %q", string(data), expected)
	}
}

func TestServiceManagerInstall(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// Install requires root and will fail, but should not panic
	err := sm.Install()
	// Expected to fail without root privileges
	_ = err
}

func TestServiceManagerUninstall(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// Uninstall will fail without privileges
	err := sm.Uninstall()
	_ = err
}

func TestServiceManagerStatus(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	status, err := sm.Status()
	// Should return inactive or error (no service installed)
	if err == nil {
		// Should be inactive since service isn't installed
		if status != "inactive" && status != "unknown" && status != "active" {
			t.Logf("Status = %q", status)
		}
	}
}

// Test maintenance service health check scenarios

func TestAppendToFileError(t *testing.T) {
	err := appendToFile("/nonexistent/dir/file.txt", "content")
	if err == nil {
		t.Error("appendToFile should fail for non-existent directory")
	}
}

// Test renderTemplate with execution error
func TestServiceManagerRenderTemplateExecuteError(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// Template with missing field should cause execution error
	tmpl := "Hello, {{.MissingField}}!"
	data := struct{ Name string }{"World"}

	_, err := sm.renderTemplate(tmpl, data)
	if err == nil {
		t.Error("renderTemplate should fail when field is missing")
	}
}

// Test createServiceDirectories
func TestServiceManagerCreateServiceDirectories(t *testing.T) {
	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	// This should create directories (may fail due to permissions)
	err := sm.createServiceDirectories()
	_ = err
}

// Test maintenance service with auto-exit maintenance mode cancelled

func TestRunCommandSuccess(t *testing.T) {
	// Run a simple command that should succeed
	err := runCommand("true")
	if err != nil {
		t.Errorf("runCommand(true) error = %v", err)
	}
}

// Test health status initialization

func TestInstallUserServiceNonLinux(t *testing.T) {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		t.Skip("Test covers the unsupported-platform error branch only")
	}

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	err := sm.InstallUserService()
	if err == nil {
		t.Error("InstallUserService() on unsupported OS should return error, got nil")
	}
}

// TestCreateServiceDirectoriesMkdirFails covers the error-return branch in
// createServiceDirectories by injecting a mkdirAll failure.
func TestCreateServiceDirectoriesMkdirFails(t *testing.T) {
	orig := mkdirAll
	mkdirAll = func(_ string, _ os.FileMode) error {
		return fmt.Errorf("injected mkdir failure")
	}
	defer func() { mkdirAll = orig }()

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	if err := sm.createServiceDirectories(); err == nil {
		t.Error("createServiceDirectories() should fail when mkdirAll fails")
	}
}

// TestCreateServiceDirectoriesSecureDirFails covers the error-return branch
// in the secure-subdirectory loop inside createServiceDirectories.
func TestCreateServiceDirectoriesSecureDirFails(t *testing.T) {
	orig := mkdirAll
	callCount := 0
	mkdirAll = func(_ string, _ os.FileMode) error {
		callCount++
		// Let the first 4 standard-dir calls succeed; fail on the 5th (first security subdir).
		if callCount >= 5 {
			return fmt.Errorf("injected secure-dir failure")
		}
		return nil
	}
	defer func() { mkdirAll = orig }()

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)

	if err := sm.createServiceDirectories(); err == nil {
		t.Error("createServiceDirectories() should fail when secure mkdirAll fails")
	}
}

// TestCreateServiceDirectoriesSecureDirMode verifies that security-sensitive
// subdirectories are created with permission 0700 per AI.md PART 23.
func TestCreateServiceDirectoriesSecureDirMode(t *testing.T) {
	orig := mkdirAll
	recorded := map[string]os.FileMode{}
	mkdirAll = func(path string, perm os.FileMode) error {
		recorded[filepath.Base(path)] = perm
		return nil
	}
	defer func() { mkdirAll = orig }()

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)
	_ = sm.createServiceDirectories()

	for _, secureDir := range []string{"security", "ssl", "tor"} {
		perm, ok := recorded[secureDir]
		if !ok {
			t.Errorf("mkdirAll not called for %q", secureDir)
			continue
		}
		if perm != 0700 {
			t.Errorf("secure dir %q mode = %04o, want 0700", secureDir, perm)
		}
	}
}

// TestCreateServiceDirectoriesChownFails covers the non-fatal error bodies when
// chown fails for both standard and secure directories.
func TestCreateServiceDirectoriesChownFails(t *testing.T) {
	origMkdir := mkdirAll
	origRunCmd := runCmd
	mkdirAll = func(_ string, _ os.FileMode) error { return nil }
	runCmd = func(_ string, _ ...string) error {
		return fmt.Errorf("injected chown failure")
	}
	defer func() {
		mkdirAll = origMkdir
		runCmd = origRunCmd
	}()

	cfg := config.DefaultServerConfig()
	sm := NewServiceManager(cfg)
	// Chown happens only after the system account has been created.
	if err := sm.createServiceDirectories(); err != nil {
		t.Errorf("createServiceDirectories() returned unexpected error: %v", err)
	}
	sm.chownServiceDirectories()
}

// Test RegisterCallback with nil (should handle gracefully)
