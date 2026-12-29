package server

import (
	"strings"

	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/search"
)

var enginePrivacyDisclosures = map[string]config.PrivacyThirdPartyService{
	"google":        {Name: "Google", Purpose: "Web, image, video, news, and map search", DataSent: "Search query and requested result type; no visitor IP, cookies, or account identifier", PolicyURL: "https://policies.google.com/privacy"},
	"bing":          {Name: "Bing", Purpose: "Web, image, video, and news search", DataSent: "Search query and requested result type; no visitor IP, cookies, or account identifier", PolicyURL: "https://www.microsoft.com/en-US/privacy/privacystatement"},
	"duckduckgo":    {Name: "DuckDuckGo", Purpose: "Web and image search", DataSent: "Search query and requested result type; no visitor IP, cookies, or account identifier", PolicyURL: "https://duckduckgo.com/privacy"},
	"brave":         {Name: "Brave Search", Purpose: "Web, image, video, and news search", DataSent: "Search query and requested result type; no visitor IP, cookies, or account identifier", PolicyURL: "https://search.brave.com/help/privacy-policy"},
	"yahoo":         {Name: "Yahoo", Purpose: "Web, image, and news search", DataSent: "Search query and requested result type; no visitor IP, cookies, or account identifier", PolicyURL: "https://legal.yahoo.com/us/en/yahoo/privacy/index.html"},
	"yandex":        {Name: "Yandex", Purpose: "Web and image search", DataSent: "Search query and requested result type; no visitor IP, cookies, or account identifier", PolicyURL: "https://yandex.com/legal/confidential/en/"},
	"baidu":         {Name: "Baidu", Purpose: "Web and image search", DataSent: "Search query and requested result type; no visitor IP, cookies, or account identifier", PolicyURL: "https://privacy.baidu.com/policy/"},
	"wikipedia":     {Name: "Wikipedia", Purpose: "Search and article answers", DataSent: "Search query or article title; no visitor IP, cookies, or account identifier", PolicyURL: "https://foundation.wikimedia.org/wiki/Policy:Privacy_policy/en"},
	"youtube":       {Name: "YouTube", Purpose: "Video search", DataSent: "Search query; no visitor IP, cookies, or account identifier", PolicyURL: "https://policies.google.com/privacy"},
	"peertube":      {Name: "PeerTube.tv", Purpose: "Federated video search", DataSent: "Search query; no visitor IP, cookies, or account identifier", PolicyURL: "https://peertube.tv/about/instance"},
	"reddit":        {Name: "Reddit", Purpose: "Social search when OAuth prerequisites are configured", DataSent: "Search query and category; provider authentication is service-level and does not use visitor credentials", PolicyURL: "https://www.reddit.com/policies/privacy-policy"},
	"stackoverflow": {Name: "Stack Exchange", Purpose: "Programming Q&A search", DataSent: "Search query and result limit; no visitor IP, cookies, or account identifier", PolicyURL: "https://stackoverflow.com/legal/privacy-policy"},
	"github":        {Name: "GitHub", Purpose: "Code and repository search", DataSent: "Search query and result limit; no visitor IP, cookies, or account identifier", PolicyURL: "https://docs.github.com/en/site-policy/privacy-policies/github-general-privacy-statement"},
	"hackernews":    {Name: "Algolia (Hacker News search)", Purpose: "Technology-news search", DataSent: "Search query and result limit; no visitor IP, cookies, or account identifier", PolicyURL: "https://www.algolia.com/policies/privacy/"},
	"arxiv":         {Name: "arXiv", Purpose: "Academic-paper search", DataSent: "Search query and result limit; no visitor IP, cookies, or account identifier", PolicyURL: "https://info.arxiv.org/help/policies/privacy_policy.html"},
	"pubmed":        {Name: "PubMed", Purpose: "Biomedical literature search", DataSent: "Search query and result limit; no visitor IP, cookies, or account identifier", PolicyURL: "https://www.nlm.nih.gov/web_policies.html"},
	"openstreetmap": {Name: "OpenStreetMap Nominatim", Purpose: "Map search and geocoding", DataSent: "Submitted place query; no visitor address or coordinates are inferred", PolicyURL: "https://operations.osmfoundation.org/policies/nominatim/"},
}

var fixedPrivacyDisclosures = []config.PrivacyThirdPartyService{
	{Name: "mledoze/countries", Purpose: "Country information answers", DataSent: "The server requests the shared public country dataset; the provider sees the server's egress IP and User-Agent, but receives no lookup term or visitor identifier", PolicyURL: "https://docs.github.com/en/site-policy/privacy-policies/github-general-privacy-statement"},
	{Name: "Open-Meteo", Purpose: "Weather lookup and geocoding", DataSent: "Requested city, ZIP code, or explicitly submitted coordinates; no visitor IP is sent", PolicyURL: "https://open-meteo.com/en/terms"},
	{Name: "Frankfurter", Purpose: "Currency-rate lookup", DataSent: "Currency codes only; conversion amounts remain local", PolicyURL: "https://frankfurter.dev/license/"},
	{Name: "Free Dictionary API", Purpose: "Word definitions", DataSent: "Requested word", PolicyURL: "https://github.com/meetDeveloper/freeDictionaryAPI#privacy"},
	{Name: "Datamuse API", Purpose: "Synonym, antonym, rhyme, and related-word answers", DataSent: "Requested word and relation type; Datamuse temporarily logs queries until the end of the day and sees the server's egress IP", PolicyURL: "https://www.datamuse.com/api/"},
	{Name: "ABC Thesaurus", Purpose: "Synonym and antonym answers", DataSent: "Requested word; the provider can see the server's egress IP", PolicyURL: "https://abcthesaurus.com/terms/"},
	{Name: "Wiktionary", Purpose: "Word definitions and lexical information", DataSent: "Requested word; Wikimedia can see the server's egress IP", PolicyURL: "https://foundation.wikimedia.org/wiki/Policy:Privacy_policy/en"},
	{Name: "npm", Purpose: "Package registry metadata and download statistics", DataSent: "Requested package name; the registry can see the server's egress IP", PolicyURL: "https://docs.npmjs.com/policies/privacy"},
	{Name: "PyPI", Purpose: "Python package metadata and download statistics", DataSent: "Requested package name; PyPI can see the server's egress IP", PolicyURL: "https://www.python.org/privacy/"},
	{Name: "Go Module Proxy", Purpose: "Go module metadata and source archives", DataSent: "Requested module path and version; the proxy can see the server's egress IP", PolicyURL: "https://policies.google.com/privacy"},
	{Name: "pkg.go.dev", Purpose: "Go package documentation and metadata", DataSent: "Requested module path and version; Google can see the server's egress IP", PolicyURL: "https://policies.google.com/privacy"},
	{Name: "crates.io", Purpose: "Rust package metadata", DataSent: "Requested crate name; the registry can see the server's egress IP", PolicyURL: "https://crates.io/policies"},
	{Name: "RubyGems", Purpose: "Ruby package metadata", DataSent: "Requested gem name; the registry can see the server's egress IP", PolicyURL: "https://rubygems.org/policies/privacy?locale=en"},
	// These providers publish no policy URL; matching operator rows can override these disclosures.
	{Name: "man.cx", Purpose: "Unix command manual pages", DataSent: "Requested command name and manual section; the provider can see the server's egress IP"},
	{Name: "cheat.sh", Purpose: "Command cheat sheets", DataSent: "Requested command name; the provider can see the server's egress IP"},
	{Name: "IETF Datatracker", Purpose: "RFC and IETF document metadata", DataSent: "Requested RFC number; the provider can see the server's egress IP", PolicyURL: "https://www.ietf.org/privacy-policy/"},
	{Name: "Urban Dictionary", Purpose: "Slang definitions", DataSent: "Requested slang term; the provider can see the server's egress IP", PolicyURL: "https://urbandictionary.help/privacy/"},
	{Name: "Wayback Machine", Purpose: "Archived-page lookup and retrieval", DataSent: "Requested original page URL; Internet Archive can see the server's egress IP", PolicyURL: "https://archive.org/about/terms.php"},
	{Name: "Archive.today", Purpose: "Archived-page lookup and retrieval", DataSent: "Requested original page URL; Archive.today can see the server's egress IP"},
	{Name: "Common Crawl", Purpose: "Archived-page lookup and retrieval", DataSent: "Requested original page URL and selected WARC record range; Common Crawl can see the server's egress IP", PolicyURL: "https://commoncrawl.org/privacy-policy"},
	{Name: "Requested webpage", Purpose: "Live preview of a user-requested archived page", DataSent: "The requested HTTPS URL, including its path and query; the destination can see the server's egress IP and Scourli User-Agent, but no visitor IP, cookies, or account identifier"},
	{Name: "crt.sh", Purpose: "Certificate-transparency hostname lookup", DataSent: "Requested hostname; the provider can see the server's egress IP", PolicyURL: "https://www.sectigo.com/privacy-policy"},
	{Name: "Lingva Translate", Purpose: "On-demand translation answers", DataSent: "Text submitted for translation and source/target language codes; the server's egress IP is visible to Lingva, with no visitor IP, cookies, or account identifier forwarded", PolicyURL: "https://lingva.ml/terms"},
	{Name: "BBC News RSS", Purpose: "Default news widget feed", DataSent: "The server requests the configured BBC feed URL; BBC can see the server's egress IP and Scourli User-Agent, but receives no search query or visitor identifier", PolicyURL: "https://www.bbc.com/pages/privacy-policy"},
	{Name: "The New York Times RSS", Purpose: "Default news widget feed", DataSent: "The server requests the configured New York Times feed URL; the provider can see the server's egress IP and Scourli User-Agent, but receives no search query or visitor identifier", PolicyURL: "https://help.nytimes.com/policies/10940941449492-The-New-York-Times-Company-Privacy-Policy"},
	{Name: "CoinGecko", Purpose: "Cryptocurrency prices and 24-hour market data", DataSent: "Requested coin IDs, quote currency, and market-data fields; the server's egress IP is visible, with no visitor IP, cookies, or account identifier forwarded", PolicyURL: "https://www.coingecko.com/en/privacy"},
	{Name: "Yahoo Finance", Purpose: "Stock quotes and price history", DataSent: "Requested ticker symbols and the one-day, five-minute chart interval; the server's egress IP is visible, with no visitor IP, cookies, or account identifier forwarded", PolicyURL: "https://legal.yahoo.com/us/en/yahoo/privacy/index.html"},
	{Name: "TheSportsDB", Purpose: "Sports schedules and scores", DataSent: "Requested team or league identifiers, schedule lookup date, and the provider's public API key; the server's egress IP is visible, with no visitor IP, cookies, or account identifier forwarded", PolicyURL: "https://www.thesportsdb.com/docs_privacy_policy.php"},
	{Name: "USDA FoodData Central", Purpose: "Nutrition lookup for whole foods", DataSent: "Submitted food search term and the USDA API key used by the server; the provider can see the server's egress IP, but receives no visitor IP, cookies, or account identifier", PolicyURL: "https://www.usda.gov/policies-and-links/privacy"},
	{Name: "Open Food Facts", Purpose: "Nutrition lookup for packaged foods", DataSent: "Submitted food search term when USDA has no result or fails; the provider can see the server's egress IP, but receives no visitor IP, cookies, or account identifier", PolicyURL: "https://world.openfoodfacts.org/privacy"},
	{Name: "17TRACK", Purpose: "Live package-tracking status", DataSent: "Submitted tracking number and detected carrier code, plus the server's egress IP and the provider-issued API key; no visitor IP, cookies, or account identifier are forwarded", PolicyURL: "https://www.17track.net/en/about/privacy"},
	{Name: "ip-location-db", Purpose: "Server-side GeoIP database updates", DataSent: "Public database download request; no visitor lookup data is sent", PolicyURL: "https://github.com/sapics/ip-location-db"},
	{Name: "RIPEstat Data API", Purpose: "Public ASN registration and routing answers", DataSent: "Requested ASN or prefix", PolicyURL: "https://www.ripe.net/about-us/legal/ripestat-service-terms-and-conditions/"},
	{Name: "RDAP.org", Purpose: "Domain registration details, domain age, and registration privacy checks", DataSent: "Requested domain name; RDAP.org and the authoritative RDAP server it selects can see the server's egress IP, with no visitor IP, cookies, or account identifier forwarded", PolicyURL: "https://about.rdap.org/#privacy-considerations"},
	{Name: "NVD", Purpose: "Vulnerability database updates and CVE lookup", DataSent: "Scheduled database update requests and the explicitly requested CVE identifier; the provider can see the server's egress IP", PolicyURL: "https://www.nist.gov/privacy-policy"},
}

func collectPrivacyThirdPartyServices(existing []config.PrivacyThirdPartyService, engines []search.Engine, captchaProvider string, safe config.SafeSearchConfig, trackingEnabled bool) []config.PrivacyThirdPartyService {
	services := append([]config.PrivacyThirdPartyService(nil), existing...)
	seen := make(map[string]struct{}, len(services))
	knownPolicyURLs := make(map[string]string, len(enginePrivacyDisclosures)+len(fixedPrivacyDisclosures))
	for _, disclosure := range enginePrivacyDisclosures {
		if disclosure.PolicyURL != "" {
			knownPolicyURLs[normalizePrivacyServiceName(disclosure.Name)] = disclosure.PolicyURL
		}
	}
	for _, disclosure := range fixedPrivacyDisclosures {
		if disclosure.PolicyURL != "" {
			knownPolicyURLs[normalizePrivacyServiceName(disclosure.Name)] = disclosure.PolicyURL
		}
	}
	for index := range services {
		name := normalizePrivacyServiceName(services[index].Name)
		seen[name] = struct{}{}
		if services[index].PolicyURL == "" {
			services[index].PolicyURL = knownPolicyURLs[name]
		}
	}
	appendService := func(service config.PrivacyThirdPartyService) {
		name := normalizePrivacyServiceName(service.Name)
		if name == "" {
			return
		}
		if _, exists := seen[name]; exists {
			return
		}
		seen[name] = struct{}{}
		services = append(services, service)
	}
	for _, current := range engines {
		if current == nil {
			continue
		}
		if disclosure, exists := enginePrivacyDisclosures[strings.ToLower(current.Name())]; exists {
			appendService(disclosure)
		}
	}
	for _, disclosure := range fixedPrivacyDisclosures {
		if disclosure.Name == "17TRACK" && !trackingEnabled {
			continue
		}
		appendService(disclosure)
	}
	if strings.TrimSpace(safe.GoogleSafeBrowsingAPIKey) != "" {
		appendService(config.PrivacyThirdPartyService{
			Name:      "Google Safe Browsing",
			Purpose:   "Domain reputation checks for the safe direct answer",
			DataSent:  "Requested domain root and server authentication key; Google can see the server's egress IP, with no visitor IP, cookies, or account identifier forwarded",
			PolicyURL: "https://policies.google.com/privacy",
		})
	}
	if strings.TrimSpace(safe.PhishTankAPIKey) != "" {
		appendService(config.PrivacyThirdPartyService{
			Name:      "PhishTank",
			Purpose:   "Domain reputation checks for the safe direct answer",
			DataSent:  "Requested domain root and server authentication key; PhishTank can see the server's egress IP, with no visitor IP, cookies, or account identifier forwarded",
			PolicyURL: "https://www.cisco.com/site/us/en/about/legal/privacy.html",
		})
	}
	switch strings.ToLower(strings.TrimSpace(captchaProvider)) {
	case "recaptcha":
		appendService(config.PrivacyThirdPartyService{
			Name:      "Google reCAPTCHA",
			Purpose:   "Contact and security-report bot prevention",
			DataSent:  "The visitor's browser connects to Google and sends the challenge response; Google can receive the visitor's IP address and browser data",
			PolicyURL: "https://policies.google.com/privacy",
		})
	case "hcaptcha":
		appendService(config.PrivacyThirdPartyService{
			Name:      "hCaptcha",
			Purpose:   "Contact and security-report bot prevention",
			DataSent:  "The visitor's browser connects to hCaptcha and sends the challenge response; hCaptcha can receive the visitor's IP address and browser data",
			PolicyURL: "https://www.hcaptcha.com/privacy",
		})
	}
	return services
}

func normalizePrivacyServiceName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
