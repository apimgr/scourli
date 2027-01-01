## Project description

Scourli is a privacy-respecting, self-hosted metasearch engine that aggregates results directly from primary search engines (Google, Bing, DuckDuckGo, Brave) without tracking users. It combines the best reliability and feature ideas from Whoogle, SearX, and SearXNG into a single, always-working solution — but queries source engines directly rather than through proxies or other metasearch engines.

Target users include privacy-conscious individuals who want web search without being tracked, self-hosters running their own search infrastructure, organizations requiring private internal search, Tor users seeking an .onion-accessible search engine, power users wanting keyboard-driven search with vim-style shortcuts, and developers needing structured API access to aggregated search results.

## Project variables

project_name:     scourli
project_org:      apimgr
internal_org:     apimgr
internal_name:    scourli
app_name:         Scourli
# Cookie-name identifier only; this grandfathered value preserves existing browser cookies and is not a credential.
owner_token:      search_owner_token_xJ5yCXLv
maintainer_name:  casjay
maintainer_email: casjay@yahoo.com
official_site:    https://scour.li
resource_label_plural: alerts

## Business logic

### Product scope & non-goals

`search` aggregates results from primary search engines (Google, Bing, DuckDuckGo, Brave, Yahoo, Yandex, Baidu) plus specialized engines (Wikipedia, YouTube, Reddit, StackOverflow, GitHub, Hacker News, arXiv, PubMed, OpenStreetMap). The full feature inventory lives in `### Features` below. Wolfram Alpha, Qwant, Mojeek, and Startpage are not implemented as search engines — Wolfram Alpha's page is JS-rendered with no open API without a key, Qwant's public API is hard-blocked by DataDome anti-bot (403 CAPTCHA on every request), Mojeek returns an explicit bot-block 403 and only offers a paid commercial Scourli API, and Startpage serves an Anubis proof-of-work anti-bot challenge page with no public API at all; all four were removed entirely rather than kept as dead code.

Operator-authored links in `branding.content` stay clickable when relative or
when they point to the active overlay host. On Tor and I2P pages, links to
clearnet hosts render as plain text so the visitor's browser stays on the
current overlay.

Reddit search uses its OAuth API and requires a registered Reddit application, its client ID and secret, and the operator's Reddit username. Reddit requires explicit approval before API access; commercial use requires written permission and a contract. Review Reddit's current [developer access policy](https://support.reddithelp.com/hc/en-us/articles/14945211791892-Developer-Platform-Accessing-Reddit-Data) and [Responsible Builder Policy](https://support.reddithelp.com/hc/en-us/articles/42728983564564-Responsible-Builder-Policy) for eligibility, terms, and rate limits. Reddit becomes available automatically when those credentials are configured; there is no manual engine enable/disable setting.

**Non-goals:**
- No proxying through other metasearch engines — we hit primary sources directly.
- Not included as sources: Ecosia (Bing-powered), SearXNG (metasearch).
- No user accounts on the public surface; preferences can be transferred using portable sync data, while search history and browser-only tools stay on the visitor's device.
- Search queries are omitted from default access logs; full normalized client IPs are retained in access, security, audit, rate-limit, and abuse records as specified by AI.md PART 11.
- No paid tiers, license keys, or feature gating (per AI.md PART 1 — all features free).
- Core search remains usable without JavaScript on mobile and desktop.

### Terminology

| Term | Meaning | Not |
|------|---------|-----|
| `scourli` | The server process and HTTP service that provide this product's search and API features. | `search provider` |
| `scourli-cli` | The required command-line client for managing a Scourli server. | `admin web UI` |
| `operator` | The person managing Scourli through `scourli-cli` and `server.yml`. | `visitor` |

### Roles & permissions

| Role | Authentication | Permissions |
|------|---------------|-------------|
| Anonymous public user | None | Search, view results, set client-side preferences, create/manage accountless search alerts via signed manage links |
| Operator | Possession of the operator bearer token | Operator-only API endpoints for service status, safe configuration, alert moderation, and maintenance. |

There is **no admin web UI** and **no end-user account system**. The operator manages the service through the required command-line client. There are no regular-user accounts, organization tiers, or user-managed custom-domain registration. Host names whose DNS points at this server are accepted automatically as specified by AI.md's “Custom Domains (DNS Only)” rule. Dynamic custom-domain certificate orders are limited to one per hostname per minute and ten total per hour; configured server domains are outside that limiter.

### Data model & sensitivity

Full schemas are documented under `### Data Models` below. Sensitivity classification:

| Data | Sensitivity | Storage | Retention |
|------|------------|---------|-----------|
| Search queries (per request) | High (potentially identifying) | Omitted from default access logs and never linked to a visitor; an operator may opt into sanitized query-string logging with the custom access format in AI.md PART 11. Only queries passing the `AI.md` recent-search privacy filter enter the bounded in-memory public feed | Request data is discarded after response; filtered feed entries remain until evicted or server restart |
| User preferences | Low | Stored on the visitor's device; search history and browser-only tools remain local | User-controlled |
| Search alerts (email + query + tokens) | Medium (PII: email, signed tokens) | Service storage, with tokens protected from disclosure | Until user deletes; opt-in only |
| Alert deduplication state (URL hashes) | Low | Service storage | Lifetime of alert |
| Engine health metrics (response times, error rates) | None | Service metrics | Per metrics retention |
| Cached search results | None (no user attribution) | Service cache | Briefly, to reduce engine load |
| NVD vulnerability data | Public | Service-managed data | Refreshed daily; health reports degraded after 72 hours without a successful update |
| Operator bearer token | High | Protected operator credential storage; never logged | Until operator rotates |
| Per-resource owner tokens | High | Stored only in protected, non-plaintext form | Until owner revokes |

### Trust boundaries & external services

Full provider list under `### Data Sources`. Trust assumptions and failure modes:

The privacy page automatically lists enabled providers. An operator may override an automatic disclosure by adding a `privacy.third_party.services` row with the same service name. The override keeps its own purpose and data description; when the provider has a known policy URL and the override omits `policy_url`, the known URL remains available. If no provider policy URL is published, the row may omit `policy_url`, and the page says that no provider policy is available instead of linking to an invented URL.

| External service | Trusted for | Failure mode |
|------------------|-------------|--------------|
| Primary search engines (Google, Bing, DuckDuckGo, Brave, Yandex, Baidu) | Web/image/video/news/maps results | Engine health monitor marks providers unavailable after consecutive failures; failover to remaining providers; results cached briefly to mask transient outages |
| Specialized engines (Wikipedia, YouTube, PeerTube, Reddit, StackOverflow, GitHub, HN, arXiv, PubMed, OpenStreetMap) | Domain-specific search/answers | Same as above |
| Instant-answer providers (Open-Meteo, Nominatim, Frankfurter, Free Dictionary API, Lingva, ip-location-db, etc.) | Read-only widget data; conversion requests send currency codes, not amounts; Lingva receives translation text and language codes | Validate bounded responses; skip the widget on failure and never block main search |
| RIPEstat Data API for `asn:` answers | Current public registration and RIS routing observations; data may be delayed or incomplete | A failed core AS overview fails that direct answer, while unavailable optional prefixes, neighbors, history, or registry details are omitted; observed path positions do not prove commercial relationships. Operators using RIPEstat commercially must contact RIPE NCC. |
| RDAP.org and the authoritative RDAP server it selects | Domain registration dates and privacy indicators for domain lookup and safety checks | The requested domain and the server's egress IP are visible; visitor IP, cookies, and account identifiers are not forwarded. RDAP.org may redirect the request to the authoritative registry or registrar RDAP service. | Unavailable registration dates or privacy fields are reported as unknown; the domain answer continues without them. |
| Outbound responses from any engine | Untrusted | Provider content cannot execute markup or scripts; user queries are not sent as scraped HTML; tracking parameters are stripped |
| SMTP for alert delivery | Trusted to deliver | A failed send is reported and is not queued or retried (per AI.md PART 17) |
| Webhook destinations (per-alert) | Untrusted (user-supplied URL) | Signed payload (HMAC); HTTPS-only SSRF defenses pin the validated public address, reject credentials/fragments and private addresses, and revalidate same-origin redirects; use configured retries only when a transport error proves the request was never written; never retry an HTTP response or an ambiguous/post-write error |
| Tor SOCKS5 proxy (optional, AI.md PART 31) | Privacy-preserving outbound | Loopback-only listener with non-loopback clients rejected; incoming visitors never choose outbound destinations |
| Google reCAPTCHA or hCaptcha (optional contact configuration) | Contact and security-report bot prevention | Loaded only for the configured provider on clearnet pages; its browser widget may receive the visitor's IP address and browser data. Tor and I2P pages use the built-in challenge |

Server-side search and data providers receive only the query or lookup inputs needed for the requested feature; the server does not forward visitor cookies, account identifiers, or the visitor's IP address. When configured, a CAPTCHA provider is contacted directly by the visitor's browser and may receive the visitor's IP address and browser data. Failures omit the affected results or widget and do not stop the main search page.

| Service | Purpose | Data sent | Provider policy | Failure behavior |
|---------|---------|-----------|-----------------|------------------|
| Google | Web, image, video, news, and map search | Query and requested result type; the server's egress IP is visible to Google | [Google Privacy Policy](https://policies.google.com/privacy) | Provider is marked unavailable after repeated failures; remaining engines and cached results are used |
| Bing | Web, image, video, and news search | Query and requested result type | [Microsoft Privacy Statement](https://www.microsoft.com/en-US/privacy/privacystatement) | Same engine failover behavior |
| DuckDuckGo | Web and image search | Query and requested result type | [DuckDuckGo Privacy Policy](https://duckduckgo.com/privacy) | Same engine failover behavior |
| Brave Search | Web, image, video, and news search | Query and requested result type | [Brave Search Privacy Notice](https://search.brave.com/help/privacy-policy) | Same engine failover behavior |
| Yahoo | Web, image, and news search | Query and requested result type | [Yahoo Privacy Policy](https://legal.yahoo.com/us/en/yahoo/privacy/index.html) | Same engine failover behavior |
| Yandex | Web and image search | Query and requested result type | [Yandex Privacy Policy](https://yandex.com/legal/confidential/en/) | Same engine failover behavior |
| Baidu | Web and image search | Query and requested result type | [Baidu Privacy Policy](https://privacy.baidu.com/policy/) | Same engine failover behavior |
| Wikipedia | Search and article answers | Query or article title | [Wikimedia Foundation Privacy Policy](https://foundation.wikimedia.org/wiki/Policy:Privacy_policy/en) | The related answer is omitted |
| YouTube | Video search | Query | [Google Privacy Policy](https://policies.google.com/privacy) | The related results are omitted |
| PeerTube.tv | Federated video search and same-origin previews | Query; preview media is loaded only from the result's PeerTube instance after navigation or explicit playback | [PeerTube.tv instance information](https://peertube.tv/about/instance) | Video results are omitted |
| Reddit | Social search when OAuth prerequisites are configured | Query and category; operator-configured OAuth credentials authenticate the provider request | [Reddit Privacy Policy](https://www.reddit.com/policies/privacy-policy) | Reddit is unavailable until configured or while its API is failing; other engines continue |
| Stack Exchange | Programming Q&A search | Query and result limit | [Stack Overflow Privacy Policy](https://stackoverflow.com/legal/privacy-policy) | The related results are omitted |
| GitHub | Code and repository search | Query and result limit; a configured API credential is sent only to GitHub for authentication | [GitHub General Privacy Statement](https://docs.github.com/en/site-policy/privacy-policies/github-general-privacy-statement) | The related results are omitted |
| Hacker News via Algolia | Technology-news search | Query and result limit | [Algolia Privacy Policy](https://www.algolia.com/policies/privacy/) | The related results are omitted |
| arXiv | Academic-paper search | Query and result limit | [arXiv Privacy Policy](https://info.arxiv.org/help/policies/privacy_policy.html) | The related results are omitted |
| PubMed | Biomedical literature search | Query and result limit | [U.S. National Library of Medicine policies](https://www.nlm.nih.gov/web_policies.html) | The related results are omitted |
| mledoze/countries | Country information answers | The server requests the shared public dataset; the provider sees the server's egress IP and User-Agent, but receives no lookup term or visitor identifier | [GitHub General Privacy Statement](https://docs.github.com/en/site-policy/privacy-policies/github-general-privacy-statement) | A failed update uses the last-good dataset and reports `degraded`; if no usable dataset exists, the answer reports unavailable and `data_countries` is `error` |
| OpenStreetMap Nominatim | Map search and geocoding | The submitted place query; no visitor address or coordinates are inferred | [Nominatim usage policy](https://operations.osmfoundation.org/policies/nominatim/) | Map answers are omitted |
| Open-Meteo | Weather lookup and geocoding | Requested city, ZIP code, or explicitly submitted coordinates; no visitor IP is sent | [Open-Meteo terms and privacy](https://open-meteo.com/en/terms) | The weather widget is omitted |
| Frankfurter | Currency-rate lookup | Currency codes only; conversion amounts remain local | [Frankfurter license and provider terms](https://frankfurter.dev/license/) | The conversion answer is omitted |
| Free Dictionary API | Word definitions | Requested word | [Free Dictionary API privacy policy](https://github.com/meetDeveloper/freeDictionaryAPI#privacy) | The definition answer is omitted |
| Lingva Translate | On-demand translation answers | Text submitted for translation and source/target language codes; the server's egress IP is visible to Lingva, with no visitor IP, cookies, or account identifier forwarded | [Lingva Translate Terms of Service and Privacy](https://lingva.ml/terms) | The translation answer is omitted; main search continues |
| BBC News RSS | Default news widget feed | The server requests the configured BBC feed URL; BBC can see the server's egress IP and Scourli User-Agent, but receives no search query or visitor identifier | [BBC Privacy Policy](https://www.bbc.com/pages/privacy-policy) | Failed feed requests are omitted from the combined news results |
| The New York Times RSS | Default news widget feed | The server requests the configured New York Times feed URL; the provider can see the server's egress IP and Scourli User-Agent, but receives no search query or visitor identifier | [The New York Times Company Privacy Policy](https://help.nytimes.com/policies/10940941449492-The-New-York-Times-Company-Privacy-Policy) | Failed feed requests are omitted from the combined news results |
| CoinGecko | Cryptocurrency prices and 24-hour market data | Requested coin IDs, quote currency, and market-data fields; the server's egress IP is visible, with no visitor IP, cookies, or account identifier forwarded | [CoinGecko Privacy Policy](https://www.coingecko.com/en/privacy) | The crypto widget reports the provider error; search continues |
| Yahoo Finance | Stock quotes and price history | Requested ticker symbols and the one-day, five-minute chart interval; the server's egress IP is visible, with no visitor IP, cookies, or account identifier forwarded | [Yahoo Privacy Policy](https://legal.yahoo.com/us/en/yahoo/privacy/index.html) | The stock widget reports the provider error; search continues |
| TheSportsDB | Sports schedules and scores | Requested team or league identifiers, schedule lookup date, and the provider's public API key; the server's egress IP is visible, with no visitor IP, cookies, or account identifier forwarded | [TheSportsDB Privacy Policy](https://www.thesportsdb.com/docs_privacy_policy.php) | Unavailable sports data is omitted; search continues |
| USDA FoodData Central | Nutrition lookup for whole foods | Submitted food search term and the USDA API key used by the server; the provider can see the server's egress IP, but receives no visitor IP, cookies, or account identifier | [USDA Privacy Policy](https://www.usda.gov/policies-and-links/privacy) | A failed or empty lookup falls back to Open Food Facts |
| Open Food Facts | Nutrition lookup for packaged foods | Submitted food search term when USDA has no result or fails; the provider can see the server's egress IP, but receives no visitor IP, cookies, or account identifier | [Open Food Facts Privacy Policy](https://world.openfoodfacts.org/privacy) | The nutrition widget reports unavailable data; search continues |
| 17TRACK | Optional live package-tracking status when `search.widgets.tracking.api_key` is configured | Tracking number and detected carrier code; the provider sees the server's egress IP and receives its issued API key, but no visitor IP, cookies, or account identifier | [17TRACK Privacy Policy](https://www.17track.net/en/about/privacy) | API errors fall back to local carrier detection and a carrier-site link; search continues |
| ip-location-db | Server-side GeoIP database updates | Public database download request; no visitor lookup data is sent | [Project repository](https://github.com/sapics/ip-location-db) | The last valid database remains in use; transient or invalid downloads degrade its check, while HTTP 404/410 and configuration failures 401/403/405 report `error` |
| RIPEstat Data API | Public ASN registration and routing answers | Requested ASN or prefix | [RIPEstat service terms](https://www.ripe.net/about-us/legal/ripestat-service-terms-and-conditions/) | Optional answer sections are omitted; failure of the core lookup returns a direct-answer error |
| RDAP.org and authoritative RDAP servers | Domain registration details, domain age, and registration privacy checks | Requested domain name; the RDAP services can see the server's egress IP, with no visitor IP, cookies, or account identifier forwarded | [RDAP.org privacy considerations](https://about.rdap.org/#privacy-considerations) | Unavailable registration dates or privacy fields are reported as unknown; the domain answer continues without them |
| NVD | Vulnerability database updates and direct CVE lookup | Scheduled database update requests and the explicitly requested CVE identifier; the provider can see the server's egress IP | [NIST Privacy Policy](https://www.nist.gov/privacy-policy) | The last valid data remains in use; transient failures or data older than 72 hours report `degraded`, while permanent or configuration failures report `error`; failed direct lookups are omitted |
| Datamuse API | Synonym, antonym, rhyme, and related-word answers | Requested word and relation type; Datamuse temporarily logs queries until the end of the day and sees the server's egress IP | [Datamuse API privacy and usage information](https://www.datamuse.com/api/) | The lexical answer is omitted; main search continues |
| ABC Thesaurus | Synonym and antonym answers | Requested word; the provider can see the server's egress IP | [ABC Thesaurus Terms of Use](https://abcthesaurus.com/terms/) | The thesaurus answer is omitted |
| Wiktionary | Word definitions and lexical information | Requested word; Wikimedia can see the server's egress IP | [Wikimedia Foundation Privacy Policy](https://foundation.wikimedia.org/wiki/Policy:Privacy_policy/en) | The definition answer is omitted |
| npm | Package registry metadata and download statistics | Requested package name; the registry can see the server's egress IP | [npm privacy information](https://docs.npmjs.com/policies/privacy) | Unavailable package metadata is omitted |
| PyPI | Python package metadata and download statistics | Requested package name; PyPI can see the server's egress IP | [Python Software Foundation Privacy Policy](https://www.python.org/privacy/) | Unavailable package metadata is omitted |
| Go Module Proxy | Go module metadata and source archives | Requested module path and version; the proxy can see the server's egress IP | [Google Privacy Policy](https://policies.google.com/privacy) | Unavailable module metadata is omitted |
| pkg.go.dev | Go package documentation and metadata | Requested module path and version; Google can see the server's egress IP | [Google Privacy Policy](https://policies.google.com/privacy) | Unavailable package metadata is omitted |
| crates.io | Rust package metadata | Requested crate name; the registry can see the server's egress IP | [crates.io Usage Policy](https://crates.io/policies) | Unavailable package metadata is omitted |
| RubyGems | Ruby package metadata | Requested gem name; the registry can see the server's egress IP | [RubyGems.org Privacy Notice](https://rubygems.org/policies/privacy?locale=en) | Unavailable package metadata is omitted |
| man.cx | Unix command manual pages | Requested command name and manual section; the provider can see the server's egress IP | No provider privacy policy located | The manual-page answer is omitted |
| cheat.sh | Command cheat sheets | Requested command name; the provider can see the server's egress IP | No provider privacy policy located | The cheat-sheet answer is omitted |
| IETF Datatracker | RFC and IETF document metadata | Requested RFC number; the provider can see the server's egress IP | [IETF Privacy Policy](https://www.ietf.org/privacy-policy/) | The document answer is omitted |
| Urban Dictionary | Slang definitions | Requested slang term; the provider can see the server's egress IP | [Urban Dictionary Privacy Policy](https://urbandictionary.help/privacy/) | The definition answer is omitted |
| Wayback Machine | Archived-page lookup and retrieval | Requested original page URL; Internet Archive can see the server's egress IP | [Internet Archive Terms of Use](https://archive.org/about/terms.php) | Archive results are omitted; the cache answer remains available from other sources |
| Archive.today | Archived-page lookup and retrieval | Requested original page URL; Archive.today can see the server's egress IP | No provider privacy policy located | Archive results are omitted; the cache answer remains available from other sources |
| Common Crawl | Archived-page lookup and retrieval | Requested original page URL and selected WARC record range; Common Crawl can see the server's egress IP | [Common Crawl Privacy Policy](https://commoncrawl.org/privacy-policy) | Archive results are omitted; the cache answer remains available from other sources |
| Requested webpage | Live preview of a user-requested archived page | The requested HTTPS URL, including its path and query; the destination can see the server's egress IP and Scourli User-Agent, but no visitor IP, cookies, or account identifier | No provider privacy policy applies to arbitrary user-selected destinations | The live preview is omitted |
| crt.sh | Certificate-transparency hostname lookup | Requested hostname; the provider can see the server's egress IP | [Sectigo Privacy Policy](https://www.sectigo.com/privacy-policy) | Certificate results are omitted |
| Google Safe Browsing | Domain reputation checks for the safe direct answer when `search.safe.google_safe_browsing_api_key` is configured | Requested domain root and the required Google API key; Google can see the server's egress IP | [Google Privacy Policy](https://policies.google.com/privacy) | Provider status is unknown; local checks continue |
| PhishTank | Domain reputation checks for the safe direct answer when `search.safe.phishtank_api_key` is configured | Requested domain root and the required PhishTank API key; PhishTank can see the server's egress IP | [Cisco Privacy Statement](https://www.cisco.com/site/us/en/about/legal/privacy.html) | Provider status is unknown; local checks continue |
| Google reCAPTCHA | Contact and security-report bot prevention when `server.pages.contact.captcha` is `recaptcha` | The visitor's browser connects to Google and sends the challenge response; Google can receive the visitor's IP address and browser data | [Google Privacy Policy](https://policies.google.com/privacy) | The submission fails closed and can be retried; Tor and I2P use the built-in challenge |
| hCaptcha | Contact and security-report bot prevention when `server.pages.contact.captcha` is `hcaptcha` | The visitor's browser connects to hCaptcha and sends the challenge response; hCaptcha can receive the visitor's IP address and browser data | [hCaptcha Privacy Policy](https://www.hcaptcha.com/privacy) | The submission fails closed and can be retried; Tor and I2P use the built-in challenge |

The disclosure shown on `/server/privacy` includes every currently available search provider and the fixed data services above, including the default RSS, crypto, stock, sports, nutrition, lexical, package, command-reference, archive, and reputation providers. 17TRACK is included only when its API key is configured and widgets are enabled. Optional Reddit and reputation providers are included only when their required credentials are configured. Operator-added disclosure rows may add services but cannot remove these built-in entries.

### Threat model & abuse cases

**Primary assets:** end-user search queries (must remain unlinkable to user identity), alert subscriptions (signed manage tokens), operator bearer token, server availability.

**Untrusted inputs:** end-user HTTP requests, alert email addresses, alert webhook URLs, search engine response bodies (HTML/JSON), instant-answer provider responses, ip-location-db downloads.

**Trusted (with controls):** operator bearer token, signed alert manage tokens, internal scheduler, internal cache.

**Attacker goals & defenses:**

| Goal | Vector | Defense / explicit non-goal |
|------|--------|-----------------------------|
| De-anonymize a query to a specific user | Query logs, IP logs | No server-side user/IP/session mapping. Default access records omit search query content, while full normalized client IPs are retained for security and abuse prevention; the public recent-search feeds may retain only filtered query text and time in bounded memory, never persisted, with sensitive-looking queries dropped (per AI.md). Image proxy strips Referer. |
| Scrape the public service as free metasearch | High-volume bots | Rate limiting (per AI.md PART 1). Engine rotation. Optional CAPTCHA on abuse signals. |
| Spam alert subscriptions / abuse for email amplification | Mass alert creation, bogus addresses | Rate limit alert creation. Per-email cap. |
| Phish via alert manage links | Signed-token forgery, link confusion | Alert manage tokens are cryptographically signed and unguessable; emails sent from the configured sender address. |
| SSRF via webhook destinations | User-supplied webhook URL | Validate URL scheme; block private/loopback ranges; signed payload so target can verify origin; outbound timeout. |
| Inject malicious content into result snippets | Hostile engine response | Result content cannot execute markup or scripts; relative, malformed, non-HTTP(S), and obsolete local `/go/v1/` redirect destinations are omitted; result links are never opened automatically; tracking parameters are stripped. |
| Steal operator bearer token | Disk read on the server host, MitM on plain-HTTP traffic | Operator credential access is restricted; the token is never logged, can be rotated, and requires TLS for remote use. |
| Deny availability | DDoS, engine bans | Rate limits, engine rotation, cached fallback. Admin-tunable. |
| Exfiltrate alert subscriber list | Server DB read by attacker with host access | Operator actions are auditable, and access to subscriber data is restricted. |
| Abuse instant-answer widgets | Crafted query → widget XSS | External answer content cannot execute markup or scripts in the interface. |
| Enumerate alerts publicly | Token guessing | Manage and RSS tokens are cryptographically random and unguessable; not enumerable. |

### Security decisions & exceptions

- **Request limits.** Defaults are 120 reads per client identity per minute, 10 writes per client identity per minute, 120 health requests per client identity per minute, 10 sensitive token operations per client identity per 15 minutes, and 5 failed authentication attempts per IP per 15 minutes. Anonymous requests use the client IP as the identity; authenticated owner and operator bearer tokens use their token identity. A separate global burst allows up to 240 requests per client identity per minute. The operator may tune these limits.
- **Anonymous-by-default public surface.** No user accounts on the public side; all preferences are client-side. Trade-off: cannot offer per-user history. Reason: privacy is the product.
- **Accountless alerts without verification flows.** Alerts accept a contact email without creating an account or sending verification email, following AI.md PART 17. Cryptographically random manage and RSS tokens grant access.
- **Direct querying of primary engines.** We query Google/Bing/etc. directly (no intermediary). Trade-off: engines may rate-limit or change their response format. Mitigation: per-engine health monitoring, parser fallback, engine rotation, brief result caching.
- **Image proxy enabled by default.** Result thumbnails are proxied through this server to strip Referer and prevent third-party tracking when users hover/load images. Trade-off: bandwidth cost on the server. Reason: privacy.
- **Tor hidden service support is automatic when available.** The service publishes an `.onion` address without an operator enable/disable toggle. Outbound requests use Tor only when the operator opts into Tor routing. Reason: make the service reachable to Tor users while keeping outbound routing opt-in.
- **Cached results may be stale.** Search results are cached briefly to reduce engine load and protect against transient failures. Trade-off: a result can be slightly out of date.
- **Webhook URL is user-supplied.** SSRF mitigations apply but cannot prevent a user from configuring webhooks pointing at private addresses they own. Reason: legitimate self-hosted automation. Mitigation: SSRF protections applied (per AI.md trust boundary rules).
- **No admin web UI or user accounts.** The spec (AI.md PART 0–33) has no admin web panel, no session system, no login form, no user registration, no organizations, and no user-managed custom-domain registration. DNS-pointed host names are accepted automatically by the shared server behavior in AI.md. Dynamic custom-domain certificate orders are limited to one per hostname per minute and ten total per hour. The operator surface uses an operator bearer credential alongside per-resource owner tokens. Reason: privacy is the product; the application has no UI-driven configuration and no end-user accounts.
- **Original branding content.** The included Scourli branding assets (logo, favicon, application icons, and splash artwork) are original content owned by the project owner. They are publicly available, with no license or copyright claimed.

### API routes

The following inventory records product-specific API capabilities and routes declared by this project. Shared template routes such as health, authentication, documentation, and well-known resources are defined by AI.md and are not repeated here.

| Method | Path | Authentication | Purpose | Request / response summary | GraphQL field |
|--------|------|----------------|---------|----------------------------|---------------|
| GET, POST | `/api/{api_version}/search` | None | Aggregate search | Query parameters or JSON search request; returns ranked results | `search` (GET only) |
| GET | `/api/{api_version}/search/related` | None | Related queries | Query parameter `q`; returns suggestions | `relatedSearches` |
| GET | `/api/{api_version}/autocomplete` | None | Search suggestions | Query parameter `q`; returns suggestions | `autocomplete` |
| GET | `/api/{api_version}/engines` | None | List search engines | No body; returns engine metadata and state | `engines` |
| GET | `/api/{api_version}/engines/{engine_id}` | None | Inspect an engine | Engine identifier path parameter; returns engine details | `engine(engineId:)` |
| GET | `/api/{api_version}/categories` | None | List search categories | No body; returns categories | `categories` |
| GET | `/api/{api_version}/bangs` | None | List currently available search bang shortcuts | No body; local-engine bangs reflect the current engine availability | `bangs` |
| GET | `/api/{api_version}/widgets` | None | List instant-answer widgets | No body; returns widget metadata | `widgets` |
| GET | `/api/{api_version}/widgets/{widget_id}` | None | Fetch widget data | Widget identifier path parameter and query; returns widget data | `-` (Document: arbitrary JSON) |
| GET | `/api/{api_version}/instant` | None | Fetch an instant answer | Required query parameter `q`; returns answer data | `-` (Document: arbitrary JSON) |
| GET | `/api/{api_version}/direct/{type}/{term}` | None | Fetch a direct answer | Answer type and term path parameters; returns answer data | `-` (Document: arbitrary JSON) |
| GET | `/api/{api_version}/server/source-details` | Operator Bearer token | Inspect remote data source failures | Returns source ID, gone/configuration kind, HTTP status, sanitized URL, reason, and detection time; recovered sources are omitted | `-` (operator-only REST detail) |
| POST | `/api/{api_version}/server/backup/test` | Operator Bearer token | Verify backup archives without restoring | Optional JSON `backup_file` must be a filename in the configured primary or fallback backup directory. Omitted means the newest full plus present daily/hourly incrementals. Encrypted archives use `{PROJECT_NAME}_BACKUP_PASSWORD`; passwords are not accepted in request bodies. `200` returns `passed` and each archive's checks; unsafe names return `422`, missing names or no full backup return `404` | `-` (operator-only REST operation) |
| GET | `/api/{api_version}/server/preferences/tools` | None | Describe the preferences tools page | Available bangs and categories plus a declaration that user-defined tool settings remain browser-local; returns no visitor-local values | `preferenceTools` |
| GET, POST | `/api/{api_version}/server/preferences/widgets` | None | Read or update this device's homepage widget order | GET returns the effective ordered widget IDs; POST accepts `{"widgets":[...]}` or `{"widget":"weather","direction":"up"}` and returns the order. POST changes only the `search_widgets` cookie when existing preference consent permits it; it does not add widget order to portable preference sync. Invalid direction or an unknown directional widget returns `422`; malformed JSON returns `400`; requests over 4 KiB return `413`; blocked writes return the current order and `consent_required: true` | `-` (device-cookie state) |
| GET, POST | `/api/{api_version}/alerts` | GET: Operator or active system-owner linked token with read scope; POST: None or an active read-write owner token | List or create accountless alerts | GET lists alerts for operator moderation with `page` and `limit` (default 1/250; maximum 250) and returns `pagination` (`page`, `limit`, `total`, `pages`); POST accepts query/email/webhook settings and returns an alert or signed manage link | `-` (operator read; owner token required only for managed ownership) |
| GET | `/api/{api_version}/alerts/new` | None | Get alert creation form data | Query accepts `q`, `category`, `language`, `region`, `safe_search`, and `engines`; `200` returns `query`, `category`, `language`, `region`, `safe_search`, `frequency`, `email_enabled`, `default_rss`, `default_webhook`, `available_engines` (`name`, `display_name`, `selected`), and optional `error`/`success`; excludes CSRF and layout data; `503` when alert or owner storage is unavailable | `-` (REST) |
| GET | `/api/{api_version}/alerts/created` | None | Consume the one-time alert creation result | Requires the encrypted one-use result cookie; `200` returns `manage_url`, `rss_url`, and optional `owner_token`, `owner_token_masked`, and `webhook_secret`. Missing, invalid, or consumed cookie returns generic `404`; response is `no-store` | `-` (one-time cookie) |
| GET, DELETE | `/api/{api_version}/alerts/{token}` | Signed alert token | Read or delete an alert | GET reads; DELETE removes; returns alert state or deletion status | `-` (token-gated REST read) |
| PATCH | `/api/{api_version}/alerts/{token}` | Signed alert token | Update alert settings or pause state | Settings fields or `{"paused": true|false}`; settings updates return alert details and pause-only updates return the paused state | `-` (token-gated REST operation) |
| GET | `/api/{api_version}/alerts/{token}/rss` | Signed RSS token | Read alert RSS feed | Token in path; returns RSS XML | `-` (Binary) |
| GET | `/api/{api_version}/server/preferences/sync/import` | None | Import shared browser preferences | Validated preference values in the query; applies accepted values as cookies only when this device has accepted the Preferences cookie category | `-` (state-changing GET) |

### Page routes

This inventory records the search, alert, and project-specific preferences pages owned by this project and every form action they expose. Shared template pages and actions are defined by AI.md.

| Method | Path | Page or action | Auth requirement | Purpose | Action fields and paired API route |
|--------|------|----------------|------------------|---------|-----------------------------------|
| GET | `/` | Search homepage | None | Render search and homepage widgets | `GET /api/{api_version}/homepage` (same localized homepage model) |
| GET | `/search` | Search results | None | Render shareable search results | N/A; corresponds to `GET /api/{api_version}/search` |
| GET | `/direct/{type}/{term}` | Direct answer | None | Render a direct answer | `GET /api/{api_version}/direct/{type}/{term}` |
| GET | `/server/preferences` | Preferences page | None | Render the single preferences form | N/A; preference data is also available through `GET /api/{api_version}/server/preferences` |
| POST | `/server/preferences` | Save preferences | None; CSRF protected | Validate the single form, apply consent-gated preference writes, and redirect back with `303 See Other`; Reset clears noncredential site data | Preference and consent fields, including `theme`, `lang`, `widget`, and `search_pref_*`; Reset submits to `/server/preferences?action=reset`; API mirror: `POST /api/{api_version}/server/preferences` |
| GET | `/alerts/new` | Alert creation form | None | Render alert creation form | Same form data: `GET /api/{api_version}/alerts/new` |
| POST | `/alerts` | Create alert | None | Create an accountless alert | `query`, `category`, `language`, `region`, `safe_search`, `frequency`, `email`, `webhook_url`; `POST /api/{api_version}/alerts` (the frontend route maps JSON requests to this API operation) |
| GET | `/alerts/created` | Alert creation result | One-use encrypted result cookie | Render and consume the one-time alert creation result | Same one-use result data: `GET /api/{api_version}/alerts/created`; missing, invalid, or consumed cookie returns generic `404` for JSON |
| GET | `/alerts/manage/{token}` | Alert management page | Signed alert token | Render alert management controls | `GET /api/{api_version}/alerts/{token}` (same alert data) |
| POST | `/alerts/{token}/update` | Update alert | Signed alert token | Update alert settings | `query`, `category`, `language`, `region`, `safe_search`, `frequency`, `email`, `webhook_url`; `PATCH /api/{api_version}/alerts/{token}` |
| POST | `/alerts/{token}/pause` | Pause or resume alert | Signed alert token | Change alert paused state | `paused`; `PATCH /api/{api_version}/alerts/{token}` |
| POST | `/alerts/{token}/delete` | Delete alert | Signed alert token | Delete the alert | No fields; `DELETE /api/{api_version}/alerts/{token}` |
| GET | `/server/preferences/tools` | Preferences tools page | None | Render available search tools and categories | N/A |
| GET, POST | `/server/backup/test` | Verify backups | Operator token restored in the owner-token cookie; POST is CSRF protected | Narrow operator utility page, not an administration panel. GET renders the form. POST accepts optional `backup_file` filename, verifies exactly that archive or the default full and present incrementals, and renders each check. Encrypted archives use `{PROJECT_NAME}_BACKUP_PASSWORD`; the browser does not submit passwords | `backup_file`; API mirror: `POST /api/{api_version}/server/backup/test` |
| POST | `/server/preferences/widgets` | Save widget order | None; CSRF protected | Move one enabled homepage widget up or down and redirect to the home page | One `widget` ID and a `direction` of `up` or `down`; an ordered widget list remains accepted for existing clients; `POST /api/{api_version}/server/preferences/widgets` |

### Homepage

- `title`: the localized `homepage.sections.search.title` value (`Search` in English), describing the page's function rather than repeating the app name
- `description`: the localized `homepage.description` lead
- `lead_component`: `Search form and suggestions`
- `actions`: none
- `sections`, in order:
  - `id: history`, `title: Recent searches`, `component: Search history`
  - `id: widgets`, `title: Homepage Widgets`, `description: Choose the widgets shown on the home page.`, `component: Homepage widget shell`
- Search history and widgets are optional browser-facing enhancements. Data-backed widgets other than weather load through a native form that the server handles and renders; JavaScript never fetches their initial page data. Weather uses browser geolocation only after an explicit user action, then requests its forecast with the selected coordinates. The text-browser homepage omits the optional history and widget components and retains the search form.

---

### Features

#### Companion CLI

- The `scourli-cli` client checks its configured server for a compatible release and can install a checksum-verified update on request.
- Search supports project flags `--page N` (default `1`) and `--limit N` (default `20`, maximum `250`); `cli.yml` may set their defaults with `defaults.page` and `defaults.limit`.

#### Server self-updates

- Operators can check for server updates and choose the stable, beta, or rolling devel channel from the server CLI. Scheduled checks notify by default; automatic installation is opt-in. The scheduled defer window applies only to stable and beta releases, while manual checks bypass it.

#### Operator email notifications

- Email remains unavailable until the configured or autodetected SMTP relay completes its runtime handshake. Embedded notification templates can be overridden from the configuration directory.
- Maintenance entry notifications follow `maintenance.notify.on_enter`; self-healing exhaustion sends one operator notice; maintenance recovery follows `maintenance.notify.on_exit`. All three go only to `contact.admin.email`, require no database, and have no sender or public-contact fallback. Missing administrator email is logged and, at exhaustion, recorded in the audit event.
- Delivery is a single attempt. Failed email is reported to the caller and is not queued or retried; visitor-facing WebUI notifications remain independent of SMTP.

#### Built-in scheduler

- The server runs configured maintenance tasks through its built-in scheduler. If a task is still running when another occurrence is due, the occurrence is recorded as skipped and later occurrences stay on the configured schedule. Unless configured explicitly, each task deadline is the smaller of one hour and half the gap between scheduled runs, with a ten-second minimum. One deadline covers the complete run, including retry delays and attempts; deadline failures are recorded with the configured timeout. Active task state is saved for recovery after an unexpected stop.

#### Core Search

- **Multi-Engine Aggregation**: Query multiple engines simultaneously, merge and deduplicate results
- **Provider Result Windows**: Request up to each engine's configured `max_results` (default 100), bounded by that provider's supported request size. Provider page offsets use the same window size; `results_per_page` controls how many aggregated results the visitor sees per page.
- **Smart Ranking**: Weight and rank results based on engine reliability, result position, and frequency across engines
- **Multi-Category Search**: Web, images, videos, news, maps, files, music, science, IT, social media
- **Search Operators**: AND, OR, NOT, quotes, site:, filetype:, intitle:, inurl:, daterange:. Boolean operators are case-insensitive; adjacency means AND; NOT binds before AND, and AND binds before OR; parentheses group expressions. Quoted phrases are single terms. Negation applies to one term, phrase, or parenthesized expression. Queries are normalized to equivalent common syntax before they reach each upstream search engine.
- **Advanced Search Form**: GUI for building complex queries without knowing operators
- **Alternative software search**: Submit `#alt {software}` to search configured providers for software that can replace it. Results depend on provider coverage and are not guaranteed to be exhaustive.
- **Search Pagination**: Navigate result pages through server-rendered, query-preserving links that work without JavaScript
- **Related Searches**: Suggestions for similar or refined queries

### JavaScript features

| Feature | File | Page or component | User action | Why HTML and CSS cannot do it |
|---|---|---|---|---|
| Live word statistics | `static/js/pages/direct.js` | Direct answer page and in-search instant answer | Edit the text in a word-analysis answer to refresh the displayed counts and top-word list. | HTML and CSS cannot recalculate statistics from an edited text value. |
| Search suggestions | `static/js/components/search-form-and-suggestions.js` | Search form and suggestions | Type a query to request and select autocomplete suggestions. | Suggestions depend on an asynchronous request to the search suggestion endpoint. |
| Search history | `static/js/components/search-history.js` | Search history | Enable history, search, and revisit or clear recent queries on the homepage. | History is private browser-local state and requires reading and writing local storage. |
| Custom bangs | `static/js/components/search-form-and-suggestions.js` | Search form and suggestions | Create, update, delete, and use a browser-local `!shortcut` search. | Custom bang definitions are private browser-local state and must expand into a destination URL before the server receives the search. |
| Homepage widgets | `static/js/components/homepage-widget-panels.js` | Homepage widget panels | Use local tools, manage browser-local quick links and notes, and request data-backed widget updates. | Time, timers, calculations, and browser-local data need browser APIs; non-location data widgets are fetched and rendered by the server after a native form submission. Weather requires browser geolocation after a user action, then uses the selected coordinates to request its forecast. |
| Homepage widget notes | `static/js/components/homepage-widget-notes.js` | Homepage widget notes | Edit and retain browser-local notes while offline. | Note storage needs IndexedDB transactions and preserves notes from the previous storage database. |
| OpenSearch URL preview | `static/js/pages/preferences_tools.js` | Preferences tools page | Enter an optional display name and copy the matching OpenSearch installation URL. | The preview changes as the name field is edited; HTML and CSS cannot interpolate the input value into the server-rendered URL. |
| Keyboard shortcuts | `app.js` | Shared page shell | Use configured keyboard keys to focus search, open settings or help, navigate results, and toggle the theme through its form when available. | HTML and CSS cannot bind single-key and sequence shortcuts to document-level keyboard events. |
| Health page refresh | `app.js` | Health status page | Refresh the health page every 30 seconds with a countdown; visitors can pause or resume, and reduced-motion visitors start paused. | Automatic refresh timing and an interactive pause control require JavaScript. |
| Image preview | `static/js/components/image-results-and-preview.js` | Image results and preview | Select an image result to open a populated preview dialog with dimensions, source, and download links. | The selected result's data must populate the dialog without leaving the result page. |
| Video previews | `static/js/components/video-results-and-preview.js` | Video results and preview | Preview supported clips on desktop hover and mobile tap, scrub by touch, and open the full video on a double tap. | Playback is user-triggered, time-limited, and coordinated with pointer and touch gestures. |
| Stopwatch and timers | `static/js/pages/direct.js` | Direct answer page and in-search instant answer | Start, pause, stop, reset, and record laps; notify when a countdown completes. | Elapsed time and completion events must update while the page remains open. |
| Chmod permission grid | `static/js/pages/direct.js` | Direct answer page | Toggle permission bits and immediately recalculate octal, symbolic, command, and warning output. | HTML and CSS cannot derive the combined output from multiple checkbox states. |
| Manual page search | `static/js/pages/direct.js` | Direct answer page | Filter manual sections as the visitor types and open matching sections. | The search applies to the rendered manual content held in the current document. |

#### Reliability ("Always Works")

- **Engine Health Monitoring**: Track response times, error rates, and availability per engine
- **Automatic Failover**: If primary engines fail, seamlessly switch to backups
- **Engine Rotation**: Distribute requests to avoid rate limiting and detection
- **Multiple Query Strategies**: Multiple query approaches per engine with automatic fallback
- **Cached Results Fallback**: Serve stale results if all engines are temporarily down
- **Self-Healing**: Automatically restore recovered providers to the available result pool

#### Privacy & Security

- **Zero Tracking**: No server-side logging of queries or user behavior. Error logs may include the canonical client IP and request context required by AI.md PART 9; these diagnostics are not associated with search queries or used for tracking.
- **No Cookies Required**: Fully functional without cookies
- **No JavaScript Required**: Core search works with JS disabled (progressive enhancement)
- **Tor Integration**: SOCKS5 proxy support, automatic circuit rotation, .onion hidden service. Outbound SOCKS listens only on loopback and cannot relay visitor-selected destinations.
- **Proxy Chain Support**: Operators configure named SOCKS5 chains under `proxy.chains.<name>.hops`; the default is an empty map. Each `hops` value is an ordered list of SOCKS5 hop mappings with a required `address` and optional `username` and `password`. Credentials use the identical indexed key paths under `secrets.yml` (for example, `proxy.chains.research.hops.0.password`) and are never written to `server.yml`. `engines.<provider>.proxy_chain` selects a named chain; an unset value sends the provider request directly. Only application-owned provider requests use the selected chain; an unavailable or invalid selected chain fails closed and the request is not sent directly. Never expose an inbound proxy or relay visitor-selected destinations.
- **Request Sanitization**: Strip tracking parameters from outgoing requests
- **Referrer Hiding**: Never leak search queries to result sites

#### GeoIP

GeoIP provides IP country, city, and network-operator details to the lookup pages and direct answers. Operators may optionally block requests by country or allow only selected countries; this is a risk signal, never authentication. A successful public-IP lookup with no country and requests to the active Tor onion Host are allowed by default, with operator-configurable policies for unknown locations and Tor traffic. Tor classification uses the active onion Host and never geolocates the Tor client's loopback address. Country lists and reusable named lists are operator-authored; no preset list ships and presets are never applied automatically. Private and loopback addresses are not looked up or country-blocked.

#### User Preferences

Preferences persist across sessions without accounts. Visitors edit them from the server-rendered preferences page and can transfer the supported theme, language, search preference values, and Custom CSS on the separate preferences page using a sync URL or code. Preference writes, including API writes and imports, require the current device's accepted Preferences cookie category; a missing or declined category leaves the request unchanged and reports that consent is required. Honored privacy opt-out signals also block non-essential preference cookies. Custom CSS is limited to 64 characters so it fits the preference sync contract. Bangs, filters, OpenSearch settings, and search history remain local to the browser and are not part of preference export/import. The preferences page links to the tools, sync, and (when owner tokens are enabled) token pages from its More preferences card.

Custom bangs are non-core browser-only state stored solely in `localStorage`. Their create, update, and delete controls require JavaScript and are identified as unavailable when JavaScript is disabled. Core search remains usable without JavaScript.

The Search tools page describes custom bangs, filters, and OpenSearch settings. Its read-only descriptor reports available bangs and categories and states that user-defined tools remain browser-local; the same information is available through GraphQL. Custom CSS is included in preference sync and edited from the main Preferences page. Bangs, filters, and OpenSearch settings remain browser-local and are not included in preference sync.

The language selector lists the supported locales by native name. Automatic language detection is the first option; an explicit language choice can be included in portable preference sync data. The footer shows the active language and links to its preferences control.

Per AI.md PART 16, `theme`, `lang`, and the validated search preferences below can be transferred through a sync URL or code. The allowed keys and values are:

| Preference | Accepted values |
|---|---|
| Search category | `general`, `images`, `videos`, `news`, `maps`, `files`, `music`, `science`, `it`, `social` |
| Safe search | `0`, `1`, `2` |
| Results per page | `10`, `20`, `30`, `50`, `100` |
| Measurement units | `metric`, `imperial` |
| Weather units | `auto`, `metric`, `imperial` |
| `new_tab`, `keyboard_shortcuts` | `0`, `1` |
| `save_history` | `0`, `1` |
| `font_size` | `small`, `medium`, `large` |
| `results_density` | `compact`, `comfortable`, `spacious` |
| `accent_color` | six-digit hexadecimal color (`#RRGGBB`) |
| `custom_css` | Up to 64 characters of CSS using letters, digits, spaces, and the supported punctuation; URL references and at-rules are rejected |

**Use Cases:**
- **Sync URL**: a portable link containing the selected theme and language
- **Sync Code**: base64url form of the same query string, for copying to another device

**Workflow:**
1. Open the preference sync page to view the generated link and code.
2. Copy the URL or code to another device. Paste it into the sync page's import form and submit it.
3. Import validates each value against its allowlist, sets the matching cookies, and redirects — no account or server-side preference row is created.

**Note:** The broader `?prefs=` URL parameter is not the cross-device preference sync format. Sync uses only the allowlisted cookie preferences described above.

#### Search Alerts

Google Alerts-style monitoring for saved queries without requiring user accounts.

- **Accountless subscriptions**: Create alerts with a contact email and signed manage link; they become active immediately without an email verification flow, following AI.md PART 17
- **Delivery Channels**: Email notifications, private RSS feed, and webhook delivery
- **Flexible Schedules**: Immediate, daily digest, or weekly digest
- **New Results Only**: Only send newly discovered results since the last successful check
- **Filter-Aware**: Alert preserves query, category, safe search, language, region, and selected engines
- **Pause/Resume**: Temporarily disable alerts without deleting them
- **Per-Alert Manage Page**: Update query, frequency, destinations, or delete without logging in
- **Privacy-Respecting Storage**: Store only the minimum server-side data needed to deliver opted-in alerts

**Create Alert Workflow:**
1. User performs a search
2. Clicks **Create Alert** from the results page
3. Chooses delivery methods: email, RSS, webhook (one or more)
4. Selects frequency: immediate, daily, weekly
5. Submits email address and optional webhook URL
6. Server activates the alert and begins scheduled monitoring without an email verification flow, following AI.md PART 17
7. User manages the alert later via signed manage link or private RSS URL

**Alert Delivery Rules:**
- **Email**: Summary of new results with direct links and unsubscribe/manage links
- **RSS**: Private, tokenized feed containing only newly matched results for that alert
- **Webhook**: Signed JSON payload with alert metadata and new results
- **Deduplication**: Track seen result URLs/hashes so the same result is not re-sent repeatedly
- **Failure Handling**: Email is a single attempt; a failed send is reported and is not queued or retried. Webhook delivery retries with backoff; repeated failures pause the affected channel and notify the user when possible.

**Use Cases:**
- Track new results for a brand, person, topic, or domain
- Monitor news or blog mentions for a query
- Watch for new PDF/files matching a research topic
- Trigger automations through webhook when new results appear

#### Instant Answers (Widgets)

Zero-click answers displayed above search results. Each widget has trigger patterns and displays contextual information.

Instant-answer triggers work in every search category. Users may add one leading `#` to any instant-answer query to mark it as an instant answer; the server removes that marker before matching, and the same trigger works without it. Typing `#` opens native search-form completions for every instant-answer widget. These options are rendered by the server in a `<datalist>`, so completion suggestions and GET search continue to work without JavaScript.

##### Notes

Notes are user-entered browser-local data that remain available offline and are never sent to the server. Resetting site data clears them.

---

##### Calculator
**Triggers**: Mathematical expressions
```
2 + 2, 15% of 200, sqrt(144), sin(45), 2^10, (5+3)*2
```
**Displays**: Result with expression, copy button
**Features**: Basic arithmetic, percentages, powers, roots, trigonometry, logarithms, constants (pi, e)

---

##### Unit Converter
**Triggers**: Number + unit, "convert X to Y"
```
5 miles in km, 100 fahrenheit to celsius, 2 cups in ml
50kg to lbs, 1000 bytes to kb, 90 degrees in radians
```
**Displays**: Converted value with both units, common conversions
**Categories**:
- Length: mm, cm, m, km, in, ft, yd, mi
- Weight: mg, g, kg, oz, lb, st
- Volume: ml, l, tsp, tbsp, cup, pt, qt, gal
- Temperature: C, F, K
- Area: sq ft, sq m, acre, hectare
- Speed: mph, km/h, m/s, knots
- Data: B, KB, MB, GB, TB
- Time: sec, min, hr, day, week, year

---

##### Currency Converter
**Triggers**: Amount + currency, "X USD to EUR"
```
100 usd to eur, $50 in pounds, 1000 jpy to usd
convert 500 euros to dollars
```
**Displays**: Converted amount, exchange rate, last updated time
**Features**: 150+ currencies, current daily rates, historical chart (7 days). Frankfurter supplies rates for 223 currencies without an API key; conversions are calculated locally, and only currency codes are sent upstream.

---

##### Weather
**Triggers**: "weather", "weather in [location]", "[location] weather", or an explicit US ZIP code such as "weather 90210"
```
weather, weather in tokyo, new york weather
forecast london, temperature paris, weather 10001
```
**Displays**:
- Current: temp, feels like, conditions, humidity, wind
- Forecast: 5-day outlook with highs/lows
- Icon: sun, cloud, rain, snow, etc.
**Settings**: per-widget units override (metric/imperial) with a third "Use global preference" auto option (default) that follows the user's global units preference from the Preferences page instead of locking to a stored value. The user may opt in to browser geolocation and explicitly request a one-time current-location weather fetch. Coordinates are not persisted, logged, cached, or reused. `uses_geolocation: true` declares this browser capability for the project's Permissions-Policy.

Bare `weather` uses the requester's city from the local GeoIP database when available, then the operator-configured default weather city. If neither location is available, it falls through to ordinary search. The requester's IP is never sent to the weather provider.

---

##### Dictionary
**Triggers**: "define [word]", "meaning of [word]", "[word] definition"
```
define ubiquitous, meaning of ephemeral, serendipity definition
what does "catharsis" mean
```
**Displays**:
- Word, pronunciation (IPA), audio button
- Part of speech
- Definitions (numbered)
- Example sentences
- Etymology (origin)

**Data source**: Free Dictionary API.

---

##### Thesaurus
**Triggers**: "synonyms for [word]", "[word] synonyms", "antonyms of [word]"
```
synonyms for happy, beautiful synonyms, antonyms of good
words like "important"
```
**Displays**: Grouped synonyms/antonyms by meaning, word type labels

---

##### IP Lookup
**Triggers**: IP address, "my ip", "what is my ip", "ip [address]"
```
my ip, what is my ip, 8.8.8.8, ip 1.1.1.1
2001:4860:4860::8888, ip 2606:4700:4700::1111
ip address, my ip address
```
**Displays**:
- IP address
- Location (city, region, country)
- ISP / Organization
- Timezone
- Map preview (optional)

---

##### ZIP Code Lookup
**Triggers**: explicit `zip`, `zipcode`, or `zip code` followed by a US five-digit ZIP code or ZIP+4 code. Bare numeric queries remain ordinary searches.
```
zip 90210
zipcode 10001
zip code 94105-1234
```
**Displays**: matched ZIP code, city/place, state, country, coordinates, and timezone when available. ZIP+4 lookups resolve at the five-digit ZIP level; they do not identify a delivery point.
**Data source**: Open-Meteo geocoding. Only explicitly requested ZIP lookups are sent to the provider. If the provider has no exact matching US postal-code result, the lookup returns no result rather than selecting a nearby location.

---

##### Color Picker
**Triggers**: Hex code, RGB, HSL, color name
```
#ff5733, rgb(255,87,51), hsl(11,100%,60%)
red, dark blue, coral
```
**Displays**:
- Color swatch (large preview)
- All formats: HEX, RGB, HSL, CMYK
- Color name (if applicable)
- Complementary colors
- Copy buttons for each format
**Features**: Click swatch to open full color picker tool

---

##### Timezone Converter
**Triggers**: "time in [location]", "[time] [zone] to [zone]", "current time [city]"
```
time in tokyo, current time london
3pm EST to PST, 14:00 UTC to CET
what time is it in sydney
```
**Displays**:
- Current time in location
- UTC offset
- Conversion result with both times
- World clock (multiple cities)

---

##### Calendar / Date Calculator
**Triggers**: "days until [date]", "days between [date] and [date]", "[date] + [days]"
```
days until christmas, days until 2025-12-31
days between jan 1 and mar 15
today + 90 days, 2025-06-15 - 30 days
what day is july 4 2025
```
**Displays**: Result with day of week, calendar preview
**Features**: Date arithmetic, weekday lookup, countdown

---

##### Hash Generator
**Triggers**: "md5 [text]", "sha256 [text]", "hash [text]"
```
md5 hello world, sha256 password123
sha1 test, sha512 secret
hash my string
```
**Displays**: Hash output with algorithm label, copy button
**Algorithms**: MD5, SHA1, SHA256, SHA384, SHA512, CRC32

---

##### Base64 Encode/Decode
**Triggers**: "base64 encode [text]", "base64 decode [encoded]"
```
base64 encode hello world
base64 decode aGVsbG8gd29ybGQ=
b64 encode test, b64 decode dGVzdA==
```
**Displays**: Result with copy button, input/output labels

---

##### URL Encode/Decode
**Triggers**: "url encode [text]", "url decode [encoded]", "urlencode [text]"
```
url encode hello world!
url decode hello%20world%21
urlencode special chars: &?=
```
**Displays**: Encoded/decoded result with copy button

---

##### UUID Generator
**Triggers**: "uuid", "generate uuid", "new uuid", "guid"
```
uuid, generate uuid, new uuid, guid
random uuid, uuid v4
```
**Displays**:
- Generated UUID (v4 random)
- Copy button
- Generate another button
**Format**: `xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx`

---

##### Password Generator
**Triggers**: "password", "generate password", "random password"
```
password, generate password, random password
strong password, secure password
password 16 characters
```
**Displays**:
- Generated password
- Strength indicator
- Copy button
- Regenerate button
**Options**: Length (8-64), include uppercase, lowercase, numbers, symbols

---

##### QR Code Generator
**Triggers**: "qr [text/url]", "qr code [text]", "generate qr [url]"
```
qr https://example.com
qr code hello world
generate qr my wifi password
```
**Displays**:
- QR code image
- Download button (PNG/SVG)
- Size options
**Features**: URLs auto-linked, WiFi config format supported

---

##### Stopwatch / Timer
**Triggers**: "stopwatch", "timer [duration]", "countdown [duration]"
```
stopwatch, timer 5 minutes, countdown 30 seconds
timer 1h30m, pomodoro timer
```
**Displays**:
- Interactive stopwatch/timer
- Start/stop/reset buttons
- Lap times (stopwatch)
- Audio notification when done (timer)
**Note**: Runs in browser, persists during session

---

##### Random Number
**Triggers**: "random number", "roll dice", "flip coin", "random [min]-[max]"
```
random number, random 1-100, random 1-6
roll dice, roll d20, roll 2d6
flip coin, coin flip
pick random 1-10
```
**Displays**: Result with animation, roll again button
**Features**: Dice notation (d4, d6, d8, d10, d12, d20, d100)

---

##### Lorem Ipsum
**Triggers**: "lorem ipsum", "placeholder text", "dummy text"
```
lorem ipsum, lorem ipsum 3 paragraphs
placeholder text 100 words
dummy text 5 sentences
```
**Displays**: Generated text with copy button
**Options**: Paragraphs, sentences, or word count

---

##### Cryptocurrency Prices
**Triggers**: "[crypto] price", "bitcoin", "ethereum price", "[amount] btc to usd"
```
bitcoin price, btc, ethereum, eth price
1 btc to usd, 0.5 eth in dollars
dogecoin, doge price
```
**Displays**:
- Current price (USD)
- 24h change (% and $)
- Market cap
- Mini price chart (24h)

---

##### Stock Prices
**Triggers**: "stock [symbol]", "[symbol] stock", "[symbol] price"
```
stock AAPL, TSLA stock, MSFT price
$GOOGL, $AMZN stock price
```
**Displays**:
- Current price
- Change ($ and %)
- Open, high, low, volume
- Mini chart
**Note**: May be delayed 15-20 minutes (free tier limitation)

---

##### Package Tracking
**Triggers**: "track [number]", "[carrier] [number]", tracking number patterns
```
track 1Z999AA10123456784
usps 9400111899223033005955
fedex 123456789012
```
**Displays**:
- Carrier detected
- Current status
- Location history
- Estimated delivery
**Carriers**: USPS, UPS, FedEx, DHL (auto-detected from format)
**Live status**: local carrier detection and tracking links work without credentials. Setting `search.widgets.tracking.api_key` in `secrets.yml` enables 17TRACK status lookups; tracking numbers and detected carrier codes are sent to 17TRACK. API failures fall back to local detection and carrier links. The credential is optional and takes effect on configuration reload.

---

##### Translate
**Triggers**: "translate [text] to [language]", "[text] in [language]"
```
translate hello to spanish
bonjour in english
"good morning" to german
translate こんにちは to english
```
**Displays**:
- Translated text
- Source language (auto-detected)
- Pronunciation (if applicable)
- Copy button

---

##### Wikipedia Summary
**Triggers**: "wiki [topic]", "[topic] wikipedia", "who is [person]", "what is [thing]"
```
wiki python programming
albert einstein wikipedia
who is marie curie
what is quantum computing
```
**Displays**:
- Title and thumbnail
- First paragraph summary
- "Read more" link to Wikipedia

---

##### Sports Scores
**Triggers**: "[team] score", "[team] game", "[league] scores"
```
lakers score, yankees game
nfl scores, premier league results
world cup scores
```
**Displays**:
- Live/final score
- Teams and logos
- Game time/status
- Upcoming game (if no live)

---

##### Nutrition Facts
**Triggers**: "calories in [food]", "[food] nutrition", "how many calories [food]"
```
calories in banana, apple nutrition
how many calories in pizza
nutrition facts chicken breast
```
**Displays**:
- Calories per serving
- Macros (protein, carbs, fat)
- Common serving sizes

#### Direct Answers (Full Page Results)

Unlike Instant Answers (widgets above search results), Direct Answers ARE the result. When a direct answer operator is detected, the response is a full-page dedicated view - no search results list.

**Syntax:** `{type}:{term}` or `{type}: {term}` (space after colon allowed)

---

##### tldr:{command}
**Purpose**: Quick command reference from tldr-pages
**Triggers**: `tldr:git`, `tldr:tar`, `tldr: docker`
```
tldr:curl
tldr:ffmpeg
tldr: kubectl
```
**Displays**:
- Command name and description
- Common usage examples with explanations
- Platform indicator (linux/osx/windows/common)
- Copy button for each example
- Link to full man page
**Fallback**: If command not found, offer to search or show man page

---

##### man:{page}
**Purpose**: Unix/Linux manual pages
**Triggers**: `man:ls`, `man:grep`, `man: awk`
```
man:bash
man:ssh
man: systemctl
```
**Displays**:
- Man page content with sections (NAME, SYNOPSIS, DESCRIPTION, OPTIONS, etc.)
- Syntax highlighting for code blocks
- Collapsible sections for long pages
- Table of contents sidebar
- Section navigation (1-8)
- Copy button for command examples
**Features**:
- Section selector: `man:printf.3` (C library) vs `man:printf.1` (shell command)
- Search within page
- Related pages (SEE ALSO section)

---

##### cache:{url}
**Purpose**: View cached/archived version of a webpage
**Triggers**: `cache:example.com`, `cache:https://site.com/page`
```
cache:reddit.com
cache:https://news.ycombinator.com/item?id=12345
```
**Displays**:
- Archived page content (rendered)
- Archive date/timestamp
- Multiple archive sources if available
- Original URL link
- "Save new snapshot" button
**Sources**: Wayback Machine (archive.org), Common Crawl, and Archive.today. Google Cache is not offered because Google removed cached pages and the `cache:` operator.
**Features**:
- Native date selector and form to view different archive captures without JavaScript
- Side-by-side comparison with live site
- The original page is fetched for a live preview only over HTTPS; HTTP URLs are still checked with archive providers but are not fetched directly
- Download archived version

---

##### whois:{domain}
**Purpose**: Domain registration and ownership information
**Triggers**: `whois:google.com`, `whois: example.org`
```
whois:github.com
whois:cloudflare.com
```
**Displays**:
- Registrar information
- Registration/expiration dates
- Name servers
- Registrant info (if public)
- Domain status codes
- DNSSEC status

---

##### dns:{domain}
**Purpose**: DNS record lookup
**Triggers**: `dns:example.com`, `dns: google.com`
```
dns:cloudflare.com
dns:github.io
```
**Displays**:
- A/AAAA records (IP addresses)
- MX records (mail servers)
- NS records (name servers)
- TXT records (SPF, DKIM, etc.)
- CNAME records
- SOA record
- TTL values
**Features**: Query specific record types: `dns:example.com/mx`, `dns:example.com/txt`

---

##### wiki:{topic}
**Purpose**: Wikipedia article summary and content
**Triggers**: `wiki:quantum computing`, `wiki: linux`
```
wiki:rust programming language
wiki:solar system
```
**Displays**:
- Article title and main image
- Introduction/summary paragraphs
- Table of contents
- Infobox data (if applicable)
- Key sections expandable
- Related articles
- "Read full article" link
**Features**: Language selection, mobile-friendly rendering

---

##### dict:{word}
**Purpose**: Full dictionary entry (alias for define:, but full-page)
**Triggers**: `dict:serendipity`, `dict: ephemeral`
```
dict:ubiquitous
dict:catharsis
```
**Displays**:
- Word, pronunciation (IPA), audio playback
- All parts of speech with definitions
- Example sentences for each meaning
- Etymology (word origin)
- Related words (synonyms, antonyms)
- Word frequency/usage level
- Translations (if multilingual enabled)

---

##### thesaurus:{word}
**Purpose**: Comprehensive synonym/antonym lookup
**Triggers**: `thesaurus:happy`, `thesaurus: important`
```
thesaurus:beautiful
thesaurus:fast
```
**Displays**:
- Synonyms grouped by meaning/sense
- Antonyms grouped by meaning/sense
- Related words and phrases
- Usage examples
- Formal/informal indicators
- Word intensity scale (e.g., happy → ecstatic → elated)

---

##### pkg:{name}
**Purpose**: Package/library information across registries
**Triggers**: `pkg:lodash`, `pkg:requests`, `pkg: chi`
```
pkg:express
pkg:numpy
pkg:go-chi/chi
```
**Displays**:
- Package name, description, version
- Installation command (npm, pip, go get, etc.)
- Weekly downloads when available, otherwise a clearly labeled provider-supported popularity measure such as known importing packages or lifetime downloads
- License
- Dependencies count
- Last updated
- Repository link
- README preview
**Sources**: npm, PyPI, pkg.go.dev, crates.io, RubyGems
**Features**:
- Auto-detect registry from package name format
- Explicit registry: `pkg:npm/lodash`, `pkg:pip/requests`, `pkg:go/chi`

---

##### cve:{id}
**Purpose**: Security vulnerability details
**Triggers**: `cve:2021-44228`, `cve: CVE-2023-1234`
```
cve:2021-44228
cve:2014-0160
```
**Displays**:
- CVE ID and description
- CVSS score and severity
- Affected products/versions
- Remediation/patches
- References and advisories
- Exploit availability indicator
- Timeline (published, modified dates)

---

##### rfc:{number}
**Purpose**: IETF RFC document viewer
**Triggers**: `rfc:2616`, `rfc: 7231`
```
rfc:2616
rfc:793
rfc:7540
```
**Displays**:
- RFC title and status
- Abstract
- Table of contents
- Full document with section navigation
- Related RFCs (obsoletes, updated by)
- Authors and date
**Features**: Section deep-linking, search within document

---

##### ascii:{text}
**Purpose**: ASCII art text generator
**Triggers**: `ascii:hello`, `ascii: SEARCH`
```
ascii:Hello World
ascii:SEARCH
```
**Displays**:
- Large ASCII art rendering of text
- Multiple font style options (banner, big, block, bubble, etc.)
- Copy button
- Download as text file

---

##### qr:{text}
**Purpose**: QR code generator (full page with options)
**Triggers**: `qr:https://example.com`, `qr: wifi:...`
```
qr:https://github.com
qr:WIFI:T:WPA;S:MyNetwork;P:MyPassword;;
```
**Displays**:
- Large QR code image
- Size options (S/M/L/XL)
- Download buttons (PNG/SVG)
- Error correction level selector
- Customization (colors, logo embed)
**Features**: WiFi QR format, vCard format, optional local URL shortening through a private random redirect link; the destination is encrypted at rest and restricted to HTTP or HTTPS

---

##### resolve:{hostname}
**Purpose**: Hostname to IP resolution with details
**Triggers**: `resolve:google.com`, `resolve: cloudflare.com`
```
resolve:github.com
resolve:api.example.com
```
**Displays**:
- IPv4 addresses (A records)
- IPv6 addresses (AAAA records)
- Reverse DNS (PTR)
- GeoIP location for each IP
- ASN information
- Response time from multiple DNS servers

---

##### cert:{domain}
**Purpose**: SSL/TLS certificate information
**Triggers**: `cert:google.com`, `cert: github.com`
```
cert:cloudflare.com
cert:example.com
```
**Displays**:
- Certificate chain (root → intermediate → leaf)
- Validity dates (issued, expires)
- Subject and issuer details
- SANs (Subject Alternative Names)
- Key algorithm and size
- Certificate transparency logs
- Grade/security rating

---

##### headers:{url}
**Purpose**: HTTP response headers inspection
**Triggers**: `headers:example.com`, `headers: https://api.github.com`
```
headers:google.com
headers:https://cloudflare.com
```
**Displays**:
- All response headers
- Security headers analysis (CSP, HSTS, X-Frame-Options, etc.)
- Server identification
- Caching headers
- Cookie attributes
- Security grade
**Features**: Follow redirects option, custom request headers

---

##### directory:{term}
**Purpose**: Search open directory indexes (servers with directory listing enabled)
**Triggers**: `directory:music mp3`, `directory:linux iso`, `directory: ebooks pdf`
```
directory:beatles mp3
directory:ubuntu iso
directory:programming pdf
directory:movies mkv
```
**Displays**:
- List of discovered open directories
- URL with clickable path
- File listing preview (scraped if accessible):
  - Filename
  - File size
  - Last modified date
  - Direct download link
- Directory metadata (server type, estimated file count)
- Filter controls:
  - File type (audio/video/documents/archives/images)
  - Minimum file size
  - Date range
**Sources**: Google, Bing, DuckDuckGo (aggregated, deduplicated)
**Features**:
- Smart file extension detection: `directory:music` assumes audio files
- Site restriction: `directory:site:edu textbook pdf`
- Exclude terms: `directory:linux iso -ubuntu -mint`
- Size hints: `directory:movie 1080p` (implies large files)
- Direct scraping of accessible directories for file listings
- "Scan directory" button to enumerate files from a result

**Common use cases**:
| Query | Finds |
|-------|-------|
| `directory:mp3 album` | Music directories |
| `directory:pdf book` | Ebook/document directories |
| `directory:iso linux` | Linux ISO mirrors |
| `directory:mkv movie` | Video file directories |
| `directory:apk android` | Android APK repositories |
| `directory:rom nintendo` | ROM/emulator file directories |

**Privacy note**: Results link to public servers with open directory listing.
Files are not hosted by search - only indexed.

---

##### cheat:{command}
**Purpose**: Detailed command cheatsheets from cheat.sh
**Triggers**: `cheat:tar`, `cheat:curl`, `cheat: git`
```
cheat:rsync
cheat:find
cheat:awk
```
**Displays**:
- Command with detailed examples (more than tldr)
- Multiple use cases with explanations
- Related commands
- Community-contributed examples
- Copy button for each example
**Difference from tldr**: More verbose, community examples, covers edge cases

---

##### http:{code}
**Purpose**: HTTP status code explanation
**Triggers**: `http:404`, `http:503`, `http: 418`
```
http:200
http:301
http:429
http:502
```
**Displays**:
- Status code and official name
- Category (1xx/2xx/3xx/4xx/5xx)
- Detailed explanation
- Common causes
- How to fix (for errors)
- Related status codes
- RFC reference

---

##### port:{number}
**Purpose**: Port number to service mapping
**Triggers**: `port:22`, `port:443`, `port: 8080`
```
port:80
port:3306
port:5432
port:6379
```
**Displays**:
- Port number and protocol (TCP/UDP)
- Service name
- Description
- Common software using this port
- Security notes (if applicable)
- IANA registration status
- Alternative ports for the service

---

##### cron:{expression}
**Purpose**: Cron expression explainer and validator
**Triggers**: `cron:*/5 * * * *`, `cron:0 2 * * 0`
```
cron:0 0 * * *
cron:*/15 * * * *
cron:0 9-17 * * 1-5
```
**Displays**:
- Human-readable explanation
- Next 5 scheduled run times
- Visual breakdown of each field
- Field editor (interactive)
- Common presets (hourly, daily, weekly, monthly)
- Timezone selector
**Features**: Validates expression, warns about common mistakes

---

##### chmod:{permissions}
**Purpose**: Unix permission calculator
**Triggers**: `chmod:755`, `chmod:rwxr-xr-x`, `chmod: 644`
```
chmod:777
chmod:600
chmod:rwx------
chmod:u+x,g+r
```
**Displays**:
- Numeric notation (octal)
- Accept standard three-digit modes and a zero-prefixed four-digit form; reject nonzero special bits rather than silently dropping them
- Symbolic notation (rwx), validating each permission character in its position
- Visual permission grid (owner/group/other × read/write/execute)
- Interactive toggle to modify
- Changing the permission grid recalculates the octal and symbolic values, copyable command, and security warning immediately
- Without JavaScript, submit changed permissions through a native GET form and render the updated values and warnings
- Explanation of what each permission means
- Common use cases for this permission set
- Security warnings (e.g., 777 is dangerous)

---

##### regex:{pattern}
**Purpose**: Regular expression tester and explainer
**Triggers**: `regex:^[a-z]+$`, `regex:\d{3}-\d{4}`
```
regex:^[\w.-]+@[\w.-]+\.\w+$
regex:\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b
regex:(?<=@)\w+
```
**Displays**:
- Pattern breakdown (visual tree)
- Explanation of each component
- Test input field with live highlighting
- Match results with groups
- Common regex library differences (PCRE, RE2, JS)
- Optimization suggestions
**Features**: Supports test strings, shows capture groups

---

##### jwt:{token}
**Purpose**: JWT (JSON Web Token) decoder
**Triggers**: `jwt:eyJhbG...`
```
jwt:eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U
```
**Displays**:
- Header (algorithm, type) - decoded JSON
- Payload (claims) - decoded JSON with timestamps converted
- Signature (verification status if secret provided)
- Expiration status (valid/expired)
- Standard claims explained (iat, exp, sub, iss, aud)
- Copy buttons for each section
**Security**: Tokens are never logged or sent to the server

---

##### timestamp:{value}
**Purpose**: Unix timestamp converter
**Triggers**: `timestamp:1704067200`, `timestamp:2024-01-01`
```
timestamp:now
timestamp:1700000000
timestamp:2025-06-15T14:30:00Z
```
**Displays**:
- Unix timestamp (seconds)
- Unix timestamp (milliseconds)
- ISO 8601 format
- RFC 2822 format
- Human readable (multiple formats)
- Relative time (X days ago / in X days)
- Multiple timezone conversions
**Features**: Bidirectional (timestamp ↔ date), timezone selector

---

##### asn:{number}
**Purpose**: Autonomous System Number lookup
**Triggers**: `asn:15169`, `asn:AS13335`, `asn: 32934`
```
asn:15169
asn:13335
asn:32934
```
**Displays**:
- ASN number and name
- Organization/company
- Country of registration
- IP prefixes announced (IPv4 and IPv6)
- Number of IPs
- Upstream/downstream peers
- Looking glass links
- Historical changes

---

##### subnet:{cidr}
**Purpose**: Subnet/CIDR calculator
**Triggers**: `subnet:192.168.1.0/24`, `subnet:10.0.0.0/8`
```
subnet:192.168.1.0/24
subnet:10.0.0.0/16
subnet:172.16.0.0/12
```
**Displays**:
- Network address
- Broadcast address
- First/last usable host
- Total hosts
- Subnet mask (decimal and binary)
- Wildcard mask
- CIDR notation
- Binary representation
- Subnetting table (split into smaller subnets)
- Supernetting (combine into larger)
**Features**: IPv4 and IPv6 support

---

##### robots:{domain}
**Purpose**: Fetch and display robots.txt
**Triggers**: `robots:google.com`, `robots:github.com`
```
robots:example.com
robots:reddit.com
```
**Displays**:
- Full robots.txt content (syntax highlighted)
- Parsed rules by user-agent
- Disallowed paths
- Allowed paths
- Sitemap references
- Crawl-delay directives
- Analysis: what's blocked, what's allowed
- Warnings about common issues

---

##### sitemap:{domain}
**Purpose**: Fetch and parse sitemap.xml
**Triggers**: `sitemap:example.com`, `sitemap:blog.example.com`
```
sitemap:github.com
sitemap:news.ycombinator.com
```
**Displays**:
- Sitemap index (if multiple sitemaps)
- URL list with last modified dates
- URL count and structure analysis
- Frequency/priority if specified
- Tree view of site structure
- Export options (CSV, JSON)
- Filter by path pattern

---

##### tech:{domain}
**Purpose**: Technology stack detection
**Triggers**: `tech:github.com`, `tech:stripe.com`
```
tech:netflix.com
tech:shopify.com
tech:cloudflare.com
```
**Displays**:
- Web server (nginx, Apache, etc.)
- Programming language/framework
- CMS/Platform (WordPress, Shopify, etc.)
- JavaScript libraries/frameworks
- Analytics tools
- CDN provider
- SSL certificate issuer
- Hosting provider
- Security headers present
**Features**: Confidence scores, detection method shown

---

##### feed:{domain}
**Purpose**: Discover RSS/Atom feeds on a website
**Triggers**: `feed:example.com`, `feed:blog.example.com`
```
feed:bbc.com
feed:techcrunch.com
feed:reddit.com/r/programming
```
**Displays**:
- List of discovered feeds (RSS, Atom, JSON Feed)
- Feed title and description
- Last update time
- Entry count
- Subscribe links (various readers)
- Feed preview (latest 5 items)
- Auto-discovery method used

---

##### expand:{url}
**Purpose**: Expand shortened URLs and reveal destination
**Triggers**: `expand:bit.ly/abc123`, `expand:t.co/xyz`
```
expand:bit.ly/3xKpQr5
expand:tinyurl.com/example
expand:t.co/abc123
```
**Displays**:
- Original short URL
- Final destination URL
- Redirect chain (all hops)
- Each redirect's status code
- Final page title and description
- Screenshot preview (optional)
- Safety warning if suspicious
**Supported shorteners**: bit.ly, t.co, tinyurl, goo.gl, ow.ly, is.gd, and any HTTP redirect

---

##### safe:{url}
**Purpose**: URL safety and reputation check
**Triggers**: `safe:suspicious-site.com`, `safe:example.com`
```
safe:google.com
safe:some-unknown-site.xyz
```
**Displays**:
- Overall safety rating (Safe/Suspicious/Unknown)
- Google Safe Browsing status
- Domain age
- SSL certificate validity
- WHOIS privacy (hidden owner = flag)
- Known blacklist presence
- Redirect chain analysis
- Phishing indicators
- Related malicious domains
**Privacy**: Only domain is checked, not full URLs with parameters
**Reputation providers**: When `search.safe.google_safe_browsing_api_key` and/or `search.safe.phishtank_api_key` is configured in `secrets.yml`, check only the domain root with Google Safe Browsing and/or PhishTank. Both credentials default to unset and are never read from environment variables. A verified, active phishing match or a known failed safety check is Suspicious. A clean rating requires every configured provider to return a clean result and local domain threat intelligence to be available and clean. Missing keys, failed requests, inconclusive matches, or unavailable local threat intelligence remain Unknown. Never report a clean result from local heuristics alone.

---

##### html:{text}
**Purpose**: HTML entity encode/decode
**Triggers**: `html:encode <script>`, `html:decode &lt;script&gt;`
```
html:encode <div class="test">Hello & Goodbye</div>
html:decode &lt;p&gt;Test &amp; Demo&lt;/p&gt;
html:&copy; &rarr; &mdash;
```
**Displays**:
- Encoded/decoded result
- Character-by-character breakdown
- Named entities vs numeric entities
- Copy button
- Bidirectional converter (input either format)
**Features**: Named entities (&amp;), decimal (&#38;), hex (&#x26;)

---

##### unicode:{char}
**Purpose**: Unicode character information
**Triggers**: `unicode:U+1F600`, `unicode:😀`, `unicode:A`
```
unicode:U+1F600
unicode:😀
unicode:\u0041
unicode:SNOWMAN
```
**Displays**:
- Character rendered large
- Code point (U+XXXX)
- UTF-8 bytes (hex)
- UTF-16 encoding
- HTML entity
- Name and category
- Block/script
- Related characters
- Copy in various formats

---

##### emoji:{name}
**Purpose**: Emoji search and information
**Triggers**: `emoji:smile`, `emoji:heart`, `emoji:flag`
```
emoji:thumbs up
emoji:fire
emoji:country flag
emoji:cat
```
**Displays**:
- Matching emojis with names
- Unicode code points
- Shortcodes (:smile:, :+1:)
- Copy buttons
- Categories (smileys, animals, flags, etc.)
- Skin tone variants (if applicable)
- Platform rendering differences
- Recently added emojis labeled

---

##### escape:{text}
**Purpose**: String escaper for various languages/formats
**Triggers**: `escape:json "hello\nworld"`, `escape:sql O'Brien`
```
escape:json {"key": "value with \"quotes\""}
escape:sql It's a test
escape:html <script>alert('xss')</script>
escape:url hello world?foo=bar
escape:regex file.txt
escape:shell $HOME/*.txt
```
**Displays**:
- Escaped output for multiple languages simultaneously:
  - JSON
  - SQL (MySQL, PostgreSQL, SQLite)
  - HTML
  - URL (percent encoding)
  - Regex
  - Shell (bash)
  - JavaScript
  - Python
  - C/C++
- Copy button for each
- Unescape mode available

---

##### json:{data}
**Purpose**: JSON formatter, validator, and tools
**Triggers**: `json:{"key":"value"}`, `json:validate {...}`
```
json:{"name":"test","values":[1,2,3]}
json:minify { "spaced" : "json" }
json:validate {"test":}
```
**Displays**:
- Formatted/pretty-printed JSON (syntax highlighted)
- Collapsible tree view
- Validation errors with line numbers
- Minified version
- JSON path navigator
- Type annotations
- Size (bytes, keys, depth)
**Modes**:
- `json:` or `json:format` - Pretty print
- `json:minify` - Compress
- `json:validate` - Check validity
- `json:tree` - Tree view

---

##### yaml:{data}
**Purpose**: YAML formatter, validator, and converter
**Triggers**: `yaml:key: value`, `yaml:to-json {...}`
```
yaml:name: test
  items:
    - one
    - two
yaml:to-json key: value
yaml:from-json {"key": "value"}
```
**Displays**:
- Formatted YAML (syntax highlighted)
- JSON equivalent
- Validation errors
- Type detection
- Anchor/alias resolution
**Modes**:
- `yaml:` - Format/validate
- `yaml:to-json` - Convert to JSON
- `yaml:from-json` - Convert JSON to YAML

---

##### diff:{texts}
**Purpose**: Text/code comparison tool
**Triggers**: `diff:old|||new` (triple pipe separator)
```
diff:hello world|||hello there
diff:function old()|||function new()
```
**Displays**:
- Side-by-side comparison
- Unified diff format
- Inline highlighting of changes
- Line numbers
- Added/removed/changed statistics
- Word-level diff option
- Ignore whitespace option
- Copy diff output
**Features**: Syntax highlighting for code, multiple diff formats

---

##### beautify:{code}
**Purpose**: Code beautifier/formatter
**Triggers**: `beautify:js {...}`, `beautify:css {...}`
```
beautify:js function test(){return{a:1,b:2}}
beautify:css .class{color:red;margin:0}
beautify:html <div><p>test</p></div>
beautify:sql SELECT * FROM users WHERE id=1
```
**Displays**:
- Formatted code (syntax highlighted)
- Indentation options (2/4 spaces, tabs)
- Style options per language
- Minified version toggle
- Copy button
- Line count before/after
**Supported languages**:
- JavaScript/TypeScript
- CSS/SCSS/LESS
- HTML/XML
- SQL
- JSON (redirects to json:)
- PHP
- Python (via autopep8 rules)

---

##### case:{text}
**Purpose**: Text case converter
**Triggers**: `case:hello world`, `case:camel hello world`
```
case:Hello World
case:upper hello world
case:snake Hello World
case:camel hello-world
```
**Displays all conversions simultaneously**:
- UPPERCASE
- lowercase
- Title Case
- Sentence case
- camelCase
- PascalCase
- snake_case
- kebab-case
- SCREAMING_SNAKE_CASE
- dot.case
- Copy button for each

---

##### slug:{text}
**Purpose**: URL slug generator
**Triggers**: `slug:Hello World!`, `slug:Café & Résumé`
```
slug:Hello, World! How are you?
slug:Über die Brücke
slug:日本語テスト
```
**Displays**:
- Generated slug (hello-world-how-are-you)
- Character replacements shown
- Options:
  - Separator (- or _)
  - Lowercase only
  - Max length
  - Transliteration (ü→u, é→e)
  - CJK romanization
- Multiple slug styles
- Copy button

---

##### lorem:{count}
**Purpose**: Lorem ipsum placeholder text generator
**Triggers**: `lorem:3`, `lorem:5 paragraphs`, `lorem:100 words`
```
lorem:3
lorem:5 paragraphs
lorem:100 words
lorem:50 sentences
```
**Displays**:
- Generated lorem ipsum text
- Word/character/paragraph count
- Options:
  - Paragraphs (default)
  - Sentences
  - Words
  - Characters
  - Start with "Lorem ipsum..." toggle
- Alternative generators:
  - Hipster ipsum
  - Bacon ipsum
  - Tech ipsum
- Copy button

---

##### word:{text}
**Purpose**: Word, character, and text statistics
**Triggers**: `word:The quick brown fox`
```
word:The quick brown fox jumps over the lazy dog.
word:This is a longer piece of text to analyze...
```
**Displays**:
- Character count (with/without spaces)
- Word count
- Sentence count
- Paragraph count
- Line count
- Average word length
- Reading time estimate
- Speaking time estimate
- Most frequent words
- Unique words percentage
- Text input area for live counting

Words are whitespace-delimited. Unique-word matching is case-insensitive and
trims surrounding common punctuation; the percentage is unique words divided
by the whitespace-delimited word count. Editing the input refreshes all
statistics. Reading and speaking estimates use 200 and 150 words per minute,
respectively.

---

##### useragent:{string}
**Purpose**: Parse and explain user agent strings
**Triggers**: `useragent:Mozilla/5.0...`
```
useragent:Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36
useragent:my (detect current browser)
```
**Displays**:
- Browser name and version
- Rendering engine
- Operating system and version
- Device type (desktop/mobile/tablet)
- Architecture (x64, ARM)
- Bot detection
- Parsed components breakdown
- Raw string analysis
- Known UA database match
**Features**: `useragent:my` shows the incoming request's UA; if the request has no UA, it reports `Unknown`

---

##### mime:{type}
**Purpose**: MIME type information and lookup
**Triggers**: `mime:application/json`, `mime:pdf`, `mime:.mp4`
```
mime:application/json
mime:image/png
mime:pdf
mime:.docx
```
**Displays**:
- Full MIME type
- File extensions associated
- Type category (text, image, audio, video, application)
- Description
- Common software that uses it
- Binary vs text
- Compressible flag
- IANA registration status
- Related MIME types
**Features**: Lookup by MIME type, extension, or common name

The lookup registry is the pinned `mime-db` v1.54.0 dataset embedded at
`src/data/mime_types.json`. It makes no runtime requests; update it only when a
reviewed release refreshes the snapshot. Registry source metadata determines
whether a type is IANA-registered; unknown source metadata is reported as
unknown. Curated descriptions and common-software/related-type notes supplement
the registry. Other entries use a generic media-type description and may have
no software or related-type notes. The data is MIT-licensed and attributed in
`LICENSE.md`.

---

##### license:{name}
**Purpose**: Software license information and text
**Triggers**: `license:MIT`, `license:GPL-3.0`, `license:Apache`
```
license:MIT
license:GPL-3.0
license:Apache-2.0
license:BSD-3-Clause
license:ISC
```
**Displays**:
- License name and SPDX identifier
- Full license text
- Summary (permissions, conditions, limitations)
- OSI approved status
- Copyleft/permissive classification
- Compatibility with other licenses
- Use cases (when to use this license)
- Copy button for full text
- Template with placeholders filled

Copyright placeholders default to the current UTC year and `project_org`
(`apimgr`). The generated text is a starting template, not a claim that the
visitor owns the copyright; visitors must review and replace the holder and
year as their rights and project require. The original full license text
remains available alongside the filled template.

---

##### country:{code}
**Purpose**: Country information lookup
**Triggers**: `country:US`, `country:Japan`, `country:DE`
```
country:US
country:United States
country:JP
country:276
```
**Displays**:
- Country name (official and common)
- Flag emoji and SVG
- ISO codes (alpha-2, alpha-3, numeric)
- Capital city
- Region and subregion
- Population
- Area (km²)
- Currency (code, name, symbol)
- Languages (official)
- Calling code
- TLD (top-level domain)
- Timezone(s)
- Driving side
- Map preview

The server downloads the `mledoze/countries` JSON dataset on first use and
refreshes the shared dataset every 30 days, matching the country answer cache
interval. A successful, non-empty update replaces the last-good dataset. When
an update fails, lookups continue from the last-good dataset and
`data_countries` reports `degraded`; with no usable dataset it reports
`error`. Permanent HTTP 404/410 and configuration HTTP 401/403/405 failures
are exposed separately as `dependency_countries` with status `error` and
operator-only source details. A successful refresh clears that source failure.

The dataset request sends no lookup term or visitor identifier. The provider
can see the server's egress IP and User-Agent. See the third-party service
disclosure for its policy and failure behavior.

---

##### slang:{term}
**Purpose**: Slang, internet lingo, and informal language definitions
**Triggers**: `slang:yeet`, `slang:67`, `slang: bussin`
```
slang:yeet
slang:no cap
slang:simp
slang:67
slang:rizz
```
**Displays**:
- Term and pronunciation (if applicable)
- Definition(s) ranked by popularity/votes
- Example usage in context
- Origin/etymology (when known)
- Related slang terms
- Age/generation indicator (Gen Z, Millennial, etc.)
- Region indicator (US, UK, internet-wide, etc.)
- Upvotes/popularity score
- Date added/last updated
- NSFW warning (if applicable)
**Features**:
- Multiple definitions shown (top 5 by votes)
- NSFW filter option (configurable)
- "Random slang" if no term provided
- Number codes (67, 420, etc.) supported

---

##### rules:{query}
**Purpose**: Rules of the Internet lookup (easter egg)
**Triggers**: `rules:`, `rules:34`, `rules: cat`, `rules:all`
```
rules:
rules:34
rules:1
rules:cat
rules:all
```
**Displays**:
- `rules:` or `rules:all` - All rules of the internet
- `rules:{number}` - Specific rule by number (e.g., rule 34)
- `rules:{term}` - Search rules containing the term
- Invalid number falls back to showing all rules
**Features**:
- Complete rules 1-100+ as owner-declared original content
- Search functionality for finding relevant rules
- Humorous/nostalgic easter egg for internet veterans

**Provenance:** The owner declares the bundled Rules of the Internet records to be original content owned by `apimgr`, written with AI assistance at the owner's direction, and released under the project source code MIT license. Every API record carries `source: "original"`; the About page identifies the collection as owner-declared original content under the project license.

---

#### Direct Answer Behavior

**Query Processing Order:**
1. Check for direct answer operator (`type:term`)
2. If found → render full-page direct answer
3. If not found → continue to instant answers → search

**Access:**
- Direct answers are accessible as full-page views and can also be triggered from a regular search query using the `type:term` operator syntax.
- Route paths are defined in AI.md PART 14.

**Caching:**
- tldr pages: 7 days (updated weekly)
- man pages: 30 days
- DNS/whois: 1 hour
- cache/archive: no cache (always fetch fresh)
- wiki: 24 hours
- pkg: 6 hours
- cve: 24 hours

**Error Handling:**
- Not found: Show "No results for {type}:{term}" with suggestions
- Timeout: Show cached version if available, else error
- Rate limited: Queue request, show loading state

#### Bang Shortcuts

Quick redirects to specific sites/engines. 500+ bangs implemented across categories (516 unique built-in shortcuts as of `src/search/bang/defaults.go`, plus aliases):

**General Search**: `!g` Google, `!b` Bing, `!ddg` DuckDuckGo, `!sp` Startpage, `!br` Brave, `!q` Qwant, `!ya` Yahoo, `!kagi` Kagi, `!you` You.com, `!perplexity` Perplexity

**Images**: `!gi` Google Images, `!bi` Bing Images, `!fl` Flickr, `!pexels` Pexels, `!pixabay` Pixabay, `!500px` 500px, `!pinterest` Pinterest, `!imgur` Imgur, `!tineye` TinEye

**Video**: `!yt` YouTube, `!v` Vimeo, `!twitch` Twitch, `!tiktok` TikTok, `!dtube` DTube, `!pt` PeerTube, `!rumble` Rumble

**Maps**: `!gm` Google Maps, `!osm` OpenStreetMap, `!waze` Waze, `!mapquest` MapQuest, `!yelp` Yelp, `!tripadvisor` TripAdvisor

**News**: `!gn` Google News, `!reuters` Reuters, `!bbc` BBC, `!techcrunch` TechCrunch, `!verge` The Verge, `!hn` Hacker News, `!r` Reddit

**Knowledge**: `!w` Wikipedia, `!wa` Wolfram Alpha, `!wd` Wikidata, `!britannica` Britannica, `!quora` Quora

**Social**: `!tw` Twitter/X, `!mast` Mastodon, `!fb` Facebook, `!linkedin` LinkedIn, `!bluesky` Bluesky, `!lb` Lobsters

**Code & Dev**: `!gh` GitHub, `!gl` GitLab, `!bb` Bitbucket, `!so` Stack Overflow, `!npm` NPM, `!pypi` PyPI, `!crates` Crates.io, `!gopkg` Go Packages, `!hex` Hex.pm, `!nuget` NuGet, `!mdn` MDN, `!devdocs` DevDocs, `!can` Can I Use, `!tldr` tldr pages, `!docker` Docker Hub, `!codepen` CodePen

**Shopping**: `!amz` Amazon, `!eb` eBay, `!aliexpress` AliExpress, `!walmart` Walmart, `!etsy` Etsy, `!camelcamelcamel` CamelCamelCamel

**Files & Books**: `!archive` Internet Archive, `!libgen` Library Genesis, `!annas` Anna's Archive, `!gutenberg` Project Gutenberg, `!goodreads` Goodreads, `!googlebooks` Google Books

**Music**: `!spot` Spotify, `!sc` SoundCloud, `!bc` Bandcamp, `!lastfm` Last.fm, `!discogs` Discogs

**Science**: `!scholar` Google Scholar, `!arxiv` arXiv, `!pubmed` PubMed, `!semanticscholar` Semantic Scholar, `!doi` DOI Resolver

**Translation**: `!gt` Google Translate, `!deepl` DeepL, `!dict` Dictionary.com, `!thesaurus` Thesaurus.com, `!mw` Merriam-Webster, `!ud` Urban Dictionary

**Privacy & Security**: `!wbm` Wayback Machine, `!virustotal` VirusTotal, `!shodan` Shodan, `!whois` WHOIS, `!urlscan` URLScan

**Movies & TV**: `!imdb` IMDb, `!rt` Rotten Tomatoes, `!letterboxd` Letterboxd, `!justwatch` JustWatch, `!tmdb` TMDB

**Games**: `!steam` Steam, `!gog` GOG, `!itch` itch.io, `!igdb` IGDB, `!howlongtobeat` HowLongToBeat

**Jobs**: `!indeed` Indeed, `!glassdoor` Glassdoor, `!linkedin` LinkedIn Jobs

- **Custom Bangs**: Define your own shortcuts in settings
- **Bang Autocomplete**: Suggestions as you type `!`
- **Bang Categories**: Organize bangs by type (search, shopping, dev, etc.)

Local-engine bang availability is dynamic and depends only on this server's provider prerequisites and health state. Operators cannot manually enable or disable registered engines. A built-in bang associated with one of this server's search engines is available only while that engine's required credentials are configured and its health monitor permits searches. When an engine is unavailable or in cooldown after repeated failures, the bang is omitted from the available-bangs API, autocomplete, and bang tools, and parsing it does not trigger its shortcut. The health monitor restores availability after successful checks. The shortcut's configured action is retained while available; the remote destination is never probed. All surfaces use the same live local-engine availability state. Bangs with no associated local engine remain unaffected.

#### Keyboard Shortcuts

Vim-inspired navigation for power users:

```
/         → Focus search box
Escape    → Clear/unfocus search box
j/k       → Navigate results down/up
Enter     → Open selected result
o         → Open in current tab
O         → Open in new tab
h/l       → Previous/next page
g g       → Go to first result
G         → Go to last result
t         → Toggle theme
s         → Open settings
?         → Show keyboard shortcuts help
1-9       → Jump to result N
```

#### Theming & Customization

- **Built-in Themes**: Dark (Dracula), Light, Auto (system preference)
- **Custom CSS**: User-provided stylesheet override limited to 64 characters and included in preference export/import
- **Font Size**: Small, medium, large
- **Results Density**: Compact, comfortable, spacious
- **Accent Color**: Customizable highlight color
- Font size and results density accept the listed values; accent color is a six-digit hexadecimal color. Invalid saved or imported values fall back to the default. Changes appear immediately, save through the preferences form, and transfer through preference sync.
- **Logo Customization**: The operator configures logo and branding values in `server.yml` or a `server.d/` drop-in.

#### Filtering & Refinement

- **Time Filter**: Past hour, day, week, month, year, custom range
- **Region Filter**: Country/region-specific results
- **Language Filter**: Results in specific language
- **File Type Filter**: PDF, DOC, XLS, PPT, etc.
- **Site Filter**: Include/exclude specific domains
- **Domain Blocklist**: Never show results from blocked domains
- **Safe Search**: Off, moderate, strict

#### Search History (Local Only)

- Stored only in the visitor's browser, never on the server
- Quick access to recent searches
- Clear history button
- Disable history option
- Stored locally in browser storage; excluded from preference export/import

#### Browser Integration

- **OpenSearch**: Add as browser search engine
- **PWA Support**: Install Search as a standalone app on supported platforms, with platform-specific home-screen setup, icons, and an offline fallback page. Static installation instructions and the optional browser install action appear only in `/server/help`; the action is shown only when the browser supports it.
- **Browser Extension**: Quick search from any page (future)
- **Search Bar Widget**: Embeddable search box for other sites

#### Video Previews

Interactive video thumbnails without leaving search results:

**Desktop (Hover)**:
- Hover over video thumbnail → animated preview plays (muted)
- Preview loads first 5-10 seconds of video as WebM/MP4 snippet
- Shows duration overlay, view count, channel name
- Click to open video page or embedded player

**Mobile (Touch)**:
- Tap thumbnail → plays inline preview (muted)
- Swipe left/right on thumbnail → scrub through video timeline
- Double-tap → open full video
- Shows progress bar during preview

**Privacy & Fallback Behavior**:
- Thumbnails proxied for privacy (same image proxy as search results)
- Preview clips loaded on demand, not preloaded
- Preview clips must be provider-supplied same-origin WebM/MP4 URLs; third-party embed URLs are not preview clips
- Falls back to static thumbnail if video preview unavailable
- Respects user preference to disable previews (bandwidth/privacy)

---

### UI/Layout Specification

#### Design Philosophy

Google-like simplicity with SearXNG-style preferences:
- Clean, minimal homepage with centered logo and search bar
- Results page with left-aligned results, no clutter
- Preferences accessible via the gear icon in one form with every settings section visible on the page

#### Homepage Layout

```
┌─────────────────────────────────────────────────────────┐
│                                              [⚙️] [🌙]  │
│                                                         │
│                                                         │
│                      ┌─────────┐                        │
│                      │  LOGO   │                        │
│                      └─────────┘                        │
│                                                         │
│            ┌─────────────────────────┬───┐              │
│            │ Search...               │ 🔍│              │
│            └─────────────────────────┴───┘              │
│                                                         │
│            [Web] [Images] [Videos] [News] [More ▼]      │
│                                                         │
│                                                         │
└─────────────────────────────────────────────────────────┘
```

The advanced-search trigger sits in its own row below the primary search
controls; it never shares or compresses the query input and submit button.
Both rows retain usable touch targets on narrow screens.

#### Search Results Layout

```
┌─────────────────────────────────────────────────────────┐
│ [Logo] [Navigation links]                     [⚙️] [🌙] │
├─────────────────────────────────────────────────────────┤
│ Search Results                                          │
│ ┌─────────────────────────┬───┐ [🔍] [Create Alert]      │
│ │ query                   │   │                         │
│ └─────────────────────────┴───┘                         │
│ [Web] [Images] [Videos] [News]    [Tools ▼] [Region ▼]  │
│                                                         │
│ ┌─ Instant Answer (if applicable) ─────────────────────┐│
│ │ 2 + 2 = 4                                            ││
│ └──────────────────────────────────────────────────────┘│
│                                                         │
│ example.com                                             │
│ Result Title - Clickable Link                           │
│ Snippet text showing preview of the page content with   │
│ search terms highlighted...                             │
│                                                         │
│ another-site.org › path › page                          │
│ Another Result Title                                    │
│ More snippet text describing this result...             │
│                                                         │
│ [1] [2] [3] [4] [5] [Next →]                           │
│                                                         │
└─────────────────────────────────────────────────────────┘
```

Each result includes its title, destination, description, source and publication date when available. A native “Show more” disclosure exposes the full destination URL and available author, domain, category, language, cross-source count, media attributes and view count. It works without JavaScript.

Below the “Results For” heading, the results toolbar places an editable GET
search field and submit button on the left and the alert action on the right.
It preserves the selected category, page size, safe-search setting, portable
preferences, language, region, time range, and engine filters when the query
changes; a new query starts at the first page. At narrow widths, the toolbar
wraps without squeezing its search field. The page remains usable without
JavaScript.

#### Image Results Layout

```
┌─────────────────────────────────────────────────────────┐
│ [Logo] [Search bar]                        [⚙️] [🌙]   │
│ [Web] [Images•] [Videos] [News]                         │
├─────────────────────────────────────────────────────────┤
│ ┌───────┐ ┌───────┐ ┌───────┐ ┌───────┐ ┌───────┐      │
│ │       │ │       │ │       │ │       │ │       │      │
│ │  img  │ │  img  │ │  img  │ │  img  │ │  img  │      │
│ │       │ │       │ │       │ │       │ │       │      │
│ └───────┘ └───────┘ └───────┘ └───────┘ └───────┘      │
│ ┌───────┐ ┌───────┐ ┌───────┐ ┌───────┐ ┌───────┐      │
│ │       │ │       │ │       │ │       │ │       │      │
│ │  img  │ │  img  │ │  img  │ │  img  │ │  img  │      │
│ ...                                                     │
└─────────────────────────────────────────────────────────┘

Click image → Side panel with:
- Full size preview
- Source URL
- Image dimensions
- Download button
- "Visit page" button
```

#### Video Results Layout

```
┌─────────────────────────────────────────────────────────┐
│ [Logo] [Search bar]                        [⚙️] [🌙]   │
│ [Web] [Images] [Videos•] [News]                         │
├─────────────────────────────────────────────────────────┤
│                                                         │
│ ┌──────────┐  Video Title                               │
│ │ ▶ 10 minutes 34 seconds │  channel-name · 1,200,000 views · 2 days ago │
│ │ thumbnail │  Video description snippet text showing   │
│ │  [hover]  │  what this video is about...              │
│ └──────────┘                                            │
│                                                         │
│ ┌──────────┐  Another Video Title                       │
│ │ ▶ 5:22   │  another-channel · 500K views · 1 week    │
│ │ thumbnail │  Description of this video content...     │
│ └──────────┘                                            │
│                                                         │
└─────────────────────────────────────────────────────────┘

Hover on thumbnail → animated preview plays
Click → opens video in embedded player or source site
```

#### Preferences Page

The preferences page presents one form for preferences and consent, with all settings sections visible together and none hidden behind tabs or disclosures. Save applies the submitted controls; Cancel returns without saving, and Reset requires confirmation before clearing preferences and local browser data. Custom CSS is included with the supported synced preferences. Available and custom bangs, filters, and OpenSearch configuration are managed on a separate tools page. Owner tokens have a separate management page.

Cross-device preference export and import live on a separate preferences page. The page always shows the generated URL and short code and has an always-visible field for importing a pasted URL or code. Its form imports only; it does not save the main preferences form. Export includes only the supported theme, language, and preference values, including Custom CSS. Consent and browser-only data are not exported.

#### Mobile Responsive

- Hamburger menu for categories on small screens
- Full-width search bar
- Stack results vertically
- Touch-friendly tap targets (44px minimum)
- Swipe gestures for video previews
- Preferences sections remain visible in one scrollable page on mobile

### UI components

Project feature components use the shared token, layer, and logical-property
rules from AI.md. Their styles live in `components.css`; page placement belongs
in `public.css`. Every class below is a block, element, modifier, or state hook
used by these features.

| Component | Block and elements | Variants | States |
|-----------|-------------------|----------|--------|
| Instant answer renderers | `.direct-content`, `.direct-content-image`, `.direct-error`, `.http-code-status`, `.char-display`, `.ascii-art`, `.response-headers-table`, `.response-header-name`, `.entity-table`, `.entity-table__cell`, `.emoji-grid`, `.emoji-item`, `.emoji-item-symbol`, `.emoji-item-name`, `.robots-raw-content`, `.timer-progress`, `.progress-bar` | `.status-text--success`, `.status-text--warning`, `.status-text--error`, `.status-text--info`, `.status-text--muted`, `.has-error` | `.is-full` |
| Search form and suggestions | `.search-form`, `.search-form-row`, `.search-form-input`, `.home-search`, `.search-box`, `.search-input`, `.search-btn`, `.search-actions`, `.search-error`, `.autocomplete-dropdown`, `.autocomplete-item`, `.autocomplete-icon`, `.autocomplete-text`, `.autocomplete-bang`, `.autocomplete-bang-category`, `.autocomplete-bang-name`, `.autocomplete-bang-shortcut` | None | `.valid`, `.required`, `.empty`, `.error`, `.success`, `[aria-selected="true"]`, `[aria-busy="true"]` |
| Results search toolbar | `.search-results-toolbar`, `.search-results-search` | Search and alert actions | `:focus-visible` |
| Search categories and controls | `.search-engines`, `.category-tabs`, `.category-tab-radio`, `.filter-btn`, `.category-tab`, `.tab-icon`, `.tab-text`, `.filter-bar`, `.filter-bar-field`, `.search-category-picker`, `.search-category-tiles`, `.category-tile-radio`, `.category-tile`, `.tile`, `.tile-icon`, `.tile-label`, `.advanced-search-trigger`, `.advanced-search-fallback`, `.advanced-search-fallback-title`, `.advanced-search-fallback-label`, `.advanced-search-fallback-control`, `.search-history`, `.search-history-heading`, `.search-history-title`, `.search-history-list`, `.search-history-link`, `.results-density-compact`, `.results-density-spacious` | Current category | `[aria-current="page"]`, `[aria-selected="true"]`, expanded, collapsed, `.category-tile-radio:checked`, `.filter-btn[aria-pressed="true"]` |
| Search history | `.search-history`, `.search-history-heading`, `.search-history-title`, `.search-history-list`, `.search-history-link` | None | Hidden until local history exists |
| Search results and pagination | `.results-list`, `.result`, `.result-item`, `.result-body`, `.result-title`, `.result-url`, `.result-url-text`, `.result-description`, `.result-date`, `.result-meta`, `.result-engine`, `.result-favicon`, `.result-favicon-image`, `.result-favicon-placeholder`, `.result-link`, `.result-details`, `.result-details-summary`, `.result-details-more`, `.result-details-less`, `.result-details-list`, `.result-detail`, `.result-detail-url`, `.result-detail-label`, `.result-detail-value`, `.search-info`, `.search-info-sep`, `.pagination`, `.create-alert-link` | Result density | Loading, empty, `.is-keyboard-selected`, `.result-details[open]` |
| Shared section-card heading | `.section-card-title` | None | None |
| Related answers and knowledge results | `.instant-answer-box`, `.instant-answer-header`, `.instant-answer-title`, `.instant-answer-content`, `.instant-answer-source`, `.instant-answer-emphasis`, `.instant-answer-emphasis-muted`, `.people-also-ask`, `.paa-title`, `.paa-item`, `.paa-question`, `.paa-answer`, `.paa-link`, `.paa-arrow`, `.related-searches`, `.related-list`, `.related-item`, `.related-title`, `.related-icon`, `.wiki-result`, `.wiki-title`, `.wiki-content`, `.wiki-extract`, `.wiki-section`, `.wiki-link`, `.wiki-thumb`, `.wiki-infobox`, `.wiki-field-name`, `.wiki-field-value`, `.wiki-toc`, `.wiki-toc-title`, `.wiki-toc-list`, `.wiki-section-summary`, `.wiki-section-content`, `.wiki-language`, `.wiki-language-label`, `.wiki-language-select`, `.wiki-placeholder` | None | Expanded, collapsed, unavailable |
| Image results and preview | `.image-results`, `.image-result`, `.image-result-link`, `.image-result-image`, `.image-result-info`, `.image-source`, `.image-title`, `.image-thumb-wrap`, `.image-placeholder`, `.image-preview-dialog`, `.image-preview-header`, `.image-preview-title`, `.image-preview-figure`, `.image-preview-image`, `.image-preview-caption`, `.image-preview-actions`, `.image-preview-link` | None | Open, closed, loading, unavailable |
| Video results and preview | `.video-results`, `.video-result`, `.video-info`, `.video-title`, `.video-description`, `.video-meta`, `.video-engine`, `.video-duration`, `.video-thumbnail-container`, `.video-thumbnail-link`, `.video-thumbnail`, `.video-play-overlay`, `.video-placeholder`, `.video-preview-container`, `.video-preview-container--inline`, `.video-preview-video`, `.video-preview-progress`, `.video-preview-progress-fill` | None | `.is-visible`, `.video-preview-container--inline`, Playing, paused, loading, unavailable |
| News and feed results | `.news-widget`, `.news-item`, `.news-title`, `.news-source`, `.rss-widget`, `.rss-item`, `.rss-title`, `.rss-source` | None | Loading, empty, error |
| Homepage widget panels | `.widget-grid`, `.panel`, `.panel-header`, `.panel-title`, `.panel-actions`, `.panel-chevron`, `.panel-body`, `.widget`, `.widget-content`, `.widget-loading`, `.widget-empty`, `.widget-clock`, `.widget-quicklink-form`, `.quicklinks-list`, `.notes-textarea`, `.widget-storage-error`, `.widget-calculator`, `.widget-data`, `.widget-data-key`, `.widget-data-value` | `.widget-{type}` | Open, loading, empty, unavailable, hidden |
| Calculator and conversion widgets | `.calculator-widget`, `.calc-display`, `.calc-buttons`, `.calc-clear`, `.calc-eq`, `.calc-op`, `.converter-widget`, `.converter-row`, `.converter-equals`, `.conversion-result`, `.currency-widget`, `.currency-row`, `.currency-input`, `.currency-select`, `.currency-equals`, `.currency-convert-btn`, `.currency-history`, `.currency-history-list`, `.currency-history-chart`, `.currency-history-line`, `.price-history-line`, `.crypto-widget`, `.crypto-item`, `.crypto-name`, `.crypto-price`, `.crypto-change`, `.crypto-price-chart`, `.stocks-widget`, `.stock-item`, `.stock-symbol`, `.stock-price`, `.stock-change`, `.stock-price-chart` | None | `.is-positive`, `.is-negative`, error |
| Date, time, weather, and calendar widgets | `.calendar-widget`, `.calendar-header`, `.calendar-weekdays`, `.calendar-days`, `.calendar-day`, `.calendar-preview`, `.calendar-preview-caption`, `.calendar-preview-head-cell`, `.calendar-preview-cell`, `.calendar-previews`, `.calendar-result`, `.clock-widget`, `.clock-time`, `.clock-date`, `.world-clock`, `.world-clock-list`, `.world-clock-time`, `.world-clock-zone`, `.timezone-widget`, `.timezone-item`, `.timezone-city`, `.timezone-time`, `.weather-widget`, `.weather-location`, `.weather-main`, `.weather-temp`, `.weather-description`, `.weather-icon`, `.weather-details`, `.weather-extra`, `.weather-forecast`, `.weather-forecast-list`, `.weather-forecast-item`, `.weather-day-condition`, `.weather-day-range`, `.date-result`, `.time-result` | None | `[aria-current="date"]`, loading, unavailable |
| Reference and utility widgets | `.dictionary-widget`, `.dictionary-search-input`, `.dict-result`, `.dict-word`, `.dict-phonetic`, `.dict-pos`, `.dict-meaning`, `.dict-def`, `.dict-example`, `.dict-placeholder`, `.lorem-widget`, `.lorem-options`, `.lorem-select`, `.lorem-count`, `.lorem-generate`, `.lorem-output`, `.lorem-copy`, `.qrcode-widget`, `.qrcode-input`, `.qr-canvas`, `.qr-placeholder`, `.quicklinks-widget`, `.quicklink-item`, `.quicklink-name`, `.quicklink-favicon`, `.quicklink-add`, `.tracking-widget`, `.tracking-input-row`, `.tracking-input`, `.tracking-button`, `.tracking-placeholder`, `.nutrition-widget`, `.nutrition-search-input`, `.nutrition-name`, `.nutrition-serving`, `.nutrition-result`, `.nutrition-facts`, `.nutrition-row`, `.translate-widget`, `.translate-row`, `.translate-select`, `.translate-input`, `.translate-arrow`, `.translate-output`, `.timer-widget`, `.timer-display`, `.timer-buttons`, `.timer-button`, `.timer-presets`, `.timer-preset`, `.ip-widget`, `.ip-label`, `.ip-value`, `.ip-copy`, `.ip-error`, `.hash-result`, `.random-result`, `.random-value`, `.math-result`, `.expression`, `.phonetic` | None | `.is-rolling`, Loading, copied, error, unavailable |
| Preferences and custom bangs | `.setting-group`, `.setting-group-legend`, `.setting-help`, `.setting-checkbox`, `.form-row`, `.form-label`, `.form-input`, `.form-select`, `.form-textarea`, `.form-help`, `.form-error`, `.form-group-inline`, `.field-hint`, `.field-error`, `.preferences-actions`, `.password-input-wrapper`, `.password-requirements`, `.password-strength`, `.password-toggle`, `.toggle-copy`, `.custom-bang-item`, `.bang-info`, `.bang-suggestion-item`, `.bang-category-table`, `.search-operators-table`, `.shortcuts-help-table`, `.shortcuts-table`, `.preference-export-value`, `.copy-btn`, `.copy-icon`, `.copy-text`, `.copy-value`, `.mobile-preferences-sheet` | Error, success, inline | `.is-copied`, Invalid, valid, required, disabled |
| Cookie consent and preferences | `.cookie-consent-form` | Accept, decline, manage preferences | Visible, dismissed |
| Dialogs, PWA, and status feedback | `.modal-actions`, `.modal-backdrop`, `.modal-close`, `.modal-content`, `.modal-header`, `.modal-title`, `.modal-panel`, `.modal-body-text`, `.modal-body-input`, `.modal-panel-form`, `.close-btn`, `.install-card`, `.install-steps`, `.flash`, `.flash-close`, `.flash-error`, `.flash-info`, `.flash-success`, `.flash-warning`, `.status-badge`, `.status-icon`, `.success-icon`, `.verify-icon`, `.verify-message`, `.verify-actions`, `.forgot-link`, `.resend-form`, `.contact-honeypot` | Error, info, success, warning | `.is-visible`, open, closed, hidden, verifying, verified |
| Documentation, code, and debug views | `.api-endpoints-table`, `.archive-comparison`, `.archive-snapshot-selector`, `.archived-page-content`, `.beautify-content`, `.cache-content`, `.chmod-table`, `.chmod-toggle`, `.chmod-warning`, `.component-gallery`, `.component-gallery__contexts`, `.component-gallery__context`, `.component-gallery__sample`, `.component-gallery__variant`, `.diff-options`, `.diff-option-link`, `.diff-table`, `.diff-cell`, `.diff-deletion`, `.diff-insertion`, `.footer-container`, `.footer-info`, `.footer-links`, `.footer-version`, `.footer-row`, `.footer-link`, `.footer-separator`, `.graphql-explorer`, `.graphql-query-form`, `.graphql-query-input`, `.graphql-response`, `.graphql-schema`, `.graphql-schema-content`, `.line-counts`, `.line-number`, `.live-preview-unavailable`, `.main-content`, `.man-content`, `.man-copy-buffer`, `.man-copy-button`, `.man-search-label`, `.man-search-input`, `.man-toc-list`, `.man-toc-link`, `.man-section-link`, `.man-section-summary`, `.man-code-block`, `.man-highlight`, `.man-section`, `.man-section-body`, `.man-sections`, `.man-toc`, `.man-token-command`, `.man-token-option`, `.man-token-string`, `.man-token-variable`, `.minified-code`, `.operators-table`, `.page-info`, `.page-link`, `.responsive-grid`, `.responsive-grid-desktop`, `.responsive-grid-left`, `.responsive-grid-right`, `.responsive-grid-tablet`, `.safe-content`, `.static-page`, `.syntax-comment`, `.syntax-keyword`, `.syntax-number`, `.syntax-string`, `.syntax-tag`, `.syntax-variable`, `.unified-diff`, `.wrapper` | Compact, responsive | `.is-added`, `.is-removed`, Loading, empty, hidden |
| Additional shared rendered hooks | `.archive-comparison-panel`, `.archive-comparison-image`, `.auto-refresh`, `.beautify-code-output`, `.calendar-result-summary`, `.captcha-group`, `.captcha-label`, `.captcha-input`, `.check-indicator`, `.code-content`, `.color-preview`, `.colorpicker-widget`, `.color-picker-input`, `.color-values`, `.color-row`, `.color-field-label`, `.color-value-input`, `.color-action`, `.contact-honeypot-control`, `.converter-category`, `.converter-value`, `.converter-unit`, `.custom-bang-delete`, `.data-table-sm`, `.formatter-options`, `.keyboard-help-dialog`, `.keyboard-help-title`, `.last-updated`, `.loading-spinner`, `.man-code`, `.notes-widget`, `.notes-textarea`, `.play-icon`, `.popover-panel`, `.pwa-install-dialog__steps`, `.pwa-install-dialog__step-icon`, `.search-form__fallback`, `.search-form__fallback-select`, `.site-brand-image`, `.sports-widget`, `.sports-game`, `.sports-teams`, `.sports-vs`, `.sports-score`, `.sports-status`, `.shortcut-group`, `.shortcut-group-title`, `.shortcut`, `.shortcut-key`, `.shortcut-description`, `.toast-error`, `.update-banner`, `.update-banner-text`, `.update-banner-update`, `.update-banner-later`, `.uuid`, `.video-title-link`, `.video-meta-item`, `.wikipedia-widget`, `.wikipedia-search-input` | None | `.is-paused`, `.is-nav-collapsed` |

---

### Data Models

#### Search Query
- query: string - Search query text
- category: enum - general, images, videos, news, maps, files, music, science, it, social
- page: int - Pagination (1-indexed)
- language: string - ISO language code
- region: string - ISO country code
- safe_search: enum - off, moderate, strict
- time_range: enum - any, hour, day, week, month, year, custom
- time_from: date - Custom range start
- time_to: date - Custom range end
- engines: []string - Specific engines to query
- format: enum - html, json, rss, csv

#### Search Result
- title: string - Result title
- url: string - Absolute HTTP(S) destination URL
- content: string - Text excerpt/description
- engine: string - Source engine name
- score: float - Aggregated relevance score
- position: int - Result position
- relevance: float - Engine-provided relevance, when available
- popularity: float - Engagement/popularity score, when available
- category: string - Result category
- published_at: date - Publication date, when available
- domain: string - Destination domain, when available
- thumbnail: string - Image/video thumbnail URL, when available
- author: string - Author or channel, when available
- language: string - Detected content language, when available
- duplicate_count: int - Number of engines returning the result
- image_width, image_height: int - Image dimensions, when available
- image_format: string - Image format, when available
- duration: int - Video duration in seconds, when available
- view_count: int64 - Video view count, when available
- embed_url: string - Privacy-enhanced video embed URL, when available
- preview_url: string - Same-origin video preview URL, when available
- file_size: int64 - File size in bytes, when available
- file_type: string - File extension, when available
- metadata: object - Additional provider metadata when available

#### Image Result (extends Search Result)
- width: int - Image width
- height: int - Image height
- format: string - Image format (jpg, png, gif, webp)
- file_size: int - File size in bytes

#### Video Result (extends Search Result)
- duration: int - Video duration in seconds
- views: int - View count
- channel: string - Channel/author name
- embed_url: string - Embeddable player URL

#### User Preferences
- theme: string - dark, light, auto; visitor-device cookie and portable preference sync
- lang: string - automatic or a supported locale; an explicit locale uses a visitor-device cookie and can be included in portable preference sync
- safe_search: string - off, moderate, strict; visitor-device cookie, exported as the validated sync value
- default_category: string - Default search category; visitor-device cookie and portable preference sync
- results_per_page: int - 10, 20, 30, 50, 100; visitor-device cookie and portable preference sync
- measurement_units: string - metric, imperial; visitor-device cookie and portable preference sync
- weather_units: string - auto, metric, imperial; visitor-device cookie and portable preference sync
- new_tab: bool - Open results in new tab; visitor-device cookie and portable preference sync
- keyboard_shortcuts: bool - Enable keyboard navigation; visitor-device cookie and portable preference sync
- save_history: bool - Save search history locally; visitor-device cookie and portable preference sync
- font_size: string - small, medium, large; visitor-device cookie and portable preference sync
- results_density: string - compact, comfortable, spacious; visitor-device cookie and portable preference sync
- accent_color: string - Six-digit hexadecimal color; visitor-device cookie and portable preference sync
- custom_css: string - Up to 64 characters; visitor-device cookie and portable preference sync
- custom_bangs: map[string]string - Custom bang shortcuts stored only in browser `localStorage`; excluded from preference sync
- homepage_widgets: []string - Enabled and ordered widget types stored in the visitor-device `search_widgets` cookie with preference consent; excluded from preference sync

Preference sync transfers only the allowlisted values marked portable above; it creates no server-side preference record. Search filters, OpenSearch settings, and history remain browser-local and are not exported.

#### Search Alert
- id: string - Unique alert identifier
- query: string - Search query being monitored
- category: string - Canonical values are general, images, videos, news, maps, files, music, science, it, and social; the legacy alias web normalizes to general.
- language: string - ISO language code
- region: string - ISO country code
- safe_search: string - off, moderate, strict
- engines: []string - Optional engine subset for this alert
- frequency: string - immediate, daily, weekly
- email: string - Contact destination email
- rss_token: string - Private token for the alert RSS feed
- webhook_url: string - Optional signed webhook target
- webhook_secret: string - Secret used to sign webhook payloads
- active: bool - Alert activation state
- paused: bool - Delivery temporarily disabled
- last_checked: timestamp - Last search check time
- last_sent: timestamp - Last successful delivery time
- seen_results: []string - Result URL hashes already delivered
- manage_token: string - Signed token for accountless management links

#### Engine Status
- name: string - Engine identifier
- display_name: string - Human-readable name
- enabled: bool - Computed provider availability; not operator-controlled
- healthy: bool - Currently responding
- last_check: timestamp - Last health check
- avg_response_ms: int - Average response time
- error_rate: float - Recent error percentage
- categories: []string - Supported categories
- rate_limit: int - Requests per minute limit
- weight: float - Ranking weight multiplier

#### Instant Answer
- type: string - calculator, weather, dictionary, etc.
- query: string - Matched query pattern
- result: any - Answer data (type-specific)
- source: string - Data source attribution
- cache_ttl: int - Seconds to cache

---

### Business Rules

#### Privacy
- Search queries are omitted from default access formats. An operator may opt into query-string logging by selecting `{query}` in the custom access format described by AI.md PART 11; sensitive query parameter values are removed before logging. Error diagnostics may include canonical client IP, request ID, status, path, and method as required by AI.md PART 9; they must not include query content or associate diagnostics with search activity.
- No cookies required for core functionality
- All user preferences stored client-side only
- Search queries never associated with user identifiers
- Referrer headers stripped before following result links
- Tracking parameters removed from result URLs
- Results without an absolute HTTP or HTTPS destination URL are omitted
- Search alerts are opt-in and store only the minimum data required for scheduling, deduplication, and delivery

#### Configuration
- Breaking server configuration changes do not migrate saved settings. When a reset cutoff applies, operators configure Scourli again after startup.

#### Search Alerts
- Alerts activate at creation without email verification flows, following AI.md PART 17
- Alerts may be delivered by email, private RSS, webhook, or any enabled combination
- Each alert checks for newly matched results only; previously delivered results are suppressed
- Manage/unsubscribe actions use signed, unguessable tokens instead of accounts
- Webhook deliveries are signed; configured retry count and delay apply only to transport failures proven to occur before the request is written, because this POST has no receiver-honored idempotency key. HTTP responses and ambiguous or post-write failures are final.
- RSS feeds are private and tokenized; they must not be publicly enumerable
- Immediate alerts should batch closely-timed results to avoid notification spam

#### Engine Management
- Operators cannot manually enable or disable registered search engines. Runtime availability is derived from required provider credentials and the automatic health monitor; per-user engine selection only filters that user's searches.
- The automatic health monitor removes a failing provider from the result pool after consecutive failures and restores it after successful health checks; this runtime availability state is not operator-configurable
- Request distribution balanced across healthy engines
- Rate limits respected per engine configuration
- Results cached briefly to reduce engine load

#### Result Ranking
- Results weighted by: source engine reliability, position in source, frequency across engines
- Duplicate URLs merged, keeping best metadata
- Blocked domains filtered before display
- Safe search applied at query time

#### Caching
- Search results cached 5 minutes (configurable)
- Autocomplete cached 1 hour
- Instant answers use the type-specific refresh intervals listed in Instant Answer Data.
- Engine health status cached 1 minute

---

### Endpoints

Route paths and HTTP methods are defined in AI.md PART 14 (HOW). This section describes endpoint capabilities (WHAT).

#### Web Interface Capabilities
- Homepage with search entry point
- Search results pages per category (web, images, videos, news)
- User preferences settings page
- Search alert creation from any search context
- Per-alert management page (update, pause, delete) — accountless, accessed via signed token
- Private RSS feed per alert subscription
- About page and public instance statistics

#### JSON API Capabilities
- Search results as structured JSON with category filtering
- Autocomplete suggestions for search queries
- Instant answers (weather, currency, calculator, etc.)
- Available engine list with current health status
- Available search categories
- Available bang shortcuts
- Public instance configuration (non-sensitive settings only)
- Alert subscription lifecycle: create, update settings, pause/resume, delete
- RSS feed payload for a single alert subscription

#### Autodiscovery
- OpenSearch descriptor for browser address-bar integration
- RSS feed of search results for any query

### Data Sources

#### Search Engines (Direct Sources Only)

Primary engines with their own indexes - no proxies or metasearch:

| Engine | Categories | Notes |
|--------|-----------|-------|
| Google | web, images, videos, news, maps | Largest index; anti-bot block-page detection in place, occasionally challenges non-browser clients |
| Bing | web, images, videos, news | Microsoft's index |
| DuckDuckGo | web, images | Privacy-focused |
| Brave | web, images, videos, news | Independent index |
| Yahoo | web, images, news | Yahoo Search results |
| Yandex | web, images | Russian index (optional); anti-bot block-page detection in place |
| Baidu | web, images | Chinese index (optional); anti-bot block-page detection in place |

**Not included** (metasearch only - we go direct):
- Ecosia (Bing-powered)
- SearXNG (metasearch)
- Mojeek (bot-blocked, paid-API-only — removed entirely)
- Startpage (Anubis PoW anti-bot challenge, no public API — removed entirely)

**Note**: Reddit search becomes available automatically when its OAuth client ID, client secret, and operator Reddit username are configured. Without those prerequisites it is omitted from searches; no manual engine enable/disable setting exists. It uses Reddit's authenticated API only and does not fall back to anonymous public endpoints. Yahoo is included as a supported search provider.

#### Specialized Engines
| Engine | Category | Notes |
|--------|----------|-------|
| Wikipedia | web, instant | Instant answers |
| YouTube | videos | Video search |
| PeerTube | videos | Public search of PeerTube.TV videos and same-origin MP4/WebM preview clips for videos hosted on that instance; no account or API key required |
| Reddit | social | OAuth API; requires an app client ID, client secret, and operator Reddit username. Unavailable until configured; availability is automatic and subject to Reddit API terms. |
| StackOverflow | it | Programming Q&A |
| GitHub | it | Code/repositories |
| Hacker News | it, news | Tech news |
| arXiv | science | Academic papers |
| PubMed | science | Medical research |
| OpenStreetMap | maps | Open map data |

**Not implemented**: Wolfram Alpha (page is JS-rendered with no open API without a key) and Qwant (public API is hard-blocked by DataDome anti-bot, 403 CAPTCHA on every request) — both removed entirely rather than kept as dead/stub code.

#### Instant Answer Data
| Type | Source | Update Frequency |
|------|--------|------------------|
| Weather | Open-Meteo | 15 minutes |
| Currency | Frankfurter | 30 minutes |
| Dictionary | Free Dictionary API | On demand |
| Translation | Lingva Translate | On demand |
| IP Geolocation | sapics/ip-location-db | Weekly |
| US ZIP Code Lookup | Open-Meteo geocoding | On demand |
| Timezone | Built-in | Static |
| Calculator | Built-in | Static |

#### Direct ASN Answers
`asn:` uses RIPEstat Data API endpoints for AS overview, announced prefixes, neighbors, neighbor history, and registry Whois records. It shows distinct announced IPv4/IPv6 address counts (overlapping prefixes are not double-counted), observed upstream/downstream path positions, registration country when supplied, looking-glass links, and observed neighbor history. RIPE RIS observations can be delayed or incomplete and do not establish business relationships. If optional endpoints fail, their section is omitted; failure of the core AS overview returns a direct-answer error. See the [RIPEstat Data API documentation](https://stat.ripe.net/docs/data-api/ripestat-data-api). Commercial use may require contacting RIPE NCC.
