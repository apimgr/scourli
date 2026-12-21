package instant

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/apimgr/scourli/src/geoip"
)

// IPHandler handles IP address lookups — both "what is my ip" queries and
// specific IP lookups ("ip 1.2.3.4" or bare "8.8.8.8").
// When a *geoip.Lookup is present in the context (via WithGeoIPLookup) the
// response is enriched with country, city, region, timezone, and ASN data.
type IPHandler struct {
	// myIPPatterns match queries about the user's own IP
	myIPPatterns []*regexp.Regexp
	// specificIPPattern matches queries about a specific IPv4 address
	specificIPPattern *regexp.Regexp
	// bareIPPattern matches a bare IPv4 address as the entire query
	bareIPPattern *regexp.Regexp
	// specificIPv6Pattern matches an explicitly prefixed IPv6 address.
	specificIPv6Pattern *regexp.Regexp
	// bareIPv6Pattern matches a bare IPv6 literal as the entire query.
	bareIPv6Pattern *regexp.Regexp
}

func NewIPHandler() *IPHandler {
	return &IPHandler{
		myIPPatterns: []*regexp.Regexp{
			regexp.MustCompile(`(?i)^my\s+ip\s*$`),
			regexp.MustCompile(`(?i)^my\s+ip\s+address\s*$`),
			regexp.MustCompile(`(?i)^what\s+is\s+my\s+ip\s*\??$`),
			regexp.MustCompile(`(?i)^ip\s+address\s*$`),
			regexp.MustCompile(`(?i)^ip\s+info\s*$`),
			// bare "ip" or "ip:" with no address — shows client's IP
			regexp.MustCompile(`(?i)^ip[:\s]*$`),
		},
		// matches "ip 1.2.3.4" or "ip: 1.2.3.4" — looks up a specific address
		specificIPPattern: regexp.MustCompile(`(?i)^ip[:\s]+([\d]{1,3}\.[\d]{1,3}\.[\d]{1,3}\.[\d]{1,3})\s*$`),
		// matches a bare IPv4 address, e.g. "8.8.8.8"
		bareIPPattern: regexp.MustCompile(`^([\d]{1,3}\.[\d]{1,3}\.[\d]{1,3}\.[\d]{1,3})\s*$`),
		// IPv6 literals always contain a colon; net.ParseIP validates the captured address.
		specificIPv6Pattern: regexp.MustCompile(`(?i)^ip[:\s]+([0-9a-f:.]*:[0-9a-f:.]+)\s*$`),
		bareIPv6Pattern:     regexp.MustCompile(`(?i)^([0-9a-f:.]*:[0-9a-f:.]+)\s*$`),
	}
}

func (h *IPHandler) Name() string { return "ip" }

func (h *IPHandler) Patterns() []*regexp.Regexp {
	all := make([]*regexp.Regexp, 0, len(h.myIPPatterns)+4)
	all = append(all, h.myIPPatterns...)
	all = append(all, h.specificIPPattern, h.bareIPPattern, h.specificIPv6Pattern, h.bareIPv6Pattern)
	return all
}

func (h *IPHandler) CanHandle(query string) bool {
	for _, p := range h.myIPPatterns {
		if p.MatchString(query) {
			return true
		}
	}
	if h.specificIPPattern.MatchString(query) || h.bareIPPattern.MatchString(query) {
		return true
	}
	for _, pattern := range []*regexp.Regexp{h.specificIPv6Pattern, h.bareIPv6Pattern} {
		if match := pattern.FindStringSubmatch(query); len(match) == 2 && net.ParseIP(match[1]) != nil {
			return true
		}
	}
	return false
}

func (h *IPHandler) HandleInstantQuery(ctx context.Context, query string) (*Answer, error) {
	// Check for specific IP lookup first ("ip 1.2.3.4" or bare "8.8.8.8")
	if m := h.specificIPPattern.FindStringSubmatch(query); len(m) == 2 {
		return h.lookupSpecificIP(ctx, query, m[1])
	}
	if m := h.bareIPPattern.FindStringSubmatch(query); len(m) == 2 {
		return h.lookupSpecificIP(ctx, query, m[1])
	}
	for _, pattern := range []*regexp.Regexp{h.specificIPv6Pattern, h.bareIPv6Pattern} {
		if m := pattern.FindStringSubmatch(query); len(m) == 2 && net.ParseIP(m[1]) != nil {
			return h.lookupSpecificIP(ctx, query, m[1])
		}
	}
	return h.handleMyIP(ctx, query)
}

// handleMyIP returns the client's public IP address as seen by the server,
// enriched with GeoIP data when the MMDB lookup service is available.
func (h *IPHandler) handleMyIP(ctx context.Context, query string) (*Answer, error) {
	rawClientIP := ClientIPFromContext(ctx)

	// Parse through net.ParseIP so only a well-formed IP literal reaches HTML.
	// This strips any header-injection attempts before they reach the template.
	var safeIP string
	var parsed net.IP
	if rawClientIP != "" {
		if parsed = net.ParseIP(rawClientIP); parsed != nil {
			// .String() always returns a canonical IP literal — safe to interpolate.
			safeIP = parsed.String()
		}
	}

	data := map[string]interface{}{"ip": safeIP}

	var content strings.Builder
	if safeIP == "" {
		content.WriteString("<em class=\"instant-answer-emphasis-muted\">Unable to determine your IP address</em>")
		return &Answer{
			Type:    AnswerTypeIP,
			Query:   query,
			Title:   "Your IP Address",
			Content: content.String(),
			Data:    data,
		}, nil
	}

	fmt.Fprintf(&content, "<strong class=\"instant-answer-emphasis\">Your IP:</strong> <code>%s</code><br>", safeIP)
	fmt.Fprintf(&content, "<strong class=\"instant-answer-emphasis\">Version:</strong> %s<br>", ipVersion(parsed))
	fmt.Fprintf(&content, "<strong class=\"instant-answer-emphasis\">Type:</strong> %s<br>", ipClassification(parsed))

	// Enrich with GeoIP data when available — fail-open, never block on lookup error.
	if lookup := GeoIPLookupFromContext(ctx); lookup != nil && parsed.IsGlobalUnicast() {
		if geo := lookup.Lookup(safeIP); geo != nil && geo.Found {
			appendGeoFields(&content, data, geo)
		}
	}

	return &Answer{
		Type:    AnswerTypeIP,
		Query:   query,
		Title:   "Your IP Address",
		Content: content.String(),
		Data:    data,
	}, nil
}

// lookupSpecificIP returns classification and GeoIP information for an explicit IP.
func (h *IPHandler) lookupSpecificIP(ctx context.Context, query, rawIP string) (*Answer, error) {
	ip := net.ParseIP(rawIP)
	if ip == nil {
		return &Answer{
			Type:  AnswerTypeIP,
			Query: query,
			Title: "IP Address",
			// rawIP comes from a regex that only matches digit-and-dot sequences — safe to display.
			Content: fmt.Sprintf("<strong class=\"instant-answer-emphasis\">%s</strong> is not a valid IP address", rawIP),
			Data:    map[string]interface{}{"ip": rawIP, "valid": false},
		}, nil
	}

	safeIP := ip.String()
	class := ipClassification(ip)
	data := map[string]interface{}{
		"ip":    safeIP,
		"valid": true,
		"type":  class,
	}

	var content strings.Builder
	fmt.Fprintf(&content, "<strong class=\"instant-answer-emphasis\">IP:</strong> <code>%s</code><br>", safeIP)
	fmt.Fprintf(&content, "<strong class=\"instant-answer-emphasis\">Version:</strong> %s<br>", ipVersion(ip))
	fmt.Fprintf(&content, "<strong class=\"instant-answer-emphasis\">Type:</strong> %s<br>", class)

	// Enrich with GeoIP data for public unicast addresses only.
	if lookup := GeoIPLookupFromContext(ctx); lookup != nil && ip.IsGlobalUnicast() {
		if geo := lookup.Lookup(safeIP); geo != nil && geo.Found {
			appendGeoFields(&content, data, geo)
		}
	}

	return &Answer{
		Type:    AnswerTypeIP,
		Query:   query,
		Title:   "IP Address: " + safeIP,
		Content: content.String(),
		Data:    data,
	}, nil
}

// appendGeoFields writes non-empty GeoIP result fields into content and data.
// Callers must check geo.Found before calling — this function trusts that invariant.
func appendGeoFields(content *strings.Builder, data map[string]interface{}, geo *geoip.GeoIPResult) {
	if geo.CountryCode != "" {
		line := geo.CountryCode
		if geo.CountryName != "" {
			line = fmt.Sprintf("%s (%s)", geo.CountryName, geo.CountryCode)
		}
		fmt.Fprintf(content, "<strong class=\"instant-answer-emphasis\">Country:</strong> %s<br>", line)
		data["country_code"] = geo.CountryCode
		data["country_name"] = geo.CountryName
	}

	if geo.Continent != "" {
		data["continent"] = geo.Continent
	}

	if geo.City != "" {
		if geo.Region != "" {
			fmt.Fprintf(content, "<strong class=\"instant-answer-emphasis\">City:</strong> %s, %s<br>", geo.City, geo.Region)
		} else {
			fmt.Fprintf(content, "<strong class=\"instant-answer-emphasis\">City:</strong> %s<br>", geo.City)
		}
		data["city"] = geo.City
		data["region"] = geo.Region
	} else if geo.Region != "" {
		fmt.Fprintf(content, "<strong class=\"instant-answer-emphasis\">Region:</strong> %s<br>", geo.Region)
		data["region"] = geo.Region
	}

	if geo.PostalCode != "" {
		data["postal_code"] = geo.PostalCode
	}

	if geo.Timezone != "" {
		fmt.Fprintf(content, "<strong class=\"instant-answer-emphasis\">Timezone:</strong> %s<br>", geo.Timezone)
		data["timezone"] = geo.Timezone
	}

	if geo.Latitude != 0 {
		data["latitude"] = geo.Latitude
		data["longitude"] = geo.Longitude
	}

	if geo.ASN != 0 {
		if geo.ASNOrg != "" {
			fmt.Fprintf(content, "<strong class=\"instant-answer-emphasis\">ASN:</strong> AS%d (%s)<br>", geo.ASN, geo.ASNOrg)
		} else {
			fmt.Fprintf(content, "<strong class=\"instant-answer-emphasis\">ASN:</strong> AS%d<br>", geo.ASN)
		}
		data["asn"] = geo.ASN
		data["asn_org"] = geo.ASNOrg
	}
}

// ipVersion returns "IPv4" or "IPv6" for an already-parsed address.
func ipVersion(ip net.IP) string {
	if ip.To4() != nil {
		return "IPv4"
	}
	return "IPv6"
}

// ipClassification returns a human-readable classification for an IP address.
func ipClassification(ip net.IP) string {
	switch {
	case ip.IsLoopback():
		return "Loopback"
	case ip.IsLinkLocalUnicast():
		return "Link-local"
	case ip.IsPrivate():
		return "Private"
	case ip.IsMulticast():
		return "Multicast"
	default:
		return "Public"
	}
}
