package security

import (
	"compress/gzip"
	"context"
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
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/requestid"
	"github.com/apimgr/scourli/src/common/version"
)

const (
	nvdMaxFeedBytes  = 2 << 30
	nvdMaxCacheBytes = 2 << 30
	nvdRequestLimit  = 5 * time.Minute
)

type nvdCache struct {
	LastUpdated time.Time         `json:"-"`
	Entries     []CVEEntry        `json:"-"`
	Records     []json.RawMessage `json:"-"`
}

type nvdFeed struct {
	Vulnerabilities []nvdVulnerability `json:"vulnerabilities"`
}

type nvdVulnerability struct {
	CVE json.RawMessage `json:"cve"`
}

type nvdCVE struct {
	ID           string `json:"id"`
	Published    string `json:"published"`
	LastModified string `json:"lastModified"`
	Descriptions []struct {
		Lang  string `json:"lang"`
		Value string `json:"value"`
	} `json:"descriptions"`
	Metrics struct {
		V40 []nvdMetric `json:"cvssMetricV40"`
		V31 []nvdMetric `json:"cvssMetricV31"`
		V30 []nvdMetric `json:"cvssMetricV30"`
		V2  []nvdMetric `json:"cvssMetricV2"`
	} `json:"metrics"`
	Configurations []nvdConfiguration `json:"configurations"`
	References     []struct {
		URL string `json:"url"`
	} `json:"references"`
}

type nvdMetric struct {
	CVSS nvdCVSS `json:"cvssData"`
}
type nvdCVSS struct {
	BaseScore    float64 `json:"baseScore"`
	BaseSeverity string  `json:"baseSeverity"`
	Severity     string  `json:"severity"`
}
type nvdConfiguration struct {
	Nodes []nvdNode `json:"nodes"`
}
type nvdNode struct {
	Matches  []nvdCPEMatch `json:"cpeMatch"`
	Children []nvdNode     `json:"children"`
}
type nvdCPEMatch struct {
	Criteria              string `json:"criteria"`
	VersionStartIncluding string `json:"versionStartIncluding"`
	VersionStartExcluding string `json:"versionStartExcluding"`
	VersionEndIncluding   string `json:"versionEndIncluding"`
	VersionEndExcluding   string `json:"versionEndExcluding"`
}

type nvdMeta struct {
	LastModifiedDate time.Time
	Size             int64
	ZipSize          int64
	GzipSize         int64
	SHA256           string
}

func (m *CVEManager) updateNVD(ctx context.Context, source CVESource) (int, error) {
	base, err := url.Parse(strings.TrimRight(source.URL, "/"))
	if err != nil || base.Scheme != "https" || base.Host == "" || base.RawQuery != "" || base.Fragment != "" {
		return 0, fmt.Errorf("invalid NVD feed base URL")
	}
	feedDir := filepath.Join(m.securityDataDir(), "cve", "feeds")
	if err := os.MkdirAll(feedDir, 0750); err != nil {
		return 0, fmt.Errorf("create NVD feed cache: %w", err)
	}
	now := time.Now().UTC()
	full := m.lastSync.IsZero() || len(m.entries) == 0
	stale := !full && now.Sub(m.lastSync) > 7*24*time.Hour
	updated := make(map[string]struct{})
	if full || stale {
		for year := 2002; year <= now.Year(); year++ {
			name := strconv.Itoa(year)
			if _, err := m.ensureNVDFeed(ctx, base, feedDir, name); err != nil {
				return 0, fmt.Errorf("NVD %s feed: %w", name, err)
			}
			updated[name] = struct{}{}
		}
	}
	modifiedHash, err := m.ensureNVDFeed(ctx, base, feedDir, "modified")
	if err != nil {
		return 0, fmt.Errorf("NVD modified feed: %w", err)
	}
	if !full && !stale {
		applied, _ := os.ReadFile(filepath.Join(feedDir, "modified.applied"))
		if strings.TrimSpace(string(applied)) == modifiedHash {
			if err := atomicWrite(filepath.Join(m.cveCacheDir(), ".last_updated"), []byte(now.Format(time.RFC3339)+"\n"), 0640); err != nil {
				return 0, fmt.Errorf("update NVD freshness marker: %w", err)
			}
			m.lastSync = now
			return 0, nil
		}
	}
	updated["modified"] = struct{}{}

	feeds := make([]string, 0, len(updated))
	for name := range updated {
		feeds = append(feeds, name)
	}
	sort.Strings(feeds)
	entries := make(map[string]CVEEntry, len(m.entries))
	records := make(map[string]json.RawMessage)
	if !full {
		for id, entry := range m.entries {
			entries[id] = entry
		}
		previous, err := readNVDCache(filepath.Join(m.cveCacheDir(), "nvd.json"))
		if err != nil {
			return 0, fmt.Errorf("read existing NVD cache before merge: %w", err)
		}
		for _, record := range previous.Records {
			var parsed nvdCVE
			if err := json.Unmarshal(record, &parsed); err != nil {
				return 0, fmt.Errorf("decode existing NVD cache record: %w", err)
			}
			records[strings.ToUpper(parsed.ID)] = append(json.RawMessage(nil), record...)
		}
	}
	skipped, firstSkipped := 0, ""
	defer func() {
		if skipped > 0 {
			slog.Warn("skipped NVD records with invalid timestamps", "count", skipped, "first_cve_id", firstSkipped)
		}
	}()
	for _, name := range feeds {
		data, err := readNVDGzip(filepath.Join(feedDir, "nvdcve-2.0-"+name+".json.gz"))
		if err != nil {
			return 0, fmt.Errorf("read verified NVD %s feed: %w", name, err)
		}
		var feed nvdFeed
		if err := json.Unmarshal(data, &feed); err != nil {
			return 0, fmt.Errorf("decode NVD %s feed: %w", name, err)
		}
		if feed.Vulnerabilities == nil {
			return 0, fmt.Errorf("NVD %s feed omitted vulnerabilities", name)
		}
		valid := 0
		for _, item := range feed.Vulnerabilities {
			var parsed nvdCVE
			if err := json.Unmarshal(item.CVE, &parsed); err != nil {
				return 0, fmt.Errorf("decode NVD %s CVE record: %w", name, err)
			}
			entry, ok, invalidTimestamp := normalizeNVDEntry(parsed)
			if invalidTimestamp {
				skipped++
				if firstSkipped == "" {
					firstSkipped = strings.ToUpper(strings.TrimSpace(parsed.ID))
				}
			}
			if ok {
				entries[entry.ID] = entry
				records[entry.ID] = append(json.RawMessage(nil), item.CVE...)
				valid++
			}
		}
		if len(feed.Vulnerabilities) > 0 && valid == 0 {
			return 0, fmt.Errorf("NVD %s feed contained no valid records", name)
		}
	}
	if len(entries) == 0 {
		return 0, fmt.Errorf("NVD feeds contain no valid CVE records")
	}
	cache := nvdCache{LastUpdated: now, Entries: make([]CVEEntry, 0, len(entries)), Records: make([]json.RawMessage, 0, len(records))}
	for _, entry := range entries {
		cache.Entries = append(cache.Entries, entry)
	}
	sort.Slice(cache.Entries, func(i, j int) bool { return cache.Entries[i].ID < cache.Entries[j].ID })
	for _, record := range records {
		cache.Records = append(cache.Records, record)
	}
	sort.Slice(cache.Records, func(i, j int) bool { return string(cache.Records[i]) < string(cache.Records[j]) })
	if err := m.writeNVDCache(cache, modifiedHash); err != nil {
		return 0, err
	}
	added := 0
	for id := range entries {
		if _, ok := m.entries[id]; !ok {
			added++
		}
	}
	m.entries, m.lastSync = entries, now
	return added, nil
}

func (m *CVEManager) ensureNVDFeed(ctx context.Context, base *url.URL, dir, name string) (string, error) {
	feedBase := *base
	feedBase.Path = strings.TrimRight(feedBase.Path, "/") + "/nvdcve-2.0-" + name
	metaURL := feedBase.String() + ".meta"
	metaBytes, status, err := m.fetchNVD(ctx, metaURL, 1<<20)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", nvdHTTPError(status, metaURL)
	}
	meta, err := parseNVDMeta(metaBytes)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "nvdcve-2.0-"+name+".json.gz")
	metaPath := path + ".meta"
	if existing, err := os.ReadFile(metaPath); err == nil {
		old, parseErr := parseNVDMeta(existing)
		if parseErr == nil && old.SHA256 == meta.SHA256 {
			if info, statErr := os.Stat(path); statErr == nil && info.Size() == old.GzipSize {
				cached, err := readNVDGzip(path)
				if err == nil && int64(len(cached)) == old.Size {
					digest := sha256.Sum256(cached)
					if hex.EncodeToString(digest[:]) == meta.SHA256 {
						return meta.SHA256, nil
					}
				}
			}
		}
	}

	gzURL := feedBase.String() + ".json.gz"
	stagedPath, status, err := fetchNVDToDir(ctx, m, gzURL, dir, nvdMaxFeedBytes)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", nvdHTTPError(status, gzURL)
	}
	defer func() { _ = os.Remove(stagedPath) }()
	plain, err := readNVDGzip(stagedPath)
	if err != nil {
		return "", fmt.Errorf("read staged NVD gzip feed: %w", err)
	}
	info, err := os.Stat(stagedPath)
	if err != nil {
		return "", fmt.Errorf("inspect staged NVD gzip feed: %w", err)
	}
	if info.Size() != meta.GzipSize || int64(len(plain)) != meta.Size {
		return "", fmt.Errorf("NVD feed size does not match metadata")
	}
	digest := sha256.Sum256(plain)
	if hex.EncodeToString(digest[:]) != meta.SHA256 {
		return "", fmt.Errorf("NVD feed checksum mismatch")
	}
	if err := os.Chmod(stagedPath, 0640); err != nil {
		return "", fmt.Errorf("set verified NVD feed permissions: %w", err)
	}
	if err := os.Rename(stagedPath, path); err != nil {
		return "", fmt.Errorf("cache verified NVD feed: %w", err)
	}
	if err := atomicWrite(metaPath, metaBytes, 0640); err != nil {
		return "", fmt.Errorf("cache NVD feed metadata: %w", err)
	}
	return meta.SHA256, nil
}

func fetchNVDToDir(parent context.Context, m *CVEManager, endpoint, dir string, limit int64) (string, int, error) {
	ctx, cancel := context.WithTimeout(parent, nvdRequestLimit)
	defer cancel()
	req, err := requestid.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", 0, fmt.Errorf("create NVD feed request: %w", err)
	}
	req.Header.Set("User-Agent", version.ServerUserAgent())
	resp, err := m.client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("request NVD feed: %w", err)
	}
	defer closeutil.Close(resp.Body)
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", resp.StatusCode, nil
	}
	if resp.ContentLength > limit {
		return "", 0, fmt.Errorf("NVD response exceeds size limit")
	}
	if err := os.MkdirAll(dir, 0750); err != nil {
		return "", 0, fmt.Errorf("create NVD staging directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return "", 0, fmt.Errorf("NVD staging path is not a directory")
	}
	stage, err := os.CreateTemp(dir, ".nvd-feed-*.tmp")
	if err != nil {
		return "", 0, fmt.Errorf("create NVD staging file: %w", err)
	}
	stagePath := stage.Name()
	removeStage := true
	defer func() {
		if removeStage {
			_ = os.Remove(stagePath)
		}
	}()
	if err := stage.Chmod(0600); err != nil {
		return "", 0, fmt.Errorf("protect NVD staging file: %w", errors.Join(err, stage.Close()))
	}
	written, copyErr := io.Copy(stage, io.LimitReader(resp.Body, limit+1))
	if copyErr != nil {
		return "", 0, fmt.Errorf("write NVD staged feed: %w", errors.Join(copyErr, stage.Close()))
	}
	if written > limit {
		return "", 0, errors.Join(errors.New("NVD response exceeds size limit"), stage.Close())
	}
	if err := stage.Sync(); err != nil {
		return "", 0, fmt.Errorf("sync NVD staged feed: %w", errors.Join(err, stage.Close()))
	}
	if err := stage.Close(); err != nil {
		return "", 0, fmt.Errorf("close NVD staged feed: %w", err)
	}
	removeStage = false
	return stagePath, resp.StatusCode, nil
}

func (m *CVEManager) fetchNVD(parent context.Context, endpoint string, limit int64) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(parent, nvdRequestLimit)
	defer cancel()
	req, err := requestid.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("create NVD request: %w", err)
	}
	req.Header.Set("User-Agent", version.ServerUserAgent())
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("request NVD feed: %w", err)
	}
	defer closeutil.Close(resp.Body)
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, resp.StatusCode, nil
	}
	if resp.ContentLength > limit {
		return nil, 0, fmt.Errorf("NVD response exceeds size limit")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, 0, fmt.Errorf("read NVD response: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, 0, fmt.Errorf("NVD response exceeds size limit")
	}
	return body, resp.StatusCode, nil
}

func nvdHTTPError(status int, endpoint string) error {
	if status == http.StatusNotFound || status == http.StatusGone {
		return &sourceGoneError{status: status, url: endpoint}
	}
	if sourceConfigurationStatus(status) {
		return &sourceConfigurationError{status: status, url: endpoint}
	}
	return fmt.Errorf("NVD returned HTTP %d", status)
}

func parseNVDMeta(data []byte) (nvdMeta, error) {
	meta := nvdMeta{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch key {
		case "lastmodifieddate":
			parsed, err := time.Parse(time.RFC3339, value)
			if err != nil {
				return meta, fmt.Errorf("NVD metadata has invalid last-modified date")
			}
			meta.LastModifiedDate = parsed.UTC()
		case "size", "zipsize", "gzsize":
			size, err := strconv.ParseInt(value, 10, 64)
			if err != nil || size <= 0 {
				return meta, fmt.Errorf("NVD metadata has invalid %s", key)
			}
			switch key {
			case "size":
				meta.Size = size
			case "zipsize":
				meta.ZipSize = size
			case "gzsize":
				meta.GzipSize = size
			}
		case "sha256":
			meta.SHA256 = strings.ToLower(value)
		}
	}
	if meta.LastModifiedDate.IsZero() || meta.Size == 0 || meta.ZipSize == 0 || meta.GzipSize == 0 {
		return meta, fmt.Errorf("NVD metadata is missing required timestamps or sizes")
	}
	if len(meta.SHA256) != 64 {
		return meta, fmt.Errorf("NVD metadata has no valid SHA-256")
	}
	if _, err := hex.DecodeString(meta.SHA256); err != nil {
		return meta, fmt.Errorf("NVD metadata has invalid SHA-256")
	}
	return meta, nil
}

func readNVDGzip(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(f)
	r, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(r, nvdMaxFeedBytes+1))
	closeErr := r.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if int64(len(data)) > nvdMaxFeedBytes {
		return nil, fmt.Errorf("NVD feed exceeds size limit")
	}
	return data, nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".nvd-*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

type atomicFile struct {
	path string
	data []byte
	mode os.FileMode
}

func atomicWriteBatch(files []atomicFile) error {
	type stagedFile struct {
		atomicFile
		stagePath string
		previous  []byte
		existed   bool
	}
	staged := make([]stagedFile, 0, len(files))
	cleanup := func() {
		for _, file := range staged {
			_ = os.Remove(file.stagePath)
		}
	}
	for _, file := range files {
		previous, readErr := os.ReadFile(file.path)
		existed := readErr == nil
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			cleanup()
			return fmt.Errorf("read prior NVD file %s: %w", filepath.Base(file.path), readErr)
		}
		tmp, err := os.CreateTemp(filepath.Dir(file.path), ".nvd-*.tmp")
		if err != nil {
			cleanup()
			return fmt.Errorf("stage NVD file %s: %w", filepath.Base(file.path), err)
		}
		stagePath := tmp.Name()
		if err := tmp.Chmod(file.mode); err != nil {
			_ = tmp.Close()
			_ = os.Remove(stagePath)
			cleanup()
			return err
		}
		if _, err := tmp.Write(file.data); err != nil {
			_ = tmp.Close()
			_ = os.Remove(stagePath)
			cleanup()
			return err
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			_ = os.Remove(stagePath)
			cleanup()
			return err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(stagePath)
			cleanup()
			return err
		}
		staged = append(staged, stagedFile{atomicFile: file, stagePath: stagePath, previous: previous, existed: existed})
	}
	committed := 0
	for index, file := range staged {
		if err := os.Rename(file.stagePath, file.path); err != nil {
			var rollbackErr error
			for rollbackIndex := committed - 1; rollbackIndex >= 0; rollbackIndex-- {
				old := staged[rollbackIndex]
				if old.existed {
					rollbackErr = errors.Join(rollbackErr, atomicWrite(old.path, old.previous, old.mode))
				} else {
					rollbackErr = errors.Join(rollbackErr, os.Remove(old.path))
				}
			}
			cleanup()
			return errors.Join(fmt.Errorf("replace NVD file %s: %w", filepath.Base(file.path), err), rollbackErr)
		}
		committed = index + 1
	}
	cleanup()
	return nil
}

func (m *CVEManager) writeNVDCache(cache nvdCache, modifiedHash string) error {
	if len(cache.Entries) == 0 || len(cache.Records) == 0 {
		return fmt.Errorf("NVD cache has no valid CVE records")
	}
	dir := m.cveCacheDir()
	if err := os.MkdirAll(dir, 0750); err != nil {
		return fmt.Errorf("create NVD cache directory: %w", err)
	}
	data, err := json.Marshal(cache.Records)
	if err != nil {
		return fmt.Errorf("encode NVD cache: %w", err)
	}
	if int64(len(data)) > nvdMaxCacheBytes {
		return fmt.Errorf("NVD cache exceeds size limit")
	}
	var validated []json.RawMessage
	if err := json.Unmarshal(data, &validated); err != nil || len(validated) != len(cache.Records) {
		return fmt.Errorf("validate merged NVD cache: invalid JSON records")
	}
	return atomicWriteBatch([]atomicFile{
		{path: filepath.Join(dir, "nvd.json"), data: data, mode: 0640},
		{path: filepath.Join(dir, ".last_updated"), data: []byte(cache.LastUpdated.UTC().Format(time.RFC3339) + "\n"), mode: 0640},
		{path: filepath.Join(m.securityDataDir(), "cve", "feeds", "modified.applied"), data: []byte(modifiedHash + "\n"), mode: 0600},
	})
}

func normalizeNVDEntry(cve nvdCVE) (CVEEntry, bool, bool) {
	id := strings.ToUpper(strings.TrimSpace(cve.ID))
	if !validCVEID(id) {
		return CVEEntry{}, false, false
	}
	published, publishedOK := normalizeNVDTimestamp(cve.Published)
	modified, modifiedOK := normalizeNVDTimestamp(cve.LastModified)
	if !publishedOK || !modifiedOK {
		return CVEEntry{}, false, true
	}
	entry := CVEEntry{ID: id, Published: published, Modified: modified}
	for _, d := range cve.Descriptions {
		if d.Lang == "en" && d.Value != "" {
			entry.Description = d.Value
			break
		}
	}
	if entry.Description == "" && len(cve.Descriptions) > 0 {
		entry.Description = cve.Descriptions[0].Value
	}
	for _, group := range [][]nvdMetric{cve.Metrics.V40, cve.Metrics.V31, cve.Metrics.V30, cve.Metrics.V2} {
		if len(group) == 0 {
			continue
		}
		entry.CVSS = group[0].CVSS.BaseScore
		entry.Severity = strings.ToUpper(group[0].CVSS.BaseSeverity)
		if entry.Severity == "" {
			entry.Severity = strings.ToUpper(group[0].CVSS.Severity)
		}
		break
	}
	for _, ref := range cve.References {
		if ref.URL != "" {
			entry.References = append(entry.References, ref.URL)
		}
	}
	var walk func(nvdNode)
	walk = func(node nvdNode) {
		for _, match := range node.Matches {
			if match.Criteria == "" {
				continue
			}
			value := match.Criteria
			for _, bound := range []struct{ name, value string }{{"start including", match.VersionStartIncluding}, {"start excluding", match.VersionStartExcluding}, {"end including", match.VersionEndIncluding}, {"end excluding", match.VersionEndExcluding}} {
				if bound.value != "" {
					value += " (" + bound.name + " " + bound.value + ")"
				}
			}
			entry.Affected = append(entry.Affected, value)
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	for _, config := range cve.Configurations {
		for _, node := range config.Nodes {
			walk(node)
		}
	}
	return entry, true, false
}

func normalizeNVDTimestamp(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		parsed, err = time.ParseInLocation("2006-01-02T15:04:05.999999999", value, time.UTC)
	}
	if err != nil {
		return "", false
	}
	return parsed.UTC().Format(time.RFC3339Nano), true
}

func readNVDCache(path string) (nvdCache, error) {
	var cache nvdCache
	f, err := os.Open(path)
	if err != nil {
		return cache, err
	}
	defer closeutil.Close(f)
	info, err := f.Stat()
	if err != nil {
		return cache, err
	}
	if info.Size() > nvdMaxCacheBytes {
		return cache, fmt.Errorf("NVD cache exceeds size limit")
	}
	dec := json.NewDecoder(io.LimitReader(f, nvdMaxCacheBytes+1))
	var records []json.RawMessage
	if err := dec.Decode(&records); err != nil {
		return cache, err
	}
	if records == nil {
		return cache, fmt.Errorf("NVD cache has no vulnerability list")
	}
	if len(records) == 0 {
		return cache, fmt.Errorf("NVD cache has no valid CVE records")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return cache, fmt.Errorf("NVD cache has trailing data")
	}
	for _, record := range records {
		var parsed nvdCVE
		if err := json.Unmarshal(record, &parsed); err != nil {
			return cache, fmt.Errorf("NVD cache contains an invalid CVE record: %w", err)
		}
		entry, ok, invalidTimestamp := normalizeNVDEntry(parsed)
		if !ok || invalidTimestamp {
			return cache, fmt.Errorf("NVD cache contains an invalid CVE record")
		}
		cache.Entries = append(cache.Entries, entry)
	}
	cache.Records = records
	marker, err := os.ReadFile(filepath.Join(filepath.Dir(path), ".last_updated"))
	if err == nil {
		cache.LastUpdated, _ = time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
	}
	return cache, nil
}
