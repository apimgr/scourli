// Package version provides build info and version strings
// Per AI.md PART 7: Common Go Modules - version/version.go
package version

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// APIVersion is the current API version string. All API routes use this.
// Never hardcode "v1" directly in code — always reference APIVersion or APIPrefix.
const APIVersion = "v1"

// APIPrefix is the versioned API base path (e.g., "/api/{api_version}").
const APIPrefix = "/api/" + APIVersion

// IsValidAPIVersion reports whether value is a safe numbered API version segment.
func IsValidAPIVersion(value string) bool {
	if !strings.HasPrefix(value, "v") {
		return false
	}
	number := strings.TrimPrefix(value, "v")
	parsed, err := strconv.Atoi(number)
	return err == nil && parsed > 0 && strconv.Itoa(parsed) == number
}

// NormalizeAPIVersion returns a safe configured version or the supported default.
func NormalizeAPIVersion(value string) string {
	value = strings.TrimSpace(value)
	if IsValidAPIVersion(value) {
		return value
	}
	return APIVersion
}

// Label constants for the FullVersionString() output format — used in tests to avoid hardcoded strings.
const (
	LabelVersion   = "Version:"
	LabelCommit    = "Commit:"
	LabelBuildDate = "Build Date:"
	LabelBuilt     = "Built:"
	LabelBranch    = "Branch:"
	LabelGoVersion = "Go Version:"
	LabelGo        = "Go:"
	LabelOSArch    = "OS/Arch:"
	LabelCompiler  = "Compiler:"
)

// Build-time variables - set via ldflags
var (
	// Version is the semantic version (e.g., "1.0.0")
	Version = "dev"

	// CommitID is the git commit hash
	CommitID = "unknown"

	// BuildDate is derived from BuildEpoch in init(); "N/A" when BuildEpoch is unset
	BuildDate = "N/A"

	// BuildEpoch is the Unix build timestamp (seconds, UTC) set via -ldflags; "0" when unset
	BuildEpoch = "0"

	// Branch is the git branch name
	Branch = "unknown"

	// GoVersion is set at build time
	GoVersion = runtime.Version()
)

// buildEpoch parses the embedded BuildEpoch ldflag; 0 when unset or invalid.
func buildEpoch() int64 {
	n, err := strconv.ParseInt(BuildEpoch, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// init derives BuildDate (RFC 3339 UTC) from the embedded BuildEpoch.
func init() {
	if n := buildEpoch(); n > 0 {
		BuildDate = time.Unix(n, 0).UTC().Format("2006-01-02T15:04:05Z")
	}
}

// HealthBuildDate returns an RFC 3339 UTC build date for the mandatory health
// response field. If the build epoch was not embedded, use the executable's
// timestamp; the current time is the last-resort valid value for unusual
// environments where the executable cannot be statted.
func HealthBuildDate() string {
	if parsed, err := time.Parse(time.RFC3339, BuildDate); err == nil {
		return parsed.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")
	}
	if executable, err := os.Executable(); err == nil {
		if info, err := os.Stat(executable); err == nil {
			return info.ModTime().UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")
		}
	}
	return time.Now().UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")
}

// VersionInfo contains all version information
type VersionInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildDate string `json:"build_date"`
	Branch    string `json:"branch"`
	GoVersion string `json:"go_version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Compiler  string `json:"compiler"`
}

// Get returns the current version info
func GetVersionInfo() VersionInfo {
	return VersionInfo{
		Version:   Version,
		Commit:    CommitID,
		BuildDate: BuildDate,
		Branch:    Branch,
		GoVersion: GoVersion,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Compiler:  runtime.Compiler,
	}
}

// String returns a formatted version string
func (i VersionInfo) String() string {
	return fmt.Sprintf("%s (%s/%s)", i.Version, i.OS, i.Arch)
}

// Full returns a detailed version string
func (i VersionInfo) FullVersionString() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s    %s\n", LabelVersion, i.Version)
	fmt.Fprintf(&sb, "%s     %s\n", LabelCommit, i.Commit)
	fmt.Fprintf(&sb, "%s %s\n", LabelBuildDate, i.BuildDate)
	fmt.Fprintf(&sb, "%s     %s\n", LabelBranch, i.Branch)
	fmt.Fprintf(&sb, "%s %s\n", LabelGoVersion, i.GoVersion)
	fmt.Fprintf(&sb, "%s    %s/%s\n", LabelOSArch, i.OS, i.Arch)
	fmt.Fprintf(&sb, "%s   %s", LabelCompiler, i.Compiler)
	return sb.String()
}

// Short returns just the version number
func (i VersionInfo) ShortVersionString() string {
	return i.Version
}

// UserAgent returns a User-Agent string for HTTP clients
func (i VersionInfo) UserAgent(binaryName string) string {
	return fmt.Sprintf("%s/%s", binaryName, i.Version)
}

// ServerUserAgent returns the canonical User-Agent for outbound server requests.
func ServerUserAgent() string {
	return GetVersionInfo().UserAgent("scourli")
}

// GetShort returns just the version string
func GetShort() string {
	return Version
}

// GetCommitShort returns the first 7 characters of the commit hash
func GetCommitShort() string {
	if len(CommitID) >= 7 {
		return CommitID[:7]
	}
	return CommitID
}

// IsDev returns true if this is a development build
func IsDev() bool {
	return Version == "dev" || Version == "" || strings.HasSuffix(Version, "-dev")
}
