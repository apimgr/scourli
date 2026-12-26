# Search syntax

Scourli uses direct upstream search engines and combines their results. Search operators are normalized before a query is sent to each engine.

Each provider is asked for up to its configured `max_results` value (100 by
default) where its upstream interface supports that request size; providers
with fixed native pages return what that page supplies. Supported provider
offsets are used for later pages. The visitor's **Results per page** preference
controls how many aggregated results are displayed at once; it does not reduce
provider fetch size. Actual totals vary with provider availability, filtering,
upstream limits, and URL deduplication.

## Bang shortcuts

Use `!shortcut terms` to redirect a search to a built-in engine or site. In Preferences → Search tools, custom bangs are stored in this browser and use a URL template containing `{query}`. The autocomplete suggests matching custom bangs; submitting one replaces `{query}` with the URL-encoded search terms. Custom targets must be HTTP or HTTPS URLs without embedded credentials. The Search tools page also lets you filter the built-in bang list and copy the OpenSearch URL. Custom CSS is edited on the main Preferences page, stored in the `search_pref_custom_css` cookie, limited to 64 characters, rendered by the server, and included in preference sync. Other browser customizations remain local and are not included in preference sync URLs or codes.

Built-in bangs associated with a search engine are available only while that provider's required credentials are configured and its health monitor permits searches. Operators cannot manually enable or disable registered engines. An unavailable or cooling-down local engine makes its bang unavailable in search parsing, autocomplete, the available-bangs API, and bang tools; the health monitor restores it after successful checks. Availability is based only on this server's provider prerequisites and health state; remote destinations are not probed.

Results link directly to absolute HTTP(S) destinations. Relative destinations and obsolete local `/go/v1/` redirect wrappers are omitted. Each result's native **Show more** disclosure works without JavaScript and exposes the full destination plus available source count, author, domain, category, language, publication date, and media details.

## Image results

Image thumbnails and full-size previews load through the signed same-origin
image proxy by default. Selecting a thumbnail opens a preview panel with image
dimensions when available, a link to the source page, and a download action.
The REST and GraphQL search APIs expose the available image URL, dimensions,
format, and file size; unknown metadata is omitted. The proxy rejects private
destinations, redirects, unsupported media, and images above its configured
byte limit or built-in dimension limits.

## Boolean operators

`AND`, `OR`, and `NOT` are case-insensitive. Adjacent terms mean `AND`; `NOT` binds most tightly, followed by `AND`, then `OR`. Parentheses group expressions, and quoted phrases stay together as one search term.

```text
golang AND concurrency
golang OR rust AND concurrency
(privacy OR security) AND "search engine"
golang AND NOT java
NOT (malware OR phishing)
```

Malformed expressions, such as a trailing `AND` or an unmatched parenthesis, are rejected before any search engine is called.

## Suggestions

Search autocomplete offers local bang shortcuts and direct-answer prefixes, plus Instant Answer prefixes, before DuckDuckGo query suggestions. Type `#` to show Instant Answer examples and search shortcuts; selecting one leaves the query editable. The leading `#` is optional for Instant Answers and is removed by the server before matching. The examples are server-rendered in a native datalist, so search and its completions work without JavaScript. Instant answers appear with every search category. Related-search combines DuckDuckGo and Google suggestions with local query variations. Successful provider responses are cached for one hour, with bounded response sizes and cache entry counts; provider redirects and failed responses are ignored. Queries sent to suggestion providers are visible to those providers.

Type `#alt {software}` to search the configured providers for alternatives, for example `#alt mailman`. The server rewrites this shortcut as an alternatives query before sending it to the providers. Results depend on provider coverage and are not guaranteed to include every replacement.

## Instant answers

Weather answers show current conditions and a five-day outlook from Open-Meteo. They accept US ZIP and ZIP+4 locations, resolved at the five-digit ZIP level. The explicit `zip 90210` instant answer returns an exact matching US location from Open-Meteo geocoding. In Preferences, the weather widget can follow the global units preference or use a metric/imperial override; that choice is included in preference sync. Currency answers use Frankfurter daily exchange rates, calculate conversions locally, and show a seven-day rate chart; currency amounts are not sent to the provider.

Video results keep their proxied static thumbnails when no same-origin WebM/MP4 preview clip is available. Eligible clips load on hover or touch and can be disabled in Preferences. Third-party embeds are not used for previews.

Search pages display durations and file sizes with full translated unit names,
and use locale-specific digit grouping for counts. API responses keep duration
in seconds, size in bytes, and counts as numeric values.

URL safety answers report related domains only when a one-edit lookalike is present in a configured local domain blacklist. Reputation providers that cannot verify a result remain Unknown.

## Direct answers

Use a `type:term` prefix to open a full-page answer. The supported prefixes are
`asn:`, `ascii:`, `beautify:`, `cache:`, `case:`, `cert:`, `cheat:`, `chmod:`,
`country:`, `cron:`, `cve:`, `dict:`, `diff:`, `directory:`, `dns:`, `emoji:`,
`escape:`, `expand:`, `feed:`, `headers:`, `html:`, `http:`, `json:`, `jwt:`,
`license:`, `lorem:`, `man:`, `mime:`, `pkg:`, `port:`, `qr:`, `regex:`,
`resolve:`, `rfc:`, `robots:`, `rules:`, `safe:`, `sitemap:`, `slang:`,
`subnet:`, `tech:`, `thesaurus:`, `timestamp:`, `tldr:`, `unicode:`,
`useragent:`, `whois:`, `wiki:`, and `word:`. Each opens a dedicated result
page; enter the value after the colon. A space after the colon is optional.
For example, `dns:example.com` looks up DNS records and `ascii:hello` renders
an ASCII representation. Data-source details and individual result behavior
are shown on the relevant result pages.

`word:` includes a text input for live character, word, sentence, paragraph,
line, frequency, timing, and unique-word percentage statistics.

`wiki:` provides the article summary, a contents list, expandable text-only sections, infobox fields when present, related articles, and a language selector. Parsed Wikimedia markup is converted to escaped text before it reaches the page; if article details are unavailable, the summary remains available.

`cache:` checks the Wayback Machine, Common Crawl, and Archive.today, shows available capture dates, and provides sanitized archived and live previews side by side when both are available. The original page URL is sent to each archive queried by the server. Archive.today dates come from its Memento timeline and open at Archive.today. Wayback captures include view and download links; Common Crawl captures include a bounded preview and attachment download. Previews are bounded, and live fetches reject private destinations and unsafe redirects. `safe:` checks only the domain root and combines local reputation data with domain age, TLS certificate and crt.sh certificate-transparency checks, plus configured Google Safe Browsing and PhishTank checks. Optional Google Safe Browsing and PhishTank credentials are configured under `search.safe` in `secrets.yml`; they are not read from environment variables. When configured, each provider receives the checked domain root and its API key (Google places its key in the request URL; PhishTank sends it in the request body). Every configured reputation provider must return clean for a Safe rating; missing keys, unavailable providers, and inconclusive results remain Unknown. See `/server/privacy` for provider disclosures.

`asn:` reads current registration and observed routing data from the RIPEstat Data API. Results include announced prefixes and unique address counts, observed upstream/downstream positions, registry country when available, neighbor history, and looking-glass links. RIS observations can be delayed or incomplete; path positions do not prove commercial relationships. Optional routing sections are omitted when their data source is unavailable. See the [RIPEstat Data API documentation](https://stat.ripe.net/docs/data-api/ripestat-data-api).

`dict:` renders English definitions, pronunciation, and etymology metadata from the [Free Dictionary API](https://dictionaryapi.dev/). It also shows an optional Datamuse estimate based on Google Books Ngrams. Frequency is shown as estimated occurrences per million words. Audio is fetched through `/direct/audio` from the supported HTTPS pronunciation providers, without following redirects; the proxy accepts only audio media types and bounded response sizes. See the [Datamuse API](https://www.datamuse.com/api/) documentation for frequency data.

`thesaurus:` combines Datamuse synonym, antonym, and related-word results with optional Free Dictionary senses and examples. [ABC Thesaurus](https://abcthesaurus.com/data/) adds sense-level formal/informal register labels and a sourced −2 to +2 intensity scale. Result pages attribute this metadata to ABC Thesaurus and link its CC BY-SA 4.0 license. Provider failures leave other available thesaurus content visible.

`pkg:` looks up package metadata in npm, PyPI, Go modules, crates.io, or RubyGems. It selects a registry from an explicit prefix (`npm/`, `pip/`, `pypi/`, `go/`, `crate/`, `crates/`, `gem/`, or `rubygems/`), treats an unprefixed name containing `/` as a Go module path, and defaults other unprefixed names to npm. Package details and download/popularity figures come from the selected registry and can be unavailable independently.

`man:` and `cheat:` retrieve command references from man.cx and cheat.sh. `rfc:` retrieves RFC metadata from the IETF Datatracker and links to the RFC Editor's published document. `slang:` looks up Urban Dictionary definitions. Each answer is omitted when its provider is unavailable; these providers do not block the main search page.

The beautifier accepts indentation options before the source, for example `beautify:js --indent=4 function run(){return 1}` or `beautify:json --minify {"ok": true}`. Minification is supported for JavaScript, TypeScript, CSS, HTML, XML, JSON, and PHP; languages without a parser-backed minifier report that the option is unavailable.

### Open directory search

Use `directory:` to find public directory listings. Optional filters are `type:`, `min-size:`, `after:`, `before:`, and `site:`.

```text
directory:ubuntu iso
directory:programming books type:documents min-size:10M
directory:linux textbook after:2024-01-01 before:2024-12-31 site:edu
```

Each result shows its server header and the count of file links found in the bounded listing response. The default preview shows up to 20 files. **Scan directory** expands one result to at most 500 files. The server validates public addresses and redirect destinations before fetching a listing.

## QR codes

Use `qr:https://example.com` to generate a QR code. The options form supports size, error correction, colors, and PNG/JPEG logo uploads. For URL payloads, **Shorten with this server** creates a random local `/s/{code}` link; no third-party shortener is contacted. Destinations are encrypted at rest with the server encryption key. The short link redirects only to an absolute HTTP or HTTPS URL without credentials.

## Local search history

Recent searches are kept in this browser's `localStorage`; Scourli does not send the history list to the server. The homepage shows recent queries as links. Disable **Save search history** in Preferences to stop recording and clear the stored list, or use **Clear history** to remove it at any time. Search history is local browser data and is not included in preference exports or cross-device preference URLs.

Preferences also let you choose small, medium, or large text; compact, comfortable, or spacious result spacing; and a custom accent color. These appearance choices are stored in browser cookies, rendered by the server, and included in portable preference links.

## Export search results

Add `format=html`, `format=json`, `format=rss`, or `format=csv` to a `/search` URL to choose the response format. For example, `/search?q=privacy&format=rss` returns an RSS feed for that query, and `/search?q=privacy&format=csv` returns CSV data.
