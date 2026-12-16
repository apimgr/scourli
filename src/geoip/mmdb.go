// Package geoip MMDB reader implementation.
//
// Per AI.md PART 19: use github.com/oschwald/maxminddb-golang to read
// ip-location-db MMDB files. ip-location-db embeds custom database_type
// strings (e.g. "asn ipv4", "city ipv6") that geoip2-golang rejects, so we
// use the lower-level maxminddb reader and decode into generic maps.
package geoip

import (
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/oschwald/maxminddb-golang"
)

// mmdbMetadata mirrors the subset of MMDB metadata callers care about.
type mmdbMetadata struct {
	NodeCount                uint32
	RecordSize               uint16
	IPVersion                uint16
	DatabaseType             string
	Languages                []string
	BinaryFormatMajorVersion uint16
	BinaryFormatMinorVersion uint16
	BuildEpoch               uint64
	Description              map[string]string
}

// mmdbReader wraps a maxminddb.Reader and decodes records as generic maps.
// The wrapper keeps the same public method set the rest of the package depends
// on so callers (geoip.go) do not need to change.
type mmdbReader struct {
	mu       sync.RWMutex
	reader   *maxminddb.Reader
	metadata *mmdbMetadata
}

type countryDatabaseRecord struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
}

type asnDatabaseRecord struct {
	Number       uint   `maxminddb:"autonomous_system_number"`
	Organization string `maxminddb:"autonomous_system_organization"`
}

type cityDatabaseRecord struct {
	City        string  `maxminddb:"city"`
	CountryCode string  `maxminddb:"country_code"`
	State1      string  `maxminddb:"state1"`
	State2      string  `maxminddb:"state2"`
	Postcode    string  `maxminddb:"postcode"`
	Latitude    float64 `maxminddb:"latitude"`
	Longitude   float64 `maxminddb:"longitude"`
	Timezone    string  `maxminddb:"timezone"`
}

// openMMDB opens an MMDB database file from disk.
func openMMDB(path string) (*mmdbReader, error) {
	if path == "" {
		return nil, errors.New("mmdb path is empty")
	}
	r, err := maxminddb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open mmdb: %w", err)
	}
	meta := &mmdbMetadata{
		NodeCount:                uint32(r.Metadata.NodeCount),
		RecordSize:               uint16(r.Metadata.RecordSize),
		IPVersion:                uint16(r.Metadata.IPVersion),
		DatabaseType:             r.Metadata.DatabaseType,
		Languages:                r.Metadata.Languages,
		BinaryFormatMajorVersion: uint16(r.Metadata.BinaryFormatMajorVersion),
		BinaryFormatMinorVersion: uint16(r.Metadata.BinaryFormatMinorVersion),
		BuildEpoch:               uint64(r.Metadata.BuildEpoch),
		Description:              r.Metadata.Description,
	}
	return &mmdbReader{reader: r, metadata: meta}, nil
}

func (r *mmdbReader) metadataSnapshot() *mmdbMetadata {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.metadata == nil {
		return nil
	}
	metadata := *r.metadata
	return &metadata
}

// lookupRecord decodes the record for ip into a generic map. Returns nil when
// the IP has no record or the reader is closed.
func (r *mmdbReader) lookupRecord(ip net.IP) map[string]interface{} {
	record, _, _ := r.lookupRecordStatus(ip)
	return record
}

func (r *mmdbReader) lookupRecordStatus(ip net.IP) (map[string]interface{}, bool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.reader == nil || ip == nil {
		return nil, false, nil
	}
	var record interface{}
	if err := r.reader.Lookup(ip, &record); err != nil {
		return nil, false, err
	}
	if record == nil {
		return nil, false, nil
	}
	if m, ok := record.(map[string]interface{}); ok {
		return m, true, nil
	}
	return nil, true, nil
}

// asString returns the string at key from a generic decoded map.
func asString(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// asUint returns the uint at key from a generic decoded map.
func asUint(m map[string]interface{}, key string) uint {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case uint64:
			return uint(n)
		case uint32:
			return uint(n)
		case uint16:
			return uint(n)
		case int:
			return uint(n)
		case int64:
			return uint(n)
		}
	}
	return 0
}

// asFloat returns the float at key from a generic decoded map.
func asFloat(m map[string]interface{}, key string) float64 {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			return n
		case float32:
			return float64(n)
		}
	}
	return 0
}

// asMap returns the nested map at key from a generic decoded map.
func asMap(m map[string]interface{}, key string) map[string]interface{} {
	if v, ok := m[key]; ok {
		if inner, ok := v.(map[string]interface{}); ok {
			return inner
		}
	}
	return nil
}

// LookupCountry returns the canonical nested country.iso_code value for an IP.
func (r *mmdbReader) LookupCountry(ip net.IP) string {
	m := r.lookupRecord(ip)
	return lookupCountryCode(m)
}

// LookupCountryStatus distinguishes an unknown address from an MMDB read
// failure so request policy can fail open when the database lookup errors.
func (r *mmdbReader) LookupCountryStatus(ip net.IP) (string, bool, error) {
	var record countryDatabaseRecord
	found, err := r.decodeRecord(ip, &record)
	return record.Country.ISOCode, found, err
}

func lookupCountryCode(m map[string]interface{}) string {
	if m == nil {
		return ""
	}
	if country := asMap(m, "country"); country != nil {
		return asString(country, "iso_code")
	}
	return ""
}

// LookupASN returns the autonomous system number and organization for an IP.
func (r *mmdbReader) LookupASN(ip net.IP) (uint, string) {
	var record asnDatabaseRecord
	if _, err := r.decodeRecord(ip, &record); err != nil {
		return 0, ""
	}
	return record.Number, record.Organization
}

// LookupCity returns the city, region, postal, lat/lon and timezone for an IP.
func (r *mmdbReader) LookupCity(ip net.IP) (city, region, postal string, lat, lon float64, tz string) {
	var record cityDatabaseRecord
	if _, err := r.decodeRecord(ip, &record); err != nil {
		return
	}
	return record.City, record.State1, record.Postcode, record.Latitude, record.Longitude, record.Timezone
}

func (r *mmdbReader) decodeRecord(ip net.IP, target any) (bool, error) {
	if r == nil || ip == nil {
		return false, nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.reader == nil {
		return false, nil
	}
	_, found, err := r.reader.LookupNetwork(ip, target)
	if err != nil {
		return false, err
	}
	return found, nil
}

// Close releases the underlying reader.
func (r *mmdbReader) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader != nil {
		_ = r.reader.Close()
		r.reader = nil
	}
	r.metadata = nil
}
