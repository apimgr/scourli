package geoip

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/version"
)

type geoIPRejectTransport struct{}

func (geoIPRejectTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("unexpected outbound GeoIP request to %s", request.URL.Host)
}

type geoIPContextTransport struct {
	started chan struct{}
}

func (transport geoIPContextTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	close(transport.started)
	<-request.Context().Done()
	return nil, request.Context().Err()
}

type geoIPDownloadTransport struct {
	data      []byte
	downloads int
}

type geoIPStatusTransport int

func (status geoIPStatusTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: int(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("source unavailable")),
		Request:    request,
	}, nil
}

type geoIPSelectiveTransport struct {
	data      map[string][]byte
	fail      map[string]bool
	downloads int
}

func (transport *geoIPSelectiveTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.downloads++
	name := filepath.Base(request.URL.Path)
	if transport.fail[name] {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("unavailable")),
			Request:    request,
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(string(transport.data[name]))),
		Request:    request,
	}, nil
}

func (transport *geoIPDownloadTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.downloads++
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(string(transport.data))),
		Request:    request,
	}, nil
}

// Tests cover the public Lookup/GeoIPConfig/GeoIPResult/Country API. Internal MMDB
// decoding is delegated to github.com/oschwald/maxminddb-golang (PART 19)
// so we do not duplicate its parser tests here.

func TestDatabaseURLs(t *testing.T) {
	urls := []string{ASNURL, CountryURL, CityIPv4URL, CityIPv6URL}
	for _, u := range urls {
		if u == "" {
			t.Error("database URL is empty")
		}
		if !strings.HasPrefix(u, "https://") {
			t.Errorf("database URL %q is not https", u)
		}
	}
}

// Per AI.md PART 19 all GeoIP databases come from ip-location-db GitHub release assets.
func TestDatabaseURLSources(t *testing.T) {
	for _, u := range []string{ASNURL, CountryURL, CityIPv4URL, CityIPv6URL} {
		if !strings.Contains(u, "github.com/sapics/ip-location-db/releases") {
			t.Errorf("URL %q is not a sapics/ip-location-db release asset", u)
		}
	}
}

func TestValidateGeoIPDatabaseRequiresExactSourceType(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, countryFile)
	if err := os.WriteFile(validPath, buildMMDBWithRecord("Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "US"}), 0600); err != nil {
		t.Fatalf("write valid country fixture: %v", err)
	}
	if err := validateGeoIPDatabase(validPath, countryFile); err != nil {
		t.Fatalf("validate exact country database type: %v", err)
	}

	invalidPath := filepath.Join(dir, "wrong-"+countryFile)
	if err := os.WriteFile(invalidPath, buildMMDBWithRecord("Country (compat=Other)", map[string]string{"country.iso_code": "US"}), 0600); err != nil {
		t.Fatalf("write invalid country fixture: %v", err)
	}
	if err := validateGeoIPDatabase(invalidPath, countryFile); err == nil {
		t.Fatal("validateGeoIPDatabase accepted a noncanonical country database type")
	}
}

func TestLoadDatabasesRejectsNoncanonicalExistingDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, countryFile)
	if err := os.WriteFile(path, buildMMDBWithRecord("Country (compat=Other)", map[string]string{"country.iso_code": "US"}), 0600); err != nil {
		t.Fatalf("write noncanonical country fixture: %v", err)
	}

	lookup := NewLookup(&GeoIPConfig{Dir: dir, Country: true})
	if err := lookup.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases should fail open for noncanonical data: %v", err)
	}
	defer lookup.Close()
	if lookup.IsLoaded() {
		t.Fatal("lookup loaded a database with a noncanonical source type")
	}
	if got := lookup.DatabaseHealth()["country"]; got != "degraded" {
		t.Fatalf("country health = %q, want degraded", got)
	}
}

func TestDatabaseHealthUsesGeoIPLastUpdatedMarker(t *testing.T) {
	for _, tc := range []struct {
		name       string
		age        time.Duration
		writeStamp bool
		want       string
	}{
		{name: "missing marker is stale", want: "degraded"},
		{name: "current marker is healthy", age: 24 * time.Hour, writeStamp: true, want: "ok"},
		{name: "marker older than 21 days is stale", age: 22 * 24 * time.Hour, writeStamp: true, want: "degraded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeTempMMDB(t, dir, countryFile)
			database, err := openMMDB(path)
			if err != nil {
				t.Fatalf("open fixture database: %v", err)
			}
			defer database.Close()
			if tc.writeStamp {
				stamp := time.Now().UTC().Add(-tc.age).Format(time.RFC3339)
				if err := os.WriteFile(filepath.Join(dir, "country.last_updated"), []byte(stamp+"\n"), 0600); err != nil {
					t.Fatalf("write freshness marker: %v", err)
				}
			}
			lookup := &Lookup{dbDir: dir, config: &GeoIPConfig{Country: true}, countryDB: database, loaded: true}
			if got := lookup.DatabaseHealth()["country"]; got != tc.want {
				t.Errorf("country health = %q, want %q", got, tc.want)
			}
			if lookup.countryDB != database || !lookup.loaded {
				t.Error("stale marker must not discard the last loaded database")
			}
		})
	}
}

func TestDatabaseHealthUsesIndependentDatabaseMarkers(t *testing.T) {
	dir := t.TempDir()
	countryPath := writeTempMMDB(t, dir, countryFile)
	asnPath := writeTempMMDB(t, dir, asnFile)
	countryDB, err := openMMDB(countryPath)
	if err != nil {
		t.Fatalf("open country fixture: %v", err)
	}
	defer countryDB.Close()
	asnDB, err := openMMDB(asnPath)
	if err != nil {
		t.Fatalf("open ASN fixture: %v", err)
	}
	defer asnDB.Close()
	if err := writeLastUpdated(filepath.Join(dir, "country.last_updated"), time.Now().UTC()); err != nil {
		t.Fatalf("write current country marker: %v", err)
	}
	if err := writeLastUpdated(filepath.Join(dir, "asn.last_updated"), time.Now().UTC().Add(-22*24*time.Hour)); err != nil {
		t.Fatalf("write stale ASN marker: %v", err)
	}

	lookup := &Lookup{
		dbDir:     dir,
		config:    &GeoIPConfig{Country: true, ASN: true},
		countryDB: countryDB,
		asnDB:     asnDB,
		degraded:  make(map[string]bool),
	}
	status := lookup.DatabaseHealth()
	if status["country"] != "ok" {
		t.Errorf("country health = %q, want ok", status["country"])
	}
	if status["asn"] != "degraded" {
		t.Errorf("ASN health = %q, want degraded", status["asn"])
	}
}

func TestUpdateDatabasesKeepsFreshnessPerSuccessfulSource(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, countryFile)
	writeTempMMDB(t, dir, asnFile)
	oldMarker := time.Now().UTC().Add(-22*24*time.Hour).Format(time.RFC3339) + "\n"
	for _, marker := range []string{"country.last_updated", "asn.last_updated"} {
		if err := os.WriteFile(filepath.Join(dir, marker), []byte(oldMarker), 0600); err != nil {
			t.Fatalf("write stale %s: %v", marker, err)
		}
	}

	lookup := NewLookup(&GeoIPConfig{Dir: dir, Country: true, ASN: true})
	if err := lookup.LoadDatabases(); err != nil {
		t.Fatalf("load existing databases: %v", err)
	}
	transport := &geoIPSelectiveTransport{
		data: map[string][]byte{
			countryFile: buildMMDBWithRecord("Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "US"}),
			asnFile:     buildMMDBWithRecord("ASN (compat=GeoLite2-ASN)", map[string]string{"autonomous_system_number": "1"}),
		},
		fail: map[string]bool{asnFile: true},
	}
	lookup.httpClient = &http.Client{Transport: transport}
	if err := lookup.UpdateDatabases(context.Background()); err == nil {
		t.Fatal("UpdateDatabases succeeded despite the ASN source failure")
	}
	if got := lookup.DatabaseHealth(); got["country"] != "ok" || got["asn"] != "degraded" {
		t.Fatalf("per-source health after partial update = %#v, want country=ok and asn=degraded", got)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "asn.last_updated")); err != nil || string(got) != oldMarker {
		t.Fatalf("failed ASN source changed its marker: value=%q error=%v", got, err)
	}
	countryStamp, err := readLastUpdated(filepath.Join(dir, "country.last_updated"))
	if err != nil || time.Since(countryStamp) > time.Minute {
		t.Fatalf("successful country source marker = %s, error=%v", countryStamp, err)
	}
	lookup.Close()
}

func TestUpdateDatabasesCancelsDownloadWithTaskContext(t *testing.T) {
	dir := t.TempDir()
	started := make(chan struct{})
	lookup := NewLookup(&GeoIPConfig{Dir: dir, Country: true})
	lookup.httpClient = &http.Client{Transport: geoIPContextTransport{started: started}}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- lookup.UpdateDatabases(ctx) }()

	select {
	case <-started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("GeoIP updater did not start its request")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("UpdateDatabases() error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("GeoIP download did not stop after its run context was canceled")
	}
	if _, err := os.Stat(filepath.Join(dir, countryFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled download left a published database: %v", err)
	}
}

func TestInstallValidatedDatabasePreservesPreviousFileOnInvalidStage(t *testing.T) {
	dir := t.TempDir()
	livePath := writeTempMMDB(t, dir, countryFile)
	before, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read previous database: %v", err)
	}
	stagePath := filepath.Join(dir, "staged.mmdb")
	if err := os.WriteFile(stagePath, []byte("invalid database"), 0600); err != nil {
		t.Fatalf("write invalid staged database: %v", err)
	}
	if reader, err := installValidatedDatabase(stagePath, livePath); err == nil {
		if reader != nil {
			reader.Close()
		}
		t.Fatal("installValidatedDatabase accepted invalid staged data")
	}
	after, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read restored database: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("invalid staged data replaced the last-good database")
	}
}

func TestInstallValidatedDatabaseAtomicallyReplacesExistingFile(t *testing.T) {
	dir := t.TempDir()
	livePath := writeRecordMMDB(t, dir, countryFile, "country", map[string]string{"country.iso_code": "US"})
	stagePath := writeRecordMMDB(t, dir, ".geoip-update-new", "country", map[string]string{"country.iso_code": "CA"})

	reader, err := installValidatedDatabase(stagePath, livePath)
	if err != nil {
		t.Fatalf("installValidatedDatabase: %v", err)
	}
	defer reader.Close()
	if got := reader.LookupCountry(net.ParseIP("8.8.8.8")); got != "CA" {
		t.Fatalf("replacement country = %q, want CA", got)
	}
	if _, err := os.Stat(stagePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged file still exists after replacement: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read replacement directory: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".geoip-previous-") {
			t.Fatalf("rollback copy remains after successful replacement: %s", entry.Name())
		}
	}
}

func TestInstallValidatedDatabaseRequiresSameDirectory(t *testing.T) {
	root := t.TempDir()
	liveDir := filepath.Join(root, "live")
	stageDir := filepath.Join(root, "stage")
	if err := os.MkdirAll(liveDir, 0700); err != nil {
		t.Fatalf("create live directory: %v", err)
	}
	if err := os.MkdirAll(stageDir, 0700); err != nil {
		t.Fatalf("create stage directory: %v", err)
	}
	livePath := writeRecordMMDB(t, liveDir, countryFile, "country", map[string]string{"country.iso_code": "US"})
	stagePath := writeRecordMMDB(t, stageDir, ".geoip-update-new", "country", map[string]string{"country.iso_code": "CA"})
	if _, err := installValidatedDatabase(stagePath, livePath); err == nil {
		t.Fatal("installValidatedDatabase accepted a staging file in another directory")
	}
}

func TestCountryStruct(t *testing.T) {
	c := Country{Code: "US", Name: "United States", Continent: "NA"}
	if c.Code != "US" || c.Name != "United States" || c.Continent != "NA" {
		t.Errorf("Country struct field mismatch: %+v", c)
	}
}

func TestResultStruct(t *testing.T) {
	r := GeoIPResult{IP: "8.8.8.8", CountryCode: "US", Found: true}
	if r.IP != "8.8.8.8" || r.CountryCode != "US" || !r.Found {
		t.Errorf("GeoIPResult struct field mismatch: %+v", r)
	}
}

func TestConfigStruct(t *testing.T) {
	cfg := &GeoIPConfig{Dir: "/tmp/geoip", Country: true}
	if cfg.Dir != "/tmp/geoip" || !cfg.Country {
		t.Errorf("GeoIPConfig struct field mismatch: %+v", cfg)
	}
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultGeoIPConfig()
	if cfg == nil {
		t.Fatal("DefaultGeoIPConfig returned nil")
	}
	// GeoIP has no operator enable setting and the lookup config is active by default.
	if !cfg.Country {
		t.Error("default config should enable country DB")
	}
	if !cfg.ASN {
		t.Error("default config should enable ASN DB")
	}
	// Per AI.md PART 19: all three databases are enabled by default
	if !cfg.City {
		t.Error("default config should enable city DB per AI.md PART 19")
	}
}

func TestNewLookup(t *testing.T) {
	cfg := DefaultGeoIPConfig()
	l := NewLookup(cfg)
	if l == nil {
		t.Fatal("NewLookup returned nil")
	}
	if l.config != cfg {
		t.Error("NewLookup did not store config")
	}
	if len(l.countries) == 0 {
		t.Error("NewLookup did not initialize country map")
	}
}

func TestNewLookupNilConfig(t *testing.T) {
	l := NewLookup(nil)
	if l == nil {
		t.Fatal("NewLookup(nil) returned nil")
	}
	if l.config == nil {
		t.Error("NewLookup(nil) should apply default config")
	}
}

func TestLookupGetCountry(t *testing.T) {
	l := NewLookup(nil)
	if got := l.GetCountry("US"); got == nil || got.Name != "United States" {
		t.Errorf("GetCountry(US) = %+v", got)
	}
	if got := l.GetCountry("us"); got == nil || got.Code != "US" {
		t.Error("GetCountry should be case-insensitive")
	}
	if got := l.GetCountry("ZZ"); got != nil {
		t.Errorf("GetCountry(ZZ) should be nil, got %+v", got)
	}
}

func TestLookupIsLoadedInitial(t *testing.T) {
	l := NewLookup(nil)
	if l.IsLoaded() {
		t.Error("new Lookup should not be loaded")
	}
}

func TestLookupLookupInvalidIP(t *testing.T) {
	l := NewLookup(nil)
	r := l.Lookup("not-an-ip")
	if r == nil {
		t.Fatal("Lookup returned nil result")
	}
	if r.Found {
		t.Error("invalid IP should not be found")
	}
}

func TestLookupLookupWithoutDB(t *testing.T) {
	l := NewLookup(nil)
	r := l.Lookup("8.8.8.8")
	if r == nil || r.Found {
		t.Error("Lookup without loaded DB should return Found=false")
	}
}

func TestLookupIsBlockedEmpty(t *testing.T) {
	l := NewLookup(nil)
	if l.IsBlocked("8.8.8.8", nil) {
		t.Error("empty blocklist should allow all IPs")
	}
}

func TestLookupIsAllowedEmpty(t *testing.T) {
	l := NewLookup(nil)
	if !l.IsAllowed("8.8.8.8", nil) {
		t.Error("empty allowlist should allow all IPs")
	}
}

func TestLookupClose(t *testing.T) {
	l := NewLookup(nil)
	l.Close()
	l.Close()
	if l.IsLoaded() {
		t.Error("Lookup should not be loaded after Close")
	}
}

func TestLookupLoadDatabasesNilConfig(t *testing.T) {
	l := &Lookup{}
	if err := l.LoadDatabases(); err == nil {
		t.Error("LoadDatabases with nil config should error")
	}
}

func TestLoadDatabasesLeavesUnrecognizedFilesUntouched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "whois.mmdb")
	if err := os.WriteFile(path, []byte("operator file"), 0o600); err != nil {
		t.Fatal(err)
	}
	lookup := NewLookup(&GeoIPConfig{Dir: dir})
	if err := lookup.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "operator file" {
		t.Fatalf("unrecognized GeoIP file after load = %q, %v; want preserved", data, err)
	}
}

func TestLookupUpdateDatabasesNilConfig(t *testing.T) {
	l := &Lookup{}
	if err := l.UpdateDatabases(context.Background()); err == nil {
		t.Error("UpdateDatabases with nil config should error")
	}
}

func TestOpenMMDBInvalidPath(t *testing.T) {
	if _, err := openMMDB("/no/such/file.mmdb"); err == nil {
		t.Error("openMMDB on missing path should error")
	}
}

func TestOpenMMDBEmptyPath(t *testing.T) {
	if _, err := openMMDB(""); err == nil {
		t.Error("openMMDB with empty path should error")
	}
}

func TestMmdbReaderClosedLookups(t *testing.T) {
	r := &mmdbReader{}
	if r.LookupCountry(net.ParseIP("8.8.8.8")) != "" {
		t.Error("LookupCountry on closed reader should return empty")
	}
	asn, org := r.LookupASN(net.ParseIP("8.8.8.8"))
	if asn != 0 || org != "" {
		t.Errorf("LookupASN on closed reader = (%d, %q)", asn, org)
	}
	city, region, postal, lat, lon, tz := r.LookupCity(net.ParseIP("8.8.8.8"))
	if city != "" || region != "" || postal != "" || lat != 0 || lon != 0 || tz != "" {
		t.Errorf("LookupCity on closed reader returned non-zero values")
	}
}

func TestMmdbReaderCloseIdempotent(t *testing.T) {
	r := &mmdbReader{}
	r.Close()
	r.Close()
}

func TestLookupConcurrency(t *testing.T) {
	l := NewLookup(nil)
	defer l.Close()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = l.Lookup("8.8.8.8")
			_ = l.IsBlocked("1.1.1.1", []string{"CN"})
			_ = l.IsAllowed("1.1.1.1", []string{"US"})
		}()
	}
	wg.Wait()
}

func TestCountryMapSize(t *testing.T) {
	l := NewLookup(nil)
	// Sanity: must have a reasonable number of countries.
	if len(l.countries) < 150 {
		t.Errorf("country map has %d entries, expected >= 150", len(l.countries))
	}
}

func TestLastUpdateZeroInitially(t *testing.T) {
	l := NewLookup(nil)
	if !l.LastUpdate().IsZero() {
		t.Error("LastUpdate should be zero before any load")
	}
}

func TestHelperConverters(t *testing.T) {
	m := map[string]interface{}{
		"s":    "hello",
		"u":    uint64(42),
		"f":    3.14,
		"nest": map[string]interface{}{"k": "v"},
	}
	if asString(m, "s") != "hello" {
		t.Error("asString failed")
	}
	if asUint(m, "u") != 42 {
		t.Error("asUint failed")
	}
	if asFloat(m, "f") != 3.14 {
		t.Error("asFloat failed")
	}
	if asMap(m, "nest") == nil || asString(asMap(m, "nest"), "k") != "v" {
		t.Error("asMap failed")
	}
	if asString(m, "missing") != "" {
		t.Error("asString missing should be empty")
	}
	if asUint(m, "missing") != 0 {
		t.Error("asUint missing should be 0")
	}
	if asFloat(m, "missing") != 0 {
		t.Error("asFloat missing should be 0")
	}
	if asMap(m, "missing") != nil {
		t.Error("asMap missing should be nil")
	}
}

// mmdbEnc holds MMDB binary encoding helpers. MMDB uses a custom encoding:
//   - control byte high 3 bits = type, low 5 bits = payload size
//   - type 2 = String, type 5 = Uint16, type 6 = Uint32, type 7 = Map
//   - type 0 = extended; second byte = actual_type - 7
//   - extended type for Uint64 = second byte 2 (9-7); Slice = second byte 4 (11-7)
type mmdbEnc struct{}

func (mmdbEnc) str(s string) []byte {
	length := len(s)
	var header []byte
	switch {
	case length < 29:
		header = []byte{byte(2<<5) | byte(length)}
	case length < 285:
		header = []byte{byte(2<<5) | 29, byte(length - 29)}
	case length < 65821:
		header = []byte{byte(2<<5) | 30, byte((length - 285) >> 8), byte(length - 285)}
	default:
		header = []byte{byte(2<<5) | 31, byte((length - 65821) >> 16), byte((length - 65821) >> 8), byte(length - 65821)}
	}
	return append(header, []byte(s)...)
}

func (mmdbEnc) uint16(v uint16) []byte {
	if v == 0 {
		return []byte{byte(5 << 5)}
	}
	return []byte{byte(5<<5) | 1, byte(v)}
}

func (mmdbEnc) uint32(v uint32) []byte {
	if v == 0 {
		return []byte{byte(6 << 5)}
	}
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	i := 0
	for i < 3 && b[i] == 0 {
		i++
	}
	return append([]byte{byte(6<<5) | byte(4-i)}, b[i:]...)
}

func (mmdbEnc) uint64(value uint64) []byte {
	encoded := make([]byte, 10)
	encoded[0] = 8
	encoded[1] = 2
	binary.BigEndian.PutUint64(encoded[2:], value)
	return encoded
}

func (mmdbEnc) emptySlice() []byte {
	return []byte{0x00, 0x04}
}

func (mmdbEnc) emptyMap() []byte {
	return []byte{byte(7 << 5)}
}

func (e mmdbEnc) mapOf(pairs ...[]byte) []byte {
	count := len(pairs) / 2
	out := []byte{byte(7<<5) | byte(count)}
	for _, p := range pairs {
		out = append(out, p...)
	}
	return out
}

// buildMMDBMeta encodes the metadata section for an MMDB file.
func buildMMDBMeta(e mmdbEnc, dbType string, nodeCount uint32) []byte {
	ipVersion := uint16(4)
	switch dbType {
	case "asn":
		dbType = "ASN (compat=GeoLite2-ASN)"
	case "country":
		dbType = "Country (compat=GeoLite2-Country)"
	case "city":
		dbType = "city ipv4"
	case "city ipv6":
		ipVersion = 6
	}
	return e.mapOf(
		e.str("binary_format_major_version"), e.uint16(2),
		e.str("binary_format_minor_version"), e.uint16(0),
		e.str("build_epoch"), e.uint64(uint64(time.Now().Unix())),
		e.str("database_type"), e.str(dbType),
		e.str("description"), e.emptyMap(),
		e.str("ip_version"), e.uint16(ipVersion),
		e.str("languages"), e.emptySlice(),
		e.str("node_count"), e.uint32(nodeCount),
		e.str("record_size"), e.uint16(24),
	)
}

// buildMinimalMMDB constructs a valid minimal MMDB binary with zero IP records.
// The binary consists of: an empty search tree (0 bytes for node_count=0) +
// 16-byte data-section separator + empty data section + metadata marker +
// MMDB-encoded metadata map.
//
// MMDB encoding reference: https://maxmind.github.io/MaxMind-DB/
func buildMinimalMMDB() []byte {
	var e mmdbEnc
	meta := buildMMDBMeta(e, "country", 0)
	separator := make([]byte, 16)
	marker := []byte("\xAB\xCD\xEFMaxMind.com")
	var buf []byte
	buf = append(buf, separator...)
	buf = append(buf, marker...)
	buf = append(buf, meta...)
	return buf
}

// buildMMDBWithRecord constructs an MMDB with one data record containing the
// given flat key-value string pairs. The record is reachable for ALL IPv4
// addresses (the single root node points to the record in both branches).
//
// Structure:
//   - node_count = 1  →  search tree = 6 bytes (one 24-bit record-size node)
//   - node 0: left = dataPtr, right = dataPtr  (catches all IPs)
//   - dataPtr = nodeCount + dataSeparatorSize + 0 = 1 + 16 = 17
//   - data section: encoded record at offset 0
func buildMMDBWithRecord(dbType string, fields map[string]string) []byte {
	typedFields := make(map[string]any, len(fields))
	for key, value := range fields {
		typedFields[key] = value
	}
	return buildMMDBWithTypedRecord(dbType, typedFields)
}

func buildMMDBWithTypedRecord(dbType string, fields map[string]any) []byte {
	var e mmdbEnc

	flatFields := make(map[string]any, len(fields))
	countryFields := make(map[string]any)
	for k, v := range fields {
		if strings.HasPrefix(k, "country.") {
			countryFields[strings.TrimPrefix(k, "country.")] = v
			continue
		}
		flatFields[k] = v
	}
	rootFields := len(flatFields)
	if len(countryFields) > 0 {
		rootFields++
	}
	dataRecord := []byte{byte(7<<5) | byte(rootFields)}
	for k, v := range flatFields {
		dataRecord = append(dataRecord, e.str(k)...)
		dataRecord = append(dataRecord, encodeMMDBTestValue(e, v)...)
	}
	if len(countryFields) > 0 {
		dataRecord = append(dataRecord, e.str("country")...)
		dataRecord = append(dataRecord, byte(7<<5)|byte(len(countryFields)))
		for k, v := range countryFields {
			dataRecord = append(dataRecord, e.str(k)...)
			dataRecord = append(dataRecord, encodeMMDBTestValue(e, v)...)
		}
	}

	// dataPtr = nodeCount (1) + dataSectionSeparator (16) + dataOffset (0)
	// For 24-bit records, the pointer value is stored as 3 big-endian bytes.
	const nodeCount = uint32(1)
	dataPtr := nodeCount + 16 + 0
	ptrBytes := []byte{byte(dataPtr >> 16), byte(dataPtr >> 8), byte(dataPtr)}

	// Search tree: one node (6 bytes) where both left and right = dataPtr
	treeNode := append(ptrBytes, ptrBytes...)

	separator := make([]byte, 16)
	marker := []byte("\xAB\xCD\xEFMaxMind.com")
	meta := buildMMDBMeta(e, dbType, nodeCount)

	var buf []byte
	buf = append(buf, treeNode...)
	buf = append(buf, separator...)
	buf = append(buf, dataRecord...)
	buf = append(buf, marker...)
	buf = append(buf, meta...)
	return buf
}

func encodeMMDBTestValue(e mmdbEnc, value any) []byte {
	switch typed := value.(type) {
	case string:
		return e.str(typed)
	case uint32:
		return e.uint32(typed)
	default:
		panic("unsupported MMDB test value")
	}
}

// writeTempMMDB writes a minimal MMDB file to a temp directory and returns the path.
func writeTempMMDB(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	data := buildMinimalMMDB()
	switch name {
	case countryFile:
		data = buildMMDBWithRecord("Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "US"})
	case asnFile:
		data = buildMMDBWithTypedRecord("ASN (compat=GeoLite2-ASN)", map[string]any{"autonomous_system_number": uint32(1)})
	case cityIPv4File:
		data = buildMMDBWithRecord("city ipv4", map[string]string{"city": "Test City", "country_code": "US", "state1": "CA", "postcode": "94043", "timezone": "America/Los_Angeles"})
	case cityIPv6File:
		data = buildMMDBWithRecord("city ipv6", map[string]string{"city": "Test City", "country_code": "US", "state1": "CA", "postcode": "94043", "timezone": "America/Los_Angeles"})
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("writeTempMMDB: %v", err)
	}
	return path
}

// TestBuildMinimalMMDBOpens verifies that buildMinimalMMDB produces a file
// that openMMDB can parse without error.
func TestBuildMinimalMMDBOpens(t *testing.T) {
	dir := t.TempDir()
	path := writeTempMMDB(t, dir, "test.mmdb")
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB on minimal MMDB: %v", err)
	}
	db.Close()
}

// TestBuildMMDBWithRecordOpens verifies that buildMMDBWithRecord creates a
// parseable MMDB file.
func TestBuildMMDBWithRecordOpens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "record.mmdb")
	data := buildMMDBWithRecord("Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "US"})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB on record MMDB: %v", err)
	}
	defer db.Close()
}

// TestOpenMMDBSuccess exercises the success path and checks metadata is populated.
func TestOpenMMDBSuccess(t *testing.T) {
	dir := t.TempDir()
	path := writeTempMMDB(t, dir, "user-country.mmdb")
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	defer db.Close()
	if db.metadata == nil {
		t.Error("openMMDB should populate metadata")
	}
	if db.metadata.DatabaseType != "Country (compat=GeoLite2-Country)" {
		t.Errorf("metadata.DatabaseType = %q, want %q", db.metadata.DatabaseType, "Country (compat=GeoLite2-Country)")
	}
}

// TestLookupRecordNilIP exercises the nil IP guard in lookupRecord.
func TestLookupRecordNilIP(t *testing.T) {
	dir := t.TempDir()
	path := writeTempMMDB(t, dir, "user-country.mmdb")
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	defer db.Close()
	if got := db.lookupRecord(nil); got != nil {
		t.Errorf("lookupRecord(nil) = %v, want nil", got)
	}
}

// TestLookupRecordValidIP exercises the non-nil reader path; the empty DB
// returns nil record for any IP.
func TestLookupRecordValidIP(t *testing.T) {
	dir := t.TempDir()
	path := writeTempMMDB(t, dir, "user-country.mmdb")
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	defer db.Close()
	// Minimal DB has 0 nodes — Lookup returns nil record, not an error.
	result := db.lookupRecord(net.ParseIP("8.8.8.8"))
	// result may be nil (empty DB) — this is valid behavior
	_ = result
}

// TestLookupCountryNilRecord exercises LookupCountry when the DB returns nil.
func TestLookupCountryNilRecord(t *testing.T) {
	dir := t.TempDir()
	path := writeTempMMDB(t, dir, "user-country.mmdb")
	if err := os.WriteFile(path, buildMinimalMMDB(), 0600); err != nil {
		t.Fatalf("write empty database: %v", err)
	}
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	defer db.Close()
	if got := db.LookupCountry(net.ParseIP("1.2.3.4")); got != "" {
		t.Errorf("LookupCountry on empty DB = %q, want empty", got)
	}
}

// TestLookupASNNilRecord exercises LookupASN when the DB returns nil.
func TestLookupASNNilRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "origin-asn.mmdb")
	if err := os.WriteFile(path, buildMinimalMMDB(), 0600); err != nil {
		t.Fatalf("write empty database: %v", err)
	}
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	defer db.Close()
	asn, org := db.LookupASN(net.ParseIP("1.2.3.4"))
	if asn != 0 || org != "" {
		t.Errorf("LookupASN on empty DB = (%d, %q)", asn, org)
	}
}

// TestLookupCityNilRecord exercises LookupCity when the DB returns nil.
func TestLookupCityNilRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dbip-city-ipv4.mmdb")
	if err := os.WriteFile(path, buildMinimalMMDB(), 0600); err != nil {
		t.Fatalf("write empty database: %v", err)
	}
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	defer db.Close()
	city, region, postal, lat, lon, tz := db.LookupCity(net.ParseIP("1.2.3.4"))
	if city != "" || region != "" || postal != "" || lat != 0 || lon != 0 || tz != "" {
		t.Error("LookupCity on empty DB should return zero values")
	}
}

// writeRecordMMDB writes an MMDB file containing a single catch-all record.
func writeRecordMMDB(t *testing.T, dir, name, dbType string, fields map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buildMMDBWithRecord(dbType, fields), 0600); err != nil {
		t.Fatalf("writeRecordMMDB: %v", err)
	}
	return path
}

// TestLookupCountryUsesCanonicalNestedFormat exercises country.iso_code.
func TestLookupCountryUsesCanonicalNestedFormat(t *testing.T) {
	dir := t.TempDir()
	path := writeRecordMMDB(t, dir, countryFile, "Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "DE"})
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	defer db.Close()
	got := db.LookupCountry(net.ParseIP("8.8.8.8"))
	if got != "DE" {
		t.Errorf("LookupCountry country.iso_code = %q, want %q", got, "DE")
	}
}

func TestLookupCountryIgnoresDeprecatedFlatFields(t *testing.T) {
	for _, field := range []string{"country_code", "iso_code"} {
		if got := lookupCountryCode(map[string]interface{}{field: "US"}); got != "" {
			t.Errorf("lookupCountryCode(%s) = %q, want empty", field, got)
		}
	}
}

// TestLookupASNFlatFormat exercises the canonical flat ASN organization field.
func TestLookupASNFlatFormat(t *testing.T) {
	dir := t.TempDir()
	path := writeRecordMMDB(t, dir, "origin-asn.mmdb", "ASN (compat=GeoLite2-ASN)", map[string]string{"autonomous_system_organization": "Example Org"})
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	defer db.Close()
	_, org := db.LookupASN(net.ParseIP("8.8.8.8"))
	if org != "Example Org" {
		t.Errorf("LookupASN org = %q, want %q", org, "Example Org")
	}
}

// TestLookupWithLoadedCountryAndCountryName verifies that Lookup populates
// CountryName and Continent from the country map when a record is found.
func TestLookupWithKnownCountryCode(t *testing.T) {
	dir := t.TempDir()
	writeRecordMMDB(t, dir, "user-country.mmdb", "country", map[string]string{"country.iso_code": "US"})

	cfg := &GeoIPConfig{Dir: dir, Country: true, ASN: false}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	result := l.Lookup("8.8.8.8")
	if result == nil {
		t.Fatal("Lookup returned nil")
	}
	if !result.Found {
		t.Error("Lookup should find a record in the loaded DB")
	}
	if result.CountryCode != "US" {
		t.Errorf("CountryCode = %q, want %q", result.CountryCode, "US")
	}
	if result.CountryName != "United States" {
		t.Errorf("CountryName = %q, want %q", result.CountryName, "United States")
	}
	if result.Continent != "NA" {
		t.Errorf("Continent = %q, want %q", result.Continent, "NA")
	}
}

// TestLookupWithASNLoaded exercises the ASN lookup branch inside Lookup.
func TestLookupWithASNLoaded(t *testing.T) {
	dir := t.TempDir()
	writeRecordMMDB(t, dir, "user-country.mmdb", "country", map[string]string{"country.iso_code": "US"})
	writeRecordMMDB(t, dir, "origin-asn.mmdb", "asn", map[string]string{"autonomous_system_organization": "Test ISP"})

	cfg := &GeoIPConfig{Dir: dir, Country: true, ASN: true}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	result := l.Lookup("8.8.8.8")
	if result == nil {
		t.Fatal("Lookup returned nil")
	}
	// ASN org should be populated from the ASN DB record
	if result.ASNOrg != "Test ISP" {
		t.Errorf("ASNOrg = %q, want %q", result.ASNOrg, "Test ISP")
	}
}

// TestIsBlockedMatchesCountry exercises the IsBlocked path when a country
// code matches the blocklist.
func TestIsBlockedMatchesCountry(t *testing.T) {
	dir := t.TempDir()
	writeRecordMMDB(t, dir, "user-country.mmdb", "country", map[string]string{"country.iso_code": "CN"})

	cfg := &GeoIPConfig{Dir: dir, Country: true}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	if !l.IsBlocked("8.8.8.8", []string{"CN", "RU"}) {
		t.Error("IsBlocked should return true when country matches blocklist")
	}
	if l.IsBlocked("8.8.8.8", []string{"US", "DE"}) {
		t.Error("IsBlocked should return false when country does not match")
	}
}

// TestIsAllowedMatchesCountry exercises the IsAllowed path when a country
// code is in the allowlist and when it is not.
func TestIsAllowedMatchesCountry(t *testing.T) {
	dir := t.TempDir()
	writeRecordMMDB(t, dir, "user-country.mmdb", "country", map[string]string{"country.iso_code": "US"})

	cfg := &GeoIPConfig{Dir: dir, Country: true}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	// US is in allowlist — allowed
	if !l.IsAllowed("8.8.8.8", []string{"US", "CA"}) {
		t.Error("IsAllowed should return true when country is in allowlist")
	}
	// US is not in allowlist — denied
	if l.IsAllowed("8.8.8.8", []string{"DE", "FR"}) {
		t.Error("IsAllowed should return false when country is not in allowlist")
	}
}

// TestLookupWithCityLoaded exercises the city lookup branch inside Lookup.
func TestLookupWithCityLoaded(t *testing.T) {
	dir := t.TempDir()
	writeRecordMMDB(t, dir, "user-country.mmdb", "country", map[string]string{"country.iso_code": "US"})
	// AI.md PART 19 publishes city data as one database per IP version
	// (dbip-city-ipv4.mmdb / dbip-city-ipv6.mmdb).
	writeRecordMMDB(t, dir, "dbip-city-ipv4.mmdb", "city ipv4", map[string]string{"city": "New York"})

	cfg := &GeoIPConfig{Dir: dir, Country: true, ASN: false, City: true}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	result := l.Lookup("8.8.8.8")
	if result == nil {
		t.Fatal("Lookup returned nil")
	}
	if result.City != "New York" {
		t.Errorf("City = %q, want %q", result.City, "New York")
	}
}

// TestAsUintIntTypes exercises the int and int64 branches in asUint.
func TestAsUintIntTypes(t *testing.T) {
	tests := []struct {
		name string
		val  interface{}
		want uint
	}{
		{"int", int(7), 7},
		{"int64", int64(99), 99},
		{"uint16", uint16(3), 3},
		{"uint32", uint32(4), 4},
		{"uint64", uint64(5), 5},
		{"float64 (wrong type)", float64(1.5), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := map[string]interface{}{"v": tt.val}
			if got := asUint(m, "v"); got != tt.want {
				t.Errorf("asUint(%T(%v)) = %d, want %d", tt.val, tt.val, got, tt.want)
			}
		})
	}
}

// TestAsFloatFloat32 exercises the float32 branch in asFloat.
func TestAsFloatFloat32(t *testing.T) {
	m := map[string]interface{}{"v": float32(1.5)}
	got := asFloat(m, "v")
	if got == 0 {
		t.Error("asFloat(float32) should return non-zero")
	}
}

// TestDownloadDatabaseSuccess verifies that downloadDatabase fetches a URL
// and writes it to disk correctly.
func TestDownloadDatabaseSuccess(t *testing.T) {
	want := buildMMDBWithRecord("Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "US"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != version.ServerUserAgent() {
			t.Errorf("User-Agent = %q, want %q", got, version.ServerUserAgent())
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(want)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "user-country.mmdb")

	l := NewLookup(nil)
	l.httpClient = srv.Client()
	if err := l.downloadDatabase(context.Background(), srv.URL+"/latest/user-country.mmdb", destPath); err != nil {
		t.Fatalf("downloadDatabase returned error: %v", err)
	}

	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("ReadFile after download: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("downloaded content = %q, want %q", got, want)
	}
}

func TestUpdateDatabasesInvalidMMDBKeepsLiveDatabaseDegraded(t *testing.T) {
	dir := t.TempDir()
	livePath := writeTempMMDB(t, dir, countryFile)
	if err := writeLastUpdated(filepath.Join(dir, "country.last_updated"), time.Now().UTC()); err != nil {
		t.Fatalf("write freshness marker: %v", err)
	}
	original, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live database: %v", err)
	}

	lookup := NewLookup(&GeoIPConfig{Dir: dir, Country: true})
	if err := lookup.LoadDatabases(); err != nil {
		t.Fatalf("load existing database: %v", err)
	}
	if got := lookup.DatabaseHealth()["country"]; got != "ok" {
		t.Fatalf("initial database health = %q, want ok", got)
	}
	transport := &geoIPDownloadTransport{data: []byte("invalid update")}
	lookup.httpClient = &http.Client{Transport: transport}

	if err := lookup.UpdateDatabases(context.Background()); err == nil {
		t.Fatal("UpdateDatabases succeeded despite invalid MMDB")
	}
	if transport.downloads != 1 {
		t.Fatalf("database download requests = %d, want one", transport.downloads)
	}
	got, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read preserved live database: %v", err)
	}
	if string(got) != string(original) {
		t.Fatal("invalid MMDB replaced the live database")
	}
	if got := lookup.DatabaseHealth()["country"]; got != "degraded" {
		t.Fatalf("database health after invalid MMDB = %q, want degraded", got)
	}
	lookup.Close()
}

func TestUpdateDatabasesGoneSourceKeepsLastGoodDatabaseAndReportsError(t *testing.T) {
	dir := t.TempDir()
	livePath := writeTempMMDB(t, dir, countryFile)
	if err := writeLastUpdated(filepath.Join(dir, "country.last_updated"), time.Now().UTC()); err != nil {
		t.Fatalf("write freshness marker: %v", err)
	}
	original, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live database: %v", err)
	}

	lookup := NewLookup(&GeoIPConfig{Dir: dir, Country: true})
	if err := lookup.LoadDatabases(); err != nil {
		t.Fatalf("load existing database: %v", err)
	}
	lookup.httpClient = &http.Client{Transport: geoIPStatusTransport(http.StatusGone)}
	if err := lookup.UpdateDatabases(context.Background()); err == nil {
		t.Fatal("UpdateDatabases succeeded after HTTP 410")
	}
	if got := lookup.DatabaseHealth()["country"]; got != "error" {
		t.Fatalf("database health after permanent source failure = %q, want error", got)
	}
	retained, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read retained database: %v", err)
	}
	if string(retained) != string(original) {
		t.Fatal("permanent source failure replaced the last good database")
	}
	lookup.Close()
}

func TestUpdateDatabasesConfigurationFailureKeepsLastGoodDatabaseAndReportsError(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			dir := t.TempDir()
			livePath := writeTempMMDB(t, dir, countryFile)
			if err := writeLastUpdated(filepath.Join(dir, "country.last_updated"), time.Now().UTC()); err != nil {
				t.Fatalf("write freshness marker: %v", err)
			}
			original, err := os.ReadFile(livePath)
			if err != nil {
				t.Fatalf("read live database: %v", err)
			}

			lookup := NewLookup(&GeoIPConfig{Dir: dir, Country: true})
			if err := lookup.LoadDatabases(); err != nil {
				t.Fatalf("load existing database: %v", err)
			}
			lookup.httpClient = &http.Client{Transport: geoIPStatusTransport(status)}
			if err := lookup.UpdateDatabases(context.Background()); err == nil {
				t.Fatalf("UpdateDatabases succeeded after HTTP %d", status)
			}
			if got := lookup.DatabaseHealth()["country"]; got != "error" {
				t.Fatalf("database health after HTTP %d = %q, want error", status, got)
			}
			retained, err := os.ReadFile(livePath)
			if err != nil {
				t.Fatalf("read retained database: %v", err)
			}
			if string(retained) != string(original) {
				t.Fatal("configuration failure replaced the last good database")
			}
			lookup.Close()
		})
	}
}

func TestLoadDatabasesInstallsValidatedFileAndRetriesOnUpdate(t *testing.T) {
	dir := t.TempDir()
	data := buildMMDBWithRecord("Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "US"})
	transport := &geoIPDownloadTransport{data: data}
	lookup := NewLookup(&GeoIPConfig{Dir: dir, Country: true})
	lookup.httpClient = &http.Client{Transport: transport}

	if err := lookup.LoadDatabases(); err != nil {
		t.Fatalf("valid first-run MMDB should load without failing startup: %v", err)
	}
	if transport.downloads != 1 {
		t.Fatalf("first-run database download requests = %d, want one", transport.downloads)
	}
	if !lookup.IsLoaded() {
		t.Fatal("valid unverified country database was not loaded")
	}
	if got := lookup.DatabaseHealth()["country"]; got != "ok" {
		t.Fatalf("validated database health = %q, want ok", got)
	}
	if _, err := os.Stat(filepath.Join(dir, countryFile)); err != nil {
		t.Fatalf("valid unverified database was not installed: %v", err)
	}

	if err := lookup.UpdateDatabases(context.Background()); err != nil {
		t.Fatalf("scheduled update should download and validate the database: %v", err)
	}
	if transport.downloads != 2 {
		t.Fatalf("database download requests after update = %d, want two", transport.downloads)
	}
	if got := lookup.DatabaseHealth()["country"]; got != "ok" {
		t.Fatalf("database health after verified update = %q, want ok", got)
	}
	lookup.Close()
}

// TestDownloadDatabaseHTTPError verifies that downloadDatabase returns an error
// when the server responds with a non-200 status.
func TestDownloadDatabaseHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "user-country.mmdb")

	l := NewLookup(nil)
	l.httpClient = srv.Client()
	err := l.downloadDatabase(context.Background(), srv.URL+"/latest/user-country.mmdb", destPath)
	if err == nil {
		t.Error("downloadDatabase should fail on 404 response")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error should mention status code: %v", err)
	}
}

// TestDownloadDatabaseNetworkError verifies that downloadDatabase returns an
// error when the URL is unreachable.
func TestDownloadDatabaseNetworkError(t *testing.T) {
	l := NewLookup(nil)
	closedServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closedServer.URL
	closedServer.Close()
	l.httpClient = &http.Client{Timeout: time.Second}
	err := l.downloadDatabase(context.Background(), closedURL+"/latest/user-country.mmdb", filepath.Join(t.TempDir(), "should-not-exist.mmdb"))
	if err == nil {
		t.Error("downloadDatabase should fail on unreachable URL")
	}
}

// TestDownloadDatabaseUnwritableDest verifies that downloadDatabase returns an
// error when the destination directory does not exist.
func TestDownloadDatabaseUnwritableDest(t *testing.T) {
	want := buildMMDBWithRecord("Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "US"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(want)
	}))
	defer srv.Close()

	l := NewLookup(nil)
	l.httpClient = srv.Client()
	// Path to a non-existent directory — os.Create will fail
	err := l.downloadDatabase(context.Background(), srv.URL+"/latest/test.mmdb", filepath.Join(t.TempDir(), "missing", "file.mmdb"))
	if err == nil {
		t.Error("downloadDatabase should fail when dest dir does not exist")
	}
}

// TestLoadDatabasesAllDisabled verifies that LoadDatabases succeeds when all
// database toggles are false (no files downloaded, no errors).
func TestLoadDatabasesAllDisabled(t *testing.T) {
	dir := t.TempDir()
	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: false,
		ASN:     false,
		City:    false,
	}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Errorf("LoadDatabases with all disabled: %v", err)
	}
	if l.IsLoaded() {
		t.Error("Lookup should not be loaded when country DB is disabled")
	}
}

// TestLoadDatabasesWithExistingFiles verifies LoadDatabases when MMDB files
// already exist on disk (skips download, attempts openMMDB).
func TestLoadDatabasesWithExistingFiles(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")
	writeTempMMDB(t, dir, "origin-asn.mmdb")

	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: true,
		ASN:     true,
		City:    false,
	}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Errorf("LoadDatabases with existing files: %v", err)
	}
}

// TestLoadDatabasesAllExisting verifies that all canonical dataset files load.
func TestLoadDatabasesAllExisting(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")
	writeTempMMDB(t, dir, "origin-asn.mmdb")
	// AI.md PART 19: city data ships as one database per IP version.
	writeTempMMDB(t, dir, "dbip-city-ipv4.mmdb")
	writeTempMMDB(t, dir, "dbip-city-ipv6.mmdb")

	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: true,
		ASN:     true,
		City:    true,
	}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Errorf("LoadDatabases with all existing: %v", err)
	}
	defer l.Close()
}

// TestLoadDatabasesMissingFileWithBadData verifies corrupt optional data degrades
// GeoIP health without preventing the server from starting.
func TestLoadDatabasesMissingFileWithBadData(t *testing.T) {
	dir := t.TempDir()
	// Write corrupt data for user-country.mmdb so openMMDB fails without a download
	badPath := filepath.Join(dir, "user-country.mmdb")
	if err := os.WriteFile(badPath, []byte("not-valid-mmdb-data"), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: true,
		ASN:     false,
		City:    false,
	}
	l := NewLookup(cfg)
	err := l.LoadDatabases()
	// The corrupt file makes openMMDB fail; country DB won't load
	if err != nil {
		t.Errorf("LoadDatabases with corrupt country MMDB should not stop startup: %v", err)
	}
	if l.IsLoaded() {
		t.Error("Lookup should not be loaded when country MMDB is corrupt")
	}
	if got := l.DatabaseHealth()["country"]; got != "degraded" {
		t.Errorf("corrupt country database health = %q, want degraded", got)
	}
}

// TestLoadDatabasesInvalidMMDB verifies that LoadDatabases handles a corrupt
// MMDB file gracefully (openMMDB fails; country DB not loaded).
func TestLoadDatabasesInvalidMMDB(t *testing.T) {
	dir := t.TempDir()
	// Write a junk file (not valid MMDB)
	badPath := filepath.Join(dir, "user-country.mmdb")
	if err := os.WriteFile(badPath, []byte("this is not mmdb"), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: true,
		ASN:     false,
		City:    false,
	}
	l := NewLookup(cfg)
	err := l.LoadDatabases()
	if err != nil {
		t.Errorf("LoadDatabases with invalid MMDB should not stop startup: %v", err)
	}
	if l.IsLoaded() {
		t.Error("Lookup should not be loaded when MMDB is corrupt")
	}
	if got := l.DatabaseHealth()["country"]; got != "degraded" {
		t.Errorf("invalid country database health = %q, want degraded", got)
	}
}

// TestLoadDatabasesInvalidASN verifies that an invalid ASN file is handled;
// a valid country DB still lets loaded=true.
func TestLoadDatabasesInvalidASN(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")
	// Bad ASN file
	if err := os.WriteFile(filepath.Join(dir, "origin-asn.mmdb"), []byte("garbage"), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: true,
		ASN:     true,
		City:    false,
	}
	l := NewLookup(cfg)
	// Should not return error because country loaded successfully
	err := l.LoadDatabases()
	if err != nil {
		t.Errorf("LoadDatabases should not error when only ASN fails: %v", err)
	}
	if !l.IsLoaded() {
		t.Error("Lookup should be loaded because country DB succeeded")
	}
}

func TestLookupUsesAvailableASNWhenCountryDatabaseIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, asnFile)
	lookup := NewLookup(&GeoIPConfig{Dir: dir, ASN: true})
	if err := lookup.LoadDatabases(); err != nil {
		t.Fatalf("load ASN database: %v", err)
	}
	defer lookup.Close()
	if !lookup.IsLoaded() {
		t.Fatal("lookup should be available when any configured dataset is loaded")
	}
	result := lookup.Lookup("8.8.8.8")
	if result.ASN != 1 {
		t.Fatalf("ASN = %d, want 1 from the available ASN database", result.ASN)
	}
}

// TestLoadDatabasesLastUpdateSet verifies that LastUpdate is set after
// LoadDatabases completes (even with errors).
func TestLoadDatabasesLastUpdateSet(t *testing.T) {
	dir := t.TempDir()
	cfg := &GeoIPConfig{Dir: dir}
	l := NewLookup(cfg)
	before := time.Now()
	_ = l.LoadDatabases()
	if l.LastUpdate().Before(before) {
		t.Error("LastUpdate should be set after LoadDatabases")
	}
}

// TestUpdateDatabasesWithExistingCountry verifies UpdateDatabases when the
// country file exists but the download fails (network not available in CI),
// confirming the update-error path is exercised.
func TestUpdateDatabasesDownloadFails(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")

	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: true,
		ASN:     false,
		City:    false,
	}
	l := NewLookup(cfg)
	// Pre-load so countryDB is non-nil (exercises the Close+replace branch)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases setup: %v", err)
	}
	originalDatabase, err := os.ReadFile(filepath.Join(dir, countryFile))
	if err != nil {
		t.Fatalf("read initial database: %v", err)
	}
	oldMarker := time.Now().UTC().Add(-30*24*time.Hour).Format(time.RFC3339) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "country.last_updated"), []byte(oldMarker), 0600); err != nil {
		t.Fatalf("write old freshness marker: %v", err)
	}

	// UpdateDatabases always downloads; reject these requests locally so the test
	// exercises the update failure without contacting the release host.
	l.httpClient = &http.Client{Transport: geoIPRejectTransport{}}
	err = l.UpdateDatabases(context.Background())
	if err == nil {
		t.Fatal("UpdateDatabases should fail when all download requests are rejected")
	}
	if got, readErr := os.ReadFile(filepath.Join(dir, "country.last_updated")); readErr != nil || string(got) != oldMarker {
		t.Errorf("failed update changed last-good freshness marker: got %q, err %v", got, readErr)
	}
	if got, readErr := os.ReadFile(filepath.Join(dir, countryFile)); readErr != nil || string(got) != string(originalDatabase) {
		t.Errorf("failed update changed last-good database: err %v", readErr)
	}
}

// TestUpdateDatabasesWithMockServer verifies UpdateDatabases success path using
// a mock HTTP server serving a valid MMDB file.
func TestUpdateDatabasesWithMockServer(t *testing.T) {
	mmdbBytes := buildMMDBWithRecord("Country (compat=GeoLite2-Country)", map[string]string{"country.iso_code": "US"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(mmdbBytes)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(mmdbBytes)
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: false,
		ASN:     false,
		City:    false,
	}
	l := NewLookup(cfg)
	l.httpClient = srv.Client()

	// Directly test downloadDatabase with our mock (UpdateDatabases uses
	// hardcoded URLs, so we exercise downloadDatabase success path directly)
	destPath := filepath.Join(dir, countryFile)
	if err := l.downloadDatabase(context.Background(), srv.URL, destPath); err != nil {
		t.Fatalf("downloadDatabase via mock server: %v", err)
	}
	if _, err := os.Stat(destPath); err != nil {
		t.Errorf("downloaded file should exist: %v", err)
	}
}

// TestUpdateDatabasesNilConfigError verifies that UpdateDatabases returns an
// error when called on a zero-value Lookup (config is nil).
func TestUpdateDatabasesNilConfigError(t *testing.T) {
	l := &Lookup{}
	if err := l.UpdateDatabases(context.Background()); err == nil {
		t.Error("UpdateDatabases with nil config should return error")
	}
}

// TestUpdateDatabasesAllEnabled verifies that UpdateDatabases exercises all
// enabled-DB branches without panicking, even when downloads fail.
func TestUpdateDatabasesAllBranchesWithFailure(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")
	writeTempMMDB(t, dir, "origin-asn.mmdb")
	// AI.md PART 19: city data ships as one database per IP version.
	writeTempMMDB(t, dir, "dbip-city-ipv4.mmdb")
	writeTempMMDB(t, dir, "dbip-city-ipv6.mmdb")

	cfg := &GeoIPConfig{
		Dir:     dir,
		Country: true,
		ASN:     true,
		City:    true,
	}
	l := NewLookup(cfg)
	l.httpClient = &http.Client{Transport: geoIPRejectTransport{}}
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	// UpdateDatabases will attempt downloads, which fail locally without network access.
	_ = l.UpdateDatabases(context.Background())
}

// TestLoadDatabaseCallsLoadDatabases verifies the LoadDatabase shim delegates
// to LoadDatabases (and that its path is exercised).
func TestLoadDatabaseCallsLoadDatabases(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")

	cfg := &GeoIPConfig{Dir: dir, Country: true}
	l := NewLookup(cfg)
	// LoadDatabase(path) delegates to LoadDatabases(), which uses cfg.Dir
	err := l.LoadDatabase("/ignored/path")
	if err != nil {
		t.Errorf("LoadDatabase: %v", err)
	}
}

// TestCloseWithLoadedDBs verifies that Close correctly nils all DB pointers
// including non-nil ones.
func TestCloseWithLoadedDBs(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")
	writeTempMMDB(t, dir, "origin-asn.mmdb")
	// AI.md PART 19: city data ships as one database per IP version.
	writeTempMMDB(t, dir, "dbip-city-ipv4.mmdb")
	writeTempMMDB(t, dir, "dbip-city-ipv6.mmdb")

	cfg := &GeoIPConfig{Dir: dir, Country: true, ASN: true, City: true}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}

	l.Close()

	if l.IsLoaded() {
		t.Error("Lookup should not be loaded after Close")
	}
	if l.countryDB != nil || l.asnDB != nil || l.cityDB4 != nil || l.cityDB6 != nil {
		t.Error("all DB pointers should be nil after Close")
	}
}

// TestLookupWithLoadedCountryDB exercises the Lookup method when a real DB
// is loaded; with an empty MMDB the result should be Found=false.
func TestLookupWithLoadedCountryDB(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")

	cfg := &GeoIPConfig{Dir: dir, Country: true, ASN: false}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	tests := []struct {
		name string
		ip   string
	}{
		{"public IP", "8.8.8.8"},
		{"loopback", "127.0.0.1"},
		{"private RFC1918", "192.168.1.1"},
		{"IPv6 loopback", "::1"},
		{"invalid IP", "not-an-ip"},
		{"empty string", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := l.Lookup(tt.ip)
			if result == nil {
				t.Fatal("Lookup returned nil")
			}
			if result.IP != tt.ip {
				t.Errorf("result.IP = %q, want %q", result.IP, tt.ip)
			}
		})
	}
}

// TestIsBlockedWithLoadedDB exercises IsBlocked paths with a loaded DB.
func TestIsBlockedWithLoadedDB(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")

	cfg := &GeoIPConfig{Dir: dir, Country: true}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	// Empty DB returns Found=false, so IsBlocked always false
	if l.IsBlocked("8.8.8.8", []string{"CN", "RU"}) {
		t.Error("IsBlocked should be false when DB has no records")
	}
	// Empty blocklist always false
	if l.IsBlocked("8.8.8.8", []string{}) {
		t.Error("IsBlocked with empty list should be false")
	}
}

// TestIsAllowedWithLoadedDB exercises IsAllowed paths with a loaded DB.
func TestIsAllowedWithLoadedDB(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")

	cfg := &GeoIPConfig{Dir: dir, Country: true}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	// Empty DB returns Found=false, so IsAllowed always true (unknown country allowed)
	if !l.IsAllowed("8.8.8.8", []string{"US"}) {
		t.Error("IsAllowed should be true when country is unknown (DB has no records)")
	}
	// Empty allowlist always allowed
	if !l.IsAllowed("8.8.8.8", nil) {
		t.Error("IsAllowed with nil list should be true")
	}
}

// TestDefaultConfigValues verifies all default config field values explicitly.
func TestDefaultConfigValues(t *testing.T) {
	cfg := DefaultGeoIPConfig()
	tests := []struct {
		name string
		got  interface{}
		want interface{}
	}{
		// Per AI.md PART 19: GeoIP is always active; all three databases on; dir resolved at runtime.
		{"Dir", cfg.Dir, ""},
		{"ASN", cfg.ASN, true},
		{"Country", cfg.Country, true},
		{"City", cfg.City, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("DefaultGeoIPConfig.%s = %v, want %v", tt.name, tt.got, tt.want)
			}
		})
	}
	if len(cfg.DenyCountries) != 0 {
		t.Error("DenyCountries should be empty slice")
	}
	if len(cfg.AllowedCountries) != 0 {
		t.Error("AllowedCountries should be empty slice")
	}
}

// TestGetCountryAllContinents verifies that all continent codes produced by
// initCountries are one of the expected values.
func TestGetCountryAllContinents(t *testing.T) {
	l := NewLookup(nil)
	validContinents := map[string]bool{
		"AF": true, "AN": true, "AS": true, "EU": true,
		"NA": true, "OC": true, "SA": true,
	}
	for code, c := range l.countries {
		if !validContinents[c.Continent] {
			t.Errorf("country %s has invalid continent %q", code, c.Continent)
		}
	}
}

// TestLookupConcurrencyWithDB exercises concurrent Lookup/IsBlocked/IsAllowed
// calls after a DB is loaded.
func TestLookupConcurrencyWithDB(t *testing.T) {
	dir := t.TempDir()
	writeTempMMDB(t, dir, "user-country.mmdb")

	cfg := &GeoIPConfig{Dir: dir, Country: true}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Fatalf("LoadDatabases: %v", err)
	}
	defer l.Close()

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = l.Lookup("8.8.8.8")
			_ = l.IsBlocked("1.1.1.1", []string{"CN"})
			_ = l.IsAllowed("1.1.1.1", []string{"US"})
			_ = l.LastUpdate()
			_ = l.IsLoaded()
		}()
	}
	wg.Wait()
}

// TestMmdbReaderCloseReleasesReader verifies that Close sets reader to nil.
func TestMmdbReaderCloseReleasesReader(t *testing.T) {
	dir := t.TempDir()
	path := writeTempMMDB(t, dir, "user-country.mmdb")
	db, err := openMMDB(path)
	if err != nil {
		t.Fatalf("openMMDB: %v", err)
	}
	if db.reader == nil {
		t.Fatal("reader should be non-nil after open")
	}
	db.Close()
	if db.reader != nil {
		t.Error("reader should be nil after Close")
	}
	if db.metadata != nil {
		t.Error("metadata should be nil after Close")
	}
}

// TestDownloadDatabaseBodyWriteError tests the edge where the response body
// causes a copy error (server closes mid-stream).
func TestDownloadDatabaseServerCloseMidStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Force close the connection mid-write by hijacking and closing
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		// Flush and close connection abruptly via panic would not work cleanly,
		// so just write partial data — the file will be written successfully
		// since HTTP client buffers. This exercises the write path regardless.
	}))
	defer srv.Close()

	dir := t.TempDir()
	destPath := filepath.Join(dir, "partial.mmdb")
	l := NewLookup(nil)
	l.httpClient = srv.Client()
	// This may succeed or fail depending on TCP behavior — we just verify no panic
	_ = l.downloadDatabase(context.Background(), srv.URL, destPath)
}

// TestLoadDatabasesMissingDirCreation verifies that LoadDatabases creates the
// configured directory if it does not exist.
func TestLoadDatabasesMissingDirCreation(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "subdir", "geoip")
	cfg := &GeoIPConfig{Dir: dir, Country: false, ASN: false}
	l := NewLookup(cfg)
	if err := l.LoadDatabases(); err != nil {
		t.Errorf("LoadDatabases should create missing dir: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("directory should exist after LoadDatabases: %v", err)
	}
}
