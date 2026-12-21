//go:build integration && !windows

package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

const torOwnerHelperEnv = "SCOURLI_TOR_OWNER_HELPER_DIR"

func TestTorOwnerProcessHelper(t *testing.T) {
	root := os.Getenv(torOwnerHelperEnv)
	if root == "" {
		return
	}
	if err := runTorOwnerProcessHelper(root); err != nil {
		errPath := filepath.Join(root, "helper.err")
		_ = os.WriteFile(errPath, []byte(err.Error()), 0o600)
		t.Error(err)
		return
	}
	select {}
}

func runTorOwnerProcessHelper(root string) error {
	binary := os.Getenv("SCOURLI_TOR_BINARY")
	if binary == "" {
		return fmt.Errorf("SCOURLI_TOR_BINARY is required")
	}
	cfg := config.DefaultServerConfig()
	cfg.Server.Tor.Binary = binary
	cfg.Server.Port = 8080
	service := NewTorService(cfg)
	service.dataDir = filepath.Join(root, "data", "tor")
	service.configDir = filepath.Join(root, "config", "tor")
	if err := service.ensureTorDirs(); err != nil {
		return err
	}
	backendPort := config.GetRandomPort()
	backend, err := newTorBackend(backendPort, "127.0.0.1:8080")
	if err != nil {
		return err
	}
	defer backend.Close()
	service.backend = backend
	service.backendPort = backendPort
	torrcPath := filepath.Join(service.configDir, "torrc")
	if err := os.WriteFile(torrcPath, []byte(service.getTorConfig()), 0o600); err != nil {
		return err
	}
	output := &lockedBuffer{}
	process, err := startTorCommand(binary, torrcPath, output, filepath.Join(root, "logs", "tor.log"))
	if err != nil {
		return err
	}
	controlPortPath := filepath.Join(service.dataDir, "control_port")
	if _, err := waitControlPort(context.Background(), process, output, controlPortPath, 30*time.Second); err != nil {
		_ = stopTorProcess(process, nil, nil)
		return err
	}
	return nil
}

func TestTorProcessExitsWhenOwnerReceivesSIGKILL(t *testing.T) {
	torBinary, err := exec.LookPath("tor")
	if err != nil {
		t.Skip("Tor binary is not installed")
	}
	root := newProjectScopedTorTemp(t)
	output := &lockedBuffer{}
	helper := exec.Command(os.Args[0], "-test.run=^TestTorOwnerProcessHelper$")
	helper.Env = append(os.Environ(), torOwnerHelperEnv+"="+root, "SCOURLI_TOR_BINARY="+torBinary)
	helper.Stdout = output
	helper.Stderr = output
	if err := helper.Start(); err != nil {
		t.Fatalf("start Tor owner helper: %v", err)
	}
	var torPID int
	t.Cleanup(func() {
		if helper.Process != nil {
			_ = helper.Process.Kill()
			_ = helper.Wait()
		}
		if torPID > 0 && processExists(torPID) {
			if process, err := os.FindProcess(torPID); err == nil {
				_ = process.Kill()
			}
		}
	})

	pidPath := filepath.Join(root, "data", "tor", "tor.pid")
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(pidPath); err == nil {
			if torPID, err = strconv.Atoi(strings.TrimSpace(string(data))); err == nil && torPID > 0 {
				break
			}
		}
		if _, err := os.Stat(filepath.Join(root, "helper.err")); err == nil {
			failure, _ := os.ReadFile(filepath.Join(root, "helper.err"))
			t.Fatalf("Tor owner helper failed: %s; process output: %s", failure, output.String())
		}
		if err := helper.Process.Signal(syscall.Signal(0)); err != nil {
			t.Fatalf("Tor owner helper exited before Tor became ready: %v; process output: %s", err, output.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if torPID == 0 {
		t.Fatalf("Tor did not write its PID file before timeout; process output: %s", output.String())
	}

	if err := helper.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL Tor owner helper: %v", err)
	}
	if err := helper.Wait(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatalf("wait for SIGKILLed Tor owner: %v", err)
		}
	}

	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && processExists(torPID) {
		time.Sleep(100 * time.Millisecond)
	}
	if processExists(torPID) {
		t.Fatalf("Tor process %d remained alive after its owning server process was SIGKILLed", torPID)
	}
}

func newProjectScopedTorTemp(t *testing.T) string {
	t.Helper()
	base := filepath.Join(os.TempDir(), config.ProjectOrg)
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatalf("create project temp root: %v", err)
	}
	root, err := os.MkdirTemp(base, config.InternalName+"-")
	if err != nil {
		t.Fatalf("create project temp directory: %v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("secure project temp directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove project temp directory: %v", err)
		}
	})
	return root
}

func processExists(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return process.Signal(syscall.Signal(0)) == nil
}
