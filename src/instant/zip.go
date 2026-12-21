package instant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/postal"
	"github.com/apimgr/scourli/src/common/requestid"
)

const maxZIPGeocodingResponseBytes = 1 << 20

// ZIPHandler resolves explicitly requested US ZIP codes to place-level data.
type ZIPHandler struct {
	client   *http.Client
	patterns []*regexp.Regexp
}

type zipGeocodingResponse struct {
	Results []struct {
		Name        string   `json:"name"`
		Postcodes   []string `json:"postcodes"`
		Country     string   `json:"country"`
		CountryCode string   `json:"country_code"`
		Admin1      string   `json:"admin1"`
		Latitude    float64  `json:"latitude"`
		Longitude   float64  `json:"longitude"`
		Timezone    string   `json:"timezone"`
	} `json:"results"`
}

// NewZIPHandler creates an instant-answer handler for US ZIP-code lookups.
func NewZIPHandler() *ZIPHandler {
	return &ZIPHandler{
		client: httputil.RetryingClient(&http.Client{Timeout: 10 * time.Second}),
		patterns: []*regexp.Regexp{
			regexp.MustCompile(`(?i)^zip\s+\d{5}(?:-\d{4})?$`),
			regexp.MustCompile(`(?i)^zipcode\s+\d{5}(?:-\d{4})?$`),
			regexp.MustCompile(`(?i)^zip\s+code\s+\d{5}(?:-\d{4})?$`),
		},
	}
}

func (h *ZIPHandler) Name() string { return "zip" }

func (h *ZIPHandler) Patterns() []*regexp.Regexp { return h.patterns }

func (h *ZIPHandler) CanHandle(query string) bool {
	for _, pattern := range h.patterns {
		if pattern.MatchString(strings.TrimSpace(query)) {
			return true
		}
	}
	return false
}

func (h *ZIPHandler) HandleInstantQuery(ctx context.Context, query string) (*Answer, error) {
	trimmed := strings.TrimSpace(query)
	var rawZIP string
	for _, pattern := range h.patterns {
		if match := pattern.FindStringSubmatch(trimmed); len(match) > 0 {
			fields := strings.Fields(trimmed)
			rawZIP = fields[len(fields)-1]
			break
		}
	}
	if rawZIP == "" {
		return nil, nil
	}

	zipCode, valid := postal.NormalizeUSZIP(rawZIP)
	if !valid {
		return nil, nil
	}
	lang := LangFromContext(ctx)
	answer := &Answer{
		Type:      AnswerTypeZIP,
		Query:     query,
		Title:     i18n.T(lang, "instant.zip_lookup_title"),
		Source:    "Open-Meteo",
		SourceURL: "https://open-meteo.com/en/docs/geocoding-api",
		Data:      map[string]interface{}{"zip": zipCode, "country_code": "US"},
	}

	result, err := h.lookup(ctx, zipCode)
	if err != nil {
		answer.Content = fmt.Sprintf(`<p>%s</p>`, escapeHTML(i18n.T(lang, "instant.zip_lookup_unavailable")))
		return answer, nil
	}
	if result == nil {
		answer.Content = fmt.Sprintf(`<p>%s</p>`, escapeHTML(i18n.Tf(lang, "instant.zip_lookup_not_found", "zip_code", zipCode)))
		return answer, nil
	}

	location := result.Name
	if result.Admin1 != "" {
		location += ", " + result.Admin1
	}
	if result.Country != "" {
		location += ", " + result.Country
	}
	answer.Data["location"] = location
	answer.Data["latitude"] = result.Latitude
	answer.Data["longitude"] = result.Longitude
	if result.Timezone != "" {
		answer.Data["timezone"] = result.Timezone
	}
	answer.Content = fmt.Sprintf(`<div class="zip-result">
<strong class="instant-answer-emphasis">%s:</strong> <code>%s</code><br>
<strong class="instant-answer-emphasis">%s:</strong> %s<br>
<strong class="instant-answer-emphasis">%s:</strong> %.4f, %.4f`,
		escapeHTML(i18n.T(lang, "instant.zip_lookup_code")), escapeHTML(zipCode),
		escapeHTML(i18n.T(lang, "instant.zip_lookup_location")), escapeHTML(location),
		escapeHTML(i18n.T(lang, "instant.zip_lookup_coordinates")), result.Latitude, result.Longitude)
	if result.Timezone != "" {
		answer.Content += fmt.Sprintf(`<br><strong class="instant-answer-emphasis">%s:</strong> %s`,
			escapeHTML(i18n.T(lang, "instant.zip_lookup_timezone")), escapeHTML(result.Timezone))
	}
	answer.Content += fmt.Sprintf(`<p class="instant-answer-emphasis-muted">%s</p></div>`, escapeHTML(i18n.T(lang, "instant.zip_lookup_precision")))
	return answer, nil
}

func (h *ZIPHandler) lookup(ctx context.Context, zipCode string) (*zipGeocodingResponseResult, error) {
	query := url.Values{
		"name":        {zipCode},
		"countryCode": {"US"},
		"count":       {"10"},
		"language":    {"en"},
		"format":      {"json"},
	}
	endpoint := "https://geocoding-api.open-meteo.com/v1/search?" + query.Encode()
	req, err := requestid.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeutil.Close(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("geocoding provider returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxZIPGeocodingResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxZIPGeocodingResponseBytes {
		return nil, fmt.Errorf("geocoding response exceeds %d bytes", maxZIPGeocodingResponseBytes)
	}
	var response zipGeocodingResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, err
	}
	for _, candidate := range response.Results {
		if !strings.EqualFold(candidate.CountryCode, "US") {
			continue
		}
		for _, postcode := range candidate.Postcodes {
			matchedZIP, ok := postal.NormalizeUSZIP(postcode)
			if ok && matchedZIP == zipCode {
				return &zipGeocodingResponseResult{
					Name: candidate.Name, Admin1: candidate.Admin1, Country: candidate.Country,
					Latitude: candidate.Latitude, Longitude: candidate.Longitude, Timezone: candidate.Timezone,
				}, nil
			}
		}
	}
	return nil, nil
}

type zipGeocodingResponseResult struct {
	Name      string
	Admin1    string
	Country   string
	Latitude  float64
	Longitude float64
	Timezone  string
}
