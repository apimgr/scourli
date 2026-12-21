package output

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/direct"
	"github.com/apimgr/scourli/src/instant"
)

type DirectAnswerResponse struct {
	Type string                 `json:"type"`
	Data map[string]interface{} `json:"data"`
}

type InstantAnswerResponse struct {
	Type string                 `json:"type"`
	Data map[string]interface{} `json:"data"`
}

func TestAnswerFieldRegistryInventory(t *testing.T) {
	inventories := map[string]map[string]string{
		"direct": {
			"tldr": "platform command markdown", "man": "name section synopsis description", "cheat": "command raw",
			"dns": "domain records", "whois": "domain status dnssec_status registrar registrant created expires updated nameservers",
			"resolve":   "hostname ipv4 ipv6 ptr geoip dns_timings",
			"cert":      "subject issuer notBefore notAfter sans serial version keyAlgo keySize sigAlgo isCA chainLen valid dateValid hostnameValid chainTrusted verificationError chain chainOrder embeddedSCTs ctEntries ctAvailable rating daysUntilExpiry",
			"headers":   "url status statusText headers security",
			"asn":       "asn name description country rir dateAllocated ipv4Prefixes ipv6Prefixes ipv4PrefixCount ipv6PrefixCount ipv4AddressCount ipv6AddressCount upstreams downstreams history upstreamSource lookingGlass",
			"subnet":    "cidr network broadcast firstUsable lastUsable subnetMask wildcardMask prefixLength totalHosts usableHosts isIPv6",
			"wiki":      "title extract description url thumbnail language sections infobox related_articles",
			"dict":      "phonetic frequency_per_million translations",
			"thesaurus": "word synonyms antonyms synonym_entries antonym_entries senses related_words synonyms_available antonyms_available related_available senses_available formality_intensity_available formality_intensity thesaurus_data_license thesaurus_data_attribution",
			"pkg":       "name description version license registry weekly_downloads dependencies updated repository readme_preview description_type downloads recent_downloads popularity",
			"cve":       "id description cvss severity vector published modified references affected remediation exploit_available",
			"rfc":       "number title abstract authors date", "directory": "term query filters results",
			"html": "input output mode", "unicode": "character codePoint name category utf8 utf16 decimal htmlEntity htmlHex",
			"emoji": "search emojis count", "escape": "input format escapes", "json": "input output mode valid keys depth sizeInput sizeOutput",
			"yaml": "input output mode valid", "http": "code name description category", "port": "port service description protocol",
			"cron": "expression fields description nextRuns", "chmod": "octal relative symbolic owner group other baseline",
			"regex": "pattern valid analysis numSubexp", "jwt": "header payload expired expiresIn",
			"timestamp": "unix unixMilli iso8601 rfc2822 human relative utc", "robots": "url content analysis",
			"sitemap": "url urlCount isIndex sitemapIndex", "tech": "url technologies", "feed": "url feeds",
			"expand": "original final redirects hops safe url domain reputation_checked rating checks archives snapshots snapshot_count selected_snapshot selected_snapshot_id selected_snapshot_index archived_content live_content",
			"safe":   "url domain safe reputation_checked rating checks redirects original final hops archives snapshots snapshot_count selected_snapshot selected_snapshot_id selected_snapshot_index archived_content live_content",
			"cache":  "url archives snapshots snapshot_count selected_snapshot selected_snapshot_id selected_snapshot_index archived_content live_content original final redirects hops safe domain reputation_checked rating checks",
			"case":   "input conversions target", "slug": "input slugs", "lorem": "text count unit wordCount charCount",
			"word":     "charCount charNoSpaces wordCount sentenceCount paragraphCount lineCount avgWordLen readingTime speakingTime",
			"beautify": "input output language input_lines output_lines indent style minified", "diff": "text1 text2 diff word_level ignore_whitespace",
			"useragent": "raw parsed", "mime": "type extensions category description binary",
			"license": "spdx name permissions conditions limitations osi copyleft",
			"country": "name official cca2 cca3 ccn3 capital population timezones drivingSide flagSVG mapURL region subregion area currencies languages tld callingCode flag",
			"slang":   "word definition_count definitions", "rules": "count mode rule_number rule_text search_term",
			"ascii": "text art", "qr": "text image_type image_b64 png_sizes svg_b64 error_correction_svg_b64 size level foreground background",
		},
		"instant": {
			"definition": "word phonetic meanings", "dictionary": "word phonetic meanings", "synonym": "word synonyms groups", "antonym": "word antonyms groups",
			"math": "expression result key", "convert": "value fromUnit toUnit result global",
			"time":      "local utc timestamp type interactive workDuration breakDuration longBreakDuration pomodorosForLongBreak durationSeconds displayTime endTime",
			"date":      "days targetDate date1 date2 baseDate resultDate date weekday weekNumber months",
			"calendar":  "days targetDate date1 date2 baseDate resultDate date weekday weekNumber months",
			"timezone":  "time timezone zone offset worldClock fromTime toTime fromTimezone toTimezone",
			"stopwatch": "type interactive workDuration breakDuration longBreakDuration pomodorosForLongBreak durationSeconds displayTime endTime",
			"ip":        "ip valid type", "zip": "zip country_code location latitude longitude timezone", "hash": "", "base64": "input output operation", "url": "",
			"color": "hex rgb hsl cmyk name complementary", "uuid": "uuid", "random": "result rolls sides min max",
			"password": "password length strength", "qr": "text image_b64 image_type png_sizes svg_b64", "ascii": "input art",
			"case": "input upper lower title camel pascal snake kebab constant", "slug": "input slug underscore camel truncated",
			"json":     "valid error line position input pretty minified type depth keys objects arrays inputSize outputSize",
			"yaml":     "valid error line position column input mode inputFormat yaml json type depth keys maps lists",
			"escape":   "input html javascript url sql regex shell csv xml unicode hex",
			"asn":      "asn name description country rir dateAllocated ipv4Prefixes ipv6Prefixes ipv4PrefixCount ipv6PrefixCount ipv4AddressCount ipv6AddressCount upstreams downstreams history upstreamSource lookingGlass",
			"whois":    "domain status dnssec_status registrar registrant created expires updated nameservers",
			"dns":      "domain records a_records aaaa_records mx_records ns_records txt_records cname_records soa_record",
			"beautify": "language mode input output inputSize outputSize indentSize", "lorem": "text count mode", "tldr": "command",
			"httpcode": "code name description category", "port": "port service protocol description", "cron": "expression", "chmod": "octal symbolic",
			"timestamp": "timestamp utc local", "subnet": "cidr netmask network broadcast usable_hosts", "jwt": "header payload",
			"feed": "domain feeds count", "tech": "domain technologies count",
			"sitemap": "is_index sitemaps sitemap_count urls url_count domain sitemap_url", "safe": "url safe score checks certificate",
			"emoji": "searchTerm count emojis", "htmlentity": "input decoded operation encoded fullEncoded",
			"unicode": "character codePoint decimal utf8Bytes name block category",
			"cert":    "domain error subject_cn subject_org issuer_cn issuer_org not_before not_after days_remaining is_valid dns_names signature_algo public_key_algo chain_length key_usage ext_key_usage",
			"expand":  "original_url final_url hops redirect_count", "headers": "url status_code status protocol headers security_analysis",
			"resolve": "hostname records record_count reverse_hostname", "robots": "domain url status_code found user_agents sitemaps content_size",
		},
	}
	answerTypes := map[string][]string{
		"direct": {
			string(direct.AnswerTypeTLDR), string(direct.AnswerTypeMan), string(direct.AnswerTypeCheat),
			string(direct.AnswerTypeDNS), string(direct.AnswerTypeWhois), string(direct.AnswerTypeResolve), string(direct.AnswerTypeCert), string(direct.AnswerTypeHeaders), string(direct.AnswerTypeASN), string(direct.AnswerTypeSubnet),
			string(direct.AnswerTypeWiki), string(direct.AnswerTypeDict), string(direct.AnswerTypeThesaurus), string(direct.AnswerTypePkg), string(direct.AnswerTypeCVE), string(direct.AnswerTypeRFC), string(direct.AnswerTypeDirectory),
			string(direct.AnswerTypeHTML), string(direct.AnswerTypeUnicode), string(direct.AnswerTypeEmoji), string(direct.AnswerTypeEscape), string(direct.AnswerTypeJSON), string(direct.AnswerTypeYAML),
			string(direct.AnswerTypeHTTP), string(direct.AnswerTypePort), string(direct.AnswerTypeCron), string(direct.AnswerTypeChmod), string(direct.AnswerTypeRegex), string(direct.AnswerTypeJWT), string(direct.AnswerTypeTimestamp),
			string(direct.AnswerTypeRobots), string(direct.AnswerTypeSitemap), string(direct.AnswerTypeTech), string(direct.AnswerTypeFeed), string(direct.AnswerTypeExpand), string(direct.AnswerTypeSafe), string(direct.AnswerTypeCache),
			string(direct.AnswerTypeCase), string(direct.AnswerTypeSlug), string(direct.AnswerTypeLorem), string(direct.AnswerTypeWord), string(direct.AnswerTypeBeautify), string(direct.AnswerTypeDiff),
			string(direct.AnswerTypeUserAgent), string(direct.AnswerTypeMIME), string(direct.AnswerTypeLicense), string(direct.AnswerTypeCountry), string(direct.AnswerTypeSlang), string(direct.AnswerTypeRules), string(direct.AnswerTypeASCII), string(direct.AnswerTypeQR),
		},
		"instant": {
			string(instant.AnswerTypeDefinition), string(instant.AnswerTypeDictionary), string(instant.AnswerTypeSynonym), string(instant.AnswerTypeAntonym), string(instant.AnswerTypeMath), string(instant.AnswerTypeConvert),
			string(instant.AnswerTypeTime), string(instant.AnswerTypeDate), string(instant.AnswerTypeCalendar), string(instant.AnswerTypeTimezone), string(instant.AnswerTypeStopwatch),
			string(instant.AnswerTypeIP), string(instant.AnswerTypeZIP), string(instant.AnswerTypeHash), string(instant.AnswerTypeBase64), string(instant.AnswerTypeURL), string(instant.AnswerTypeColor), string(instant.AnswerTypeUUID), string(instant.AnswerTypeRandom), string(instant.AnswerTypePassword),
			string(instant.AnswerTypeQR), string(instant.AnswerTypeASCII), string(instant.AnswerTypeCase), string(instant.AnswerTypeSlug), string(instant.AnswerTypeJSON), string(instant.AnswerTypeYAML), string(instant.AnswerTypeEscape), string(instant.AnswerTypeASN), string(instant.AnswerTypeWHOIS), string(instant.AnswerTypeDNS), string(instant.AnswerTypeBeautify), string(instant.AnswerTypeLorem),
			string(instant.AnswerTypeTLDR), string(instant.AnswerTypeHTTPCode), string(instant.AnswerTypePort), string(instant.AnswerTypeCron), string(instant.AnswerTypeChmod), string(instant.AnswerTypeTimestamp), string(instant.AnswerTypeSubnet), string(instant.AnswerTypeJWT),
			string(instant.AnswerTypeFeed), string(instant.AnswerTypeTech), string(instant.AnswerTypeSitemap), string(instant.AnswerTypeSafe), string(instant.AnswerTypeEmoji), string(instant.AnswerTypeHTMLEntity), string(instant.AnswerTypeUnicode),
			string(instant.AnswerTypeCert), string(instant.AnswerTypeExpand), string(instant.AnswerTypeHeaders), string(instant.AnswerTypeResolve), string(instant.AnswerTypeRobots),
		},
	}

	for source, expectedTypes := range inventories {
		t.Run(source, func(t *testing.T) {
			declaredTypes := make(map[string]struct{}, len(answerTypes[source]))
			for _, answerType := range answerTypes[source] {
				declaredTypes[answerType] = struct{}{}
			}
			if len(declaredTypes) != len(expectedTypes) {
				t.Fatalf("%s declared answer type count = %d, inventory = %d", source, len(declaredTypes), len(expectedTypes))
			}
			for answerType := range expectedTypes {
				if _, exists := declaredTypes[answerType]; !exists {
					t.Errorf("%s/%s is absent from the package AnswerType constants", source, answerType)
				}
			}
			actualTypes := answerDataFields[source]
			if len(actualTypes) != len(expectedTypes) {
				t.Fatalf("registered %s answer types = %d, inventory = %d", source, len(actualTypes), len(expectedTypes))
			}
			for answerType, fields := range expectedTypes {
				actual := AnswerFieldNames(source, answerType)
				sort.Strings(actual)
				expected := strings.Fields(fields)
				sort.Strings(expected)
				if !reflect.DeepEqual(actual, expected) {
					t.Errorf("%s/%s public fields = %v, want %v", source, answerType, actual, expected)
				}
				values := make(map[string]interface{}, len(expected)+1)
				for _, field := range expected {
					values[field] = "allowed"
				}
				values["unexpected_internal_field"] = "must be removed"
				filtered := AllowAnswerFields(source, answerType, values)
				encoded, err := json.Marshal(filtered)
				if err != nil {
					t.Fatal(err)
				}
				var filteredValues map[string]any
				if err := json.Unmarshal(encoded, &filteredValues); err != nil {
					t.Fatal(err)
				}
				if _, exists := filteredValues["unexpected_internal_field"]; exists {
					t.Errorf("%s/%s allowed an undeclared field", source, answerType)
				}
				if len(filteredValues) != len(expected) {
					t.Errorf("%s/%s returned %d fields, want %d", source, answerType, len(filteredValues), len(expected))
				}
			}
		})
	}
	for _, source := range []string{"direct", "instant"} {
		fields := AllowAnswerFields(source, "unregistered", map[string]interface{}{"secret": "hidden"})
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		var filteredValues map[string]any
		if err := json.Unmarshal(encoded, &filteredValues); err != nil {
			t.Fatal(err)
		}
		if len(filteredValues) != 0 {
			t.Errorf("%s unknown answer type returned fields: %v", source, filteredValues)
		}
	}
}

func TestAnswerDataSanitizerUsesTypeSpecificAllowlist(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		value any
		want  string
	}{
		{
			name: "direct",
			value: DirectAnswerResponse{Type: "dns", Data: map[string]interface{}{
				"domain": "example.test", "records": []string{"192.168.1.2"}, "internal_token": "hidden",
			}},
			want: `{"type":"dns","data":{"domain":"example.test","records":["[redacted]"]}}`,
		},
		{
			name: "instant",
			value: InstantAnswerResponse{Type: "dns", Data: map[string]interface{}{
				"domain": "example.test", "records": []string{"192.168.1.2"}, "internal_token": "hidden",
			}},
			want: `{"type":"dns","data":{"domain":"example.test","records":["[redacted]"]}}`,
		},
		{
			name: "unknown type",
			value: DirectAnswerResponse{Type: "unknown", Data: map[string]interface{}{
				"domain": "example.test", "internal_token": "hidden",
			}},
			want: `{"type":"unknown","data":{}}`,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			encoded, err := json.Marshal(SanitizeJSON(testCase.value, true))
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != testCase.want {
				t.Fatalf("sanitized answer = %s, want %s", encoded, testCase.want)
			}
		})
	}
}
