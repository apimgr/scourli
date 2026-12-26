package update

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/version"
	"github.com/apimgr/scourli/src/config"
)

// ReleasesURL is the URL to check for releases
const ReleasesURL = "https://api.github.com/repos/apimgr/scourli/releases"

const stagedChecksumFetchTimeout = 10 * time.Second

var allowedReleaseHosts = map[string]bool{
	"api.github.com":                       true,
	"github.com":                           true,
	"objects.githubusercontent.com":        true,
	"release-assets.githubusercontent.com": true,
}

// Release channels per AI.md PART 22 "Update Branches".
// Channels are cumulative: a less-stable channel also accepts every release
// from all more-stable channels, so a beta or devel user is never left older
// than the newest stable release.
const (
	// BranchStable considers strict SemVer releases with optional v/V prefixes.
	BranchStable = "stable"
	// BranchBeta considers beta pre-releases (*-beta) plus all stable releases
	BranchBeta = "beta"
	// BranchDevel considers the rolling "devel" pre-release plus beta and stable.
	BranchDevel = "devel"
	// BranchDaily is a legacy name for BranchDevel.
	BranchDaily = BranchDevel
)

// DevelTag is the rolling pre-release tag that is deleted and recreated nightly.
const DevelTag = "devel"

// DailyTag is a legacy name for DevelTag.
const DailyTag = DevelTag

// Manager handles update operations
type Manager struct {
	currentVersion string
	// buildEpoch is the embedded build timestamp, needed to tell whether the
	// rolling "devel" release is newer than this binary (AI.md PART 22)
	buildEpoch int64
	binaryPath string
	tempDir    string
	dataDir    string
}

func updateAttemptEnvironmentName() string {
	return strings.ToUpper(config.ProjectName) + "_UPDATE_ATTEMPT"
}

// ConsumeUpdateAttemptMarker consumes the updater marker only when it names
// this exact candidate version. Other values remain ignored and untouched.
func ConsumeUpdateAttemptMarker(version string) bool {
	if version == "" || os.Getenv(updateAttemptEnvironmentName()) != version {
		return false
	}
	return os.Unsetenv(updateAttemptEnvironmentName()) == nil
}

// Release represents a GitHub release
type Release struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	CreatedAt   time.Time `json:"created_at"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []Asset   `json:"assets"`
}

// Asset represents a release asset
type Asset struct {
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"browser_download_url"`
	ContentType string `json:"content_type"`
}

// UpdateInfo contains information about an available update
type UpdateInfo struct {
	Available      bool   `json:"available"`
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	ReleaseNotes   string `json:"release_notes"`
	DownloadURL    string `json:"download_url"`
	// Per AI.md PART 22: URL to sha256.txt for SHA-256 verification
	ChecksumURL string `json:"checksum_url,omitempty"`
	// AssetName is the release asset filename; sha256.txt keys its entries by
	// this name, so it is required to look the expected hash up
	AssetName string `json:"asset_name,omitempty"`
	// Branch is the release channel this result was resolved against
	Branch       string    `json:"branch"`
	AssetSize    int64     `json:"asset_size"`
	PublishedAt  time.Time `json:"published_at"`
	IsPrerelease bool      `json:"is_prerelease"`
}

// NewManager creates a new update manager
func NewManager() *Manager {
	binaryPath, _ := os.Executable()
	if resolvedPath, err := filepath.EvalSymlinks(binaryPath); err == nil {
		binaryPath = resolvedPath
	}
	epoch, err := strconv.ParseInt(config.BuildEpoch, 10, 64)
	if err != nil {
		epoch = 0
	}
	return &Manager{
		currentVersion: config.Version,
		buildEpoch:     epoch,
		binaryPath:     binaryPath,
		tempDir:        config.GetTempDir(),
		dataDir:        config.GetDataDir(),
	}
}

// NormalizeBranch maps a configured or CLI-supplied channel name onto a known
// release channel. Anything unrecognised falls back to the stable channel,
// which is the PART 22 default.
func NormalizeBranch(branch string) string {
	return config.NormalizeUpdateBranch(branch)
}

// IsValidBranch reports whether branch names a known release channel
func IsValidBranch(branch string) bool {
	switch strings.ToLower(strings.TrimSpace(branch)) {
	case BranchStable, BranchBeta, BranchDevel, "daily", "rolling", "dev", "development":
		return true
	default:
		return false
	}
}

// CheckForUpdates checks whether a newer release exists on the given channel.
// Per AI.md PART 22 the channels are cumulative, so the newest release across
// the requested channel and every more-stable channel wins.
func (m *Manager) CheckForUpdates(branch string) (*UpdateInfo, error) {
	return m.check(branch, time.Time{})
}

// CheckForUpdatesDeferred behaves like CheckForUpdates but only considers
// releases that have already been public for deferDays days, per the
// defer_days semantics in AI.md PART 22. Eligibility is per release: the
// NEWEST eligible release wins, so a brand-new release never resets the clock
// for an older release that has already aged past the window.
func (m *Manager) CheckForUpdatesDeferred(branch string, deferDays int) (*UpdateInfo, error) {
	branch = NormalizeBranch(branch)
	if branch == BranchDevel {
		return m.check(branch, time.Time{})
	}
	if deferDays <= 0 {
		return m.check(branch, time.Time{})
	}
	cutoff := time.Now().UTC().Add(-time.Duration(deferDays) * 24 * time.Hour)
	return m.check(branch, cutoff)
}

// check resolves the newest release on branch that is newer than the running
// build. When cutoff is non-zero, releases published after it are ineligible.
func (m *Manager) check(branch string, cutoff time.Time) (*UpdateInfo, error) {
	branch = NormalizeBranch(branch)

	releases, err := m.fetchReleases()
	if err != nil {
		return nil, fmt.Errorf("failed to fetch releases: %w", err)
	}

	info := &UpdateInfo{
		Available:      false,
		CurrentVersion: m.currentVersion,
		Branch:         branch,
	}

	// Channel rules select the release before comparing it with the running
	// build: stable uses SemVer, beta compares its best stable and beta
	// candidates by publication time, and devel uses publication time directly.
	candidates := make([]*Release, 0, len(releases))
	for i := range releases {
		r := &releases[i]
		if r.Draft || !matchesBranch(*r, branch) {
			continue
		}
		if !cutoff.IsZero() && r.PublishedAt.After(cutoff) {
			continue
		}
		candidates = append(candidates, r)
	}
	latest := selectReleaseCandidate(candidates, branch)

	if latest == nil || !m.isNewerReleaseAgainst(*latest, matchingRunningRelease(releases, m.currentVersion)) {
		return info, nil
	}

	info.Available = true
	info.LatestVersion = latest.TagName
	info.ReleaseNotes = latest.Body
	info.PublishedAt = latest.PublishedAt
	info.IsPrerelease = latest.Prerelease

	// Find the appropriate asset for this platform
	if asset := m.findAsset(latest.Assets); asset != nil {
		info.DownloadURL = asset.DownloadURL
		info.AssetName = asset.Name
		info.AssetSize = asset.Size
		// Look for sha256.txt in the same release for SHA-256 verification
		info.ChecksumURL = m.findChecksumURL(latest.Assets)
	}

	return info, nil
}

func selectReleaseCandidate(candidates []*Release, branch string) *Release {
	if branch == BranchStable {
		var latest *Release
		for _, candidate := range candidates {
			if latest == nil || compareVersions(candidate.TagName, latest.TagName) > 0 {
				latest = candidate
			}
		}
		return latest
	}

	if branch == BranchBeta {
		var stable, beta *Release
		for _, candidate := range candidates {
			if isSemverTag(candidate.TagName) {
				if stable == nil || compareVersions(candidate.TagName, stable.TagName) > 0 {
					stable = candidate
				}
				continue
			}
			candidateOrder, valid := parseBetaTag(candidate.TagName)
			if !valid {
				continue
			}
			if beta == nil {
				beta = candidate
				continue
			}
			betaOrder, _ := parseBetaTag(beta.TagName)
			if compareBetaOrder(candidateOrder, betaOrder, candidate.PublishedAt, beta.PublishedAt) > 0 {
				beta = candidate
			}
		}
		if stable == nil {
			return beta
		}
		if beta == nil || !beta.PublishedAt.After(stable.PublishedAt) {
			return stable
		}
		return beta
	}

	var latest *Release
	for _, candidate := range candidates {
		if latest == nil || candidate.PublishedAt.After(latest.PublishedAt) {
			latest = candidate
		}
	}
	return latest
}

// matchesBranch implements the cumulative channel rule from AI.md PART 22:
// each channel also accepts every release from all more-stable channels.
func matchesBranch(r Release, branch string) bool {
	// Only full numeric semantic-version releases count as stable releases.
	// Stable releases match every channel, while arbitrary non-prerelease tags
	// do not silently enter the cumulative channel set.
	if !r.Prerelease {
		return isSemverTag(r.TagName)
	}
	_, isBeta := parseBetaTag(r.TagName)
	// The devel channel is a single rolling release: tag "devel", rebuilt nightly.
	isDevel := r.TagName == DevelTag
	switch branch {
	case BranchBeta:
		return isBeta
	case BranchDevel:
		return isBeta || isDevel
	default:
		return false
	}
}

// isNewerRelease reports whether r is newer than the running build. Stable
// and beta tags compare within their own formats; cross-format tags compare
// release publication times or fall back to the embedded build epoch.
func (m *Manager) isNewerRelease(r Release) bool {
	return m.isNewerReleaseAgainst(r, nil)
}

func (m *Manager) isNewerReleaseAgainst(r Release, current *Release) bool {
	if isSemverTag(r.TagName) && isSemverTag(m.currentVersion) {
		return compareVersions(normalizeVersion(r.TagName), normalizeVersion(m.currentVersion)) > 0
	}
	if candidateOrder, ok := parseBetaTag(r.TagName); ok {
		if currentOrder, currentOK := parseBetaTag(m.currentVersion); currentOK {
			if candidateOrder.timestampForm == currentOrder.timestampForm {
				return compareBetaOrder(candidateOrder, currentOrder, r.PublishedAt, time.Time{}) > 0
			}
			if current != nil {
				return r.PublishedAt.After(current.PublishedAt)
			}
			return m.buildEpoch > 0 && r.PublishedAt.Unix() > m.buildEpoch
		}
	}
	if current != nil {
		minimumAge := time.Duration(0)
		if r.TagName == DevelTag {
			minimumAge = time.Hour
		}
		return r.PublishedAt.After(current.PublishedAt.Add(minimumAge))
	}
	// Cross-format candidates use the running release publication time when
	// available; otherwise they fall back to the embedded build epoch.
	if m.buildEpoch <= 0 {
		return false
	}
	if r.TagName == DevelTag {
		return r.PublishedAt.After(time.Unix(m.buildEpoch, 0).Add(time.Hour))
	}
	return r.PublishedAt.Unix() > m.buildEpoch
}

func matchingRunningRelease(releases []Release, currentVersion string) *Release {
	for i := range releases {
		release := &releases[i]
		if release.Draft {
			continue
		}
		if isSemverTag(currentVersion) && isSemverTag(release.TagName) &&
			compareVersions(normalizeVersion(currentVersion), normalizeVersion(release.TagName)) == 0 {
			return release
		}
		if currentOrder, ok := parseBetaTag(currentVersion); ok {
			if releaseOrder, releaseOK := parseBetaTag(release.TagName); releaseOK {
				if currentOrder.timestampForm && releaseOrder.timestampForm && currentOrder.timestamp.Equal(releaseOrder.timestamp) ||
					!currentOrder.timestampForm && !releaseOrder.timestampForm && currentOrder.version == releaseOrder.version {
					return release
				}
			}
		}
	}
	return nil
}

// isSemverTag reports whether tag is strict MAJOR.MINOR.PATCH, optionally
// prefixed with v or V.
func isSemverTag(tag string) bool {
	return semverPattern.MatchString(strings.TrimSpace(tag))
}

// semverPattern accepts strict MAJOR.MINOR.PATCH components without leading
// zeroes, prerelease labels, or build metadata.
var semverPattern = regexp.MustCompile(`^[vV]?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

var betaTimestampPattern = regexp.MustCompile(`^\d{14}-beta$`)
var betaSemverPattern = regexp.MustCompile(`^[vV]?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)-beta$`)

type betaOrder struct {
	timestamp     time.Time
	version       string
	timestampForm bool
}

func parseBetaTag(tag string) (betaOrder, bool) {
	if betaTimestampPattern.MatchString(tag) {
		parsed, err := time.Parse("20060102150405", strings.TrimSuffix(tag, "-beta"))
		return betaOrder{timestamp: parsed, timestampForm: true}, err == nil && parsed.Year() > 0
	}
	if betaSemverPattern.MatchString(tag) {
		return betaOrder{version: normalizeVersion(strings.TrimSuffix(tag, "-beta"))}, true
	}
	return betaOrder{}, false
}

func compareBetaOrder(a, b betaOrder, aPublished, bPublished time.Time) int {
	if a.timestampForm == b.timestampForm {
		if a.timestampForm {
			if a.timestamp.After(b.timestamp) {
				return 1
			}
			if a.timestamp.Before(b.timestamp) {
				return -1
			}
			return 0
		}
		return compareVersions(a.version, b.version)
	}
	if aPublished.After(bPublished) {
		return 1
	}
	if aPublished.Before(bPublished) {
		return -1
	}
	return 0
}

func normalizeVersion(tag string) string {
	return strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")
}

func validChannelVersion(version, branch string) bool {
	if isSemverTag(version) {
		return true
	}
	if _, ok := parseBetaTag(version); ok {
		return branch == BranchBeta || branch == BranchDevel
	}
	return version == DevelTag && branch == BranchDevel
}

// findChecksumURL returns the download URL of a checksums file in the release assets.
func (m *Manager) findChecksumURL(assets []Asset) string {
	names := []string{"sha256.txt", "checksums.txt", "sha256sums.txt", "SHA256SUMS", "checksums"}
	for _, asset := range assets {
		for _, name := range names {
			if strings.EqualFold(asset.Name, name) {
				return asset.DownloadURL
			}
		}
	}
	return ""
}

// fetchReleases fetches releases from GitHub API
func (m *Manager) fetchReleases() ([]Release, error) {
	client := commonhttputil.RetryingClient(&http.Client{Timeout: 30 * time.Second})

	req, err := http.NewRequest("GET", ReleasesURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", version.ServerUserAgent())

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			slog.Warn("failed to close update download response", "error", err)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return []Release{}, nil
		}
		return nil, fmt.Errorf("API returned status %d", resp.StatusCode)
	}

	var releases []Release
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, err
	}

	return releases, nil
}

// GetBinaryName returns the release asset name for the running platform.
// Per AI.md PART 22 the release publishes raw, unarchived binaries named
// "{project_name}-{GOOS}-{GOARCH}" with a ".exe" suffix on Windows, which is
// exactly what the Makefile release target and .github/workflows/release.yml
// upload.
func GetBinaryName() string {
	name := config.ProjectName + "-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// findAsset finds the release asset holding the binary for this platform
func (m *Manager) findAsset(assets []Asset) *Asset {
	want := GetBinaryName()
	for i := range assets {
		if assets[i].Name == want {
			return &assets[i]
		}
	}
	return nil
}

// DownloadUpdate downloads the update to a temporary location
func (m *Manager) DownloadUpdate(downloadURL string, progressFn func(downloaded, total int64)) (string, error) {
	client := commonhttputil.RetryingClient(&http.Client{Timeout: 30 * time.Minute})

	request, err := http.NewRequest(http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", fmt.Errorf("create update download request: %w", err)
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	resp, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("failed to download: %w", err)
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download returned status %d", resp.StatusCode)
	}

	// Keep update artifacts in the application's private cache temporary directory.
	orgDir := m.tempDir
	if orgDir == "" {
		orgDir = config.GetTempDir()
	}
	if orgDir == config.GetTempDir() {
		var err error
		orgDir, err = config.EnsureTempDir()
		if err != nil {
			return "", fmt.Errorf("prepare update temp namespace: %w", err)
		}
	} else if err := os.MkdirAll(orgDir, 0700); err != nil {
		return "", fmt.Errorf("failed to create update temp namespace: %w", err)
	}
	tempDir, err := os.MkdirTemp(orgDir, config.InternalName+"-")
	if err != nil {
		return "", fmt.Errorf("failed to create update temp directory: %w", err)
	}
	keepTempDir := false
	defer func() {
		if !keepTempDir {
			if err := os.RemoveAll(tempDir); err != nil {
				slog.Warn("failed to remove update temp directory", "error", err)
			}
		}
	}()
	tempFile, err := os.CreateTemp(tempDir, config.InternalName+"-update-*")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}

	// Download with progress
	total := resp.ContentLength
	var downloaded int64

	buf := make([]byte, 32*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := tempFile.Write(buf[:n]); werr != nil {
				return "", errors.Join(fmt.Errorf("failed to write: %w", werr), tempFile.Close())
			}
			downloaded += int64(n)
			if progressFn != nil {
				progressFn(downloaded, total)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", errors.Join(fmt.Errorf("failed to read: %w", err), tempFile.Close())
		}
	}
	if err := tempFile.Sync(); err != nil {
		return "", errors.Join(fmt.Errorf("failed to flush update temp file: %w", err), tempFile.Close())
	}
	if err := tempFile.Close(); err != nil {
		return "", fmt.Errorf("failed to close update temp file: %w", err)
	}

	keepTempDir = true
	return tempFile.Name(), nil
}

// VerifyChecksum verifies the SHA-256 checksum of a downloaded file.
// Per AI.md PART 22: "download binary → verify SHA-256 → atomic replace".
// checksumURL points to a sha256.txt-format file where each line is
// "<hex-sha256>  <filename>", keyed by the RELEASE ASSET name rather than the
// local temp filename, so assetName must be supplied. Verification is
// MANDATORY: an empty checksumURL means the release published no sha256.txt
// asset and the update is rejected.
func (m *Manager) VerifyChecksum(filePath, assetName, checksumURL string) error {
	if checksumURL == "" {
		return fmt.Errorf("release has no sha256.txt asset: refusing to install unverified binary")
	}
	if assetName == "" {
		assetName = filepath.Base(filePath)
	}

	client := commonhttputil.RetryingClient(&http.Client{Timeout: 30 * time.Second})
	request, err := http.NewRequest(http.MethodGet, checksumURL, nil)
	if err != nil {
		return fmt.Errorf("create checksum request: %w", err)
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	resp, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("failed to fetch checksums: %w", err)
	}
	defer closeutil.Close(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("checksums endpoint returned %d", resp.StatusCode)
	}

	// Find the expected hash for the published asset name
	filename := assetName
	var expected string
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 && parts[1] == filename {
			expected = parts[0]
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("failed to read checksums: %w", err)
	}
	if expected == "" {
		return fmt.Errorf("no checksum found for %s in checksums file", filename)
	}

	// Hash the local file
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open file for checksum: %w", err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			slog.Warn("failed to close update checksum file", "error", err)
		}
	}()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("failed to hash file: %w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))

	if got != expected {
		// Delete the corrupt download immediately — never install a bad binary
		removeErr := os.Remove(filePath)
		return errors.Join(fmt.Errorf("checksum mismatch for %s: expected %s, got %s", filename, expected, got), removeErr)
	}
	return nil
}

// InstallUpdate installs a downloaded release binary in place.
// downloadPath is the raw binary fetched from the release; assetName is the
// published asset name used to look its hash up in sha256.txt; checksumURL
// points at that sha256.txt. Per AI.md PART 22 the flow is
// "verify SHA-256 -> back up current binary -> replace running binary".
func (m *Manager) InstallUpdate(downloadPath, assetName, checksumURL string, attemptedVersions ...string) error {
	defer cleanupUpdateDownload(downloadPath)
	if err := checkManualInstallPermission(m.binaryPath); err != nil {
		return err
	}

	// Per AI.md PART 22: verify SHA-256 before installing
	if err := m.VerifyChecksum(downloadPath, assetName, checksumURL); err != nil {
		return fmt.Errorf("checksum verification failed: %w", err)
	}
	protectedBinary, err := protectedUpdateCopy(downloadPath, filepath.Dir(m.binaryPath))
	if err != nil {
		return fmt.Errorf("protect downloaded update binary: %w", err)
	}
	defer func() {
		if err := os.Remove(protectedBinary); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("failed to remove protected update copy", "err", err)
		}
	}()

	serviceHandoff := ServiceManaged() || ServiceInstalled() || !config.StartedElevated()
	attemptedVersion := "unknown"
	if len(attemptedVersions) > 0 && strings.TrimSpace(attemptedVersions[0]) != "" {
		attemptedVersion = attemptedVersions[0]
	}
	pending, err := m.preparePendingUpdate(attemptedVersion, serviceHandoff)
	if err != nil {
		return fmt.Errorf("prepare safe update: %w", err)
	}

	// The release asset is the binary itself; make it executable before it
	// takes the place of the running one
	// Replace current binary
	if err := m.replaceBinary(protectedBinary); err != nil {
		restoreErr := restorePreviousBinary(m.binaryPath, previousBinaryPath(m.binaryPath))
		cleanupErr := m.removePendingState(pending)
		return errors.Join(fmt.Errorf("failed to replace binary: %w", err), restoreErr, cleanupErr)
	}
	if !serviceHandoff {
		if err := os.Setenv(updateAttemptEnvironmentName(), pending.AttemptedVersion); err != nil {
			return fmt.Errorf("set update attempt marker: %w", err)
		}
	}

	// Clean up any leftover download
	if err := os.Remove(downloadPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("update installed but download cleanup failed", "err", err)
	}
	return nil
}

func (m *Manager) removePendingState(pending pendingUpdate) error {
	var result error
	for _, path := range []string{pendingRecordPath(m.binaryPath), previousBinaryPath(m.binaryPath)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	if pending.Attempt != "" {
		for _, suffix := range []string{".attempt", ".attempt.consumed"} {
			if err := os.Remove(updateMarkerPath(m.dataDir, pending.AttemptedVersion, suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, err)
			}
		}
	}
	return result
}

func newStagedChecksumClient() *http.Client {
	return commonhttputil.RetryingClient(&http.Client{
		Timeout: stagedChecksumFetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || !allowedReleaseHosts[strings.ToLower(req.URL.Hostname())] {
				return fmt.Errorf("refusing non-official update checksum redirect to %s", req.URL.Redacted())
			}
			if len(via) >= 3 {
				return fmt.Errorf("too many redirects fetching official update checksum")
			}
			return nil
		},
	})
}

func fetchOfficialRelease(releaseVersion string, client *http.Client) (*Release, error) {
	if filepath.Base(releaseVersion) != releaseVersion || strings.TrimSpace(releaseVersion) == "" {
		return nil, fmt.Errorf("invalid release identity")
	}
	if client == nil {
		client = newStagedChecksumClient()
	}
	apiURL := strings.TrimSuffix(ReleasesURL, "/") + "/tags/" + url.PathEscape(releaseVersion)
	request, err := http.NewRequest(http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create release lookup request: %w", err)
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", version.ServerUserAgent())
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch official release metadata: %w", err)
	}
	if response.StatusCode == http.StatusNotFound {
		closeErr := response.Body.Close()
		if closeErr != nil {
			return nil, fmt.Errorf("close missing official release response: %w", closeErr)
		}
		return nil, nil
	}
	if response.StatusCode != http.StatusOK {
		closeErr := response.Body.Close()
		return nil, errors.Join(fmt.Errorf("official release lookup returned %d", response.StatusCode), closeErr)
	}
	var release Release
	decodeErr := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&release)
	closeErr := response.Body.Close()
	if err := errors.Join(decodeErr, closeErr); err != nil {
		return nil, fmt.Errorf("read official release metadata: %w", err)
	}
	if release.TagName != releaseVersion || release.Draft {
		return nil, fmt.Errorf("official release metadata does not match version %q", releaseVersion)
	}
	return &release, nil
}

func fetchReleaseChecksum(releaseVersion, assetName string, client *http.Client) (string, error) {
	if assetName == "" {
		return "", fmt.Errorf("invalid staged release identity")
	}
	release, err := fetchOfficialRelease(releaseVersion, client)
	if err != nil {
		return "", err
	}
	if release == nil {
		return "", fmt.Errorf("official release %s was not found", releaseVersion)
	}
	checksumURL := (&Manager{}).findChecksumURL(release.Assets)
	if checksumURL == "" {
		return "", fmt.Errorf("official release %s has no checksum asset", releaseVersion)
	}
	checksumAsset, err := url.Parse(checksumURL)
	expectedAssetPrefix := "/apimgr/scourli/releases/download/" + url.PathEscape(releaseVersion) + "/"
	if err != nil || checksumAsset.Scheme != "https" || !strings.EqualFold(checksumAsset.Hostname(), "github.com") || !strings.HasPrefix(checksumAsset.EscapedPath(), expectedAssetPrefix) {
		return "", fmt.Errorf("official release %s has an invalid checksum asset URL", releaseVersion)
	}
	checksumRequest, err := http.NewRequest(http.MethodGet, checksumAsset.String(), nil)
	if err != nil {
		return "", fmt.Errorf("create checksum request: %w", err)
	}
	checksumRequest.Header.Set("User-Agent", version.ServerUserAgent())
	checksumResponse, err := client.Do(checksumRequest)
	if err != nil {
		return "", fmt.Errorf("fetch official release checksums: %w", err)
	}
	if checksumResponse.StatusCode != http.StatusOK {
		closeErr := checksumResponse.Body.Close()
		return "", errors.Join(fmt.Errorf("official release checksum asset returned %d", checksumResponse.StatusCode), closeErr)
	}
	checksumBody, readErr := io.ReadAll(io.LimitReader(checksumResponse.Body, 1<<20))
	closeErr := checksumResponse.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return "", fmt.Errorf("read official release checksums: %w", err)
	}
	scanner := bufio.NewScanner(strings.NewReader(string(checksumBody)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 || fields[1] != assetName {
			continue
		}
		if len(fields[0]) != sha256.Size*2 {
			return "", fmt.Errorf("official release checksum for %s is malformed", assetName)
		}
		if _, err := hex.DecodeString(fields[0]); err != nil {
			return "", fmt.Errorf("official release checksum for %s is malformed: %w", assetName, err)
		}
		return strings.ToLower(fields[0]), nil
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("scan official release checksums: %w", err)
	}
	return "", fmt.Errorf("official release checksums do not include %s", assetName)
}

func verifyStagedBinary(binaryPath, version, assetName string, client *http.Client) error {
	expected, err := fetchReleaseChecksum(version, assetName, client)
	if err != nil {
		return err
	}
	actual, err := hashUpdateFile(binaryPath)
	if err != nil {
		return fmt.Errorf("hash staged update binary: %w", err)
	}
	if !strings.EqualFold(actual, expected) {
		return fmt.Errorf("staged update checksum mismatch: expected %s, got %s", expected, actual)
	}
	return nil
}

// StagedUpdateFailure identifies the release whose staged installation failed.
// The version is kept so the scheduler can suppress another attempt until a
// distinct release is available.
type StagedUpdateFailure struct {
	Version string
	Err     error
}

func (e *StagedUpdateFailure) Error() string {
	return e.Err.Error()
}

func (e *StagedUpdateFailure) Unwrap() error {
	return e.Err
}

// StageUpdate verifies a scheduled release and atomically places it under
// {data_dir}/update for the next root-started process to install.
func (m *Manager) StageUpdate(downloadPath, assetName, checksumURL, version string, publishedAt time.Time) (result error) {
	defer cleanupUpdateDownload(downloadPath)
	if _, err := os.Lstat(pendingRecordPath(m.binaryPath)); err == nil {
		return errors.New("cannot stage an update while another update is pending")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect pending update before staging: %w", err)
	}
	if filepath.Base(version) != version || strings.TrimSpace(version) == "" {
		return fmt.Errorf("invalid staged update version %q", version)
	}
	if err := m.VerifyChecksum(downloadPath, assetName, checksumURL); err != nil {
		return fmt.Errorf("checksum verification failed: %w", err)
	}
	if runtime.GOOS == "windows" {
		return errors.New("scheduled self-update is not supported on Windows services")
	}
	dataDir := m.dataDir
	if dataDir == "" {
		dataDir = config.GetDataDir()
	}
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		return fmt.Errorf("create staged update directory: %w", err)
	}
	cleanupOnFailure := true
	defer func() {
		if cleanupOnFailure {
			if err := removeStagedUpdateFiles(updateDir); err != nil {
				result = errors.Join(result, fmt.Errorf("remove failed staged update: %w", err))
			}
		}
	}()
	if err := os.Chmod(updateDir, 0700); err != nil {
		return fmt.Errorf("secure staged update directory: %w", err)
	}

	stagedBinary := filepath.Join(updateDir, config.ProjectName+".new")
	temporaryBinary := stagedBinary + ".tmp"
	_ = os.Remove(temporaryBinary)
	if err := copyFile(temporaryBinary, downloadPath); err != nil {
		return fmt.Errorf("copy verified update into staging: %w", err)
	}
	if err := os.Rename(temporaryBinary, stagedBinary); err != nil {
		_ = os.Remove(temporaryBinary)
		return fmt.Errorf("publish staged update binary: %w", err)
	}

	digest, err := hashUpdateFile(stagedBinary)
	if err != nil {
		return fmt.Errorf("hash staged update binary: %w", err)
	}
	if err := writeStagedFile(filepath.Join(updateDir, config.ProjectName+".sha256"), []byte(digest+"\n")); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(updateDir, config.ProjectName+".new.version")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale staged version selector: %w", err)
	}
	if err := writeStagedFile(filepath.Join(updateDir, config.ProjectName+".new.version"), []byte(version+"\n")); err != nil {
		return err
	}
	cleanupOnFailure = false
	slog.Info("update staged", "version", version)
	return nil
}

// DiscardStagedUpdate removes staged binaries and metadata after the scheduler
// cannot request the restart that would apply them.
func (m *Manager) DiscardStagedUpdate() error {
	dataDir := m.dataDir
	if dataDir == "" {
		dataDir = config.GetDataDir()
	}
	if err := removeStagedUpdateFiles(filepath.Join(dataDir, "update")); err != nil {
		return fmt.Errorf("remove staged update: %w", err)
	}
	return nil
}

// removeStagedUpdateFiles removes only the untrusted staged payload and its
// metadata. Readiness and attempt markers share the directory and belong to
// the update recovery protocol, so cleanup must preserve them.
func removeStagedUpdateFiles(updateDir string) error {
	for _, name := range []string{
		config.ProjectName + ".new",
		config.ProjectName + ".new.tmp",
		config.ProjectName + ".new.version",
		config.ProjectName + ".sha256",
	} {
		path := filepath.Join(updateDir, name)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove staged update file %s: %w", name, err)
		}
	}
	return nil
}

// ApplyStagedUpdate verifies and installs a staged release during root startup.
// On success it re-executes the new binary; a false result means no update was
// staged.
func (m *Manager) ApplyStagedUpdate() (bool, error) {
	if runtime.GOOS == "windows" || !config.StartedElevated() {
		return false, nil
	}
	dataDir := m.dataDir
	if dataDir == "" {
		dataDir = config.GetDataDir()
	}
	updateDir := filepath.Join(dataDir, "update")
	stagedBinaryPath := filepath.Join(updateDir, config.ProjectName+".new")
	selectorPath := filepath.Join(updateDir, config.ProjectName+".new.version")
	if _, err := os.Stat(updateDir); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("inspect staged update directory: %w", err)
	}
	cleanup := func() {
		if err := removeStagedUpdateFiles(updateDir); err != nil {
			slog.Error("failed to remove staged update files", "err", err)
		}
	}
	version, err := readStagedVersionSelector(selectorPath)
	if err != nil {
		cleanup()
		return false, fmt.Errorf("read staged update version selector: %w", err)
	}
	serverConfig, configErr := config.LoadServerConfigFromFile(config.GetConfigPath())
	if configErr != nil {
		cleanup()
		return false, fmt.Errorf("load update channel for staged version: %w", configErr)
	}
	if !validChannelVersion(version, config.NormalizeUpdateBranch(serverConfig.Server.Update.Branch)) {
		cleanup()
		return false, fmt.Errorf("invalid staged update version %q", version)
	}
	failUpdate := func(err error) (bool, error) {
		cleanup()
		return false, &StagedUpdateFailure{Version: version, Err: err}
	}
	client := newStagedChecksumClient()
	candidateRelease, err := fetchOfficialRelease(version, client)
	if err != nil {
		return failUpdate(err)
	}
	if candidateRelease == nil {
		return failUpdate(fmt.Errorf("official release %s was not found", version))
	}
	candidate := Release{TagName: candidateRelease.TagName, PublishedAt: candidateRelease.PublishedAt}
	var currentRelease *Release
	_, candidateIsBeta := parseBetaTag(candidate.TagName)
	_, currentIsBeta := parseBetaTag(m.currentVersion)
	candidateIsStable := isSemverTag(candidate.TagName)
	currentIsStable := isSemverTag(m.currentVersion)
	if candidateIsStable && currentIsBeta || candidateIsBeta && currentIsStable ||
		candidate.TagName == DevelTag && (currentIsStable || currentIsBeta) {
		currentRelease, err = fetchMatchingOfficialRelease(m.currentVersion, client)
		if err != nil {
			return failUpdate(err)
		}
	}
	if !m.isNewerReleaseAgainst(candidate, currentRelease) {
		return failUpdate(fmt.Errorf("staged update %s is not newer than %s", version, m.currentVersion))
	}
	protectedBinary, err := copyStagedBinaryToProtectedTemp(stagedBinaryPath, filepath.Dir(m.binaryPath))
	if err != nil {
		return failUpdate(fmt.Errorf("protect staged update binary: %w", err))
	}
	defer func() {
		if err := os.Remove(protectedBinary); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("failed to remove protected update copy", "error", err)
		}
	}()
	if err := verifyStagedBinary(protectedBinary, version, GetBinaryName(), nil); err != nil {
		return failUpdate(err)
	}
	pending, err := m.preparePendingUpdate(version, false)
	if err != nil {
		return failUpdate(fmt.Errorf("prepare pending update: %w", err))
	}
	if err := m.replaceBinary(protectedBinary); err != nil {
		restoreErr := restorePreviousBinary(m.binaryPath, previousBinaryPath(m.binaryPath))
		cleanupErr := m.removePendingState(pending)
		return failUpdate(errors.Join(fmt.Errorf("replace binary from staged update: %w", err), restoreErr, cleanupErr))
	}
	cleanup()
	if err := os.Setenv(updateAttemptEnvironmentName(), version); err != nil {
		restoreErr := restorePreviousBinary(m.binaryPath, previousBinaryPath(m.binaryPath))
		cleanupErr := m.removePendingState(pending)
		return failUpdate(errors.Join(fmt.Errorf("record update attempt version: %w", err), restoreErr, cleanupErr))
	}
	if err := RestartSelf(); err != nil {
		_ = os.Unsetenv(updateAttemptEnvironmentName())
		restoreErr := restorePreviousBinary(m.binaryPath, previousBinaryPath(m.binaryPath))
		cleanupErr := m.removePendingState(pending)
		return failUpdate(errors.Join(fmt.Errorf("restart after staged update: %w", err), restoreErr, cleanupErr))
	}
	return true, nil
}

func fetchMatchingOfficialRelease(version string, client *http.Client) (*Release, error) {
	versions := []string{version}
	if isSemverTag(version) {
		bare := normalizeVersion(version)
		versions = append(versions, "v"+bare, "V"+bare, bare)
	} else if order, ok := parseBetaTag(version); ok && !order.timestampForm {
		bare := order.version + "-beta"
		versions = append(versions, "v"+bare, "V"+bare, bare)
	}
	seen := make(map[string]bool, len(versions))
	for _, candidate := range versions {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		release, err := fetchOfficialRelease(candidate, client)
		if err != nil {
			return nil, err
		}
		if release != nil {
			return release, nil
		}
	}
	return nil, nil
}

func writeStagedFile(path string, content []byte) (result error) {
	temporary := path + ".tmp"
	defer func() {
		if err := os.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, fmt.Errorf("remove staged update metadata: %w", err))
		}
	}()
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create staged update metadata: %w", err)
	}
	if err := file.Chmod(0600); err != nil {
		return errors.Join(fmt.Errorf("secure staged update metadata: %w", err), file.Close())
	}
	if _, err := file.Write(content); err != nil {
		return errors.Join(fmt.Errorf("write staged update metadata: %w", err), file.Close())
	}
	if err := file.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync staged update metadata: %w", err), file.Close())
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close staged update metadata: %w", err)
	}
	if err := os.Rename(temporary, path); err != nil {
		return fmt.Errorf("publish staged update metadata: %w", err)
	}
	return nil
}

func hashUpdateFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func cleanupUpdateDownload(downloadPath string) {
	if !strings.HasPrefix(filepath.Base(downloadPath), config.InternalName+"-update-") {
		return
	}
	tempDir := filepath.Dir(downloadPath)
	if filepath.Dir(tempDir) != config.GetTempDir() || !strings.HasPrefix(filepath.Base(tempDir), config.InternalName+"-") {
		return
	}
	if err := os.RemoveAll(tempDir); err != nil {
		slog.Warn("failed to remove update temp directory", "error", err)
	}
}

// replaceBinary swaps the new binary in for the currently installed one using
// the platform-specific strategy from AI.md PART 22
func (m *Manager) replaceBinary(newBinaryPath string) error {
	return replaceBinary(m.binaryPath, newBinaryPath)
}

// ListAvailableVersions returns a list of available versions
func (m *Manager) ListAvailableVersions() ([]string, error) {
	releases, err := m.fetchReleases()
	if err != nil {
		return nil, err
	}

	var versions []string
	for _, r := range releases {
		if !r.Draft {
			versions = append(versions, r.TagName)
		}
	}

	return versions, nil
}

// compareVersions compares two semantic versions
// Returns: -1 if v1 < v2, 0 if v1 == v2, 1 if v1 > v2
func compareVersions(v1, v2 string) int {
	parts1 := strings.Split(normalizeVersion(v1), ".")
	parts2 := strings.Split(normalizeVersion(v2), ".")

	for i := 0; i < len(parts1) && i < len(parts2); i++ {
		part1 := strings.TrimLeft(parts1[i], "0")
		part2 := strings.TrimLeft(parts2[i], "0")
		if part1 == "" {
			part1 = "0"
		}
		if part2 == "" {
			part2 = "0"
		}
		if len(part1) < len(part2) {
			return -1
		}
		if len(part1) > len(part2) {
			return 1
		}
		if comparison := strings.Compare(part1, part2); comparison != 0 {
			return comparison
		}
	}

	// If all compared parts are equal, longer version is greater
	if len(parts1) < len(parts2) {
		return -1
	}
	if len(parts1) > len(parts2) {
		return 1
	}

	return 0
}

// GetCurrentVersion returns the current version
func (m *Manager) GetCurrentVersion() string {
	return m.currentVersion
}
