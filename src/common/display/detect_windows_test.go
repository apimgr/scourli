//go:build windows

package display

import (
	"errors"
	"testing"
)

func TestWindowsServiceStateUsesServiceManagerResult(t *testing.T) {
	if !windowsServiceState(true, nil) {
		t.Fatal("service manager positive result must identify a service")
	}
	if windowsServiceState(false, nil) {
		t.Fatal("interactive process must not be identified as a service")
	}
	if windowsServiceState(true, errors.New("service query failed")) {
		t.Fatal("failed service query must not identify a service")
	}
}
