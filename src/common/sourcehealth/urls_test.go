package sourcehealth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/closeutil"
	"github.com/apimgr/scourli/src/common/version"
)

type remoteSourceURL struct {
	id            string
	url           string
	method        string
	credentialEnv string
	skipReason    string
	fullGET       bool
	dynamicProbe  string
}

func TestDefaultRemoteSourceURLs(t *testing.T) {
	sources := []remoteSourceURL{
		{id: "blocklist.firehol_level1", url: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset"},
		{id: "geoip.asn", url: "https://github.com/sapics/ip-location-db/releases/download/latest/origin-asn.mmdb"},
		{id: "geoip.country", url: "https://github.com/sapics/ip-location-db/releases/download/latest/user-country.mmdb"},
		{id: "geoip.city_ipv4", url: "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv4.mmdb"},
		{id: "geoip.city_ipv6", url: "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv6.mmdb"},
		{id: "news.bbc_world", url: "https://feeds.bbci.co.uk/news/world/rss.xml"},
		{id: "news.nyt_world", url: "https://rss.nytimes.com/services/xml/rss/nyt/World.xml"},
		{id: "widget.crypto.coingecko", url: "https://api.coingecko.com/api/v3/simple/price?ids=bitcoin&vs_currencies=usd"},
		{id: "widget.stocks.yahoo_finance", url: "https://query1.finance.yahoo.com/v8/finance/chart/AAPL?range=1d&interval=1d"},
		{id: "widget.sports.thesportsdb", url: "https://www.thesportsdb.com/api/v1/json/3/all_leagues.php"},
		{id: "widget.nutrition.usda", url: "https://api.nal.usda.gov/fdc/v1/foods/search?query=apple&pageSize=1", method: http.MethodGet, credentialEnv: "SCOURLI_TEST_USDA_API_KEY"},
		{id: "widget.nutrition.open_food_facts", url: "https://world.openfoodfacts.org/cgi/search.pl?search_terms=apple&search_simple=1&action=process&json=1&page_size=1"},
		{id: "widget.translate.lingva", url: "https://lingva.ml/api/v1/en/es/hello"},
		{id: "widget.weather.geocoding", url: "https://geocoding-api.open-meteo.com/v1/search?name=London&count=1&language=en&format=json"},
		{id: "widget.weather.forecast", url: "https://api.open-meteo.com/v1/forecast?latitude=51.5&longitude=-0.1&current_weather=true"},
		{id: "widget.weather.nominatim", url: "https://nominatim.openstreetmap.org/reverse?lat=51.5&lon=-0.1&format=json&zoom=10"},
		{id: "widget.currency.frankfurter_rate", url: "https://api.frankfurter.dev/v2/rate/USD/EUR"},
		{id: "widget.currency.frankfurter_rates", url: "https://api.frankfurter.dev/v2/rates?from=USD&to=EUR"},
		{id: "widget.wikipedia.summary", url: "https://en.wikipedia.org/api/rest_v1/page/summary/Go_(programming_language)"},
		{id: "widget.dictionary", url: "https://api.dictionaryapi.dev/api/v2/entries/en/example"},
		{id: "widget.npm", url: "https://registry.npmjs.org/golang"},
		{id: "widget.npm.weekly_downloads", url: "https://api.npmjs.org/downloads/point/last-week/golang"},
		{id: "widget.pypi", url: "https://pypi.org/pypi/requests/json"},
		{id: "widget.bgpview", url: "https://api.bgpview.io/asn/15169"},
		{id: "instant.datamuse", url: "https://api.datamuse.com/words?ml=example&max=1"},
		{id: "instant.cve.nvd", url: "https://services.nvd.nist.gov/rest/json/cves/2.0?cveId=CVE-2021-44228"},
		{id: "search.google.autocomplete", url: "https://suggestqueries.google.com/complete/search?client=firefox&q=example"},
		{id: "instant.tldr", url: "https://raw.githubusercontent.com/tldr-pages/tldr/main/pages/common/ls.md"},
		{id: "search.duckduckgo.autocomplete", url: "https://duckduckgo.com/ac/?q=example&type=list"},
		{id: "search.duckduckgo.images", url: "https://duckduckgo.com/i.js?q=example"},
		{id: "search.duckduckgo.videos", url: "https://duckduckgo.com/v.js?q=example"},
		{id: "search.duckduckgo.news", url: "https://duckduckgo.com/news.js?q=example"},
		{id: "search.wikipedia", url: "https://en.wikipedia.org/w/api.php?action=query&list=search&srsearch=example&format=json"},
		{id: "search.stackexchange", url: "https://api.stackexchange.com/2.3/search/advanced?site=stackoverflow&q=example"},
		{id: "search.pubmed", url: "https://eutils.ncbi.nlm.nih.gov/entrez/eutils/esearch.fcgi?db=pubmed&term=example&retmode=json"},
		{id: "search.arxiv", url: "https://export.arxiv.org/api/query?search_query=all:example&max_results=1"},
		{id: "search.hackernews", url: "https://hn.algolia.com/api/v1/search?query=example"},
		{id: "search.github", url: "https://api.github.com/search/repositories?q=example"},
		{id: "search.openstreetmap", url: "https://nominatim.openstreetmap.org/search?q=London&format=json&limit=1"},
		{id: "search.brave", url: "https://search.brave.com/search?q=example"},
		{id: "search.bing", url: "https://www.bing.com/search?q=example"},
		{id: "search.yahoo", url: "https://search.yahoo.com/search?p=example"},
		{id: "search.yandex", url: "https://yandex.com/search/?text=example"},
		{id: "search.baidu", url: "https://www.baidu.com/s?wd=example"},
		{id: "search.youtube", url: "https://www.youtube.com/results?search_query=example"},
		{id: "search.reddit", url: "https://oauth.reddit.com/search?q=example&limit=1&type=link", method: http.MethodGet, credentialEnv: "SCOURLI_TEST_REDDIT_ACCESS_TOKEN"},
		{id: "search.reddit.oauth_token", url: "https://www.reddit.com/api/v1/access_token", method: http.MethodPost, skipReason: "OAuth access-token issuance creates a remote credential; runtime calls are the only verification"},
		{id: "search.duckduckgo.html", url: "https://html.duckduckgo.com/html/", method: http.MethodPost},
		{id: "search.google", url: "https://www.google.com/search?q=example"},
		{id: "search.peertube", url: "https://peertube.tv/api/v1/search/videos?search=example&count=1"},
		{id: "search.peertube_video", url: "https://peertube.tv/api/v1/videos/00000000-0000-0000-0000-000000000000"},
		{id: "direct.countries", url: "https://raw.githubusercontent.com/mledoze/countries/master/dist/countries.json"},
		{id: "direct.wikipedia_summary", url: "https://en.wikipedia.org/api/rest_v1/page/summary/Go_(programming_language)"},
		{id: "direct.wikipedia_search", url: "https://en.wikipedia.org/w/api.php?action=query&list=search&srsearch=example&format=json&utf8=1"},
		{id: "direct.wiktionary", url: "https://en.wiktionary.org/api/rest_v1/page/definition/example"},
		{id: "direct.abc_thesaurus", url: "https://abcthesaurus.com/api/example.json"},
		{id: "direct.pypistats", url: "https://pypistats.org/api/packages/requests/recent?period=week"},
		{id: "direct.go_proxy_latest", url: "https://proxy.golang.org/github.com/gorilla/mux/@latest"},
		{id: "direct.go_proxy_mod", url: "https://proxy.golang.org/github.com/gorilla/mux/@v/v1.8.1.mod"},
		{id: "direct.go_proxy_zip", url: "https://proxy.golang.org/github.com/gorilla/mux/@v/v1.8.1.zip"},
		{id: "direct.pkg_go_dev", url: "https://pkg.go.dev/v1/package/github.com/gorilla/mux?imported-by-counts=true"},
		{id: "direct.crates_metadata", url: "https://crates.io/api/v1/crates/serde"},
		{id: "direct.crates_downloads", url: "https://crates.io/api/v1/crates/serde/downloads"},
		{id: "direct.rubygems_metadata", url: "https://rubygems.org/api/v1/gems/rails.json"},
		{id: "direct.rubygems_download", url: "https://rubygems.org/downloads/rails-7.1.0.gem"},
		{id: "direct.ietf_datatracker", url: "https://datatracker.ietf.org/doc/rfc9110/doc.json"},
		{id: "instant.man_cx", url: "https://man.cx/ls"},
		{id: "instant.man_cx.api", url: "https://man.cx/api/doc/ls"},
		{id: "instant.cheat_sh", url: "https://cheat.sh/ls?T"},
		{id: "instant.rfc_editor", url: "https://www.rfc-editor.org/rfc/rfc9110.txt"},
		{id: "direct.ripestat", url: "https://stat.ripe.net/data/network-info/data.json?resource=8.8.8.8"},
		{id: "direct.ripestat.as_overview", url: "https://stat.ripe.net/data/as-overview/data.json?resource=AS15169"},
		{id: "direct.ripestat.announced_prefixes", url: "https://stat.ripe.net/data/announced-prefixes/data.json?resource=AS15169"},
		{id: "direct.ripestat.asn_neighbours", url: "https://stat.ripe.net/data/asn-neighbours/data.json?resource=AS15169"},
		{id: "direct.ripestat.asn_neighbours_history", url: "https://stat.ripe.net/data/asn-neighbours-history/data.json?resource=AS15169"},
		{id: "direct.ripestat.whois", url: "https://stat.ripe.net/data/whois/data.json?resource=AS15169"},
		{id: "direct.rdap", url: "https://rdap.org/domain/example.com"},
		{id: "direct.bgpview_prefixes", url: "https://api.bgpview.io/asn/15169/prefixes"},
		{id: "direct.crtsh", url: "https://crt.sh/?q=www.example.com&output=json", fullGET: true},
		{id: "direct.wayback_cdx", url: "https://web.archive.org/cdx/search/cdx?url=example.com&output=json&limit=1"},
		{id: "direct.wayback_archive_payload", url: "https://web.archive.org/web/{timestamp}id_/{original-url}", dynamicProbe: "wayback_archive"},
		{id: "direct.archive_today_timemap", url: "https://archive.today/timemap/https://example.com/"},
		{id: "direct.commoncrawl_collections", url: "https://index.commoncrawl.org/collinfo.json"},
		{id: "direct.commoncrawl_index", url: "https://index.commoncrawl.org/{latest-collection}-index?url=commoncrawl.org&output=json&limit=1", dynamicProbe: "commoncrawl_index"},
		{id: "direct.commoncrawl_warc_payload", url: "https://data.commoncrawl.org/{warc-filename}", dynamicProbe: "commoncrawl_warc"},
		{id: "direct.urbandictionary_define", url: "https://api.urbandictionary.com/v0/define?term=example"},
		{id: "direct.urbandictionary_random", url: "https://api.urbandictionary.com/v0/random"},
		{id: "server.public_ip.ifcfg", url: "http://ifcfg.us"},
		{id: "server.public_ip.ifconfig_co", url: "http://ifconfig.co/ip"},
		{id: "server.public_ip.ifconfig_me", url: "http://ifconfig.me/ip"},
		{id: "server.public_ip.ipify", url: "http://api.ipify.org"},
		{id: "server.public_ip.icanhazip", url: "http://icanhazip.com"},
		{id: "server.public_ip.amazon", url: "http://checkip.amazonaws.com"},
		{id: "server.captcha.recaptcha", url: "https://www.google.com/recaptcha/api/siteverify", method: http.MethodPost, credentialEnv: "SCOURLI_TEST_RECAPTCHA_SECRET"},
		{id: "server.captcha.hcaptcha", url: "https://api.hcaptcha.com/siteverify", method: http.MethodPost, credentialEnv: "SCOURLI_TEST_HCAPTCHA_SECRET"},
		{id: "server.acme.staging", url: "https://acme-staging-v02.api.letsencrypt.org/directory"},
		{id: "update.github_releases", url: "https://api.github.com/repos/apimgr/scourli/releases"},
		{id: "direct.phishtank", url: "https://checkurl.phishtank.com/checkurl/", method: http.MethodPost, credentialEnv: "SCOURLI_TEST_PHISHTANK_API_KEY"},
		{id: "direct.safebrowsing.google", url: "https://safebrowsing.googleapis.com/v4/threatMatches:find", method: http.MethodPost, credentialEnv: "SCOURLI_TEST_GOOGLE_SAFE_BROWSING_API_KEY"},
		{id: "widget.tracking.17track", url: "https://api.17track.net/track/v2/gettrackinfo", method: http.MethodPost, credentialEnv: "SCOURLI_TEST_17TRACK_API_KEY"},
		{id: "security.pgp.openpgp_upload", url: "https://keys.openpgp.org/vks/v1/upload", method: http.MethodPost, skipReason: "key upload changes remote state; runtime calls are the only verification"},
		{id: "security.pgp.hkp_upload", url: "https://{configured-keyserver}/pks/add", method: http.MethodPost, skipReason: "key upload changes remote state; runtime calls are the only verification"},
		{id: "notify.webhook_send", url: "{configured-webhook-url}", method: http.MethodPost, skipReason: "webhook delivery changes remote state; runtime calls are the only verification"},
		{id: "notify.email_send", url: "smtp://{configured-smtp-host}:{port}", skipReason: "email delivery changes remote state; runtime calls are the only verification"},
	}
	nvdBaseURL := "https://nvd.nist.gov/feeds/json/cve/2.0/nvdcve-2.0-"
	currentYear := time.Now().Year()
	for year := 2002; year <= currentYear; year++ {
		name := fmt.Sprintf("%d", year)
		sources = append(sources,
			remoteSourceURL{id: "cve.nvd." + name + ".meta", url: nvdBaseURL + name + ".meta"},
			remoteSourceURL{id: "cve.nvd." + name + ".feed", url: nvdBaseURL + name + ".json.gz"},
		)
	}
	for _, suffix := range []struct {
		name string
		ext  string
	}{{"modified.meta", ".meta"}, {"modified.feed", ".json.gz"}} {
		sources = append(sources, remoteSourceURL{id: "cve.nvd." + suffix.name, url: nvdBaseURL + "modified" + suffix.ext})
	}

	type result struct {
		source     remoteSourceURL
		status     int
		seen       bool
		err        error
		skipped    bool
		skipReason string
	}
	results := make(chan result, len(sources))
	semaphore := make(chan struct{}, 8)
	var workers sync.WaitGroup
	for _, source := range sources {
		source := source
		if source.skipReason != "" {
			results <- result{source: source, skipped: true, skipReason: source.skipReason}
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			if source.credentialEnv != "" {
				credential := strings.TrimSpace(os.Getenv(source.credentialEnv))
				if credential == "" {
					results <- result{source: source, skipped: true}
					return
				}
				status, seen, err := verifyAuthenticatedURL(source, credential)
				results <- result{source: source, status: status, seen: seen, err: err}
				return
			}
			if source.dynamicProbe != "" {
				status, seen, err := verifyDynamicSourceURL(source)
				results <- result{source: source, status: status, seen: seen, err: err}
				return
			}
			if source.method != "" {
				status, seen, err := verifyMethodURL(source)
				results <- result{source: source, status: status, seen: seen, err: err}
				return
			}
			status, seen, err := verifySourceURL(source)
			results <- result{source: source, status: status, seen: seen, err: err}
		}()
	}
	workers.Wait()
	close(results)

	var responses int
	var inaccessible []string
	var gone []string
	var unpublishedCurrentYearNVDFeeds []string
	var skippedCredentials []string
	var skippedByPolicy []string
	for result := range results {
		if result.skipped {
			if result.skipReason != "" {
				skippedByPolicy = append(skippedByPolicy, fmt.Sprintf("%s (%s): %s", result.source.id, result.source.url, result.skipReason))
				continue
			}
			skippedCredentials = append(skippedCredentials, fmt.Sprintf("%s (%s): credential not available", result.source.id, result.source.url))
			continue
		}
		if result.seen {
			responses++
		}
		if result.err != nil {
			inaccessible = append(inaccessible, fmt.Sprintf("%s (%s): %v", result.source.id, result.source.url, result.err))
			continue
		}
		switch result.status {
		case http.StatusNotFound, http.StatusGone:
			currentYearNVDPrefix := fmt.Sprintf("cve.nvd.%d.", currentYear)
			if result.status == http.StatusNotFound && strings.HasPrefix(result.source.id, currentYearNVDPrefix) {
				unpublishedCurrentYearNVDFeeds = append(unpublishedCurrentYearNVDFeeds, result.source.id)
				continue
			}
			gone = append(gone, fmt.Sprintf("%s: HTTP %d for %s", result.source.id, result.status, result.source.url))
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			inaccessible = append(inaccessible, fmt.Sprintf("%s (%s): HTTP %d indicates missing credentials or unsupported method", result.source.id, result.source.url, result.status))
		}
	}
	for _, message := range inaccessible {
		t.Logf("default source URL verification skipped for unreachable source: %s", message)
	}
	for _, message := range skippedCredentials {
		t.Logf("default source URL verification skipped for authenticated source: %s", message)
	}
	for _, message := range skippedByPolicy {
		t.Logf("default source URL verification skipped for side-effecting source: %s", message)
	}
	for _, sourceID := range unpublishedCurrentYearNVDFeeds {
		t.Logf("current-year NVD feed is not published yet: %s", sourceID)
	}
	if len(skippedByPolicy) != 5 {
		t.Fatalf("skipped %d side-effecting sources, want two keyserver upload endpoints, Reddit OAuth token issuance, webhook delivery, and SMTP email delivery", len(skippedByPolicy))
	}
	if responses == 0 {
		t.Skipf("default source URL verification skipped: no network responses were reachable (%d sources)", len(sources))
	}
	if len(gone) > 0 {
		t.Fatalf("default source URLs returned HTTP 404 or 410:\n%s", strings.Join(gone, "\n"))
	}
	probeable := len(sources) - len(skippedCredentials) - len(skippedByPolicy)
	t.Logf("received responses from %d of %d probeable source URLs; %d were inaccessible or restricted, %d authenticated probes skipped, and %d side-effecting probes skipped", responses, probeable, len(inaccessible), len(skippedCredentials), len(skippedByPolicy))
}

func verifyAuthenticatedURL(source remoteSourceURL, credential string) (int, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Second}
	endpoint := source.url
	request, err := http.NewRequestWithContext(ctx, source.method, endpoint, nil)
	if err != nil {
		return 0, false, err
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	switch source.id {
	case "direct.safebrowsing.google":
		parsed, parseErr := url.Parse(endpoint)
		if parseErr != nil {
			return 0, false, parseErr
		}
		query := parsed.Query()
		query.Set("key", credential)
		parsed.RawQuery = query.Encode()
		request.URL = parsed
		setProbeBody(request, `{"client":{"clientId":"apimgr-scourli","clientVersion":"1.0"},"threatInfo":{"threatTypes":["MALWARE"],"platformTypes":["ANY_PLATFORM"],"threatEntryTypes":["URL"],"threatEntries":[{"url":"https://example.com/"}]}}`, "application/json")
	case "widget.tracking.17track":
		request.Header.Set("17token", credential)
		setProbeBody(request, `[{"number":"1234567890"}]`, "application/json")
	case "widget.nutrition.usda":
		parsed, parseErr := url.Parse(endpoint)
		if parseErr != nil {
			return 0, false, parseErr
		}
		query := parsed.Query()
		query.Set("api_key", credential)
		parsed.RawQuery = query.Encode()
		request.URL = parsed
	case "direct.phishtank":
		form := url.Values{"url": {"https://example.com/"}, "format": {"json"}, "app_key": {credential}}
		setProbeBody(request, form.Encode(), "application/x-www-form-urlencoded")
		request.Header.Set("Accept", "application/json")
	case "server.captcha.recaptcha", "server.captcha.hcaptcha":
		form := url.Values{"secret": {credential}, "response": {"source-url-probe"}}
		setProbeBody(request, form.Encode(), "application/x-www-form-urlencoded")
		request.Header.Set("Accept", "application/json")
	case "search.reddit":
		request.Header.Set("Authorization", "Bearer "+credential)
	default:
		return 0, false, fmt.Errorf("authenticated source %q has no probe contract", source.id)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, false, err
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		return response.StatusCode, true, fmt.Errorf("read or close probe response: %w", errors.Join(readErr, closeErr))
	}
	return response.StatusCode, true, nil
}

func verifyDynamicSourceURL(source remoteSourceURL) (int, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Second}

	switch source.dynamicProbe {
	case "commoncrawl_index", "commoncrawl_warc":
		indexURL, payloadURL, offset, length, status, seen, err := commonCrawlProbeURLs(ctx, client)
		if err != nil {
			return status, seen, err
		}
		if indexURL == "" || source.dynamicProbe == "commoncrawl_warc" && payloadURL == "" {
			return status, seen, nil
		}
		if source.dynamicProbe == "commoncrawl_index" {
			return requestURL(ctx, client, http.MethodGet, indexURL, true)
		}
		if length > 4096 {
			length = 4096
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, payloadURL, nil)
		if err != nil {
			return 0, false, err
		}
		request.Header.Set("User-Agent", version.ServerUserAgent())
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
		response, err := client.Do(request)
		if err != nil {
			return 0, false, err
		}
		defer closeutil.Close(response.Body)
		_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return response.StatusCode, true, readErr
	case "wayback_archive":
		archiveURL, status, seen, err := waybackArchiveProbeURL(ctx, client)
		if err != nil {
			return status, seen, err
		}
		if archiveURL == "" {
			return status, seen, nil
		}
		return requestURL(ctx, client, http.MethodGet, archiveURL, true)
	default:
		return 0, false, fmt.Errorf("unknown dynamic probe %q", source.dynamicProbe)
	}
}

func commonCrawlProbeURLs(ctx context.Context, client *http.Client) (string, string, int64, int64, int, bool, error) {
	collectionsURL := "https://index.commoncrawl.org/collinfo.json"
	status, seen, body, err := requestBody(ctx, client, collectionsURL)
	if err != nil {
		return "", "", 0, 0, status, seen, fmt.Errorf("fetch Common Crawl collections: %w", err)
	}
	if status != http.StatusOK {
		return "", "", 0, 0, status, seen, nil
	}
	var collections []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &collections); err != nil || len(collections) == 0 || !strings.HasPrefix(collections[0].ID, "CC-MAIN-") {
		return "", "", 0, 0, status, seen, fmt.Errorf("Common Crawl returned no usable collection")
	}
	query := url.Values{"url": {"commoncrawl.org"}, "output": {"json"}, "filter": {"status:200"}, "limit": {"1"}}
	indexURL := "https://index.commoncrawl.org/" + collections[0].ID + "-index?" + query.Encode()
	status, seen, body, err = requestBody(ctx, client, indexURL)
	if err != nil {
		return indexURL, "", 0, 0, status, seen, fmt.Errorf("fetch Common Crawl index %s: %w", indexURL, err)
	}
	if status != http.StatusOK {
		return indexURL, "", 0, 0, status, seen, nil
	}
	var entry struct {
		Filename string `json:"filename"`
		Offset   string `json:"offset"`
		Length   string `json:"length"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(body), &entry); err != nil {
		return indexURL, "", 0, 0, status, seen, fmt.Errorf("Common Crawl index returned no usable record")
	}
	if !strings.HasPrefix(entry.Filename, "crawl-data/") || strings.Contains(entry.Filename, "..") {
		return indexURL, "", 0, 0, status, seen, fmt.Errorf("Common Crawl index returned an invalid WARC filename")
	}
	offset, offsetErr := strconv.ParseInt(entry.Offset, 10, 64)
	length, lengthErr := strconv.ParseInt(entry.Length, 10, 64)
	if offsetErr != nil || lengthErr != nil || offset < 0 || length <= 0 {
		return indexURL, "", 0, 0, status, seen, fmt.Errorf("Common Crawl index returned an invalid WARC range")
	}
	return indexURL, "https://data.commoncrawl.org/" + entry.Filename, offset, length, status, seen, nil
}

func waybackArchiveProbeURL(ctx context.Context, client *http.Client) (string, int, bool, error) {
	query := url.Values{
		"url":    {"example.com"},
		"output": {"json"},
		"fl":     {"timestamp,original"},
		"filter": {"statuscode:200"},
		"limit":  {"1"},
	}
	catalogURL := "https://web.archive.org/cdx/search/cdx?" + query.Encode()
	status, seen, body, err := requestBody(ctx, client, catalogURL)
	if err != nil {
		return "", status, seen, fmt.Errorf("fetch Wayback CDX sample: %w", err)
	}
	if status != http.StatusOK {
		return "", status, seen, nil
	}
	var rows [][]string
	if err := json.Unmarshal(body, &rows); err != nil {
		return "", status, seen, fmt.Errorf("Wayback CDX returned invalid JSON: %w", err)
	}
	for _, row := range rows {
		if len(row) < 2 || len(row[0]) != 14 {
			continue
		}
		archiveURL := "https://web.archive.org/web/" + row[0] + "id_/" + row[1]
		return archiveURL, status, seen, nil
	}
	return "", status, seen, fmt.Errorf("Wayback CDX returned no usable capture")
}

func requestBody(ctx context.Context, client *http.Client, rawURL string) (int, bool, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, false, nil, err
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	response, err := client.Do(request)
	if err != nil {
		return 0, false, nil, err
	}
	defer closeutil.Close(response.Body)
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil {
		return response.StatusCode, true, nil, err
	}
	if len(body) > 1<<20 {
		return response.StatusCode, true, nil, fmt.Errorf("response exceeded 1 MiB")
	}
	return response.StatusCode, true, body, nil
}

func verifyMethodURL(source remoteSourceURL) (int, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Second}
	request, err := http.NewRequestWithContext(ctx, source.method, source.url, nil)
	if err != nil {
		return 0, false, err
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	switch source.id {
	case "search.duckduckgo.html":
		setProbeBody(request, url.Values{"q": {"example"}}.Encode(), "application/x-www-form-urlencoded")
		request.Header.Set("Origin", "https://html.duckduckgo.com")
		request.Header.Set("Referer", "https://html.duckduckgo.com/")
	default:
		return 0, false, fmt.Errorf("method-specific source %q has no probe contract", source.id)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, false, err
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		return response.StatusCode, true, fmt.Errorf("read or close probe response: %w", errors.Join(readErr, closeErr))
	}
	return response.StatusCode, true, nil
}

func setProbeBody(request *http.Request, body, contentType string) {
	request.Body = io.NopCloser(strings.NewReader(body))
	request.ContentLength = int64(len(body))
	request.Header.Set("Content-Type", contentType)
}

func verifyURL(rawURL string) (int, bool, error) {
	return verifyURLWithRange(rawURL, true)
}

func verifySourceURL(source remoteSourceURL) (int, bool, error) {
	return verifyURLWithRange(source.url, !source.fullGET)
}

func verifyURLWithRange(rawURL string, rangedGET bool) (int, bool, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return 0, false, fmt.Errorf("invalid source URL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Second}
	status, seen, headErr := requestURL(ctx, client, http.MethodHead, rawURL, false)
	if headErr == nil && status >= http.StatusOK && status < http.StatusMultipleChoices {
		return status, seen, nil
	}
	getStatus, getSeen, getErr := requestURL(ctx, client, http.MethodGet, rawURL, rangedGET)
	if getErr != nil {
		getMethod := "ranged GET"
		if !rangedGET {
			getMethod = "full GET"
		}
		if headErr != nil {
			return getStatus, seen || getSeen, fmt.Errorf("HEAD: %v; %s: %w", headErr, getMethod, getErr)
		}
		return getStatus, seen || getSeen, getErr
	}
	return getStatus, true, nil
}

func TestVerifyURLFallsBackFromHEADToRangedGET(t *testing.T) {
	var headRequests, getRequests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != version.ServerUserAgent() {
			t.Errorf("probe User-Agent = %q, want the canonical server User-Agent", r.Header.Get("User-Agent"))
		}
		switch r.Method {
		case http.MethodHead:
			headRequests++
			w.WriteHeader(http.StatusMethodNotAllowed)
		case http.MethodGet:
			getRequests++
			if r.Header.Get("Range") != "bytes=0-0" {
				t.Errorf("GET Range = %q, want bytes=0-0", r.Header.Get("Range"))
			}
			w.WriteHeader(http.StatusGone)
		default:
			t.Errorf("probe method = %q, want HEAD or GET", r.Method)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()

	status, seen, err := verifyURL(server.URL)
	if err != nil {
		t.Fatalf("verifyURL() error = %v", err)
	}
	if status != http.StatusGone || !seen || headRequests != 1 || getRequests != 1 {
		t.Fatalf("verifyURL() = (%d, %v), HEAD/GET requests = %d/%d; want 410, seen, one each", status, seen, headRequests, getRequests)
	}
}

func TestVerifySourceURLUsesFullGETWhenRangeIsNotSupported(t *testing.T) {
	var rangedGET bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		rangedGET = r.Header.Get("Range") != ""
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	status, seen, err := verifySourceURL(remoteSourceURL{url: server.URL, fullGET: true})
	if err != nil || status != http.StatusOK || !seen || rangedGET {
		t.Fatalf("verifySourceURL() = (%d, %t, %v), ranged GET = %t; want 200, seen, no error, no Range", status, seen, err, rangedGET)
	}
}

func TestVerifyMethodURLUsesTheSourcePOSTContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != version.ServerUserAgent() {
			t.Errorf("probe User-Agent = %q, want the canonical server User-Agent", r.Header.Get("User-Agent"))
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read POST body: %v", err)
		}
		values, err := url.ParseQuery(string(body))
		if err != nil || values.Get("q") != "example" {
			t.Errorf("POST body = %q, want q=example", body)
		}
		w.WriteHeader(http.StatusNotImplemented)
	}))
	defer server.Close()

	status, seen, err := verifyMethodURL(remoteSourceURL{id: "search.duckduckgo.html", url: server.URL, method: http.MethodPost})
	if err != nil {
		t.Fatalf("verifyMethodURL() error = %v", err)
	}
	if status != http.StatusNotImplemented || !seen {
		t.Fatalf("verifyMethodURL() = (%d, %v), want HTTP 501 response", status, seen)
	}
}

func TestVerifyAuthenticatedURLUsesCredentialAndRealMethod(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != version.ServerUserAgent() {
			t.Errorf("probe User-Agent = %q, want the canonical server User-Agent", r.Header.Get("User-Agent"))
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %q, want POST", r.Method)
		}
		if r.URL.Query().Get("key") != "probe-key" {
			t.Errorf("credential query parameter was not sent")
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode POST body: %v", err)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	status, seen, err := verifyAuthenticatedURL(remoteSourceURL{
		id: "direct.safebrowsing.google", url: server.URL, method: http.MethodPost,
	}, "probe-key")
	if err != nil {
		t.Fatalf("verifyAuthenticatedURL() error = %v", err)
	}
	if status != http.StatusUnauthorized || !seen {
		t.Fatalf("verifyAuthenticatedURL() = (%d, %v), want HTTP 401 response", status, seen)
	}
}

func TestVerifyAuthenticatedURLUsesRedditBearerToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		if r.Header.Get("Authorization") != "Bearer probe-token" {
			t.Errorf("Authorization header did not contain the configured bearer token")
		}
		if r.URL.Query().Get("q") != "example" {
			t.Errorf("query = %q, want example", r.URL.Query().Get("q"))
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	status, seen, err := verifyAuthenticatedURL(remoteSourceURL{
		id: "search.reddit", url: server.URL + "?q=example", method: http.MethodGet,
	}, "probe-token")
	if err != nil {
		t.Fatalf("verifyAuthenticatedURL() error = %v", err)
	}
	if status != http.StatusOK || !seen {
		t.Fatalf("verifyAuthenticatedURL() = (%d, %v), want HTTP 200 response", status, seen)
	}
}

func requestURL(ctx context.Context, client *http.Client, method, rawURL string, rangedGET bool) (int, bool, error) {
	request, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return 0, false, err
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	if method == http.MethodGet && rangedGET {
		request.Header.Set("Range", "bytes=0-0")
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, false, err
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		return response.StatusCode, true, fmt.Errorf("read or close probe response: %w", errors.Join(readErr, closeErr))
	}
	return response.StatusCode, true, nil
}
