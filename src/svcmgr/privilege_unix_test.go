//go:build !windows

package svcmgr

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestAvailablePrivilegeEscalationMethods(t *testing.T) {
	order := []string{"sudo", "doas", "pkexec", "su"}
	lookPath := func(name string) (string, error) { return "/fake/" + name, nil }

	tests := []struct {
		name            string
		privilegedGroup bool
		graphical       bool
		commandSucceeds map[string]bool
		want            []string
	}{
		{
			name:            "su alone is never detected",
			commandSucceeds: map[string]bool{},
			want:            nil,
		},
		{
			name:            "sudo noninteractive permission",
			commandSucceeds: map[string]bool{"sudo -n true": true},
			want:            []string{"sudo"},
		},
		{
			name:            "sudo privileged group fallback",
			privilegedGroup: true,
			commandSucceeds: map[string]bool{},
			want:            []string{"sudo"},
		},
		{
			name:            "doas configuration permission",
			commandSucceeds: map[string]bool{"doas -C /etc/doas.conf true": true},
			want:            []string{"doas"},
		},
		{
			name:            "doas noninteractive permission",
			commandSucceeds: map[string]bool{"doas -n true": true},
			want:            []string{"doas"},
		},
		{
			name:            "pkexec requires graphical session",
			graphical:       true,
			commandSucceeds: map[string]bool{},
			want:            []string{"pkexec"},
		},
		{
			name:            "installed pkexec without graphical session is unusable",
			commandSucceeds: map[string]bool{},
			want:            nil,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			commandSucceeds := func(name string, args ...string) bool {
				key := name + " " + strings.Join(args, " ")
				return test.commandSucceeds[key]
			}
			got := availablePrivilegeEscalationMethods(order, test.privilegedGroup, test.graphical, lookPath, commandSucceeds)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("availablePrivilegeEscalationMethods() = %v, want %v", got, test.want)
			}
		})
	}

	noBinaries := availablePrivilegeEscalationMethods(order, true, true, func(string) (string, error) {
		return "", errors.New("not found")
	}, func(string, ...string) bool { return true })
	if want := []string{"sudo"}; !reflect.DeepEqual(noBinaries, want) {
		t.Fatalf("availablePrivilegeEscalationMethods() with group membership and no executables = %v, want %v", noBinaries, want)
	}
}

func TestMacOSGraphicalSessionDetection(t *testing.T) {
	for _, test := range []struct {
		name       string
		manager    string
		sshTTY     string
		wantAccess bool
	}{
		{name: "Aqua manager", manager: "Aqua\n", wantAccess: true},
		{name: "background manager", manager: "Background", wantAccess: false},
		{name: "remote terminal", manager: "Aqua", sshTTY: "/dev/pts/3", wantAccess: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := macOSGraphicalSession(test.manager, test.sshTTY); got != test.wantAccess {
				t.Fatalf("macOSGraphicalSession() = %v, want %v", got, test.wantAccess)
			}
		})
	}
}

func TestEscalationMethodOrder(t *testing.T) {
	tests := []struct {
		goos string
		want []string
	}{
		{goos: "linux", want: []string{"sudo", "doas", "pkexec"}},
		{goos: "darwin", want: []string{"sudo", "osascript"}},
		{goos: "freebsd", want: []string{"doas", "sudo"}},
		{goos: "openbsd", want: []string{"doas", "sudo"}},
		{goos: "netbsd", want: []string{"doas", "sudo"}},
		{goos: "dragonfly", want: []string{"doas", "sudo"}},
	}

	for _, test := range tests {
		t.Run(test.goos, func(t *testing.T) {
			if got := escalationMethodOrderFor(test.goos); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("escalationMethodOrderFor(%q) = %v, want %v", test.goos, got, test.want)
			}
		})
	}
}

func TestTryEscalationMethodsOrderAndFallback(t *testing.T) {
	t.Run("tries detected methods in order", func(t *testing.T) {
		var tried []string
		err := tryEscalationMethods([]string{"sudo", "doas", "pkexec"}, []string{"scourli", "--service"}, false, func(method string, _ []string) error {
			tried = append(tried, method)
			if method == "doas" {
				return nil
			}
			return errors.New("denied")
		})
		if err != nil {
			t.Fatalf("tryEscalationMethods() error = %v", err)
		}
		if want := []string{"sudo", "doas"}; !reflect.DeepEqual(tried, want) {
			t.Fatalf("tried methods = %v, want %v", tried, want)
		}
	})

	t.Run("uses su only as terminal fallback", func(t *testing.T) {
		var tried []string
		err := tryEscalationMethods([]string{"sudo", "doas"}, []string{"scourli"}, true, func(method string, _ []string) error {
			tried = append(tried, method)
			return errors.New("denied")
		})
		if err == nil {
			t.Fatal("tryEscalationMethods() unexpectedly succeeded")
		}
		if want := []string{"sudo", "doas", "su"}; !reflect.DeepEqual(tried, want) {
			t.Fatalf("tried methods = %v, want %v", tried, want)
		}
	})

	t.Run("does not use su without a terminal", func(t *testing.T) {
		var tried []string
		err := tryEscalationMethods([]string{"sudo"}, []string{"scourli"}, false, func(method string, _ []string) error {
			tried = append(tried, method)
			return errors.New("denied")
		})
		if err == nil {
			t.Fatal("tryEscalationMethods() unexpectedly succeeded")
		}
		if want := []string{"sudo"}; !reflect.DeepEqual(tried, want) {
			t.Fatalf("tried methods = %v, want %v", tried, want)
		}
	})
}
