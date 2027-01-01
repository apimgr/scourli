# Scourli

[![CI](https://github.com/apimgr/scourli/actions/workflows/ci.yml/badge.svg)](https://github.com/apimgr/scourli/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/apimgr/scourli)](https://github.com/apimgr/scourli/releases)
[![License](https://img.shields.io/github/license/apimgr/scourli)](LICENSE.md)
[![Docs](https://img.shields.io/badge/docs-online-blue)](https://apimgr.github.io/scourli/)

## About

Scourli is a privacy-respecting metasearch engine that aggregates results from multiple search engines without tracking you. Built in Go for enhanced performance, security, and ease of deployment.

Single self-contained binary. Runs with zero configuration on first start. No admin web UI — settings live in `server.yml` or ordered `server.d/` drop-ins, and credentials live in `secrets.yml`.

## Official Site

**https://scour.li**

## Features

- Privacy First: No third-party analytics by default, consent-aware preferences, data control on your own machine
- Tor Support: Full Tor integration with SOCKS5, circuit rotation, and .onion service
- Portable Preferences: Save supported theme, language, search preferences, and custom CSS locally, then export/import them with a sync URL or code
- Search Engine Preferences: Select which available engines to use for each search category
- Server-rendered Preferences: Manage guest settings, including custom CSS, in one form; use separate tools for bangs, filters, and OpenSearch
- Search Alerts: Accountless alerts that activate at creation, with private RSS and webhook delivery
- Embeddable Search Bar: Native HTML form snippet that works without JavaScript or third-party embeds ([integration guide](docs/integrations.md#search-bar-widget))
- Browser Search: OpenSearch description and a copyable, customizable browser search URL
- Fast and Efficient: Written in Go with concurrent engine queries
- Multiple Engines: Aggregate results from Google, Bing, DuckDuckGo, and more
- Instant Answers: Calculator, unit/currency converter, weather, dictionary, and more
- Bang Shortcuts: Quick redirects like `!g`, `!w`, `!gh` for fast searching
- Keyboard Navigation: Vim-style shortcuts for power users (j/k, /, Enter)
- Mobile Friendly: Responsive design that works on all devices
- Installable PWA: Add Scourli to your home screen; the service worker stores the current language's offline message and can show it when a page is unavailable
- Dark, Light, and Auto Themes: Choose the theme, font size, results density, and accent color in Preferences
- Custom CSS: Save a server-rendered stylesheet override in a browser cookie, included in preference sync, limited to 64 characters
- File-only Configuration: Hot-reloaded `server.yml` and `server.d/` drop-ins, with credentials isolated in `secrets.yml`
- Multi-Category Search: Web, images, videos, news, maps, files, music, science, IT, and social
- Built-in SSL: Let's Encrypt integration for automatic HTTPS
- Monitoring: Prometheus metrics and health endpoints
- Server Updates: Operators can select stable, beta, or devel channels; scheduled automatic installation is opt-in
- Container Ready: Docker and Docker Compose support
- GeoIP: Country detection and blocking capabilities
- Email Notifications: SMTP-verified alerts for important events, including administrator-only maintenance and recovery notices

### Search Syntax

Boolean search terms are case-insensitive. Adjacent terms mean AND, `NOT` excludes a term or phrase, and `AND` binds more tightly than `OR`. Use parentheses to group expressions and quotes for exact phrases:

```text
golang AND NOT java
(privacy OR security) AND "search engine"
```

Direct answers start with a prefix. For example, `directory:linux iso type:documents min-size:10M after:2024-01-01 site:edu` searches for open directory listings and filters their file previews. Each discovered listing shows its server and estimated file count; **Scan directory** loads up to 500 entries from that listing. Package answers (`pkg:chi`, `pkg:npm/lodash`) show weekly downloads when available, or a clearly labeled provider-supported popularity measure.

The `rules:` answer identifies its bundled owner-declared original records as project content on the About page.

Use `#alt <term>` to search configured providers for software alternatives, for example `#alt mailman`.

The `word:` answer reports text statistics, including unique-word percentage,
and updates them live as the text changes.

## Production

Run these deployment commands on the host yourself — not by AI. Machine-level
installation, service, and Docker commands belong on the deployment machine.

### Binary

```bash
# Download the latest Linux AMD64 release
curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-linux-amd64
chmod +x scourli-linux-amd64
sudo install -m 0755 scourli-linux-amd64 /usr/local/bin/scourli

# Start the server (auto-selects and saves a port in 64000-64999)
scourli

# Specify port
scourli --port 64080
```

### Docker

```bash
# Run from a deployment directory outside the source checkout
mkdir -p "$HOME/scourli-deployment" && cd "$HOME/scourli-deployment"
docker run -d \
  --name scourli \
  -p 172.17.0.1:64580:80 \
  -v scourli-config:/config \
  -v scourli-data:/data \
  ghcr.io/apimgr/scourli:latest
```

### Docker Compose

```bash
git clone https://github.com/apimgr/scourli.git
mkdir -p "$HOME/scourli-deployment"
cp scourli/docker/docker-compose.yml "$HOME/scourli-deployment/docker-compose.yml"
cd "$HOME/scourli-deployment"
docker compose up -d
```

### Install as System Service

```bash
# Install and start the service
sudo scourli --service --install

# Uninstall (prompts before deleting all config, data, cache, logs, and backups)
sudo scourli --service --uninstall
```

### Multi-Platform Downloads

| Platform | Download |
|----------|----------|
| Linux amd64 | `scourli-linux-amd64` |
| Linux arm64 | `scourli-linux-arm64` |
| macOS amd64 | `scourli-darwin-amd64` |
| macOS arm64 | `scourli-darwin-arm64` |
| Windows amd64 | `scourli-windows-amd64.exe` |
| Windows arm64 | `scourli-windows-arm64.exe` |
| FreeBSD amd64 | `scourli-freebsd-amd64` |
| FreeBSD arm64 | `scourli-freebsd-arm64` |

All binaries at: https://github.com/apimgr/scourli/releases/latest

## Client

A companion CLI/TUI client (`scourli-cli`) is available for interacting with the Scourli API from the terminal.
The client can check for a compatible update from its configured server with
`scourli-cli --update check` and install a checksum-verified update with
`scourli-cli --update yes`.

### Install

Download the release binary matching your operating system and architecture:

| Platform | Binary |
|----------|--------|
| Linux amd64 | `scourli-cli-linux-amd64` |
| Linux arm64 | `scourli-cli-linux-arm64` |
| macOS amd64 | `scourli-cli-darwin-amd64` |
| macOS arm64 | `scourli-cli-darwin-arm64` |
| Windows amd64 | `scourli-cli-windows-amd64.exe` |
| Windows arm64 | `scourli-cli-windows-arm64.exe` |
| FreeBSD amd64 | `scourli-cli-freebsd-amd64` |
| FreeBSD arm64 | `scourli-cli-freebsd-arm64` |

All client binaries are available from [the latest release](https://github.com/apimgr/scourli/releases/latest).
On macOS, remove the quarantine attribute after installing with
`xattr -d com.apple.quarantine /usr/local/bin/scourli-cli`.

```bash
# Example: install on Linux amd64
curl -q -LSsfO https://github.com/apimgr/scourli/releases/latest/download/scourli-cli-linux-amd64
chmod +x scourli-cli-linux-amd64
sudo mv scourli-cli-linux-amd64 /usr/local/bin/scourli-cli
```

### Configure

```bash
# Connect to a server URL supplied by the operator
scourli-cli --server https://YOUR_SERVER --token YOUR_API_TOKEN search golang

# Or via environment variables
export SCOURLI_SERVER_PRIMARY="https://YOUR_SERVER"
export SCOURLI_TOKEN="your-api-token"
# Or use the same host and port as the server container
export DOMAIN="YOUR_SERVER"
export PORT="80"
export TOKEN="your-api-token"
```

The CLI checks server candidates in this order: `--server`,
`SCOURLI_SERVER_PRIMARY`, `DOMAIN` with optional `PORT`, `server.primary` in
`cli.yml`, then the embedded official-site URL. It accepts a candidate only
when `GET /api/autodiscover` identifies the Scourli project. `SCOURLI_TOKEN`
takes precedence over `TOKEN`; neither environment value is saved. An explicit
`--token` is saved only after the server confirms it at
`/api/{api_version}/server/auth/check`; an existing token is replaced only after it gets
`401`. An invalid explicit address reports an error. Invalid configured
defaults are skipped; if no candidate identifies a Scourli server, the CLI
starts its setup wizard. Autodiscovery is performed without an API token, and
only a verified address may be saved as `server.primary`.

### Usage

```bash
# Search from command line
scourli-cli search "golang tutorials"

# Search with category
scourli-cli search --category images "cute cats"

# Interactive TUI mode
scourli-cli

# Show help
scourli-cli --help
```

### GUI accessibility

The native GUI supports keyboard navigation and exposes internal accessibility
labels, but the current toolkit does not bridge its accessibility tree to
native screen readers. Use the plain CLI commands as the screen-reader path;
the full-screen TUI is not required to support screen readers.

## Configuration

On first run, Scourli creates a minimal `server.yml` and stores credentials in
`secrets.yml`. The final startup banner shows the operator token once when this start generated it, including in container stdout. Any
non-secret setting may be stored in `server.yml` or an ordered `server.d/`
drop-in. The server does not split files or move ordinary settings between
them. Secret values written in another configuration file are moved to
`secrets.yml` on startup, as described in the configuration guide.

### Existing installation reset

The project is running without configuration or database migrations. On the
first server start, an installation with application state whose node or
database record is missing or older than `202612311937` is reset and must be
configured again. The reset drops the application's database
tables and removes other files from the configuration, data, database, cache,
log, and backup directories. This includes saved settings, drop-ins, backups,
and local database mirror state. Configured data, database, cache, log, or
backup paths outside the app-owned directory tree are left untouched and
listed in one warning. The reset does not make a backup to restore later.

The reset keeps database connection settings, `{config_dir}/ssl/`, Tor and I2P
state directories, and the audit log, its anchor, and `{log_dir}/audit/` when
present. Back up anything you need outside those directories before starting
an older installation with this version.

Optional URL reputation providers for `safe:` direct answers are configured
under `search.safe` in `secrets.yml`: `google_safe_browsing_api_key` and
`phishtank_api_key`. These credentials are not read from environment
variables.

**Config file locations:**

| OS | Path |
|----|------|
| Linux (root) | `/etc/apimgr/scourli/server.yml` |
| Linux (user) | `~/.config/apimgr/scourli/server.yml` |
| macOS | `~/Library/Application Support/apimgr/scourli/server.yml` |
| Windows (administrator) | `%ProgramData%\apimgr\scourli\config\server.yml` |
| Windows (user) | `%AppData%\apimgr\scourli\server.yml` |
| BSD | `/usr/local/etc/apimgr/scourli/server.yml` |

### Basic Configuration

```yaml
server:
  # Random port in 64000-64999 on first run, saved to config
  port: 64080

  # Listen address: [::] (all interfaces) or 127.0.0.1 (localhost only)
  address: "[::]"

  # Application mode: production, development, or debug
  mode: production

```

Search engines and other application settings may be stored in `server.yml` or
any `server.d/` drop-in. Credentials belong in `secrets.yml`. The server moves
supported secret keys found elsewhere into that file on startup.

### Environment Variables

```bash
MODE=production
DEBUG=false
PORT=64080
LISTEN="0.0.0.0"
DOMAIN="scour.li"
TZ="America/New_York"
CONFIG_DIR="/etc/apimgr/scourli"
DATA_DIR="/var/lib/apimgr/scourli"
LOG_DIR="/var/log/apimgr/scourli"
DATABASE_DIR="/var/lib/apimgr/scourli/db"
BACKUP_DIR="/var/backups/apimgr/scourli"
CACHE_DIR="/var/cache/apimgr/scourli"
PID_FILE="/var/run/apimgr/scourli/scourli.pid"
```

The values above are read at every startup; matching CLI flags take precedence.
`SMTP_*`, `I2P_ENABLED`, `DB_TYPE`, `DB_HOST`, `DB_TOKEN`, `DATABASE_URL`,
`CACHE_URL`,
`APPLICATION_NAME`, and `APPLICATION_TAGLINE` are read only on the first run
to seed files. Their values are ignored on subsequent starts.

### Operator Access

There is **no admin web UI**. Configuration is file-driven: changes to
`server.yml`, `server.d/`, and `secrets.yml` are hot-reloaded automatically via a
file watcher (no signal required). The operator bearer token is stored at
`server.operator_token` in `secrets.yml`; generated metrics tokens are under
`server.metric.auth.tokens` in the same file.
The operator token uses the `adm_` prefix, metrics tokens use `mtr_`, and new
owner tokens use `own_`; previously issued `tok_` owner tokens remain valid.
Scheduled task settings under `scheduler.{task}` in
a configuration file support per-task
`enabled`, `schedule`, `retry_on_fail`, `retry_delay`, and `timeout` values.

```bash
# Preview and validate all email templates without sending
scourli --maintenance email test --dry-run

# Send a test email (defaults to server.notifications.email.reply_to)
scourli --maintenance email test [--to ADDRESS]

# Inspect or operate scheduled tasks
scourli --maintenance scheduler list
scourli --maintenance scheduler show backup_daily
scourli --maintenance scheduler run backup_daily
scourli --maintenance scheduler enable backup_hourly
scourli --maintenance scheduler disable backup_hourly
scourli --maintenance scheduler history backup_daily
```

Scheduler maintenance uses the local configuration and shared scheduler
database. `run` executes the task in the maintenance process with the same task
lock and history as the server. Enabling or disabling a skippable task updates
its `enabled` setting in the file that supplies it; the running server applies
the change on its next configuration reload.

```bash
scourli --maintenance secret rotate installation_secret
scourli --maintenance secret rotate encryption_key
```

Encryption-key rotation re-encrypts owner and linked API token copies,
AES-encrypted security reports and contacts, QR short-link destinations, and
DNS provider credentials. The previous key is stored wrapped in the database
for a 30-day grace period; interrupted re-encryption resumes at server startup.

## API

The REST API is versioned under `/api/{api_version}/`; replace `{api_version}` with `data.api.current_version` from `GET /api/autodiscover`. The homepage returns the same localized data as `GET /api/{api_version}/homepage` when requested with `Accept: application/json`. `POST /alerts` accepts the matching API request and returns its JSON envelope when requested with `Accept: application/json`. The alert creation form returns its normalized defaults from `GET /api/{api_version}/alerts/new`, and the result page consumes its encrypted one-use cookie through `GET /api/{api_version}/alerts/created`. The alert management page returns the same alert JSON as `GET /api/{api_version}/alerts/{token}` when requested with `Accept: application/json`. The server also provides a GraphQL API and JSON representations of informational pages; see the [API reference](docs/api.md) for the documented endpoints.

### Search

```bash
# Search
curl -q -LSsf "https://YOUR_SERVER/api/{api_version}/search?q=golang&category=general"

# Autocomplete
curl -q -LSsf "https://YOUR_SERVER/api/{api_version}/autocomplete?q=gol"

# List engines
curl -q -LSsf "https://YOUR_SERVER/api/{api_version}/engines"
```

### Alerts

```bash
# Create an alert (accountless)
curl -q -LSsf -X POST "https://YOUR_SERVER/api/{api_version}/alerts" \
  -H "Content-Type: application/json" \
  -d '{
    "query": "golang release notes",
    "category": "news",
    "email": "alerts@example.com",
    "frequency": "daily",
    "deliver_rss": true
  }'

# Manage alert with returned token
curl -q -LSsf "https://YOUR_SERVER/api/{api_version}/alerts/MANAGE_TOKEN"

# Read the private feed with its RSS token
scourli-cli alerts rss RSS_TOKEN
```

### Health and Status

```bash
# Public health (no auth)
curl -q -LSsf https://YOUR_SERVER/server/healthz

# List available search engines (public)
curl -q -LSsf https://YOUR_SERVER/api/{api_version}/engines
```

### API Documentation

Interactive API docs at: `/server/docs/swagger`

GraphQL playground at: `/server/docs/graphql`

## Other

### Supported Search Engines

Web: Google, Bing, DuckDuckGo, Yahoo, Brave Search, Wikipedia

Video: YouTube, PeerTube

News and Social: Reddit (available automatically after its OAuth credentials are configured;
see [Reddit setup](docs/configuration.md#reddit-search))

Code: GitHub, Stack Overflow

### Instant Answers

Zero-click answers displayed above search results:

| Widget | Example |
|--------|---------|
| Calculator | `2 + 2`, `sqrt(144)` |
| Unit Converter | `5 miles in km`, `100F to C` |
| Currency | `100 usd to eur` |
| Weather | `weather tokyo`, `weather 10001` |
| Dictionary | `define ubiquitous` |
| IP Lookup | `my ip`, `8.8.8.8`, `ip 2001:4860:4860::8888` |
| US ZIP Code Lookup | `zip 90210`, `zip code 94105-1234` |
| QR Code | `qr https://example.com` |
| UUID | `uuid` |
| Hash | `sha256 hello` |

Type `#` in any search category to show native completions for all instant-answer widgets. The leading marker is optional, and answers also work without JavaScript.

Dictionary definitions, pronunciation, and etymology metadata come from the [Free Dictionary API](https://dictionaryapi.dev/). Word frequency estimates come from the [Datamuse API](https://www.datamuse.com/api/) using Google Books Ngrams (occurrences per million words). Thesaurus answers combine Datamuse synonym, antonym, and related-word results with optional Free Dictionary senses and examples plus [ABC Thesaurus](https://abcthesaurus.com/data/) sense-level register and intensity metadata. ABC Thesaurus data is attributed on result pages and licensed under CC BY-SA 4.0. Each provider can fail independently; available results remain visible. Successful thesaurus responses are cached for up to 24 hours. Datamuse states that API keys will be required starting February 1, 2027; its public documentation does not yet specify the request authentication format.

### Bang Shortcuts

Quick redirects with `!` prefix: `!g` Google, `!w` Wikipedia, `!gh` GitHub, `!yt` YouTube, `!r` Reddit, `!so` Stack Overflow, `!npm` NPM, `!ddg` DuckDuckGo, and 170+ more.

### Keyboard Navigation

| Key | Action |
|-----|--------|
| `/` | Focus search box |
| `j` / `k` | Navigate results down/up |
| `Enter` | Open selected result |
| `h` / `l` | Previous/next page |
| `t` | Toggle theme |
| `?` | Show shortcuts help |

### Tor Integration

When the Tor binary is available, Scourli starts and manages its own isolated Tor
process for the hidden service; it does not use a system Tor daemon. The binary
is discovered from `server.tor.binary` or `PATH`. Configuration in the merged
server config (in `server.yml` or any `server.d/` drop-in):

When outbound SOCKS5 is enabled, its listener binds only to `127.0.0.1` and
rejects non-loopback clients. Incoming visitors cannot use it to relay requests
or choose outbound destinations.

```yaml
server:
  tor:
    # Empty means discover the Tor binary on PATH
    binary: ""

    # Publish the .onion address in /api/autodiscover only when explicitly enabled
    expose: false

    # Route outgoing engine requests through Tor
    use_network: false

    # Hidden service virtual port
    virtual_port: 80
```

Manage Tor through the server's loopback control channel with
`scourli --maintenance tor status|validate|restart|regenerate`, or use
`scourli --maintenance tor vanity start|stop|apply` for vanity addresses.
Import a key directory with `scourli --maintenance tor import-keys <path>`.

### I2P Integration

The I2P eepsite is enabled by default in application containers and disabled
by default on machines, virtual machines, and system containers. On first run
only, `I2P_ENABLED=true|false` seeds `server.i2p.enabled`; later changes to
the environment variable are ignored. Set `server.i2p.enabled` in `server.yml`
or set `server.i2p.enabled` in `server.yml` to override the default.
Its `.b32.i2p` address is omitted from `/api/autodiscover` unless
`server.i2p.expose: true` is set in `server.yml`.

When `i2pd` is available, the server starts a private instance with only its
loopback SAM bridge enabled. The server owns the SAM session and stream-forward
connections; it never adds an i2pd server tunnel. The destination key is stored
under the data directory and reused across restarts.

```yaml
server:
  i2p:
    enabled: false
    expose: false
```

### Privacy

- No third-party tracking by default
- No ads; clean result links with tracking params stripped
- Preferences stored in client-side cookies; supported theme, language, and search settings transfer through `/server/preferences/sync/import` links or codes
- Optional image proxy
- Full Tor support with per-engine routing and stream isolation

### Monitoring

Metrics endpoints require a per-service bearer token generated at startup and
stored in `secrets.yml` under `server.metric.auth.tokens`. Read the Prometheus
token from that file and supply it in the `Authorization` header; do not expose
metrics endpoints to the public internet.

```bash
# Prometheus metrics (use the token from secrets.yml)
curl -q -LSsf -H "Authorization: Bearer $PROMETHEUS_TOKEN" https://YOUR_SERVER/metrics

# Health check
curl -q -LSsf https://YOUR_SERVER/server/healthz
```

### Security Headers

HSTS, CSP, X-Frame-Options (`SAMEORIGIN` by default), X-Content-Type-Options, rate limiting (120 read, 10 write, and 120 health requests per 60-second window, with a global burst of 240), CSRF protection, and input validation on all endpoints.

### Internationalization

Language resolved from: `?lang=` query param → `lang` cookie → `Accept-Language` header → English.

All 15 embedded locales are enabled by default: English, German, French, Spanish, Italian, Portuguese, Dutch, Polish, Russian, Japanese, Chinese, Arabic, Persian, Hebrew, and Urdu.

| Code | Language | Native name | Direction | CLDR plural categories |
|------|----------|-------------|-----------|------------------------|
| `en` | English | English | LTR | one, other |
| `de` | German | Deutsch | LTR | one, other |
| `fr` | French | Français | LTR | one, other |
| `es` | Spanish | Español | LTR | one, other |
| `it` | Italian | Italiano | LTR | one, many, other |
| `pt` | Portuguese | Português | LTR | one, many, other |
| `nl` | Dutch | Nederlands | LTR | one, other |
| `pl` | Polish | Polski | LTR | one, few, many, other |
| `ru` | Russian | Русский | LTR | one, few, many, other |
| `ja` | Japanese | 日本語 | LTR | other |
| `zh` | Chinese | 中文 | LTR | other |
| `ar` | Arabic | العربية | RTL | zero, one, two, few, many, other |
| `fa` | Persian | فارسی | RTL | one, other |
| `he` | Hebrew | עברית | RTL | one, two, other |
| `ur` | Urdu | اردو | RTL | one, other |

See the [translation guide](docs/translating.md) to contribute or review a locale.

## Development

Development instructions are for contributors only.

### Prerequisites

- Docker (for builds and tests — Go is NOT installed on the local machine)
- Make
- Git

### Build

```bash
# Clone
git clone https://github.com/apimgr/scourli.git
cd scourli

# Debug builds for the host and all 8 release platforms
make build

# Production artifacts for all platforms, source archive, and checksums (local only)
make release

# Run tests and verify module/API snapshots without rewriting source (Docker)
make test

# Build and load a host-platform Docker image locally
make docker
```

The production and development images both include `bash`, `curl`, `tor`,
`i2pd`, `tini`, `tzdata`, and CA certificates. `make docker` and each CI image
pipeline run `tests/docker-image-check.sh`, which verifies required commands
and health-port publication, then probes `/api/{api_version}/server/healthz` for JSON from
inside the running container using temporary runtime mounts. A remaining
`starting` or `unavailable` status
is skipped only when an outbound connectivity probe also fails; with network
access it fails. `REQUIRE_OVERLAY=1` makes a healthy Tor status mandatory even
without network access. The development image sets
`MODE=development`; the production image uses the binary's production default.
CI workflows are maintained for GitHub Actions, GitLab CI, Gitea Actions,
Forgejo Actions, and Jenkins.

For local builds, `site.txt` sets the embedded official site URL when present;
otherwise `OFFICIAL_SITE` may be set explicitly. The CLI checks the embedded
URL with `GET /api/autodiscover` before use and also accepts the server's
`DOMAIN` and `PORT` variables. `make docker` loads a host-platform image into
the local image store and never publishes it; `REGISTRY`
selects the local image tag prefix. CI/CD publishes multi-platform images.

### Project Structure

```
src/           # Go source code
  ├── client/  # CLI/TUI client (scourli-cli)
  ├── config/  # Configuration
  ├── server/  # HTTP server + handlers
  ├── search/  # Search engine aggregator
  ├── database/# Database layer
  └── ...
docker/        # Docker configuration
  ├── Dockerfile        # Production image
  └── Dockerfile.dev    # Development image
docs/          # MkDocs documentation
tests/         # Integration tests
$PROJECT_TMP_DIR/go/bin/ # Local build output (outside the checkout)
```

### Adding a Search Engine

1. Create `src/search/engine/myengine.go`
2. Implement the `Engine` interface
3. Register in `src/search/engine/registry.go`
4. Add configuration key to `server.yml` defaults
5. Write unit tests

### Debug Mode

```bash
# Enable root debug endpoints (/debug/pprof, /debug/config, /debug/routes, etc.)
scourli --debug

# Or via environment
DEBUG=true scourli
```

Every `/debug/*` request also requires the operator Bearer token configured as
`server.operator_token`. `/debug/error500` renders the standard localized server error
page for UI verification. Debug routes are root diagnostics and are not part
of the versioned REST API.

## Disclaimer

This software is provided "as is" without warranty of any kind. Use at your own risk.

- **No Warranty**: The authors are not responsible for any damages, data loss, or issues arising from use of this software
- **Not Professional Advice**: This software does not constitute legal, financial, medical, or other professional advice
- **Third-Party Services**: If this software connects to external APIs or services, their terms of service apply separately
- **Security**: While we strive to follow security best practices, no software is guaranteed to be free of vulnerabilities
- **Production Use**: Evaluate thoroughly before deploying in production environments

By using this software, you acknowledge that you have read and understood this disclaimer.

## License

Source code is licensed under MIT. Built binaries and images are licensed under GPL-3.0-or-later. See [LICENSE.md](LICENSE.md) for details.
