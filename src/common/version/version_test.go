package version

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGet(t *testing.T) {
	info := GetVersionInfo()
	if info.Version == "" {
		t.Error("Version should not be empty")
	}
	if info.OS != runtime.GOOS {
		t.Errorf("OS = %q, want %q", info.OS, runtime.GOOS)
	}
	if info.Arch != runtime.GOARCH {
		t.Errorf("Arch = %q, want %q", info.Arch, runtime.GOARCH)
	}
	if info.GoVersion == "" {
		t.Error("GoVersion should not be empty")
	}
}

func TestHealthBuildDateFormat(t *testing.T) {
	date := HealthBuildDate()
	parsed, err := time.Parse(time.RFC3339, date)
	if err != nil {
		t.Fatalf("HealthBuildDate() = %q: %v", date, err)
	}
	if parsed.Location() != time.UTC || parsed.Nanosecond() != 0 || parsed.Format("2006-01-02T15:04:05Z") != date {
		t.Fatalf("HealthBuildDate() = %q, want UTC whole-second RFC3339", date)
	}
}

func TestInfoString(t *testing.T) {
	info := GetVersionInfo()
	s := info.String()
	if s == "" {
		t.Error("String() should not be empty")
	}
	if !strings.Contains(s, info.Version) {
		t.Error("String() should contain version")
	}
}

func TestInfoFull(t *testing.T) {
	info := GetVersionInfo()
	full := info.FullVersionString()
	if full == "" {
		t.Error("FullVersionString() should not be empty")
	}
	if !strings.Contains(full, "Version:") {
		t.Error("FullVersionString() should contain 'Version:'")
	}
	if !strings.Contains(full, "Commit:") {
		t.Error("FullVersionString() should contain 'Commit:'")
	}
	if !strings.Contains(full, "Build Date:") {
		t.Error("FullVersionString() should contain 'Build Date:'")
	}
}

func TestInfoShort(t *testing.T) {
	info := GetVersionInfo()
	s := info.ShortVersionString()
	if s != info.Version {
		t.Errorf("ShortVersionString() = %q, want %q", s, info.Version)
	}
}

func TestInfoUserAgent(t *testing.T) {
	info := GetVersionInfo()
	ua := info.UserAgent("scourli")
	if !strings.HasPrefix(ua, "scourli/") {
		t.Errorf("UserAgent() = %q, should start with 'scourli/'", ua)
	}
}

func TestServerUserAgent(t *testing.T) {
	want := "scourli/" + Version
	if got := ServerUserAgent(); got != want {
		t.Errorf("ServerUserAgent() = %q, want %q", got, want)
	}
}

func TestGetShort(t *testing.T) {
	s := GetShort()
	if s != Version {
		t.Errorf("GetShort() = %q, want %q", s, Version)
	}
}

func TestGetCommitShort(t *testing.T) {
	// Save original
	orig := CommitID
	defer func() { CommitID = orig }()

	tests := []struct {
		name   string
		commit string
		want   string
	}{
		{
			name:   "long commit hash",
			commit: "abc1234567890",
			want:   "abc1234",
		},
		{
			name:   "exactly 7 characters",
			commit: "abc1234",
			want:   "abc1234",
		},
		{
			name:   "short commit less than 7 chars",
			commit: "abc",
			want:   "abc",
		},
		{
			name:   "empty commit",
			commit: "",
			want:   "",
		},
		{
			name:   "6 characters",
			commit: "abc123",
			want:   "abc123",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			CommitID = tt.commit
			got := GetCommitShort()
			if got != tt.want {
				t.Errorf("GetCommitShort() with commit %q = %q, want %q", tt.commit, got, tt.want)
			}
		})
	}
}

func TestIsDev(t *testing.T) {
	// Save original
	orig := Version
	defer func() { Version = orig }()

	tests := []struct {
		version string
		want    bool
	}{
		{"dev", true},
		{"", true},
		{"1.0.0-dev", true},
		{"1.0.0", false},
		{"v1.0.0", false},
	}

	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			Version = tt.version
			got := IsDev()
			if got != tt.want {
				t.Errorf("IsDev() with version %q = %v, want %v", tt.version, got, tt.want)
			}
		})
	}
}

func TestAPIVersionValidationAndNormalization(t *testing.T) {
	for _, value := range []string{"v1", "v2", "v10"} {
		if !IsValidAPIVersion(value) {
			t.Errorf("IsValidAPIVersion(%q) = false, want true", value)
		}
		if got := NormalizeAPIVersion(value); got != value {
			t.Errorf("NormalizeAPIVersion(%q) = %q, want input", value, got)
		}
	}
	for _, value := range []string{"", "v0", "v01", "v2/extra", "../v2"} {
		if IsValidAPIVersion(value) {
			t.Errorf("IsValidAPIVersion(%q) = true, want false", value)
		}
		if got := NormalizeAPIVersion(value); got != APIVersion {
			t.Errorf("NormalizeAPIVersion(%q) = %q, want %q", value, got, APIVersion)
		}
	}
}
