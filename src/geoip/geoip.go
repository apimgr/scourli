package geoip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/sourcehealth"
	"github.com/apimgr/scourli/src/common/version"
)

// Database URLs from canonical sapics/ip-location-db release assets.
const (
	ASNURL      = "https://github.com/sapics/ip-location-db/releases/download/latest/origin-asn.mmdb"
	CountryURL  = "https://github.com/sapics/ip-location-db/releases/download/latest/user-country.mmdb"
	CityIPv4URL = "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv4.mmdb"
	CityIPv6URL = "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv6.mmdb"
)

// On-disk file names for the downloaded databases.
const (
	asnFile      = "origin-asn.mmdb"
	countryFile  = "user-country.mmdb"
	cityIPv4File = "dbip-city-ipv4.mmdb"
	cityIPv6File = "dbip-city-ipv6.mmdb"
)

// legacyFiles are database files written by earlier revisions of this package.
// They are removed on load so the data directory never keeps a stale database
// around, notably the retired "whois" pseudo-database that AI.md PART 19
// forbids: no such dataset exists in ip-location-db.
var legacyFiles = []string{"whois.mmdb", "city.mmdb", "asn.mmdb", "country.mmdb", "city-ipv4.mmdb", "city-ipv6.mmdb"}

// Lookup represents a GeoIP lookup service using MMDB format
type Lookup struct {
	mu        sync.RWMutex
	countryDB *mmdbReader
	asnDB     *mmdbReader
	// City data is split by IP version upstream, so one reader per version
	cityDB4              *mmdbReader
	cityDB6              *mmdbReader
	loaded               bool
	dbDir                string
	countries            map[string]*Country
	lastUpdate           time.Time
	config               *GeoIPConfig
	httpClient           *http.Client
	degraded             map[string]bool
	permanentGone        map[string]bool
	configurationFailure map[string]bool
}

type geoIPSourceGoneError struct {
	status int
	url    string
}

func (e *geoIPSourceGoneError) Error() string {
	return fmt.Sprintf("download failed: status %d", e.status)
}

type geoIPSourceConfigurationError struct {
	status int
	url    string
}

func (e *geoIPSourceConfigurationError) Error() string {
	return fmt.Sprintf("download failed: HTTP %d indicates invalid source credentials or method configuration", e.status)
}

// Country represents country information
type Country struct {
	Code      string `json:"code"`
	Name      string `json:"name"`
	Continent string `json:"continent"`
}

// GeoIPResult represents a GeoIP lookup result
type GeoIPResult struct {
	IP          string  `json:"ip"`
	CountryCode string  `json:"country_code"`
	CountryName string  `json:"country_name"`
	Continent   string  `json:"continent"`
	City        string  `json:"city,omitempty"`
	Region      string  `json:"region,omitempty"`
	PostalCode  string  `json:"postal_code,omitempty"`
	Latitude    float64 `json:"latitude,omitempty"`
	Longitude   float64 `json:"longitude,omitempty"`
	Timezone    string  `json:"timezone,omitempty"`
	ASN         uint    `json:"asn,omitempty"`
	// Autonomous system holder name from the ASN database. This is BGP/RIR
	// data, never an RDAP/WHOIS registrant record (AI.md PART 19).
	ASNOrg string `json:"asn_org,omitempty"`
	// Private reports an RFC 1918 / RFC 4193 / loopback address, which is
	// never geo-located per AI.md PART 19
	Private      bool `json:"private"`
	Found        bool `json:"found"`
	LookupFailed bool `json:"-"`
}

// GeoIPConfig holds the runtime GeoIP settings the lookup service needs.
// The operator-facing schema lives in config.GeoIPConfig (server.yml).
type GeoIPConfig struct {
	Dir              string   `yaml:"dir"`
	DenyCountries    []string `yaml:"deny_countries"`
	AllowedCountries []string `yaml:"allow_countries"`
	// Database selection exists only as an internal test seam; production uses
	// the fixed ASN, Country, and City dataset set required by AI.md PART 19.
	ASN     bool `yaml:"asn"`
	Country bool `yaml:"country"`
	City    bool `yaml:"city"`
}

// DefaultGeoIPConfig returns default GeoIP configuration.
// Per AI.md PART 19: GeoIP is always active; dir is resolved at runtime from
// {data_dir}/security/geoip. All three databases are always loaded.
func DefaultGeoIPConfig() *GeoIPConfig {
	return &GeoIPConfig{
		Dir:              "",
		DenyCountries:    []string{},
		AllowedCountries: []string{},
		ASN:              true,
		Country:          true,
		City:             true,
	}
}

// NewLookup creates a new GeoIP lookup service
func NewLookup(cfg *GeoIPConfig) *Lookup {
	if cfg == nil {
		cfg = DefaultGeoIPConfig()
	}

	l := &Lookup{
		countries:            make(map[string]*Country),
		dbDir:                cfg.Dir,
		config:               cfg,
		httpClient:           commonhttputil.RetryingClient(&http.Client{Timeout: 5 * time.Minute}),
		degraded:             make(map[string]bool),
		permanentGone:        make(map[string]bool),
		configurationFailure: make(map[string]bool),
	}

	// Initialize country names
	l.initCountries()

	return l
}

// LoadDatabases loads the fixed MMDB dataset set. Source and file failures
// degrade GeoIP lookup without preventing the server from starting.
func (l *Lookup) LoadDatabases() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.config == nil {
		return fmt.Errorf("config not set")
	}

	// Ensure directory exists
	if err := os.MkdirAll(l.dbDir, 0755); err != nil {
		return fmt.Errorf("failed to create geoip directory: %w", err)
	}

	if err := l.removeLegacyFiles(); err != nil {
		return err
	}

	var loadErrors []string

	// Databases enabled in config, in load order
	databases := []struct {
		enabled bool
		name    string
		url     string
		file    string
		marker  string
		target  **mmdbReader
	}{
		{l.config.Country, "country", CountryURL, countryFile, "country.last_updated", &l.countryDB},
		{l.config.ASN, "asn", ASNURL, asnFile, "asn.last_updated", &l.asnDB},
		{l.config.City, "city ipv4", CityIPv4URL, cityIPv4File, "dbip-city-ipv4.last_updated", &l.cityDB4},
		{l.config.City, "city ipv6", CityIPv6URL, cityIPv6File, "dbip-city-ipv6.last_updated", &l.cityDB6},
	}

	for _, db := range databases {
		if !db.enabled {
			continue
		}
		path := filepath.Join(l.dbDir, db.file)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if downloadErr := l.downloadDatabase(context.Background(), db.url, path); downloadErr != nil {
				l.degraded[geoIPDatabaseID(db.name)] = true
				var gone *geoIPSourceGoneError
				if errors.As(downloadErr, &gone) {
					name := geoIPDatabaseID(db.name)
					l.permanentGone[name] = true
					sourcehealth.WarnGone("geoip_"+name, gone.status, gone.url)
				} else {
					var configurationFailure *geoIPSourceConfigurationError
					if errors.As(downloadErr, &configurationFailure) {
						name := geoIPDatabaseID(db.name)
						l.configurationFailure[name] = true
						sourcehealth.WarnConfiguration("geoip_"+name, configurationFailure.status, configurationFailure.url)
					}
				}
				loadErrors = append(loadErrors, fmt.Sprintf("%s: %v", db.name, downloadErr))
				continue
			} else {
				if markerErr := writeLastUpdated(filepath.Join(l.dbDir, db.marker), time.Now().UTC()); markerErr != nil {
					l.degraded[geoIPDatabaseID(db.name)] = true
					loadErrors = append(loadErrors, fmt.Sprintf("%s freshness marker: %v", db.name, markerErr))
				} else {
					delete(l.degraded, geoIPDatabaseID(db.name))
				}
			}
		}
		if err := validateGeoIPDatabase(path, db.file); err != nil {
			l.degraded[geoIPDatabaseID(db.name)] = true
			loadErrors = append(loadErrors, fmt.Sprintf("%s validation: %v", db.name, err))
			continue
		}
		reader, err := openMMDB(path)
		if err != nil {
			l.degraded[geoIPDatabaseID(db.name)] = true
			loadErrors = append(loadErrors, fmt.Sprintf("%s load: %v", db.name, err))
			continue
		}
		*db.target = reader
		name := geoIPDatabaseID(db.name)
		delete(l.permanentGone, name)
		delete(l.configurationFailure, name)
		sourcehealth.ClearFailure("geoip_" + name)
		if !l.degraded[name] {
			delete(l.degraded, name)
		}
	}

	// Keep independent datasets available even if the country source is down.
	l.loaded = l.hasLoadedDatabase()
	l.lastUpdate = time.Now()
	if len(loadErrors) > 0 {
		slog.Warn("GeoIP database load incomplete; lookup will fail open for unavailable datasets", "errors", strings.Join(loadErrors, "; "))
	}

	return nil
}

// removeLegacyFiles deletes database files written by earlier revisions so a
// retired dataset is never left behind in the GeoIP directory.
func (l *Lookup) removeLegacyFiles() error {
	var removeErrors []error
	for _, name := range legacyFiles {
		path := filepath.Join(l.dbDir, name)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			removeErrors = append(removeErrors, fmt.Errorf("remove legacy GeoIP database %s: %w", name, err))
		}
	}
	return errors.Join(removeErrors...)
}

// downloadDatabase downloads and validates an MMDB database before publication.
func (l *Lookup) downloadDatabase(ctx context.Context, url, destPath string, sourceFile ...string) error {
	client := l.httpClient
	if client == nil {
		client = commonhttputil.RetryingClient(&http.Client{Timeout: 5 * time.Minute})
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create GeoIP download request: %w", err)
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	resp, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		closeErr := resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			return errors.Join(&geoIPSourceGoneError{status: resp.StatusCode, url: url}, closeErr)
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusMethodNotAllowed {
			return errors.Join(&geoIPSourceConfigurationError{status: resp.StatusCode, url: url}, closeErr)
		}
		return errors.Join(fmt.Errorf("download failed: status %d", resp.StatusCode), closeErr)
	}
	tmp, err := os.CreateTemp(filepath.Dir(destPath), ".geoip-download-*")
	if err != nil {
		_ = resp.Body.Close()
		return fmt.Errorf("failed to create temporary GeoIP database: %w", err)
	}
	tmpPath := tmp.Name()
	removeCandidate := func() {
		if removeErr := os.Remove(tmpPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			slog.Warn("failed to remove temporary GeoIP database", "path", tmpPath, "error", removeErr)
		}
	}
	_, copyErr := io.Copy(tmp, resp.Body)
	bodyCloseErr := resp.Body.Close()
	fileCloseErr := tmp.Close()
	if copyErr != nil || bodyCloseErr != nil || fileCloseErr != nil {
		removeCandidate()
		return fmt.Errorf("failed to write GeoIP database: %w", errors.Join(copyErr, bodyCloseErr, fileCloseErr))
	}
	validationName := filepath.Base(destPath)
	if len(sourceFile) > 0 && sourceFile[0] != "" {
		validationName = sourceFile[0]
	}
	if err := validateGeoIPDatabase(tmpPath, validationName); err != nil {
		removeCandidate()
		return fmt.Errorf("validate downloaded GeoIP database: %w", err)
	}
	if err := publishGeoIPCandidate(tmpPath, destPath); err != nil {
		return err
	}
	return nil
}

func publishGeoIPCandidate(candidatePath, destPath string) error {
	if err := os.Rename(candidatePath, destPath); err != nil {
		_ = os.Remove(candidatePath)
		return fmt.Errorf("failed to install GeoIP database: %w", err)
	}
	return nil
}

func validateGeoIPDatabase(path, filename string) error {
	database, err := openMMDB(path)
	if err != nil {
		return err
	}
	defer database.Close()
	metadata := database.metadata
	expectedType := ""
	expectedIPVersion := uint16(0)
	switch filename {
	case asnFile:
		expectedType = "ASN (compat=GeoLite2-ASN)"
	case countryFile:
		expectedType = "Country (compat=GeoLite2-Country)"
	case cityIPv4File:
		expectedType = "city ipv4"
		expectedIPVersion = 4
	case cityIPv6File:
		expectedType = "city ipv6"
		expectedIPVersion = 6
	default:
		return fmt.Errorf("unrecognized GeoIP database filename %q", filename)
	}
	if metadata == nil || metadata.NodeCount == 0 || metadata.DatabaseType == "" ||
		(metadata.IPVersion != 4 && metadata.IPVersion != 6) ||
		(metadata.RecordSize != 24 && metadata.RecordSize != 28 && metadata.RecordSize != 32) ||
		metadata.BinaryFormatMajorVersion != 2 || metadata.BuildEpoch == 0 ||
		metadata.BuildEpoch > uint64(time.Now().Add(24*time.Hour).Unix()) {
		return fmt.Errorf("MMDB metadata is incomplete or out of range")
	}
	if metadata.DatabaseType != expectedType {
		return fmt.Errorf("MMDB database_type %q does not match expected %q", metadata.DatabaseType, expectedType)
	}
	if expectedIPVersion != 0 && metadata.IPVersion != expectedIPVersion {
		return fmt.Errorf("MMDB IP version %d does not match expected %d", metadata.IPVersion, expectedIPVersion)
	}
	publicAddress := net.ParseIP("8.8.8.8")
	if metadata.IPVersion == 6 {
		publicAddress = net.ParseIP("2001:4860:4860::8888")
	}
	var record interface{}
	if err := database.reader.Lookup(publicAddress, &record); err != nil {
		return fmt.Errorf("known public IP lookup failed: %w", err)
	}
	return nil
}

// UpdateDatabases updates all databases
func (l *Lookup) UpdateDatabases(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	if l.config == nil {
		return fmt.Errorf("config not set")
	}

	var updateErrors []string
	if err := l.removeLegacyFiles(); err != nil {
		updateErrors = append(updateErrors, err.Error())
	}

	databases := []struct {
		enabled bool
		name    string
		url     string
		file    string
		marker  string
		target  **mmdbReader
	}{
		{l.config.Country, "country", CountryURL, countryFile, "country.last_updated", &l.countryDB},
		{l.config.ASN, "asn", ASNURL, asnFile, "asn.last_updated", &l.asnDB},
		{l.config.City, "city ipv4", CityIPv4URL, cityIPv4File, "dbip-city-ipv4.last_updated", &l.cityDB4},
		{l.config.City, "city ipv6", CityIPv6URL, cityIPv6File, "dbip-city-ipv6.last_updated", &l.cityDB6},
	}

	for _, db := range databases {
		if err := ctx.Err(); err != nil {
			updateErrors = append(updateErrors, err.Error())
			break
		}
		if !db.enabled {
			continue
		}
		path := filepath.Join(l.dbDir, db.file)
		stageFile, err := os.CreateTemp(l.dbDir, ".geoip-update-*")
		if err != nil {
			updateErrors = append(updateErrors, fmt.Sprintf("%s staging file: %v", db.name, err))
			continue
		}
		stagePath := stageFile.Name()
		if err := stageFile.Close(); err != nil {
			if removeErr := os.Remove(stagePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				slog.Warn("failed to remove temporary GeoIP update file", "path", stagePath, "error", removeErr)
			}
			updateErrors = append(updateErrors, fmt.Sprintf("%s staging file close: %v", db.name, err))
			continue
		}
		if err := os.Remove(stagePath); err != nil {
			updateErrors = append(updateErrors, fmt.Sprintf("%s staging file prepare: %v", db.name, err))
			continue
		}
		if err := l.downloadDatabase(ctx, db.url, stagePath, db.file); err != nil {
			if ctx.Err() != nil {
				if removeErr := os.Remove(stagePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					slog.Warn("failed to remove temporary GeoIP update file", "path", stagePath, "error", removeErr)
				}
				return ctx.Err()
			}
			l.degraded[geoIPDatabaseID(db.name)] = true
			var gone *geoIPSourceGoneError
			if errors.As(err, &gone) {
				name := geoIPDatabaseID(db.name)
				l.permanentGone[name] = true
				sourcehealth.WarnGone("geoip_"+name, gone.status, gone.url)
			} else {
				var configurationFailure *geoIPSourceConfigurationError
				if errors.As(err, &configurationFailure) {
					name := geoIPDatabaseID(db.name)
					l.configurationFailure[name] = true
					sourcehealth.WarnConfiguration("geoip_"+name, configurationFailure.status, configurationFailure.url)
				}
			}
			if removeErr := os.Remove(stagePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				slog.Warn("failed to remove temporary GeoIP update file", "path", stagePath, "error", removeErr)
			}
			updateErrors = append(updateErrors, fmt.Sprintf("%s: %v", db.name, err))
			continue
		}
		reader, err := installValidatedDatabase(stagePath, path)
		if removeErr := os.Remove(stagePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			slog.Warn("failed to remove temporary GeoIP update file", "path", stagePath, "error", removeErr)
		}
		if err != nil {
			l.degraded[geoIPDatabaseID(db.name)] = true
			updateErrors = append(updateErrors, fmt.Sprintf("%s load: %v", db.name, err))
			continue
		}
		if *db.target != nil {
			(*db.target).Close()
		}
		*db.target = reader
		name := geoIPDatabaseID(db.name)
		delete(l.permanentGone, name)
		delete(l.configurationFailure, name)
		sourcehealth.ClearFailure("geoip_" + name)
		if err := writeLastUpdated(filepath.Join(l.dbDir, db.marker), time.Now().UTC()); err != nil {
			l.degraded[name] = true
			updateErrors = append(updateErrors, fmt.Sprintf("%s freshness marker: %v", db.name, err))
			continue
		}
		delete(l.degraded, name)
	}

	l.loaded = l.hasLoadedDatabase()
	l.lastUpdate = time.Now()

	if len(updateErrors) > 0 {
		return fmt.Errorf("update errors: %s", strings.Join(updateErrors, "; "))
	}

	return nil
}

// installValidatedDatabase verifies and atomically replaces a live database
// using a staging file from the same directory, retaining a rollback copy.
func installValidatedDatabase(stagePath, livePath string) (*mmdbReader, error) {
	if filepath.Clean(filepath.Dir(stagePath)) != filepath.Clean(filepath.Dir(livePath)) {
		return nil, fmt.Errorf("GeoIP staging file must be in the live database directory")
	}
	if err := validateGeoIPDatabase(stagePath, filepath.Base(livePath)); err != nil {
		return nil, fmt.Errorf("validate staged GeoIP database: %w", err)
	}

	_, statErr := os.Stat(livePath)
	hadPrevious := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect live GeoIP database: %w", statErr)
	}
	backupPath := ""
	var err error
	if hadPrevious {
		backupPath, err = copyGeoIPBackup(livePath)
		if err != nil {
			return nil, err
		}
	}
	rollback := func(cause error) error {
		var restoreErr error
		if hadPrevious {
			restoreErr = replaceGeoIPFile(backupPath, livePath)
		} else if removeErr := os.Remove(livePath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			restoreErr = removeErr
		}
		return errors.Join(cause, restoreErr)
	}
	if err := replaceGeoIPFile(stagePath, livePath); err != nil {
		if hadPrevious {
			if removeErr := os.Remove(backupPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				slog.Warn("failed to remove GeoIP rollback copy after publication failure", "path", backupPath, "error", removeErr)
			}
		}
		return nil, fmt.Errorf("publish GeoIP database: %w", err)
	}
	reader, err := openMMDB(livePath)
	if err != nil {
		return nil, rollback(fmt.Errorf("open published GeoIP database: %w", err))
	}
	if hadPrevious {
		if err := os.Remove(backupPath); err != nil {
			slog.Warn("failed to remove previous GeoIP database after update", "path", backupPath, "error", err)
		}
	}
	return reader, nil
}

func copyGeoIPBackup(livePath string) (string, error) {
	backup, err := os.CreateTemp(filepath.Dir(livePath), ".geoip-previous-*")
	if err != nil {
		return "", fmt.Errorf("create GeoIP rollback copy: %w", err)
	}
	backupPath := backup.Name()
	source, err := os.Open(livePath)
	if err != nil {
		return "", errors.Join(
			fmt.Errorf("open live GeoIP database for rollback copy: %w", err),
			backup.Close(),
			os.Remove(backupPath),
		)
	}
	_, copyErr := io.Copy(backup, source)
	syncErr := backup.Sync()
	closeSourceErr := source.Close()
	closeBackupErr := backup.Close()
	if copyErr != nil || syncErr != nil || closeSourceErr != nil || closeBackupErr != nil {
		var failures []error
		if copyErr != nil {
			failures = append(failures, fmt.Errorf("copy live GeoIP database for rollback: %w", copyErr))
		}
		if syncErr != nil {
			failures = append(failures, fmt.Errorf("sync GeoIP rollback copy: %w", syncErr))
		}
		if closeSourceErr != nil {
			failures = append(failures, fmt.Errorf("close live GeoIP database: %w", closeSourceErr))
		}
		if closeBackupErr != nil {
			failures = append(failures, fmt.Errorf("close GeoIP rollback copy: %w", closeBackupErr))
		}
		if removeErr := os.Remove(backupPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("remove failed GeoIP rollback copy: %w", removeErr))
		}
		return "", errors.Join(failures...)
	}
	return backupPath, nil
}

// isPrivateIP reports whether ip is a private, loopback, link-local, or
// unspecified address. Per AI.md PART 19 these are never geo-located.
func isPrivateIP(ip net.IP) bool {
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

// hasLoadedDatabase reports whether any independently useful dataset is open.
func (l *Lookup) hasLoadedDatabase() bool {
	return l.countryDB != nil || l.asnDB != nil || l.cityDB4 != nil || l.cityDB6 != nil
}

// Lookup looks up an IP address
func (l *Lookup) Lookup(ipStr string) *GeoIPResult {
	result := &GeoIPResult{
		IP:    ipStr,
		Found: false,
	}

	ip := net.ParseIP(ipStr)
	if ip == nil {
		return result
	}

	// Per AI.md PART 19: private/internal IPs (RFC 1918, RFC 4193, loopback,
	// link-local, unspecified) are NEVER looked up or country-blocked.
	if isPrivateIP(ip) {
		result.Private = true
		return result
	}

	l.mu.RLock()
	defer l.mu.RUnlock()

	if !l.loaded {
		return result
	}

	// Country lookup
	if l.countryDB != nil {
		countryCode, recordFound, lookupErr := l.countryDB.LookupCountryStatus(ip)
		if lookupErr != nil {
			result.LookupFailed = true
		} else if recordFound && countryCode != "" {
			result.CountryCode = countryCode
			result.Found = true
			if country, ok := l.countries[countryCode]; ok {
				result.CountryName = country.Name
				result.Continent = country.Continent
			}
		} else if recordFound {
			result.Found = false
		}
	}

	// ASN lookup
	if l.asnDB != nil {
		asn, org := l.asnDB.LookupASN(ip)
		result.ASN = asn
		result.ASNOrg = org
	}

	// City lookup — DB-IP publishes one database per IP version
	if cityDB := l.cityReader(ip); cityDB != nil {
		city, region, postal, lat, lon, tz := cityDB.LookupCity(ip)
		result.City = city
		result.Region = region
		result.PostalCode = postal
		result.Latitude = lat
		result.Longitude = lon
		result.Timezone = tz
	}

	return result
}

// cityReader returns the city database matching the address family of ip.
// Callers must hold at least a read lock.
func (l *Lookup) cityReader(ip net.IP) *mmdbReader {
	if ip.To4() != nil {
		return l.cityDB4
	}
	return l.cityDB6
}

// IsLoaded returns true if database is loaded
func (l *Lookup) IsLoaded() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.loaded
}

// HasCountryDatabase reports whether country-based request policies can be evaluated.
func (l *Lookup) HasCountryDatabase() bool {
	if l == nil {
		return false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.countryDB != nil
}

// LastUpdate returns the last update time
func (l *Lookup) LastUpdate() time.Time {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.lastUpdate
}

// DatabaseInfo returns public-safe metadata for loaded GeoIP database files.
func (l *Lookup) DatabaseInfo() map[string]any {
	databases := make([]map[string]any, 0, 4)
	if l == nil {
		return map[string]any{"databases": databases}
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	for _, item := range []struct {
		file   string
		reader *mmdbReader
	}{
		{countryFile, l.countryDB},
		{asnFile, l.asnDB},
		{cityIPv4File, l.cityDB4},
		{cityIPv6File, l.cityDB6},
	} {
		metadata := item.reader.metadataSnapshot()
		if metadata == nil {
			continue
		}
		info, err := os.Stat(filepath.Join(l.dbDir, item.file))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		databases = append(databases, map[string]any{
			"file":          item.file,
			"database_type": metadata.DatabaseType,
			"build_epoch":   metadata.BuildEpoch,
			"size":          info.Size(),
		})
	}
	return map[string]any{"databases": databases}
}

// DatabaseHealth reports configured MMDB datasets using only public-safe states.
func (l *Lookup) DatabaseHealth() map[string]string {
	result := make(map[string]string)
	if l == nil {
		return result
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.config == nil {
		return result
	}
	databases := []struct {
		name    string
		enabled bool
		reader  *mmdbReader
	}{
		{"country", l.config.Country, l.countryDB},
		{"asn", l.config.ASN, l.asnDB},
		{"city_ipv4", l.config.City, l.cityDB4},
		{"city_ipv6", l.config.City, l.cityDB6},
	}
	for _, database := range databases {
		if !database.enabled {
			continue
		}
		status := "degraded"
		if l.permanentGone[database.name] || l.configurationFailure[database.name] {
			result[database.name] = "error"
			continue
		}
		if database.reader != nil {
			markerErr := fmt.Errorf("GeoIP directory is not configured")
			var markerTime time.Time
			if l.dbDir != "" {
				markerTime, markerErr = readLastUpdated(filepath.Join(l.dbDir, geoIPMarkerName(database.name)))
			}
			stale := markerErr != nil || time.Since(markerTime) > 21*24*time.Hour
			if !stale && !l.degraded[database.name] {
				status = "ok"
			}
		}
		result[database.name] = status
	}
	return result
}

// readLastUpdated returns one database marker's UTC update time. Missing or
// malformed markers are treated as stale by DatabaseHealth.
func readLastUpdated(path string) (time.Time, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, err
	}
	updated, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil {
		return time.Time{}, fmt.Errorf("parse GeoIP freshness marker: %w", err)
	}
	return updated.UTC(), nil
}

// geoIPMarkerName maps the internal health-check name to its database marker.
func geoIPMarkerName(database string) string {
	switch database {
	case "country":
		return "country.last_updated"
	case "asn":
		return "asn.last_updated"
	case "city ipv4", "city_ipv4":
		return "dbip-city-ipv4.last_updated"
	case "city ipv6", "city_ipv6":
		return "dbip-city-ipv6.last_updated"
	default:
		return database + ".last_updated"
	}
}

func geoIPDatabaseID(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), " ", "_")
}

// writeLastUpdated atomically records one database's successful replacement.
func writeLastUpdated(path string, updated time.Time) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".last_updated-*")
	if err != nil {
		return fmt.Errorf("create GeoIP freshness marker: %w", err)
	}
	tmpPath := file.Name()
	removeTemp := func() {
		if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("failed to remove temporary GeoIP freshness marker", "error", err)
		}
	}
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		removeTemp()
		return fmt.Errorf("set GeoIP freshness marker permissions: %w", err)
	}
	if _, err := fmt.Fprintln(file, updated.UTC().Format(time.RFC3339)); err != nil {
		_ = file.Close()
		removeTemp()
		return fmt.Errorf("write GeoIP freshness marker: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		removeTemp()
		return fmt.Errorf("sync GeoIP freshness marker: %w", err)
	}
	if err := file.Close(); err != nil {
		removeTemp()
		return fmt.Errorf("close GeoIP freshness marker: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		removeTemp()
		return fmt.Errorf("install GeoIP freshness marker: %w", err)
	}
	return nil
}

// GetCountry returns country info by code
func (l *Lookup) GetCountry(code string) *Country {
	if c, ok := l.countries[strings.ToUpper(code)]; ok {
		return c
	}
	return nil
}

// IsBlocked checks if an IP is from a blocked country
func (l *Lookup) IsBlocked(ipStr string, blockedCountries []string) bool {
	if len(blockedCountries) == 0 {
		return false
	}

	result := l.Lookup(ipStr)
	if !result.Found {
		return false
	}

	for _, blocked := range blockedCountries {
		if strings.EqualFold(result.CountryCode, blocked) {
			return true
		}
	}
	return false
}

// IsAllowed checks if an IP is from an allowed country
func (l *Lookup) IsAllowed(ipStr string, allowedCountries []string) bool {
	// No restrictions when allowedCountries is empty
	if len(allowedCountries) == 0 {
		return true
	}

	result := l.Lookup(ipStr)
	// Allow if country unknown
	if !result.Found {
		return true
	}

	for _, allowed := range allowedCountries {
		if strings.EqualFold(result.CountryCode, allowed) {
			return true
		}
	}
	return false
}

// Close closes all database connections
func (l *Lookup) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.countryDB != nil {
		l.countryDB.Close()
		l.countryDB = nil
	}
	if l.asnDB != nil {
		l.asnDB.Close()
		l.asnDB = nil
	}
	if l.cityDB4 != nil {
		l.cityDB4.Close()
		l.cityDB4 = nil
	}
	if l.cityDB6 != nil {
		l.cityDB6.Close()
		l.cityDB6 = nil
	}
	l.loaded = false
}

// initCountries initializes the country name map
func (l *Lookup) initCountries() {
	l.countries = map[string]*Country{
		"AD": {Code: "AD", Name: "Andorra", Continent: "EU"},
		"AE": {Code: "AE", Name: "United Arab Emirates", Continent: "AS"},
		"AF": {Code: "AF", Name: "Afghanistan", Continent: "AS"},
		"AG": {Code: "AG", Name: "Antigua and Barbuda", Continent: "NA"},
		"AI": {Code: "AI", Name: "Anguilla", Continent: "NA"},
		"AL": {Code: "AL", Name: "Albania", Continent: "EU"},
		"AM": {Code: "AM", Name: "Armenia", Continent: "AS"},
		"AO": {Code: "AO", Name: "Angola", Continent: "AF"},
		"AQ": {Code: "AQ", Name: "Antarctica", Continent: "AN"},
		"AR": {Code: "AR", Name: "Argentina", Continent: "SA"},
		"AS": {Code: "AS", Name: "American Samoa", Continent: "OC"},
		"AT": {Code: "AT", Name: "Austria", Continent: "EU"},
		"AU": {Code: "AU", Name: "Australia", Continent: "OC"},
		"AW": {Code: "AW", Name: "Aruba", Continent: "NA"},
		"AZ": {Code: "AZ", Name: "Azerbaijan", Continent: "AS"},
		"BA": {Code: "BA", Name: "Bosnia and Herzegovina", Continent: "EU"},
		"BB": {Code: "BB", Name: "Barbados", Continent: "NA"},
		"BD": {Code: "BD", Name: "Bangladesh", Continent: "AS"},
		"BE": {Code: "BE", Name: "Belgium", Continent: "EU"},
		"BF": {Code: "BF", Name: "Burkina Faso", Continent: "AF"},
		"BG": {Code: "BG", Name: "Bulgaria", Continent: "EU"},
		"BH": {Code: "BH", Name: "Bahrain", Continent: "AS"},
		"BI": {Code: "BI", Name: "Burundi", Continent: "AF"},
		"BJ": {Code: "BJ", Name: "Benin", Continent: "AF"},
		"BM": {Code: "BM", Name: "Bermuda", Continent: "NA"},
		"BN": {Code: "BN", Name: "Brunei", Continent: "AS"},
		"BO": {Code: "BO", Name: "Bolivia", Continent: "SA"},
		"BR": {Code: "BR", Name: "Brazil", Continent: "SA"},
		"BS": {Code: "BS", Name: "Bahamas", Continent: "NA"},
		"BT": {Code: "BT", Name: "Bhutan", Continent: "AS"},
		"BW": {Code: "BW", Name: "Botswana", Continent: "AF"},
		"BY": {Code: "BY", Name: "Belarus", Continent: "EU"},
		"BZ": {Code: "BZ", Name: "Belize", Continent: "NA"},
		"CA": {Code: "CA", Name: "Canada", Continent: "NA"},
		"CD": {Code: "CD", Name: "DR Congo", Continent: "AF"},
		"CF": {Code: "CF", Name: "Central African Republic", Continent: "AF"},
		"CG": {Code: "CG", Name: "Congo", Continent: "AF"},
		"CH": {Code: "CH", Name: "Switzerland", Continent: "EU"},
		"CI": {Code: "CI", Name: "Ivory Coast", Continent: "AF"},
		"CL": {Code: "CL", Name: "Chile", Continent: "SA"},
		"CM": {Code: "CM", Name: "Cameroon", Continent: "AF"},
		"CN": {Code: "CN", Name: "China", Continent: "AS"},
		"CO": {Code: "CO", Name: "Colombia", Continent: "SA"},
		"CR": {Code: "CR", Name: "Costa Rica", Continent: "NA"},
		"CU": {Code: "CU", Name: "Cuba", Continent: "NA"},
		"CV": {Code: "CV", Name: "Cape Verde", Continent: "AF"},
		"CY": {Code: "CY", Name: "Cyprus", Continent: "EU"},
		"CZ": {Code: "CZ", Name: "Czechia", Continent: "EU"},
		"DE": {Code: "DE", Name: "Germany", Continent: "EU"},
		"DJ": {Code: "DJ", Name: "Djibouti", Continent: "AF"},
		"DK": {Code: "DK", Name: "Denmark", Continent: "EU"},
		"DM": {Code: "DM", Name: "Dominica", Continent: "NA"},
		"DO": {Code: "DO", Name: "Dominican Republic", Continent: "NA"},
		"DZ": {Code: "DZ", Name: "Algeria", Continent: "AF"},
		"EC": {Code: "EC", Name: "Ecuador", Continent: "SA"},
		"EE": {Code: "EE", Name: "Estonia", Continent: "EU"},
		"EG": {Code: "EG", Name: "Egypt", Continent: "AF"},
		"ER": {Code: "ER", Name: "Eritrea", Continent: "AF"},
		"ES": {Code: "ES", Name: "Spain", Continent: "EU"},
		"ET": {Code: "ET", Name: "Ethiopia", Continent: "AF"},
		"FI": {Code: "FI", Name: "Finland", Continent: "EU"},
		"FJ": {Code: "FJ", Name: "Fiji", Continent: "OC"},
		"FM": {Code: "FM", Name: "Micronesia", Continent: "OC"},
		"FR": {Code: "FR", Name: "France", Continent: "EU"},
		"GA": {Code: "GA", Name: "Gabon", Continent: "AF"},
		"GB": {Code: "GB", Name: "United Kingdom", Continent: "EU"},
		"GD": {Code: "GD", Name: "Grenada", Continent: "NA"},
		"GE": {Code: "GE", Name: "Georgia", Continent: "AS"},
		"GH": {Code: "GH", Name: "Ghana", Continent: "AF"},
		"GM": {Code: "GM", Name: "Gambia", Continent: "AF"},
		"GN": {Code: "GN", Name: "Guinea", Continent: "AF"},
		"GQ": {Code: "GQ", Name: "Equatorial Guinea", Continent: "AF"},
		"GR": {Code: "GR", Name: "Greece", Continent: "EU"},
		"GT": {Code: "GT", Name: "Guatemala", Continent: "NA"},
		"GW": {Code: "GW", Name: "Guinea-Bissau", Continent: "AF"},
		"GY": {Code: "GY", Name: "Guyana", Continent: "SA"},
		"HK": {Code: "HK", Name: "Hong Kong", Continent: "AS"},
		"HN": {Code: "HN", Name: "Honduras", Continent: "NA"},
		"HR": {Code: "HR", Name: "Croatia", Continent: "EU"},
		"HT": {Code: "HT", Name: "Haiti", Continent: "NA"},
		"HU": {Code: "HU", Name: "Hungary", Continent: "EU"},
		"ID": {Code: "ID", Name: "Indonesia", Continent: "AS"},
		"IE": {Code: "IE", Name: "Ireland", Continent: "EU"},
		"IL": {Code: "IL", Name: "Israel", Continent: "AS"},
		"IN": {Code: "IN", Name: "India", Continent: "AS"},
		"IQ": {Code: "IQ", Name: "Iraq", Continent: "AS"},
		"IR": {Code: "IR", Name: "Iran", Continent: "AS"},
		"IS": {Code: "IS", Name: "Iceland", Continent: "EU"},
		"IT": {Code: "IT", Name: "Italy", Continent: "EU"},
		"JM": {Code: "JM", Name: "Jamaica", Continent: "NA"},
		"JO": {Code: "JO", Name: "Jordan", Continent: "AS"},
		"JP": {Code: "JP", Name: "Japan", Continent: "AS"},
		"KE": {Code: "KE", Name: "Kenya", Continent: "AF"},
		"KG": {Code: "KG", Name: "Kyrgyzstan", Continent: "AS"},
		"KH": {Code: "KH", Name: "Cambodia", Continent: "AS"},
		"KI": {Code: "KI", Name: "Kiribati", Continent: "OC"},
		"KM": {Code: "KM", Name: "Comoros", Continent: "AF"},
		"KN": {Code: "KN", Name: "Saint Kitts and Nevis", Continent: "NA"},
		"KP": {Code: "KP", Name: "North Korea", Continent: "AS"},
		"KR": {Code: "KR", Name: "South Korea", Continent: "AS"},
		"KW": {Code: "KW", Name: "Kuwait", Continent: "AS"},
		"KZ": {Code: "KZ", Name: "Kazakhstan", Continent: "AS"},
		"LA": {Code: "LA", Name: "Laos", Continent: "AS"},
		"LB": {Code: "LB", Name: "Lebanon", Continent: "AS"},
		"LC": {Code: "LC", Name: "Saint Lucia", Continent: "NA"},
		"LI": {Code: "LI", Name: "Liechtenstein", Continent: "EU"},
		"LK": {Code: "LK", Name: "Sri Lanka", Continent: "AS"},
		"LR": {Code: "LR", Name: "Liberia", Continent: "AF"},
		"LS": {Code: "LS", Name: "Lesotho", Continent: "AF"},
		"LT": {Code: "LT", Name: "Lithuania", Continent: "EU"},
		"LU": {Code: "LU", Name: "Luxembourg", Continent: "EU"},
		"LV": {Code: "LV", Name: "Latvia", Continent: "EU"},
		"LY": {Code: "LY", Name: "Libya", Continent: "AF"},
		"MA": {Code: "MA", Name: "Morocco", Continent: "AF"},
		"MC": {Code: "MC", Name: "Monaco", Continent: "EU"},
		"MD": {Code: "MD", Name: "Moldova", Continent: "EU"},
		"ME": {Code: "ME", Name: "Montenegro", Continent: "EU"},
		"MG": {Code: "MG", Name: "Madagascar", Continent: "AF"},
		"MH": {Code: "MH", Name: "Marshall Islands", Continent: "OC"},
		"MK": {Code: "MK", Name: "North Macedonia", Continent: "EU"},
		"ML": {Code: "ML", Name: "Mali", Continent: "AF"},
		"MM": {Code: "MM", Name: "Myanmar", Continent: "AS"},
		"MN": {Code: "MN", Name: "Mongolia", Continent: "AS"},
		"MO": {Code: "MO", Name: "Macau", Continent: "AS"},
		"MR": {Code: "MR", Name: "Mauritania", Continent: "AF"},
		"MT": {Code: "MT", Name: "Malta", Continent: "EU"},
		"MU": {Code: "MU", Name: "Mauritius", Continent: "AF"},
		"MV": {Code: "MV", Name: "Maldives", Continent: "AS"},
		"MW": {Code: "MW", Name: "Malawi", Continent: "AF"},
		"MX": {Code: "MX", Name: "Mexico", Continent: "NA"},
		"MY": {Code: "MY", Name: "Malaysia", Continent: "AS"},
		"MZ": {Code: "MZ", Name: "Mozambique", Continent: "AF"},
		"NA": {Code: "NA", Name: "Namibia", Continent: "AF"},
		"NE": {Code: "NE", Name: "Niger", Continent: "AF"},
		"NG": {Code: "NG", Name: "Nigeria", Continent: "AF"},
		"NI": {Code: "NI", Name: "Nicaragua", Continent: "NA"},
		"NL": {Code: "NL", Name: "Netherlands", Continent: "EU"},
		"NO": {Code: "NO", Name: "Norway", Continent: "EU"},
		"NP": {Code: "NP", Name: "Nepal", Continent: "AS"},
		"NR": {Code: "NR", Name: "Nauru", Continent: "OC"},
		"NZ": {Code: "NZ", Name: "New Zealand", Continent: "OC"},
		"OM": {Code: "OM", Name: "Oman", Continent: "AS"},
		"PA": {Code: "PA", Name: "Panama", Continent: "NA"},
		"PE": {Code: "PE", Name: "Peru", Continent: "SA"},
		"PG": {Code: "PG", Name: "Papua New Guinea", Continent: "OC"},
		"PH": {Code: "PH", Name: "Philippines", Continent: "AS"},
		"PK": {Code: "PK", Name: "Pakistan", Continent: "AS"},
		"PL": {Code: "PL", Name: "Poland", Continent: "EU"},
		"PT": {Code: "PT", Name: "Portugal", Continent: "EU"},
		"PW": {Code: "PW", Name: "Palau", Continent: "OC"},
		"PY": {Code: "PY", Name: "Paraguay", Continent: "SA"},
		"QA": {Code: "QA", Name: "Qatar", Continent: "AS"},
		"RO": {Code: "RO", Name: "Romania", Continent: "EU"},
		"RS": {Code: "RS", Name: "Serbia", Continent: "EU"},
		"RU": {Code: "RU", Name: "Russia", Continent: "EU"},
		"RW": {Code: "RW", Name: "Rwanda", Continent: "AF"},
		"SA": {Code: "SA", Name: "Saudi Arabia", Continent: "AS"},
		"SB": {Code: "SB", Name: "Solomon Islands", Continent: "OC"},
		"SC": {Code: "SC", Name: "Seychelles", Continent: "AF"},
		"SD": {Code: "SD", Name: "Sudan", Continent: "AF"},
		"SE": {Code: "SE", Name: "Sweden", Continent: "EU"},
		"SG": {Code: "SG", Name: "Singapore", Continent: "AS"},
		"SI": {Code: "SI", Name: "Slovenia", Continent: "EU"},
		"SK": {Code: "SK", Name: "Slovakia", Continent: "EU"},
		"SL": {Code: "SL", Name: "Sierra Leone", Continent: "AF"},
		"SM": {Code: "SM", Name: "San Marino", Continent: "EU"},
		"SN": {Code: "SN", Name: "Senegal", Continent: "AF"},
		"SO": {Code: "SO", Name: "Somalia", Continent: "AF"},
		"SR": {Code: "SR", Name: "Suriname", Continent: "SA"},
		"SS": {Code: "SS", Name: "South Sudan", Continent: "AF"},
		"ST": {Code: "ST", Name: "Sao Tome and Principe", Continent: "AF"},
		"SV": {Code: "SV", Name: "El Salvador", Continent: "NA"},
		"SY": {Code: "SY", Name: "Syria", Continent: "AS"},
		"SZ": {Code: "SZ", Name: "Eswatini", Continent: "AF"},
		"TD": {Code: "TD", Name: "Chad", Continent: "AF"},
		"TG": {Code: "TG", Name: "Togo", Continent: "AF"},
		"TH": {Code: "TH", Name: "Thailand", Continent: "AS"},
		"TJ": {Code: "TJ", Name: "Tajikistan", Continent: "AS"},
		"TL": {Code: "TL", Name: "Timor-Leste", Continent: "AS"},
		"TM": {Code: "TM", Name: "Turkmenistan", Continent: "AS"},
		"TN": {Code: "TN", Name: "Tunisia", Continent: "AF"},
		"TO": {Code: "TO", Name: "Tonga", Continent: "OC"},
		"TR": {Code: "TR", Name: "Turkey", Continent: "AS"},
		"TT": {Code: "TT", Name: "Trinidad and Tobago", Continent: "NA"},
		"TV": {Code: "TV", Name: "Tuvalu", Continent: "OC"},
		"TW": {Code: "TW", Name: "Taiwan", Continent: "AS"},
		"TZ": {Code: "TZ", Name: "Tanzania", Continent: "AF"},
		"UA": {Code: "UA", Name: "Ukraine", Continent: "EU"},
		"UG": {Code: "UG", Name: "Uganda", Continent: "AF"},
		"US": {Code: "US", Name: "United States", Continent: "NA"},
		"UY": {Code: "UY", Name: "Uruguay", Continent: "SA"},
		"UZ": {Code: "UZ", Name: "Uzbekistan", Continent: "AS"},
		"VA": {Code: "VA", Name: "Vatican City", Continent: "EU"},
		"VC": {Code: "VC", Name: "Saint Vincent and the Grenadines", Continent: "NA"},
		"VE": {Code: "VE", Name: "Venezuela", Continent: "SA"},
		"VN": {Code: "VN", Name: "Vietnam", Continent: "AS"},
		"VU": {Code: "VU", Name: "Vanuatu", Continent: "OC"},
		"WS": {Code: "WS", Name: "Samoa", Continent: "OC"},
		"YE": {Code: "YE", Name: "Yemen", Continent: "AS"},
		"ZA": {Code: "ZA", Name: "South Africa", Continent: "AF"},
		"ZM": {Code: "ZM", Name: "Zambia", Continent: "AF"},
		"ZW": {Code: "ZW", Name: "Zimbabwe", Continent: "AF"},
	}
}

// LoadDatabase loads a database from path (for backwards compatibility)
func (l *Lookup) LoadDatabase(path string) error {
	return l.LoadDatabases()
}
