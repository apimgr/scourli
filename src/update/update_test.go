package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/config"
)

// newTestManager returns a Manager wired to temporary directories so tests
// never touch the real binary or backup directory
func newTestManager(t *testing.T, version string) *Manager {
	t.Helper()
	dir := t.TempDir()
	binaryPath := filepath.Join(dir, "bin", config.ProjectName)
	if err := os.MkdirAll(filepath.Dir(binaryPath), 0755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(binaryPath, []byte("current binary"), 0755); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	return &Manager{
		currentVersion: version,
		binaryPath:     binaryPath,
		tempDir:        filepath.Join(dir, "tmp"),
		dataDir:        filepath.Join(dir, "data"),
	}
}

func TestWriteStagedFileDoesNotFollowPredictableTempSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require Windows developer mode or elevation")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "scourli.new.version")
	target := filepath.Join(dir, "outside")
	if err := os.WriteFile(target, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := writeStagedFile(path, []byte("1.2.3\n")); err != nil {
		t.Fatalf("writeStagedFile(): %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "unchanged" {
		t.Fatalf("symlink target = %q, %v; want unchanged", got, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "1.2.3\n" {
		t.Fatalf("staged file = %q, %v; want version selector", got, err)
	}
}

func TestConsumeUpdateAttemptMarker(t *testing.T) {
	name := updateAttemptEnvironmentName()
	t.Setenv(name, "1.2.3")
	if !ConsumeUpdateAttemptMarker("1.2.3") {
		t.Fatal("matching update attempt marker was not consumed")
	}
	if got := os.Getenv(name); got != "" {
		t.Fatalf("consumed marker remains set to %q", got)
	}

	t.Setenv(name, "1.2.4")
	if ConsumeUpdateAttemptMarker("1.2.3") {
		t.Fatal("mismatched update attempt marker was accepted")
	}
	if got := os.Getenv(name); got != "1.2.4" {
		t.Fatalf("ignored marker changed to %q", got)
	}
}

func TestPendingUpdateRequiresReadinessAndFinalizes(t *testing.T) {
	manager := newTestManager(t, "1.0.0")
	config.SetLogDirOverride(filepath.Join(t.TempDir(), "logs"))
	t.Cleanup(func() { config.SetLogDirOverride("") })
	pending, err := manager.preparePendingUpdate("1.1.0", false)
	if err != nil {
		t.Fatalf("preparePendingUpdate(): %v", err)
	}
	if pending.PreviousVersion != "1.0.0" || pending.AttemptedVersion != "1.1.0" {
		t.Fatalf("pending update versions = (%q, %q)", pending.PreviousVersion, pending.AttemptedVersion)
	}
	if info, err := os.Stat(pendingRecordPath(manager.binaryPath)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("pending record mode/stat = %v, %v; want existing mode 0600", info, err)
	}
	if err := os.WriteFile(manager.binaryPath, []byte("candidate binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	manager.currentVersion = "1.1.0"
	t.Setenv(updateAttemptEnvironmentName(), "1.1.0")
	result, err := manager.RecoverPendingUpdate()
	if err != nil || !result.Attempt {
		t.Fatalf("RecoverPendingUpdate() = %#v, %v; want matching attempt", result, err)
	}
	if err := manager.MarkUpdateReady("1.1.0"); err != nil {
		t.Fatal(err)
	}
	result, err = manager.RecoverPendingUpdate()
	if err != nil || !result.Installed {
		t.Fatalf("RecoverPendingUpdate() after ready = %#v, %v; want finalized update", result, err)
	}
	for _, path := range []string{pendingRecordPath(manager.binaryPath), previousBinaryPath(manager.binaryPath)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("finalized state %s still exists: %v", path, err)
		}
	}
}

func TestPendingUpdateRollsBackWithoutReadyMarker(t *testing.T) {
	manager := newTestManager(t, "1.0.0")
	config.SetLogDirOverride(filepath.Join(t.TempDir(), "logs"))
	defer config.SetLogDirOverride("")
	if _, err := manager.preparePendingUpdate("1.1.0", false); err != nil {
		t.Fatalf("preparePendingUpdate(): %v", err)
	}
	if err := os.WriteFile(manager.binaryPath, []byte("candidate binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	manager.currentVersion = "1.1.0"
	result, err := manager.RecoverPendingUpdate()
	if err != nil || result.FailureStage != "readiness" {
		t.Fatalf("RecoverPendingUpdate() = %#v, %v; want readiness rollback", result, err)
	}
	contents, err := os.ReadFile(manager.binaryPath)
	if err != nil || string(contents) != "current binary" {
		t.Fatalf("restored binary = %q, %v; want original bytes", contents, err)
	}
}

func TestPendingUpdateRejectsMismatchedReadyMarker(t *testing.T) {
	manager := newTestManager(t, "1.0.0")
	config.SetLogDirOverride(filepath.Join(t.TempDir(), "logs"))
	t.Cleanup(func() { config.SetLogDirOverride("") })
	if _, err := manager.preparePendingUpdate("1.1.0", false); err != nil {
		t.Fatalf("preparePendingUpdate(): %v", err)
	}
	if err := os.WriteFile(manager.binaryPath, []byte("candidate binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	manager.currentVersion = "1.1.0"
	readyPath := updateMarkerPath(manager.dataDir, "1.1.0", ".ready")
	if err := os.MkdirAll(filepath.Dir(readyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readyPath, []byte("1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := manager.RecoverPendingUpdate()
	if err != nil || result.FailureStage != "readiness" {
		t.Fatalf("RecoverPendingUpdate() = %#v, %v; want rollback for mismatched ready marker", result, err)
	}
	contents, err := os.ReadFile(manager.binaryPath)
	if err != nil || string(contents) != "current binary" {
		t.Fatalf("restored binary = %q, %v; want original bytes", contents, err)
	}
}

func TestStageUpdateRefusesWhilePendingUpdateExists(t *testing.T) {
	manager := newTestManager(t, "1.0.0")
	if _, err := manager.preparePendingUpdate("1.1.0", false); err != nil {
		t.Fatalf("preparePendingUpdate(): %v", err)
	}
	err := manager.StageUpdate(filepath.Join(manager.dataDir, "download"), "asset", "", "1.2.0", time.Now())
	if err == nil || !strings.Contains(err.Error(), "another update is pending") {
		t.Fatalf("StageUpdate() error = %v, want pending-update refusal", err)
	}
}

func TestStageUpdateVerifiesAndStoresRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("scheduled staged updates are not supported on Windows services")
	}
	payload := []byte("verified update binary")
	digest := sha256.Sum256(payload)
	checksum := hex.EncodeToString(digest[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/checksums" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, "%s scourli-linux-amd64\n", checksum)
	}))
	defer server.Close()

	m := newTestManager(t, "1.0.0")
	downloadPath := filepath.Join(t.TempDir(), "update-linux-amd64")
	if err := os.WriteFile(downloadPath, payload, 0600); err != nil {
		t.Fatal(err)
	}
	published := time.Date(2026, time.November, 22, 0, 0, 0, 0, time.UTC)
	if err := m.StageUpdate(downloadPath, "scourli-linux-amd64", server.URL+"/checksums", "1.1.0", published); err != nil {
		t.Fatalf("StageUpdate() error = %v", err)
	}

	updateDir := filepath.Join(m.dataDir, "update")
	staged, err := os.ReadFile(filepath.Join(updateDir, "scourli.new"))
	if err != nil {
		t.Fatalf("ReadFile(staged binary) error = %v", err)
	}
	if string(staged) != string(payload) {
		t.Fatalf("staged binary = %q, want %q", staged, payload)
	}
	gotChecksum, err := os.ReadFile(filepath.Join(updateDir, "scourli.sha256"))
	if err != nil {
		t.Fatalf("ReadFile(staged checksum) error = %v", err)
	}
	if strings.TrimSpace(string(gotChecksum)) != checksum {
		t.Fatalf("staged checksum = %q, want %q", gotChecksum, checksum)
	}
	selector, err := os.ReadFile(filepath.Join(updateDir, "scourli.new.version"))
	if err != nil {
		t.Fatalf("ReadFile(staged version selector) error = %v", err)
	}
	if string(selector) != "1.1.0\n" {
		t.Fatalf("staged version selector = %q, want %q", selector, "1.1.0\n")
	}
	selectorInfo, err := os.Stat(filepath.Join(updateDir, "scourli.new.version"))
	if err != nil {
		t.Fatal(err)
	}
	if selectorInfo.Mode().Perm() != 0o600 {
		t.Fatalf("staged selector mode = %04o, want 0600", selectorInfo.Mode().Perm())
	}
}

func TestDiscardStagedUpdatePreservesRecoveryMarkers(t *testing.T) {
	manager := newTestManager(t, "1.0.0")
	updateDir := filepath.Join(manager.dataDir, "update")
	if err := os.MkdirAll(updateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"scourli.new", "scourli.sha256", "scourli.new.version", "1.1.0.ready", "1.1.0.attempt"} {
		if err := os.WriteFile(filepath.Join(updateDir, name), []byte("staged"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.DiscardStagedUpdate(); err != nil {
		t.Fatalf("DiscardStagedUpdate(): %v", err)
	}
	for _, name := range []string{"scourli.new", "scourli.sha256", "scourli.new.version"} {
		if _, err := os.Stat(filepath.Join(updateDir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("staged file %s stat error = %v, want not-exist", name, err)
		}
	}
	for _, name := range []string{"1.1.0.ready", "1.1.0.attempt"} {
		if _, err := os.Stat(filepath.Join(updateDir, name)); err != nil {
			t.Errorf("recovery marker %s was removed: %v", name, err)
		}
	}
}

type stagedChecksumTransport func(*http.Request) (*http.Response, error)

func (transport stagedChecksumTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestVerifyStagedBinaryIgnoresWritableStagedChecksum(t *testing.T) {
	releasedBinary := []byte("official release binary")
	releasedDigest := sha256.Sum256(releasedBinary)
	tamperedBinary := []byte("tampered staged binary")
	tamperedDigest := sha256.Sum256(tamperedBinary)
	dir := t.TempDir()
	stagedPath := filepath.Join(dir, "scourli.new")
	if err := os.WriteFile(stagedPath, tamperedBinary, 0600); err != nil {
		t.Fatal(err)
	}
	// This file is writable by the service user and deliberately matches the
	// tampered bytes. Root verification must never consult it.
	if err := os.WriteFile(filepath.Join(dir, "scourli.sha256"), []byte(hex.EncodeToString(tamperedDigest[:])+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	checksumURL := "https://github.com/apimgr/scourli/releases/download/v1.1.0/sha256.txt"
	client := &http.Client{Transport: stagedChecksumTransport(func(request *http.Request) (*http.Response, error) {
		var body string
		switch request.URL.String() {
		case ReleasesURL + "/tags/v1.1.0":
			release := Release{
				TagName: "v1.1.0",
				Assets:  []Asset{{Name: "sha256.txt", DownloadURL: checksumURL}},
			}
			encoded, err := json.Marshal(release)
			if err != nil {
				return nil, err
			}
			body = string(encoded)
		case checksumURL:
			body = fmt.Sprintf("%s  scourli-linux-amd64\n", hex.EncodeToString(releasedDigest[:]))
		default:
			return nil, fmt.Errorf("unexpected request URL %s", request.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
			Request:    request,
		}, nil
	})}
	err := verifyStagedBinary(stagedPath, "v1.1.0", "scourli-linux-amd64", client)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("verifyStagedBinary() error = %v, want authoritative checksum mismatch", err)
	}
}

func TestNewManager(t *testing.T) {
	m := NewManager()
	if m == nil {
		t.Fatal("NewManager() = nil, want a manager")
	}
	if m.GetCurrentVersion() != config.Version {
		t.Errorf("GetCurrentVersion() = %q, want %q", m.GetCurrentVersion(), config.Version)
	}
	if m.tempDir == "" {
		t.Error("NewManager() tempDir is empty")
	}
}

func TestNormalizeBranch(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"stable", BranchStable},
		{"beta", BranchBeta},
		{"devel", BranchDevel},
		{"daily", BranchDevel},
		{"rolling", BranchDevel},
		{"dev", BranchDevel},
		{"development", BranchDevel},
		{" DEVELOPMENT ", BranchDevel},
		{"BETA", BranchBeta},
		{"  Daily  ", BranchDevel},
		{"", BranchStable},
		{"nightly", BranchStable},
		{"garbage", BranchStable},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if got := NormalizeBranch(tt.in); got != tt.want {
				t.Errorf("NormalizeBranch(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestIsValidBranch(t *testing.T) {
	valid := []string{BranchStable, BranchBeta, BranchDevel, "daily", "rolling", "dev", "development", " Stable ", "DEV"}
	for _, b := range valid {
		if !IsValidBranch(b) {
			t.Errorf("IsValidBranch(%q) = false, want true", b)
		}
	}

	invalid := []string{"", "nightly", "edge"}
	for _, b := range invalid {
		if IsValidBranch(b) {
			t.Errorf("IsValidBranch(%q) = true, want false", b)
		}
	}
}

func TestMatchesBranchIsCumulative(t *testing.T) {
	stable := Release{TagName: "v1.2.3", Prerelease: false}
	upperStable := Release{TagName: "V1.2.3", Prerelease: false}
	unprefixedStable := Release{TagName: "1.2.3", Prerelease: false}
	textRelease := Release{TagName: "release", Prerelease: false}
	beta := Release{TagName: "20251205143022-beta", Prerelease: true}
	semverBeta := Release{TagName: "V1.2.4-beta", Prerelease: true}
	devel := Release{TagName: DevelTag, Prerelease: true}
	otherPre := Release{TagName: "v2.0.0-rc1", Prerelease: true}

	tests := []struct {
		name    string
		release Release
		branch  string
		want    bool
	}{
		{"stable release on stable channel", stable, BranchStable, true},
		{"stable release on beta channel", stable, BranchBeta, true},
		{"stable release on devel channel", stable, BranchDevel, true},
		{"uppercase stable release", upperStable, BranchStable, true},
		{"unprefixed stable release", unprefixedStable, BranchStable, true},
		{"non-semver release on stable channel", textRelease, BranchStable, false},
		{"beta release on stable channel", beta, BranchStable, false},
		{"beta release on beta channel", beta, BranchBeta, true},
		{"beta release on devel channel", beta, BranchDevel, true},
		{"semver beta release", semverBeta, BranchBeta, true},
		{"devel release on stable channel", devel, BranchStable, false},
		{"devel release on beta channel", devel, BranchBeta, false},
		{"devel release on devel channel", devel, BranchDevel, true},
		{"unknown prerelease on devel channel", otherPre, BranchDevel, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchesBranch(tt.release, tt.branch); got != tt.want {
				t.Errorf("matchesBranch(%q, %q) = %v, want %v", tt.release.TagName, tt.branch, got, tt.want)
			}
		})
	}
}

func TestIsSemverTag(t *testing.T) {
	semver := []string{"1.0.0", "v1.0.0", "V1.0.0", "v10.20.30"}
	for _, tag := range semver {
		if !isSemverTag(tag) {
			t.Errorf("isSemverTag(%q) = false, want true", tag)
		}
	}

	nonSemver := []string{"devel", "daily", "", "beta", "v1.2", "latest", "v1.2.3-", "v1.2.3-beta", "1.2.3+build", "v01.2.3"}
	for _, tag := range nonSemver {
		if isSemverTag(tag) {
			t.Errorf("isSemverTag(%q) = true, want false", tag)
		}
	}
}

func TestValidChannelVersion(t *testing.T) {
	tests := []struct {
		version string
		branch  string
		want    bool
	}{
		{"1.2.3", BranchStable, true},
		{"V1.2.3", BranchStable, true},
		{"1.2.3-beta", BranchBeta, true},
		{"20261218120000-beta", BranchDevel, true},
		{"devel", BranchDevel, true},
		{"1.2.3-beta", BranchStable, false},
		{"devel", BranchBeta, false},
		{"v01.2.3", BranchStable, false},
	}
	for _, tt := range tests {
		if got := validChannelVersion(tt.version, tt.branch); got != tt.want {
			t.Errorf("validChannelVersion(%q, %q) = %v, want %v", tt.version, tt.branch, got, tt.want)
		}
	}
}

func TestSelectReleaseCandidateOrdersBetaForms(t *testing.T) {
	semverBeta := &Release{TagName: "1.9.0-beta", PublishedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	newerTimestamp := &Release{TagName: "20270101000000-beta", PublishedAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}
	if got := selectReleaseCandidate([]*Release{semverBeta, newerTimestamp}, BranchBeta); got != newerTimestamp {
		t.Fatalf("selected %q, want cross-format later publication %q", got.TagName, newerTimestamp.TagName)
	}
	olderSemver := &Release{TagName: "1.8.0-beta", PublishedAt: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}
	if got := selectReleaseCandidate([]*Release{semverBeta, olderSemver}, BranchBeta); got != semverBeta {
		t.Fatalf("selected %q, want highest SemVer beta %q", got.TagName, semverBeta.TagName)
	}
}

func TestIsNewerReleaseSemver(t *testing.T) {
	m := newTestManager(t, "1.2.3")

	tests := []struct {
		tag  string
		want bool
	}{
		{"v1.2.4", true},
		{"v2.0.0", true},
		{"v1.3.0", true},
		{"v1.2.3", false},
		{"1.2.3", false},
		{"v1.2.2", false},
		{"v1.0.0", false},
	}

	for _, tt := range tests {
		t.Run(tt.tag, func(t *testing.T) {
			got := m.isNewerRelease(Release{TagName: tt.tag})
			if got != tt.want {
				t.Errorf("isNewerRelease(%q) = %v, want %v", tt.tag, got, tt.want)
			}
		})
	}
}

func TestIsNewerReleaseUsesBuildEpochForRollingTags(t *testing.T) {
	buildTime := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)

	m := newTestManager(t, "1.2.3")
	m.buildEpoch = buildTime.Unix()

	newer := Release{TagName: DevelTag, Prerelease: true, PublishedAt: buildTime.Add(24 * time.Hour)}
	if !m.isNewerRelease(newer) {
		t.Error("isNewerRelease(devel published after build) = false, want true")
	}

	older := Release{TagName: DevelTag, Prerelease: true, PublishedAt: buildTime.Add(-24 * time.Hour)}
	if m.isNewerRelease(older) {
		t.Error("isNewerRelease(devel published before build) = true, want false")
	}

	// Without a build epoch nothing about a rolling tag can be proven newer
	m.buildEpoch = 0
	if m.isNewerRelease(newer) {
		t.Error("isNewerRelease(devel) with no build epoch = true, want false")
	}
}

func TestIsNewerReleaseUsesChannelSpecificOrdering(t *testing.T) {
	m := newTestManager(t, "20251205143022-beta")
	tests := []struct {
		name    string
		release Release
		current string
		epoch   int64
		want    bool
	}{
		{name: "newer beta timestamp", release: Release{TagName: "20251206143022-beta"}, current: "20251205143022-beta", want: true},
		{name: "older beta timestamp", release: Release{TagName: "20251204143022-beta"}, current: "20251205143022-beta", want: false},
		{name: "devel beyond one hour", release: Release{TagName: DevelTag, PublishedAt: time.Unix(10000, 0)}, current: DevelTag, epoch: 10000 - int64(time.Hour.Seconds()) - 1, want: true},
		{name: "devel exactly one hour", release: Release{TagName: DevelTag, PublishedAt: time.Unix(10000, 0)}, current: DevelTag, epoch: 10000 - int64(time.Hour.Seconds()), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m.currentVersion = tt.current
			m.buildEpoch = tt.epoch
			if got := m.isNewerRelease(tt.release); got != tt.want {
				t.Errorf("isNewerRelease(%q) = %v, want %v", tt.release.TagName, got, tt.want)
			}
		})
	}
}

func TestCrossFormatUpdateUsesCurrentReleasePublicationTime(t *testing.T) {
	candidatePublished := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	currentPublished := candidatePublished.Add(2 * time.Hour)
	manager := newTestManager(t, "v1.2.3")
	manager.buildEpoch = candidatePublished.Add(-24 * time.Hour).Unix()
	candidate := Release{TagName: "20261215130000-beta", PublishedAt: candidatePublished}
	current := &Release{TagName: "v1.2.3", PublishedAt: currentPublished}
	if manager.isNewerReleaseAgainst(candidate, current) {
		t.Fatal("candidate newer than build epoch was accepted despite being older than the current release publication")
	}
	if !manager.isNewerReleaseAgainst(candidate, nil) {
		t.Fatal("candidate was not compared with build epoch when current release metadata was unavailable")
	}
}

func TestGetBinaryName(t *testing.T) {
	got := GetBinaryName()

	want := config.ProjectName + "-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		want += ".exe"
	}
	if got != want {
		t.Errorf("GetBinaryName() = %q, want %q", got, want)
	}

	// Per AI.md PART 22 the release publishes raw binaries, never archives
	if strings.HasSuffix(got, ".tar.gz") || strings.HasSuffix(got, ".zip") {
		t.Errorf("GetBinaryName() = %q, want an unarchived binary name", got)
	}
}

func TestFindAssetExactMatch(t *testing.T) {
	m := newTestManager(t, "1.0.0")
	want := GetBinaryName()

	assets := []Asset{
		{Name: "sha256.txt", DownloadURL: "https://example.invalid/sha256.txt"},
		{Name: config.ProjectName + "-cli-" + runtime.GOOS + "-" + runtime.GOARCH, DownloadURL: "https://example.invalid/cli"},
		{Name: want, DownloadURL: "https://example.invalid/binary", Size: 4096},
	}

	asset := m.findAsset(assets)
	if asset == nil {
		t.Fatalf("findAsset() = nil, want the %q asset", want)
	}
	if asset.Name != want {
		t.Errorf("findAsset() name = %q, want %q", asset.Name, want)
	}
	if asset.Size != 4096 {
		t.Errorf("findAsset() size = %d, want 4096", asset.Size)
	}
}

func TestFindAssetNeverMatchesClientBinary(t *testing.T) {
	m := newTestManager(t, "1.0.0")

	// The client binary name contains the server binary name as a prefix, so a
	// substring match would wrongly select it
	assets := []Asset{
		{Name: config.ProjectName + "-cli-" + runtime.GOOS + "-" + runtime.GOARCH, DownloadURL: "https://example.invalid/cli"},
	}

	if asset := m.findAsset(assets); asset != nil {
		t.Errorf("findAsset() = %q, want nil", asset.Name)
	}
}

func TestFindAssetNoMatch(t *testing.T) {
	m := newTestManager(t, "1.0.0")

	assets := []Asset{
		{Name: config.ProjectName + "-plan9-riscv64"},
		{Name: "version.txt"},
	}

	if asset := m.findAsset(assets); asset != nil {
		t.Errorf("findAsset() = %q, want nil", asset.Name)
	}
}

func TestFindAssetEmpty(t *testing.T) {
	m := newTestManager(t, "1.0.0")
	if asset := m.findAsset(nil); asset != nil {
		t.Errorf("findAsset(nil) = %q, want nil", asset.Name)
	}
}

func TestFindChecksumURL(t *testing.T) {
	m := newTestManager(t, "1.0.0")

	tests := []struct {
		name   string
		assets []Asset
		want   string
	}{
		{
			name:   "sha256.txt",
			assets: []Asset{{Name: "sha256.txt", DownloadURL: "https://example.invalid/sha256.txt"}},
			want:   "https://example.invalid/sha256.txt",
		},
		{
			name:   "checksums.txt",
			assets: []Asset{{Name: "checksums.txt", DownloadURL: "https://example.invalid/checksums.txt"}},
			want:   "https://example.invalid/checksums.txt",
		},
		{
			name:   "case insensitive",
			assets: []Asset{{Name: "SHA256.TXT", DownloadURL: "https://example.invalid/sha"}},
			want:   "https://example.invalid/sha",
		},
		{
			name:   "absent",
			assets: []Asset{{Name: "version.txt", DownloadURL: "https://example.invalid/version.txt"}},
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := m.findChecksumURL(tt.assets); got != tt.want {
				t.Errorf("findChecksumURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		v1   string
		v2   string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"1.0.1", "1.0.0", 1},
		{"1.0.0", "1.0.1", -1},
		{"2.0.0", "1.9.9", 1},
		{"1.10.0", "1.9.0", 1},
		{"1.0.0", "1.0.0.1", -1},
		{"1.0.0.1", "1.0.0", 1},
		{"999999999999999999999999999999.0.0", "999999999999999999999999999998.0.0", 1},
		{"999999999999999999999999999998.0.0", "999999999999999999999999999999.0.0", -1},
	}

	for _, tt := range tests {
		t.Run(tt.v1+"_vs_"+tt.v2, func(t *testing.T) {
			if got := compareVersions(tt.v1, tt.v2); got != tt.want {
				t.Errorf("compareVersions(%q, %q) = %d, want %d", tt.v1, tt.v2, got, tt.want)
			}
		})
	}
}

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")

	if err := os.WriteFile(src, []byte("payload"), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := copyFile(dst, src); err != nil {
		t.Fatalf("copyFile() error = %v", err)
	}

	content, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(content) != "payload" {
		t.Errorf("copied content = %q, want %q", string(content), "payload")
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(dst)
		if err != nil {
			t.Fatalf("Stat() error = %v", err)
		}
		if info.Mode().Perm()&0111 == 0 {
			t.Errorf("copyFile() mode = %v, want an executable file", info.Mode().Perm())
		}
	}
}

func TestCopyFileMissingSource(t *testing.T) {
	dir := t.TempDir()
	if err := copyFile(filepath.Join(dir, "dst"), filepath.Join(dir, "missing")); err == nil {
		t.Error("copyFile() = nil, want an error for a missing source")
	}
}

func TestReplaceBinary(t *testing.T) {
	m := newTestManager(t, "1.0.0")

	if err := os.MkdirAll(m.tempDir, 0755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	newBinary := filepath.Join(m.tempDir, "new")
	if err := os.WriteFile(newBinary, []byte("new binary"), 0755); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := m.replaceBinary(newBinary); err != nil {
		t.Fatalf("replaceBinary() error = %v", err)
	}

	content, err := os.ReadFile(m.binaryPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(content) != "new binary" {
		t.Errorf("installed content = %q, want %q", string(content), "new binary")
	}
}

func TestGetCurrentVersion(t *testing.T) {
	m := newTestManager(t, "3.4.5")
	if got := m.GetCurrentVersion(); got != "3.4.5" {
		t.Errorf("GetCurrentVersion() = %q, want %q", got, "3.4.5")
	}
}

func TestServiceHelpersDoNotPanic(t *testing.T) {
	// ServiceManaged and ServiceInstalled probe the host; they must always
	// answer rather than fail, whatever the environment
	_ = ServiceManaged()
	_ = ServiceInstalled()
}

func TestRestartUsesServiceManagerWhenServiceInstalled(t *testing.T) {
	for _, tt := range []struct {
		name      string
		managed   bool
		installed bool
		want      bool
	}{
		{name: "managed process", managed: true, want: true},
		{name: "installed service invoked from CLI", installed: true, want: true},
		{name: "standalone process", want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRestartService(tt.managed, tt.installed); got != tt.want {
				t.Errorf("shouldRestartService(%t, %t) = %v, want %v", tt.managed, tt.installed, got, tt.want)
			}
		})
	}
}
