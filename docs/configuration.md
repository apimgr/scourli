# Configuration

Search merges configuration from `server.yml`, optional ordered `server.d/`
drop-ins, and `secrets.yml`. Any non-secret setting may be placed in
`server.yml` or a drop-in; credentials belong in `secrets.yml`. Only the
environment variables documented below are read. Every-start environment
values override files, and command-line flags override both. Init-only
environment variables seed configuration on first run and are ignored later.
Run `search --maintenance config show` to print the merged values with the
source layer shown above each setting. Secret values and credential-bearing
connection URLs are masked.

## Configuration File

Default location:
- Linux (root): `/etc/apimgr/search/server.yml`
- Linux (user): `~/.config/apimgr/search/server.yml`
- macOS (root): `/Library/Application Support/apimgr/search/server.yml`
- macOS (user): `~/Library/Application Support/apimgr/search/server.yml`
- Windows (administrator): `%ProgramData%\apimgr\search\config\server.yml`
- Windows (user): `%AppData%\apimgr\search\server.yml`
- FreeBSD (root): `/usr/local/etc/apimgr/search/server.yml`
- FreeBSD (user): `~/.config/apimgr/search/server.yml`
- Docker: `/config/search/server.yml`

On first run, Search creates a minimal `server.yml` and `secrets.yml` for
generated credentials. There is no admin web UI; configuration is file-only.

### Configuration layers

The effective configuration is merged in this order, from lowest to highest:
built-in defaults, `server.yml`, each `server.d/*.yml` or `*.yaml` file in
byte-wise filename order, `secrets.yml`, every-start environment variables,
then command-line flags. Maps merge recursively by key. A scalar or list
replaces the lower value as a whole; lists are never appended.

Missing and `null` values do not override lower layers. Empty strings, lists,
and maps also behave as missing unless the setting explicitly defines an empty
value. Invalid values are ignored with one warning naming the file, line, and
key; the lower layer applies. A malformed file contributes nothing at startup.
While the process is running, a malformed edit leaves that file's last valid
in-memory copy active. The source file is never rewritten to hide an error.

The server watches `server.yml`, `server.d/`, `secrets.yml`, and branding
assets for changes. A reload re-merges the layers. The server never splits
`server.yml` or moves ordinary settings between files. When it changes a
setting itself, it updates only the file that currently supplies that value;
when only a built-in default supplies it, it writes to `server.yml`. Secrets
always go to `secrets.yml`. Writes preserve the rest of the file, including key
order and comments, and use a 0600 temporary file, fsync, and atomic rename.
If the supplying file cannot be written, the change fails rather than being
saved to another layer. The first run never creates a `server.d/` file.

Earlier releases used `yaml.d/`. At startup, if `server.d/` is absent and
`yaml.d/` exists, it is renamed once to `server.d/`. If both exist,
`server.d/` wins and one warning is logged. If the config directory is
read-only, the old directory remains and is read as the drop-in directory with
one warning.

The native configuration roots are `server`, `search`, `engines`, `data`,
`web`, `tor`, and `cli`. Server settings are grouped under `server`: `tokens`,
`branding`, `rate_limit`,
`logs`, `ssl`, `tor`, `i2p`, `notifications`, `security`, `auth`, `pages`,
`privacy`, `scheduler`, `cache`, `geoip`, `metrics`, `image_proxy`, `contact`,
`tracking`, `seo`, `compression`, `trusted_proxies`, `limits`, `i18n`,
`healthz`, `backup`, `compliance`, `database`, `maintenance`, `update`, and
`debug`. The sections below document settings with additional operational
requirements; the server validates all configuration on load and reports
invalid values without exposing secrets. Invalid individual values use their
lower-layer values or built-in defaults with a warning. Configuration files
are secured to 0600 and `server.d/` to 0700. A drop-in that remains group- or
world-writable when permissions cannot be fixed is ignored. Read-only files
with restrictive permissions are used with one warning. Drop-in symlinks are
followed only when their targets remain inside `server.d/`.

`server.trusted_proxies.additional` accepts IP addresses, CIDR ranges, and DNS
names for upstream proxies. `server.trusted_proxies.client_ip_header` defaults
to `auto`, which selects the first present header in this order:
`X-Forwarded-For`, `Forwarded`, `CF-Connecting-IP`, `True-Client-IP`,
`X-Real-IP`, and `X-Client-IP`. It may instead pin one of those header names;
only the pinned header is then read. DNS names are resolved during startup and
refreshed after five minutes. Forwarded headers are honored only when the
immediate TCP peer matches one of these trusted proxies, an always-trusted
private network, or the configured listen address's `/24` (IPv4) or `/64`
(IPv6). Supported URL headers include
`X-Forwarded-Host`, `X-Real-Host`, `X-Original-Host`, `X-Forwarded-Proto`,
`X-Forwarded-Ssl`, `X-Url-Scheme`, `Front-End-Https`, `X-Forwarded-Port`,
`X-Real-Port`, `X-Forwarded-Prefix`, `X-Forwarded-Path`, and `X-Script-Name`.
For `X-Forwarded-For` and `Forwarded`, the server walks the rightmost 32 hops
from right to left, skipping trusted proxies. An invalid hop stops the walk and
uses the nearest valid hop to its right, or the TCP peer when none exists.
Matched configured Tor and enabled I2P hosts take priority over these headers
and always resolve to plain HTTP without a port.

Cache connections accept `redis://`, `rediss://`, `valkey://`, `valkeys://`,
and Unix-socket URLs such as `unix:///run/valkey/valkey.sock?db=0`. A Unix
socket URL may include a password without a username, has no TLS options, and
selects the Valkey-compatible protocol. TCP URL scheme or its `tls=true|false` query option
determines TLS when a URL is set; otherwise `server.cache.tls` controls it.
TLS defaults to accepting an unverified certificate. Set
`server.cache.tls_skip_verify: false` or configure `tls_ca` to verify the
certificate chain and host. `tls_cert` and `tls_key` configure a client
certificate; relative TLS file paths resolve inside `{config_dir}/ssl/`.
The CA, client certificate, and client key files are included in backups when
referenced, even if `--include-ssl` is omitted.

Credentials and key material are stored in the owner-only `secrets.yml` next
to `server.yml`, not in the ordinary configuration files.

MCP is always enabled and has no configuration switch.

`server.pages.help.content` accepts a Markdown string for every language or a
language map. A map uses the request's resolved language, then its `default`
entry; when neither is available, the built-in help page is used. Invalid
content is reset to the built-in page with one configuration warning. The
`/api/v1/server/help` endpoint returns localized Markdown with `title`,
`content`, `format: markdown`, and the registry-ordered help `pages` list.

### Branding and operator-authored page content

Place branding settings in `server.yml` or any `{config_dir}/server.d/` drop-in.
`branding.content.{header,about,privacy,terms,footer}` is the only source of
operator-authored page content; there is no `{config_dir}/html` file source.
About and Privacy extend their built-in content, Terms replaces its built-in
content, and Header and Footer are optional HTML fragments. A body can be one
string or a language map using the resolved language, then `default`. Formats
are `md` (default), `html`, or `txt`; Header and Footer require `html`. Every
body is limited to 256 KiB and sanitized before it renders. Custom footer HTML
appears before the Application Footer rows. The default "Made with" branding
and version row remains visible when custom content is set.

`server.branding.logo`, `server.branding.favicon`, and `server.seo.og_image`
accept an HTTPS URL, a `data:` image URI, or a filename directly inside
`{data_dir}/assets/`. The one source limit is 256 KiB per image for remote
responses, decoded data URIs, files, and web-form uploads. Supported file
extensions are SVG, PNG, ICO, WebP, and JPG. The server moves existing assets
from `{config_dir}/assets/` to `{data_dir}/assets/` at startup, secures the
directory to `0700` and files to `0600`, and leaves an old file in place when
the destination already contains that name. The server publishes cached images
through its same-origin route; those derived cache files are not synced. With
an empty or unusable value, the embedded image is used.

Search-engine verification values live in the merged configuration under
`server.seo.verification`. Provider values are checked against the format and
length required by AI.md; invalid values are ignored with a configuration
warning. Custom tags accept exactly the `name` or `property` attribute plus a
non-empty `content` value of at most 256 characters; invalid entries are
omitted. Values are escaped by the HTML template before rendering.

```yaml
server:
  seo:
    verification:
      google: ""
      bing: ""
      yandex: ""
      baidu: ""
      pinterest: ""
      facebook: ""
      custom: []
```

```yaml
server:
  branding:
    content:
      header:
        format: html
        body: '<p>Service notice</p>'
      about:
        format: md
        body:
          default: |
            Operated by the Example team.
          fr: |
            Géré par l'équipe Example.
```

Supported entries are `header`, `about`, `privacy`, `terms`, and `footer`.
`header`, `about`, and `privacy` extend their built-in page content; `footer`
adds a block before the built-in application footer; `terms` replaces the
built-in terms page. Each entry's `format` and `body` are set under
`branding.content.{name}`. A body may be a single string or a language map with
an optional `default` fallback. Every body is limited to 256 KiB.

### CLI Binary Distribution

The server can distribute operator-provisioned CLI release binaries. The
default directory is `{data_dir}/cli`; it must contain platform binaries plus
`version.txt` and `sha256.txt` from the same release. The server verifies each
binary's checksum before publishing metadata or serving it. Store the top-level
`cli` settings and `server.update` settings in the merged configuration.

```yaml
cli:
  binary_download:
    dir: "{data_dir}/cli"
    require_auth: false

server:
  update:
    cli_min_version: ""
```

Set `require_auth: true` to require the operator Bearer token for downloads.
Leave `cli_min_version` empty to allow older clients to keep using the API.

Directory variables are checked at every startup, with CLI flags taking
precedence. Only the unprefixed names documented below are accepted by the
server. `PORT` and `LISTEN` are also checked at every startup; only
`APPLICATION_NAME` and `APPLICATION_TAGLINE` seed configuration on first run.

### Reddit Search

Reddit search uses Reddit's OAuth API. It becomes available automatically when
all required credentials are present; operators cannot manually enable or
disable a search engine. A legacy `engines.<id>.enabled` key is ignored with
one warning and preserved in its source file. Register an application with
Reddit. Put the public client ID and contact username in `server.yml` or a
`server.d/` drop-in:

Request and receive explicit approval before accessing Reddit's Data API.
Before configuring credentials, review Reddit's current [developer access and
usage information](https://support.reddithelp.com/hc/en-us/articles/14945211791892-Developer-Platform-Accessing-Reddit-Data)
and [Responsible Builder Policy](https://support.reddithelp.com/hc/en-us/articles/42728983564564-Responsible-Builder-Policy)
for eligibility, approval, commercial-use, and rate-limit terms.

```yaml
engines:
  reddit:
    client_id: ""
    contact_username: ""
```

Put the OAuth client secret in `secrets.yml`:

```yaml
engines:
  reddit:
    client_secret: ""
```

The username is sent in the API User-Agent as Reddit's contact identifier.
When any required OAuth value is missing, Reddit is omitted from searches.
Search requests use the authenticated API only.

### Server Settings

```yaml
server:
  # Site title displayed in browser
  title: "Search"

  # Site description
  description: "Privacy-Respecting Metasearch Engine"

  # Example only: 64580 is a random first-run host value, not a default
  port: 64580

  # Listen address (empty = all interfaces)
  address: ""

  # Application mode: production or development
  mode: production

  # Public URL path prefix for the application
  baseurl: ""

  # Fully qualified domain name (auto-detected when empty)
  fqdn: ""

  # Operator token (auto-generated on first run)
  token: ""
```

Without a saved port, a host install selects an available port in `64000-64999`
and stores it; an application container defaults to port `80`. Set one port for
HTTP, or `HTTP,HTTPS` for dual listeners. Ports below `1024` require elevated
privileges; an interactive run may offer to relaunch with elevation, while a
port of `1024` or higher runs without it.

### Request Limits

`server.limits.max_active_requests` caps executing request handlers. When
omitted, the cap is `max(32, min(4096, logical CPUs × 64))`. A configured value
must be from 1 through 65,536; invalid values warn and use the default. At the
cap, new requests receive HTTP 503 with `Retry-After: 1` and are rejected
immediately without a waiting queue. Changing the cap takes effect on config
reload without interrupting requests already in progress.

```yaml
server:
  limits:
    max_active_requests: 128
    max_body_size: 10MB
    read_timeout: 30s
    write_timeout: 30s
    idle_timeout: 120s
```

Changes to these limits apply on a graceful configuration reload without
restarting the process. The HTTP server keeps its bound listener, routes new
connections to a server generation using the new timeout values, and lets
in-flight requests on the previous generation finish for up to 30 seconds.

### Cross-Origin Resource Sharing (CORS)

`server.cors.allowed_origins` is the allow-list. The default `["*"]` allows every origin; credentials are not emitted with a wildcard origin even though `allow_credentials` defaults to `true`. Add explicit origins to allow credentialed browser requests. A single empty-string entry disables CORS headers; otherwise `DOMAIN` and trusted reverse-proxy hosts are incorporated as specified in AI.md PART 16.

```yaml
server:
  cors:
    allowed_origins: ["*"]
    allow_credentials: true
    max_age: 86400
```

### SSL/TLS Settings

```yaml
server:
  ssl:
    enabled: false
    cert: ""
    key: ""
    min_version: TLS1.2
    auto_tls: false
    letsencrypt:
      enabled: false
      email: "operator@example.com"
      domains:
        - "search.example.com"
      staging: false
      challenge: http-01
      dns_provider: ""
      dns_credentials: {}
```

For DNS-01, set `dns_provider` to any provider supported by lego and put its
flat environment-variable-to-string credential map in `dns_credentials`.
Credential values are encrypted at rest in `secrets.yml`; see AI.md PART 15
for the provider and credential contract.

Changes to the TLS listener settings (`enabled`, `cert`, `key`, and
`min_version`) require a server restart. Let's Encrypt settings reload with the
configuration and apply at the next certificate issuance or renewal.

### Rate Limiting

```yaml
server:
  rate_limit:
    read:
      requests: 120
      window: 60
    write:
      requests: 10
      window: 60
    health:
      requests: 120
      window: 60
    strict:
      requests: 10
      window: 900
    auth_failures:
      requests: 5
      window: 900
    global_burst: 240
```

Rate limiting is always on; only its request and window limits are configurable.
Anonymous clients are keyed by IP. Requests with a valid Bearer token are keyed
by token, while failed authentication and strict token actions use their own
per-IP or per-owner windows. Counters use the server database unless Valkey or
Redis is configured; external-cache outages fall back to persisted memory
counters.

### Logging

```yaml
server:
  logs:
    # debug, info, warn, or error
    level: info
    format: logfmt
    access:
      filename: access.log
      format: combined
      log_health_checks: false
    server:
      filename: server.log
      format: logfmt
    error:
      filename: error.log
      format: iso8601
    audit:
      filename: audit.log
      # Existing system group allowed to read the audit log; ignored in user mode
      group: ""
      format: json
    security:
      filename: security.log
      format: json
    remote:
      loki:
        enabled: false
        push_url: ""
        tenant_id: ""
        auth:
          type: none
          bearer_token: ""
          username: ""
          password: ""
        labels:
          service: search
          environment: ""
        batch_size: 1000
        flush_interval: 1s
        queue_capacity: 10000
      syslog:
        enabled: false
        address: ""
        transport: udp
        app_name: search
        facility: user
        tls:
          verify_peer: true
          ca_file: ""
          client_cert_file: ""
          client_key_file: ""
```

Access logs record the request path without its query string or the client IP.
Successful health checks are omitted unless `log_health_checks` is enabled.
Debug-only request-body and SQL logging can expose sensitive data; enable debug
logging only in a controlled environment.

Remote log delivery is disabled by default and runs asynchronously so collector
outages do not block requests. Loki sends batches to a full
`/loki/api/v1/push` URL; bearer tokens and Basic credentials belong in
`secrets.yml`, never in the URL. Syslog supports RFC 5424 over UDP, octet-counted
TCP, and TLS. TLS verifies the peer by default. Referenced CA and client
certificate files live under `config_dir/ssl/`; the client key must be mode
`0600` and is included in backups whenever configured. Each sink uses a bounded
queue and drops the newest event when full. Remote forwarding redacts sensitive
fields and configured secrets. Access, server, error, audit, and security logs
are forwarded by default; debug forwarding follows `logs.debug.enabled`.

### Compliance standards

Each supported standard is independently disabled by default. Enabling any
standard requires encrypted backups and makes the compliance report show its
effective retention controls.

Audit log retention uses `server.logs.audit.keep` (or the shared log default
when unset). Enabling GDPR, CCPA, SOC 2, or PCI DSS raises retention to at
least one year; HIPAA raises it to six years; ISO 27001 raises it to three
years. The longest minimum among enabled standards applies, even when the
configured keep value is shorter. `forever` remains in effect.

```yaml
server:
  compliance:
    gdpr: false
    ccpa: false
    hipaa: false
    soc2: false
    pci_dss: false
    iso27001: false
    fedramp: false
    lgpd: false
    pipeda: false
    appi: false
    pdpa: false
```

### Tor Hidden Service

Tor settings are stored in `server.yml` under `server.tor`.

```yaml
server:
  tor:
    # Route application-owned search-engine requests through Tor.
    use_network: false
    # Publish the .onion address in /api/autodiscover only when enabled
    expose: false
```

When `use_network` is enabled, search-engine requests use the app-managed Tor
SOCKS listener. If Tor is unavailable, those requests fail closed instead of
falling back to the clearnet. User-supplied image proxy destinations use their
separate SSRF-checked transport and are never sent through the Tor client.

Named SOCKS5 chains can be assigned to individual search engines. Requests for
an engine with a selected chain fail closed if the chain is missing or cannot
connect; they never fall back to a direct connection. The configuration saver
stores each chain's hop list in `secrets.yml`, keeping the proxy endpoint and
credentials together as one protected config value.

```yaml
server:
  proxy_chains:
    research:
      hops:
        - address: proxy.example.net:1080
          username: proxy-user
          password: proxy-password

engines:
  google:
    proxy_chain: research
```

Proxy chains are used only for application-owned provider requests. Visitor
input cannot select a chain or destination, and Search does not expose an
inbound proxy endpoint.

If Tor loses its control connection, the server waits 5, 15, and 45 seconds
between at most three recovery attempts. After those attempts fail, Tor remains
unavailable until an operator restarts it, its configuration changes, or the
server restarts; the periodic health task does not bypass that limit.

### I2P Eepsite

I2P is enabled by default in application containers and disabled by default on
bare metal, virtual machines, and system containers. On first run only,
`I2P_ENABLED=true|false` seeds `server.i2p.enabled`; later changes to the
environment variable are ignored. Set `server.i2p.enabled` in `server.yml` to
override the default. The server manages its
own dedicated `i2pd` process when the binary is available. That process has
only a private loopback SAM bridge
enabled; the server creates the SAM session and stream-forward connection on
separate sockets. It does not configure an i2pd server tunnel. The destination
key is stored as one SAM private-key base64 line under the data directory,
reused across restarts, and created with owner-only file permissions.
The public address is atomically stored separately at
`{data_dir}/i2p/site/hostname` with mode `0644`; that file contains only the
derived `.b32.i2p` hostname. A managed `i2pd` uses the first available packaged
reseed certificate directory (`/usr/share/i2pd/certificates`,
`/var/lib/i2pd/certificates`, then `/usr/local/share/i2pd/certificates`). If no
directory is available, the managed provider stays unavailable and logs the
reseed verification reason; an external SAM provider is unaffected.
I2P settings are stored in `server.yml` under `server.i2p`; its address is omitted from
`/api/autodiscover` unless `server.i2p.expose` is true.
If managed `i2pd` does not open its SAM port during startup, the server makes
three additional attempts after 30, 60, and 120 seconds. After those fail, the
eepsite remains unavailable until the scheduled `i2p_health` task (every ten
minutes) tries again. Loss of an established SAM session uses its separate
5-second-to-5-minute exponential recovery schedule.
When a persisted I2P destination is available, email templates receive it as
`{i2p_address}` and `http://{i2p_address}` as `{i2p_url}`; both remain empty
before the destination is available or when I2P is disabled.

```yaml
server:
  i2p:
    enabled: false
    expose: false
    binary: ""
    sam_address: 127.0.0.1:7656
    virtual_port: 80
    inbound_length: 3
    outbound_length: 3
    inbound_quantity: 5
    outbound_quantity: 5
    signature_type: 7
    bootstrap_timeout: 300
```

### Contact Form CAPTCHA

The contact form uses the built-in challenge by default. To use reCAPTCHA or
hCaptcha, set its public site key and private server key in `server.yml`:

```yaml
server:
  pages:
    contact:
      # simple, recaptcha, or hcaptcha
      captcha: hcaptcha
      captcha_site_key: ""
      captcha_secret_key: ""
```

Provider modes fail closed when either key is missing. Keep
`captcha_secret_key` private and restrict access to the configuration file.
The provider is used on every clearnet form submission; the local arithmetic
challenge remains available when JavaScript is disabled. Requests through the
Tor hidden service use the built-in challenge and never send verification
traffic to a clearnet provider. The privacy page discloses the selected
provider and the browser data it may receive.

### Contact Notification Webhooks

Contact notifications support `telegram`, `discord`, `slack`, `mattermost`,
`pushover`, `gotify`, and `generic` transports for the `admin`, `security`,
`abuse`, and `general` roles. Configure each role under
`server.contact.<role>.webhooks` in `server.yml`; keep signing secrets in
`secrets.yml`. The server never returns these secrets from an API. Requests are
signed with HMAC-SHA256 and retried after 1 minute, 5 minutes, 15 minutes,
1 hour, 6 hours, and 24 hours.

### Search Settings

```yaml
search:
  # Safe search: 0 (off), 1 (moderate), or 2 (strict)
  safe_search: 1

  # Empty uses the built-in autocomplete provider
  autocomplete: ""

  # Default search language and categories
  default_lang: en
  default_categories:
    - general

  # Results per page for server-rendered searches
  results_per_page: 100

  # Search timeout in seconds
  timeout: 10

  # Zero queries every available engine for the selected category
  max_concurrent: 0

server:
  cache:
    type: memory
    # Default cache lifetime in seconds
    ttl: 300
```

Set `server.cache.type` to `none` to disable search-result caching. The health
endpoint still probes a small in-process cache so its required cache check
remains available; rate-limit counters continue to use `server.db` unless a
configured Redis or Valkey backend is temporarily unavailable.

The REST API uses its own `limit` parameter (default 250, maximum 250); it does
not inherit `search.results_per_page`.

Optional reputation providers for the `safe:` direct answer use credentials
from `secrets.yml`, never environment variables:

```yaml
# secrets.yml
search:
  safe:
    google_safe_browsing_api_key: "{google_safe_browsing_api_key}"
    phishtank_api_key: "{phishtank_api_key}"
```

Configure either provider or both. These keys are hot-reloaded with the
secrets file. The safe-search result is `Unknown` if a configured provider
fails or returns an inconclusive response.

### Search Alert Settings

```yaml
search:
  alerts:
    create_rate_limit_per_hour: 10
    webhook_max_retries: 3
    webhook_retry_delay_minutes: 5
    retention_days: 30
    default_frequency: "daily"
    default_deliver_rss: true
    default_deliver_webhook: false
```

These settings control accountless search alert creation limits, webhook retry and backoff behavior, how long previously seen alert results are retained for deduplication, and which delivery options are enabled by default in the alert UI.

### Metrics

```yaml
server:
  metrics:
    enabled: true
    root:
      enabled: true
    auth:
      allow_unauthenticated: false
      tokens:
        prometheus: ""
        grafana: ""
        loki: ""
    include_system: true
    include_runtime: true
```

Metrics are enabled by default. Prometheus, Grafana, and Loki status each use a
generated bearer token from `secrets.yml`; send it only in `Authorization: Bearer ...`.
Query-string tokens are rejected.
The root `/metrics` aliases are enabled by default. Set
`server.metrics.root.enabled: false` to disable them. The
`allow_unauthenticated` option is only for a firewalled internal network.

See [Integrations](integrations.md) for a Prometheus scrape example.
The `/server/metrics/loki` endpoint reports local outbound Loki delivery state;
it does not contact Loki or expose log content or destination details.

### Image Proxy

```yaml
server:
  image_proxy:
    enabled: true
    # Maximum image size in bytes (10 MiB)
    max_size: 10485760
    timeout: 30
```

Search and Wikipedia thumbnails use signed same-origin `/image-proxy` URLs when enabled, so the endpoint cannot be used as an open relay. It accepts public HTTPS sources on port 443, rejects redirects and private or reserved IP addresses, and only serves validated PNG, JPEG, GIF, or WebP images. The response limit is capped at 10 MiB and the request timeout at 30 seconds; the browser referrer is never forwarded to the image source.

## Environment Variables

Runtime settings are checked at each startup. Directory overrides are also
checked at every startup. Init-only values seed their owning configuration
file on first run. CLI flags override environment values where both exist.

### Runtime variables

| Variable | Description | Default |
|----------|-------------|---------|
| `DOMAIN` | FQDN override | detected |
| `PORT` | Listen port; `--port` takes precedence, then this value, then the saved configuration | configured port (random `64000-64999` on first run) |
| `LISTEN` | Listen address; `--address` takes precedence, then this value, then the saved configuration | `[::]` |
| `MODE` | `production`, `development`, or explicit `debug` mode | `production` |
| `DEBUG` | Debug flag; `--debug` takes precedence | `false` |
| `PID_FILE` | PID file path; `--pid` takes precedence | platform default |
| `TZ` | Time zone used for server formatting | `America/New_York` |

`DOMAIN` supplies the primary public hostname for generated URLs. The saved
`server.fqdn` value is informational and does not override hostname resolution.
If no hostname or public IP assigned to a local interface can be resolved,
the server omits the public URL and logs one warning; it never substitutes
`localhost`.

Trusted reverse-proxy hosts can be learned using the rolling settings in
`server.url_detection`. Learning defaults to enabled, requires three samples
within five minutes before inferring a wildcard, and updates URL/CORS state
immediately. Only host headers from configured or built-in trusted proxies are
observed. A configured multi-domain list takes precedence; with one `DOMAIN`,
only learned subdomains of its base domain are accepted. Set `learning: false`
to disable observation or `live_reload: false` to keep learned patterns from
affecting inferred base and wildcard values. A trusted forwarded host still
controls the URL for its own request.

```yaml
server:
  url_detection:
    learning: true
    min_samples: 3
    sample_window: 5m
    log_changes: true
    live_reload: true
```

### SMTP initialization and autodetection

When `server.notifications.email.smtp.host` is empty on first run, Search probes
local SMTP servers on ports 25, 465, and 587. It tries loopback, the Docker
bridge and default gateway, then the detected FQDN, public IPv4 address, and
`mail.`/`smtp.` hostnames. Each candidate must complete an SMTP EHLO handshake;
the first working host and port are saved to `server.yml`, with TLS mode left
at `auto`. If none responds, email notifications stay disabled and startup
continues. A configured host is checked at startup instead. A failed check
disables email and logs a warning; the server retries at the next startup or
configuration reload. These checks do not prevent the server from starting.

With `SMTP_TLS=auto` (the default), port 465 uses implicit TLS. Other ports
connect in plaintext first and use STARTTLS if the server offers it. SMTP
credentials are sent only after TLS has been established. Explicit `tls`,
`starttls`, and `none` modes retain their configured behavior.
An invalid SMTP port value produces one warning and falls back to port `587`.

Email template overrides live in `{config_dir}/template/email/{template}.txt`.
Each file uses a `Subject:` line, a line containing `---`, and a plain-text body;
the server reads overrides at send time and falls back to its embedded default
when an override is missing or invalid. Delete an override to restore the
default. Run `search --maintenance email test --dry-run` to preview and validate
all templates without sending, or `search --maintenance email test` to send a
test message when SMTP is available. The `security_report_ack` template is the
researcher receipt acknowledgment; it exposes only the application name, the
tracking ID, and the absolute one-shot status URL. It never includes submitted
report content and is sent once without queue retries. The
`security_report_status` template is the researcher-facing status notice; its
available data is limited to the tracking ID and status and never includes
submitted report content.

`PID_FILE` is read on each startup. Containers never create or check a server
PID file, and `server.pidfile: false` disables PID-file handling outside
containers. The `--pid` flag takes precedence over `PID_FILE`.

### Directory variables

These values are read on every startup. The matching CLI flag takes precedence
where one exists. They locate application files and are never saved in
`server.yml`.

| Variable | Description | Default |
|----------|-------------|---------|
| `CONFIG_DIR` | Configuration directory (`--config`) | platform default |
| `DATA_DIR` | Data directory (`--data`) | platform default |
| `LOG_DIR` | Log directory (`--log`) | platform default |
| `DATABASE_DIR` | SQLite database directory | `{data_dir}/db` |
| `BACKUP_DIR` | Backup directory (`--backup`) | platform default |
| `CACHE_DIR` | Cache directory (`--cache`) | platform default |

### Init-only variables

These variables are read only when the installation first creates its
configuration. Saved values take precedence on later starts; change them in
`server.yml`, a `server.d/` drop-in, or `secrets.yml` afterward.

| Variable | Description | Default |
|----------|-------------|---------|
| `DB_TYPE` | SQLite (`sqlite`, `sqlite3`) or libSQL/Turso (`libsql`, `turso`); used with `DB_HOST` | inferred from `DB_HOST` or `sqlite` |
| `DB_HOST` | libSQL host or SQLite absolute file path / `file:` URL; builds `db.url` | unset |
| `DB_TOKEN` | libSQL authentication token; saved to `secrets.yml` | unset |
| `DATABASE_DRIVER` | Deprecated alias for `DB_TYPE`; used when `DB_TYPE` is unset | deprecated |
| `DATABASE_URL` | SQLite file path or `file:` URL, or a libSQL `libsql://` / `https://` URL; the URL scheme selects the driver | `{data_dir}/db/server.db` |
| `CACHE_URL` | Valkey (`valkey://`, `valkeys://`, `unix://`) or Redis (`redis://`, `rediss://`) connection URL | unset (in-memory cache) |
| `CACHE_TYPE` | `valkey`, `redis`, `memory`, or `none`; defaults to Valkey when `CACHE_HOST` is set | unset |
| `CACHE_HOST` | Cache hostname/IP or absolute Unix socket (`unix:///run/valkey/valkey.sock`) | unset |
| `CACHE_PORT` | Cache port; ignored for Unix sockets | `6379` |
| `CACHE_DB` | Nonnegative cache database index | `0` |
| `CACHE_USER` | Redis/Valkey ACL username | unset |
| `CACHE_PASSWORD` | Redis/Valkey password; saved to `secrets.yml` | unset |
| `I2P_ENABLED` | Initial value for `server.i2p.enabled` | false outside containers; container default applies when unset |
| `SMTP_HOST` | SMTP server hostname; unset leaves autodetection enabled | unset |
| `SMTP_PORT` | SMTP server port | `587` |
| `SMTP_USERNAME`, `SMTP_PASSWORD` | SMTP authentication | unset |
| `SMTP_TLS` | `auto`, `starttls`, `tls`, or `none` | `auto` |
| `SMTP_FROM_NAME` | Sender name | application title |
| `SMTP_FROM_EMAIL` | Sender email | `no-reply@{fqdn}` |
| `APPLICATION_NAME` | Application title | `Search` |
| `APPLICATION_TAGLINE` | Application tagline | project default |

`DB_TYPE` takes precedence over its deprecated `DATABASE_DRIVER` alias.
`DATABASE_URL` takes precedence over `DB_TYPE` and `DB_HOST`, and its scheme
selects the driver. The server logs warnings for ignored or mismatched
settings without printing their values. `DB_TOKEN` still applies to libSQL
when `DATABASE_URL` is used because the URL does not contain its token. URLs containing a
password or token are stored in `secrets.yml`; credential-free URLs stay in
`server.yml`. Connection URLs are never written to logs or returned by APIs.
Database connection pools are configured under `db.pool` with
defaults of 25 open connections, 5 idle connections, a 5 minute maximum
lifetime, and a 1 minute maximum idle time.

SQLite opens separate read and write handles for each database file. The write
handle is limited to one connection; the read handle is query-only, and
`db.pool.max_open` sets its open-connection limit. Remote libSQL
uses one pool for its connection. The database layer maps server table and
index names to `srv_`-prefixed names for libSQL; configuration and application
queries use the same logical names as SQLite.

LibSQL verifies TLS using the system trust store. There is no `db.ssl_ca`
setting; install a private CA in the host's trust store. The cache's
`server.cache.tls_ca` setting is separate.

The server creates and updates its schema automatically at startup. Schema
changes are idempotent and additive; an unsuccessful update leaves the server
in degraded maintenance mode while recovery retries run. SQLite databases must
remain on local storage. Each file uses WAL mode, `synchronous=NORMAL`, and a
10-second busy timeout on every connection. Writes are serialized through one
connection, while reads use the query-only pool. Database queries have bounded
timeouts, and concurrent SQLite writes retry busy/locked errors within their
request deadline.

Timeout defaults are 5 seconds for simple reads, 15 seconds for joined reads,
and 10 seconds for writes. A remote multi-statement transaction is limited to
30 seconds; a SQLite write transaction remains limited to 10 seconds. Bulk work
receives 60 seconds, schema updates 5 minutes, and reports 2 minutes.

SQLite backups use a consistent online snapshot that includes committed WAL
data. Do not copy a live database file directly. During shutdown, the server
checkpoints the WAL before closing the reader and writer handles.

For a remote database, keep the URL and token in the secret configuration:

```yaml
# server.yml
db:
  driver: libsql
  url: https://database.example.com
  pool:
    max_open: 25
    max_idle: 5
    max_lifetime: 5m
    max_idle_time: 1m
  cache:
    path: /var/lib/search/db/cache.db
    sync_interval: 30s
    max_age: 1h
```

The SQLite mirror is always enabled with a remote primary. It is ignored when
the primary is local SQLite. The default mirror path is `cache.db` in the
database directory; set `path` only when the mirror needs a different local
location.

```yaml
# secrets.yml
db:
  token: ${TURSO_AUTH_TOKEN}
```

The token can also be carried as `authToken` in a `libsql://` URL. In either
form the full credential-bearing URL or token belongs in `secrets.yml`.

`DEBUG` controls diagnostics independently of `MODE`. `MODE=debug` enables
debug mode by default; an explicit `DEBUG=false` disables debug endpoints.

### Command-scoped and terminal variables

`NO_COLOR` and `TERM` affect terminal output at each invocation. The CLI also
reads `SEARCH_OUTPUT_COLOR` and `SEARCH_OUTPUT_EMOJI`; the binary's own output
settings override saved `output.color` and `output.emoji` values. `--color`
overrides the matching client setting on a terminal, except that `TERM=dumb`
always disables terminal control sequences.

| Variable | Read by | Description |
|----------|---------|-------------|
| `SEARCH_BACKUP_PASSWORD` | `--maintenance restore`, `--maintenance backup test` | Password for a non-interactive archive operation; otherwise the CLI prompts |
| `SEARCH_BACKUP_PASSWORD_NEW` | `--maintenance restore` | New scheduled-backup password required when restoring an encrypted archive |
| `SEARCH_OUTPUT_COLOR` | Server and CLI output | `auto`, `on`, `off`, or another truthy/falsey color preference |
| `SEARCH_OUTPUT_EMOJI` | Server and CLI output | Boolean emoji preference; `TERM=dumb` still disables emojis |

### Backup password

`server.backup.encryption_password` is stored in `secrets.yml` and supplies
the key for CLI and scheduled backup creation. Backup creation never prompts.
Restoring or testing an encrypted archive reads `SEARCH_BACKUP_PASSWORD` when
set, otherwise it prompts in the terminal. The configured backup password is
not used for restore or test.

```yaml
# secrets.yml
server:
  backup:
    encryption_password: "{strong_password}"
```

Backup retention values are validated without preventing startup. Invalid or
negative values use their defaults (`max_backups: 1`; optional keep counts: 0).
Falsey optional keep counts disable that bucket. Values above the recommended
warning thresholds are accepted and logged.

### Terminal variables

| Variable | Description |
|----------|-------------|
| `NO_COLOR` | Disable ANSI color output when set and non-empty |
| `TERM` | `dumb` disables ANSI output and selects CLI mode |
| `SEARCH_OUTPUT_COLOR` | `output.color` override (`auto`, `on`, `off`, or another truthy/falsey value) |
| `SEARCH_OUTPUT_EMOJI` | `output.emoji` override |

Any non-empty `NO_COLOR` disables both color and emojis and cannot be
overridden. `TERM=dumb` disables configured color and emojis; only
`--color=on` can enable ANSI color there. Output to pipes and files is always
plain.

```yaml
output:
  color: auto
  emoji: true
```

Client-side (`search-cli` talking to a remote server):

| Variable | Description |
|----------|-------------|
| `SEARCH_SERVER_PRIMARY` | Remote server base URL |
| `SEARCH_TOKEN` | Client API token (never saved); takes precedence over `TOKEN` |
| `TOKEN` | Client API token when `SEARCH_TOKEN` is unset (never saved) |
| `SEARCH_SERVER_TIMEOUT` | Request timeout in seconds |
| `SEARCH_OUTPUT_FORMAT` | Default output format (e.g. `table`, `json`) |
| `SEARCH_OUTPUT_COLOR` | Color output mode (`auto`, `on`, `off`, or another truthy/falsey value) |
| `SEARCH_OUTPUT_EMOJI` | Emoji output override (`true` or `false`) |

## CLI Flags

```bash
search --help

Usage: search [options]

Options:
  --help                 Show help
  --version              Show version
  --mode MODE            Application mode (production|development|debug)
  --debug                Enable debug mode
  --daemon               Daemonize (detach from terminal)
  --config DIR           Config directory
  --data DIR             Data directory
  --cache DIR            Cache directory
  --log DIR              Log directory
  --backup DIR           Backup directory
  --address ADDR         Listen address
  --port PORT            Listen port
  --baseurl URL          Public base URL override
  --lang CODE            Default language
  --color MODE           Color output (auto|on|off; respects NO_COLOR)
  --pid FILE             Write PID to file
  --status               Show server status
  --service CMD          Service management
  --maintenance CMD      Maintenance commands
  --update CMD           Update management
  --shell CMD            Shell integration (completions|init)
  --include-ssl          Include optional SSL files in a maintenance backup
  --include-data         Include optional data files in a maintenance backup
```

`search --help` is the authoritative and complete flag reference.


## Complete Configuration Defaults

The table below lists every YAML path emitted by the current `config.DefaultConfig()` implementation and its default value. Sequence items use `[index]` suffixes. Empty credentials and generated secrets are shown as empty or `<redacted>`; replace them only through the documented configuration or secret-management workflow. This index complements the operational explanations above and is refreshed whenever configuration defaults change.

Scheduler settings are in the root `scheduler:` section. It contains `timezone`,
`catch_up_window`, and one direct entry per task (there is no `tasks:` wrapper).
Each task accepts `enabled`, `schedule`, `retry_on_fail`, `retry_delay`, and
`timeout`; task timeouts default to `1h`. Only tasks marked skippable in
[AI.md PART 18](https://github.com/apimgr/search/blob/main/AI.md) can be disabled.
Blocklist and GeoIP retries default to `1h`; CVE retries default to `5m`.

| Merged YAML path | Default value |
|---|---|
| `cli.binary_download.dir` | `{data_dir}/cli` |
| `cli.binary_download.require_auth` | `false` |
| `data.cve.filter_by_cpe` | `false` |
| `data.cve.source` | `https://services.nvd.nist.gov/rest/json/cves/2.0` |
| `data.security_dir` | `{data_dir}/security` (platform-specific data directory) |
| `data.trivy.enabled` | `false` |
| `data.trivy.source` | `ghcr.io/aquasecurity/trivy-db:2` |
| `engines.bing.categories[0]` | `general` |
| `engines.bing.categories[1]` | `images` |
| `engines.bing.categories[2]` | `news` |
| `engines.bing.categories[3]` | `videos` |
| `engines.bing.priority` | `80` |
| `engines.bing.timeout` | `10` |
| `engines.bing.weight` | `1` |
| `engines.brave.categories[0]` | `general` |
| `engines.brave.categories[1]` | `images` |
| `engines.brave.categories[2]` | `news` |
| `engines.brave.priority` | `75` |
| `engines.brave.timeout` | `10` |
| `engines.brave.weight` | `1` |
| `engines.duckduckgo.categories[0]` | `general` |
| `engines.duckduckgo.categories[1]` | `images` |
| `engines.duckduckgo.priority` | `100` |
| `engines.duckduckgo.timeout` | `10` |
| `engines.duckduckgo.weight` | `1` |
| `engines.github.categories[0]` | `general` |
| `engines.github.categories[1]` | `it` |
| `engines.github.priority` | `50` |
| `engines.github.timeout` | `10` |
| `engines.github.weight` | `0.8` |
| `engines.google.categories[0]` | `general` |
| `engines.google.categories[1]` | `images` |
| `engines.google.categories[2]` | `news` |
| `engines.google.categories[3]` | `videos` |
| `engines.google.priority` | `90` |
| `engines.google.timeout` | `10` |
| `engines.google.weight` | `1` |
| `engines.reddit.categories[0]` | `general` |
| `engines.reddit.categories[1]` | `social` |
| `engines.reddit.priority` | `45` |
| `engines.reddit.timeout` | `10` |
| `engines.reddit.weight` | `0.7` |
| `engines.stackoverflow.categories[0]` | `general` |
| `engines.stackoverflow.categories[1]` | `it` |
| `engines.stackoverflow.priority` | `55` |
| `engines.stackoverflow.timeout` | `10` |
| `engines.stackoverflow.weight` | `0.8` |
| `engines.wikipedia.categories[0]` | `general` |
| `engines.wikipedia.priority` | `60` |
| `engines.wikipedia.timeout` | `10` |
| `engines.wikipedia.weight` | `0.5` |
| `engines.yahoo.categories[0]` | `general` |
| `engines.yahoo.categories[1]` | `images` |
| `engines.yahoo.categories[2]` | `news` |
| `engines.yahoo.priority` | `65` |
| `engines.yahoo.timeout` | `10` |
| `engines.yahoo.weight` | `1` |
| `search.alerts.create_rate_limit_per_hour` | `10` |
| `search.alerts.default_deliver_rss` | `true` |
| `search.alerts.default_deliver_webhook` | `false` |
| `search.alerts.default_frequency` | `daily` |
| `search.alerts.retention_days` | `30` |
| `search.alerts.webhook_max_retries` | `3` |
| `search.alerts.webhook_retry_delay_minutes` | `5` |
| `search.autocomplete` | `` |
| `search.bangs.enabled` | `true` |
| `search.bangs.proxy_requests` | `false` |
| `search.default_categories[0]` | `general` |
| `search.default_lang` | `en` |
| `search.max_concurrent` | `0` |
| `search.opensearch.contact` | `` |
| `search.opensearch.description` | `` |
| `search.opensearch.enabled` | `true` |
| `search.opensearch.image` | `/static/images/favicon-32.png` |
| `search.opensearch.long_name` | `` |
| `search.opensearch.short_name` | `` |
| `search.opensearch.tags` | `search privacy metasearch` |
| `search.results_per_page` | `100` |
| `search.safe_search` | `1` |
| `search.timeout` | `10` |
| `search.widgets.cache_ttl` | `300` |
| `search.widgets.crypto.currency` | `usd` |
| `search.widgets.crypto.default_coins[0]` | `bitcoin` |
| `search.widgets.crypto.default_coins[1]` | `ethereum` |
| `search.widgets.crypto.enabled` | `true` |
| `search.widgets.default_widgets[0]` | `clock` |
| `search.widgets.default_widgets[1]` | `weather` |
| `search.widgets.default_widgets[2]` | `quicklinks` |
| `search.widgets.default_widgets[3]` | `calculator` |
| `search.widgets.enabled` | `true` |
| `search.widgets.news.enabled` | `true` |
| `search.widgets.news.max_items` | `10` |
| `search.widgets.rss.enabled` | `true` |
| `search.widgets.rss.max_feeds` | `5` |
| `search.widgets.rss.max_items` | `10` |
| `search.widgets.sports.enabled` | `false` |
| `search.widgets.stocks.default_symbols[0]` | `AAPL` |
| `search.widgets.stocks.default_symbols[1]` | `GOOGL` |
| `search.widgets.stocks.default_symbols[2]` | `MSFT` |
| `search.widgets.stocks.enabled` | `true` |
| `search.widgets.weather.default_city` | `` |
| `search.widgets.weather.enabled` | `true` |
| `search.widgets.weather.units` | `imperial` |
| `server.address` | `[::]` |
| `server.api_version` | `v1` |
| `server.backup.disk_threshold` | `90` |
| `server.backup.encryption.enabled` | `false` |
| `server.backup.encryption.hint` | `` |
| `server.backup.retention.keep_monthly` | `0` |
| `server.backup.retention.keep_weekly` | `0` |
| `server.backup.retention.keep_yearly` | `0` |
| `server.backup.retention.max_backups` | `1` |
| `server.backup.retention.max_total_size` | `10%` |
| `server.baseurl` | `` |
| `server.branding.description` | `A privacy-respecting metasearch engine` |
| `server.branding.favicon` | `` |
| `server.branding.logo` | `` |
| `server.branding.tagline` | `Privacy-respecting metasearch` |
| `server.branding.title` | `Search` |
| `server.cache.db` | `0` |
| `server.cache.host` | `localhost` |
| `server.cache.min_idle` | `2` |
| `server.cache.password` | `<redacted>` |
| `server.cache.pool_size` | `10` |
| `server.cache.port` | `6379` |
| `server.cache.prefix` | `search:` |
| `server.cache.timeout` | `5s` |
| `server.cache.tls_skip_verify` | `true` when cache TLS is enabled |
| `server.cache.tls` | `false` |
| `server.cache.tls_ca` | `` |
| `server.cache.tls_cert` | `` |
| `server.cache.tls_key` | `` |
| `server.cache.ttl` | `3600` |
| `server.cache.type` | `memory` |
| `server.cache.url` | `` |
| `server.cache.username` | `` |
| `server.compliance.appi` | `false` |
| `server.compliance.ccpa` | `false` |
| `server.compliance.fedramp` | `false` |
| `server.compliance.gdpr` | `false` |
| `server.compliance.hipaa` | `false` |
| `server.compliance.iso27001` | `false` |
| `server.compliance.lgpd` | `false` |
| `server.compliance.pci_dss` | `false` |
| `server.compliance.pdpa` | `false` |
| `server.compliance.pipeda` | `false` |
| `server.compliance.soc2` | `false` |
| `server.compression.brotli` | `false` |
| `server.compression.disable_proxy` | `false` |
| `server.compression.enabled` | `true` |
| `server.compression.gzip` | `true` |
| `server.compression.level` | `5` |
| `server.compression.min_size` | `1024` |
| `server.compression.types[0]` | `text/html` |
| `server.compression.types[1]` | `text/css` |
| `server.compression.types[2]` | `text/javascript` |
| `server.compression.types[3]` | `application/javascript` |
| `server.compression.types[4]` | `application/json` |
| `server.compression.types[5]` | `application/xml` |
| `server.compression.types[6]` | `text/xml` |
| `server.cors.allowed_origins[0]` | `*` |
| `server.cors.allow_credentials` | `true` |
| `server.cors.max_age` | `86400` |
| `server.contact.abuse.email` | `` |
| `server.contact.admin.email` | `` |
| `server.contact.dpo.email` | `` |
| `server.contact.dpo.name` | `` |
| `server.contact.general.email` | `` |
| `server.contact.security.email` | `` |
| `server.daemonize` | `false` |
| `db.driver` | `sqlite` |
| `db.pool.max_idle` | `5` |
| `db.pool.max_idle_time` | `1m` |
| `db.pool.max_lifetime` | `5m` |
| `db.pool.max_open` | `25` |
| `db.url` | `` |
| `server.debug.block_profile_rate` | `1` |
| `server.debug.log_bodies` | `false` |
| `server.debug.log_cache` | `true` |
| `server.debug.log_queries` | `true` |
| `server.debug.max_body_log_size` | `10KB` |
| `server.debug.mutex_profile_fraction` | `1` |
| `server.debug.pprof` | `true` |
| `server.debug.runtime_endpoints` | `true` |
| `server.description` | `Privacy-Respecting Metasearch Engine` |
| `server.fqdn` | `` |
| `server.geoip.deny_countries` | `[]` |
| `server.geoip.allow_countries` | `[]` |
| `server.geoip.presets` | `{}` |
| `server.geoip.unknown_behavior` | `allow` |
| `server.geoip.tor_behavior` | `allow` |
| `server.group` | `search` |
| `server.healthz.root.enabled` | `false` |
| `server.https_port` | `0` |
| `server.i18n.default_language` | `en` |
| `server.i18n.enabled` | `true` |
| `server.i18n.available_languages[0]` | `en` |
| `server.i18n.available_languages[1]` | `ar` |
| `server.i18n.available_languages[2]` | `de` |
| `server.i18n.available_languages[3]` | `es` |
| `server.i18n.available_languages[4]` | `fa` |
| `server.i18n.available_languages[5]` | `fr` |
| `server.i18n.available_languages[6]` | `he` |
| `server.i18n.available_languages[7]` | `it` |
| `server.i18n.available_languages[8]` | `ja` |
| `server.i18n.available_languages[9]` | `nl` |
| `server.i18n.available_languages[10]` | `pl` |
| `server.i18n.available_languages[11]` | `pt` |
| `server.i18n.available_languages[12]` | `ru` |
| `server.i18n.available_languages[13]` | `ur` |
| `server.i18n.available_languages[14]` | `zh` |
| `server.i2p.binary` | `` |
| `server.i2p.enabled` | `false` (effective default: `true` in application containers) |
| `server.i2p.expose` | `false` |
| `server.i2p.inbound_length` | `3` |
| `server.i2p.inbound_quantity` | `5` |
| `server.i2p.outbound_length` | `3` |
| `server.i2p.outbound_quantity` | `5` |
| `server.i2p.sam_address` | `127.0.0.1:7656` |
| `server.i2p.signature_type` | `7` |
| `server.i2p.virtual_port` | `80` |
| `server.i2p.bootstrap_timeout` | `300` (30–600 seconds) |
| `server.image_proxy.enabled` | `true` |
| `server.image_proxy.max_size` | `10485760` |
| `server.image_proxy.timeout` | `30` |
| `server.limits.idle_timeout` | `120s` |
| `server.limits.max_active_requests` | CPU-scaled default (`max(32, min(4096, logical CPUs × 64))`) |
| `server.limits.max_body_size` | `10MB` |
| `server.limits.read_timeout` | `30s` |
| `server.limits.write_timeout` | `30s` |
| `server.logs.access.custom` | `` |
| `server.logs.access.filename` | `access.log` |
| `server.logs.access.format` | `apache` |
| `server.logs.access.keep` | `none` |
| `server.logs.access.log_health_checks` | `false` |
| `server.logs.access.rotate` | `monthly` |
| `server.logs.audit.custom` | `` |
| `server.logs.audit.filename` | `audit.log` |
| `server.logs.audit.group` | `` (system mode only) |
| `server.logs.audit.format` | `json` |
| `server.logs.audit.keep` | `none` |
| `server.logs.audit.rotate` | `daily` |
| `server.logs.debug.custom` | `` |
| `server.logs.debug.enabled` | `false` |
| `server.logs.debug.filename` | `debug.log` |
| `server.logs.debug.format` | `text` |
| `server.logs.debug.keep` | `none` |
| `server.logs.debug.rotate` | `weekly,50MB` |
| `server.logs.error.custom` | `` |
| `server.logs.error.filename` | `error.log` |
| `server.logs.error.format` | `text` |
| `server.logs.error.keep` | `none` |
| `server.logs.error.rotate` | `weekly,50MB` |
| `server.logs.file` | `` |
| `server.logs.format` | `` |
| `server.logs.level` | `warn` |
| `server.logs.security.custom` | `` |
| `server.logs.security.filename` | `security.log` |
| `server.logs.security.format` | `fail2ban` |
| `server.logs.security.keep` | `none` |
| `server.logs.security.rotate` | `weekly,50MB` |
| `server.logs.server.custom` | `` |
| `server.logs.server.filename` | `server.log` |
| `server.logs.server.format` | `text` |
| `server.logs.server.keep` | `none` |
| `server.logs.server.rotate` | `weekly,50MB` |
| `server.maintenance.cleanup.backup_keep_count` | `5` |
| `server.maintenance.cleanup.disk_threshold` | `90` |
| `server.maintenance.cleanup.log_retention_days` | `7` |
| `server.maintenance.notify.on_enter` | `true` |
| `server.maintenance.notify.on_exit` | `true` |
| `server.maintenance.self_healing.enabled` | `true` |
| `server.maintenance.self_healing.max_attempts` | `0` |
| `server.maintenance.self_healing.retry_interval` | `30s` |
| `server.metrics.auth.allow_unauthenticated` | `false` |
| `server.metrics.auth.tokens.grafana` | `<redacted>` |
| `server.metrics.auth.tokens.loki` | `<redacted>` |
| `server.metrics.auth.tokens.prometheus` | `<redacted>` |
| `server.metrics.enabled` | `true` |
| `server.metrics.include_runtime` | `true` |
| `server.metrics.include_system` | `true` |
| `server.metrics.root.enabled` | `true` |
| `server.mode` | `production` |
| `server.notifications.email.events.backup_complete` | `false` |
| `server.notifications.email.events.backup_failed` | `true` |
| `server.notifications.email.events.database_error` | `true` |
| `server.notifications.email.events.scheduler_error` | `true` |
| `server.notifications.email.events.security_alert` | `true` |
| `server.notifications.email.events.shutdown` | `false` |
| `server.notifications.email.events.ssl_expiring` | `true` |
| `server.notifications.email.events.ssl_renewal_failed` | `true` |
| `server.notifications.email.events.ssl_renewed` | `false` |
| `server.notifications.email.events.startup` | `false` |
| `server.notifications.email.events.update_available` | `false` |
| `server.notifications.email.events.update_failed` | `true` |
| `server.notifications.email.events.update_installed` | `true` |
| `server.notifications.email.events.update_staged` | `true` |
| `server.notifications.email.from.email` | `` |
| `server.notifications.email.from.name` | `` |
| `server.notifications.email.smtp.host` | `` |
| `server.notifications.email.smtp.password` | `<redacted>` |
| `server.notifications.email.smtp.port` | `587` |
| `server.notifications.email.smtp.tls` | `auto` |
| `server.notifications.email.smtp.username` | `` |
| `server.notifications.database_error.enabled` | `true` |
| `server.notifications.database_error.failures` | `3` |
| `server.notifications.database_error.repeat` | `24h` |
| `server.notifications.disk_low.enabled` | `true` |
| `server.notifications.disk_low.repeat` | `24h` |
| `server.notifications.disk_low.threshold_percent` | `85` |
| `server.notifications.webui.duration` | `3` |
| `server.notifications.webui.position` | `top-right` |
| `server.notifications.webui.warning_duration` | `5` |
| `server.pages.about.content` | `` |
| `server.pages.about.enabled` | `true` |
| `server.pages.contact.captcha_secret_key` | `<redacted>` |
| `server.pages.contact.captcha_site_key` | `<redacted>` |
| `server.pages.contact.captcha` | `simple` |
| `server.pages.contact.email` | `` |
| `server.pages.contact.enabled` | `true` |
| `server.pages.contact.success_message` | `Thank you for your message. We'll respond soon.` |
| `server.pages.help.content` | `` |
| `server.pages.help.enabled` | `true` |
| `server.pages.help.mcp` | `## Search tools

The live tool list above is generated from the API operations available to this request. Every MCP request requires a valid bearer token; create a linked token for the assistant with the scopes it needs. Never send the operator token.

Use \`getSearch\` or \`postApiV1Search\` to search across available engines and filter by category. Use \`getAutocomplete\` for query suggestions, and \`getInstant\` for a single instant answer. \`getCategories\` and \`getEngines\` describe the available search categories and sources. Tool schemas list each operation's accepted arguments.

Example prompt: Search for recent privacy-preserving search engine projects, then summarize the distinct results and identify their source engines.` |
| `server.pages.privacy.content` | `` |
| `server.pages.privacy.enabled` | `true` |
| `server.pages.terms.content` | `` |
| `server.pages.terms.enabled` | `false` |
| `server.pidfile` | `true` |
| `server.port` | `0` |
| `server.privacy.consent.buttons.accept` | `I Agree` |
| `server.privacy.consent.buttons.decline` | `Decline` |
| `server.privacy.consent.default_enabled` | `true` |
| `server.privacy.consent.message_if_sold` | `In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy.` |
| `server.privacy.consent.message` | `In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold.` |
| `server.privacy.consent.policy.text` | `Privacy Policy` |
| `server.privacy.consent.policy.url` | `/server/privacy` |
| `server.privacy.consent.position` | `bottom` |
| `server.privacy.consent.preferences_text` | `Manage Preferences` |
| `server.privacy.consent.show_preferences` | `true` |
| `server.privacy.consent.show_until_acknowledged` | `true` |
| `server.privacy.hash_report_ips` | `true` |
| `server.privacy.cookies.analytics.description_suffix_not_sold` | `Analytics data is anonymized and never sold.` |
| `server.privacy.cookies.analytics.description_suffix_sold` | `Analytics data may be shared with third parties.` |
| `server.privacy.cookies.analytics.description` | `Help us understand how visitors use our site to improve the experience.` |
| `server.privacy.cookies.analytics.enabled` | `true` |
| `server.privacy.cookies.essential.description` | `Required for the site to function. Includes security tokens (CSRF) and site preferences. These cookies are strictly necessary and cannot be disabled.` |
| `server.privacy.cookies.essential.enabled` | `true` |
| `server.privacy.cookies.preferences.description` | `Remember your settings such as theme (dark/light), language, and UI preferences. Disabling will reset to defaults on each visit.` |
| `server.privacy.cookies.preferences.enabled` | `true` |
| `server.privacy.data.sharing[0].condition` | `analytics` |
| `server.privacy.data.sharing[0].data` | `Anonymized: page views, browser type, country` |
| `server.privacy.data.sharing[0].when` | `Tracking configured (server.tracking.type set) AND user consents` |
| `server.privacy.data.sharing[1].condition` | `email` |
| `server.privacy.data.sharing[1].data` | `Email address, message content` |
| `server.privacy.data.sharing[1].when` | `SMTP configured for sending emails` |
| `server.privacy.data.sharing[2].condition` | `user_initiated` |
| `server.privacy.data.sharing[2].data` | `Whatever user chooses to share` |
| `server.privacy.data.sharing[2].when` | `User explicitly shares content (social buttons, exports)` |
| `server.privacy.data.sold` | `false` |
| `server.privacy.data.stored_on_server` | `true` |
| `server.privacy.retention.deletion_available` | `true` |
| `server.privacy.retention.export_available` | `true` |
| `server.privacy.retention.period` | `""` (translated built-in text; may be a scalar or per-language map) |
| `server.rate_limit.global_burst` | `240` |
| `server.rate_limit.health.requests` | `120` |
| `server.rate_limit.health.window` | `60` |
| `server.rate_limit.strict.requests` | `10` |
| `server.rate_limit.strict.window` | `900` |
| `server.rate_limit.auth_failures.requests` | `5` |
| `server.rate_limit.auth_failures.window` | `900` |
| `server.rate_limit.read.requests` | `120` |
| `server.rate_limit.read.window` | `60` |
| `server.rate_limit.write.requests` | `10` |
| `server.rate_limit.write.window` | `60` |
| `server.restore.max_archive_size` | `20GB` |
| `server.restore.max_expanded_size` | `50GB` |
| `server.restore.max_files` | `1000000` |
| `server.restore.max_path_length` | `4096` bytes |
| `scheduler.catch_up_window` | `1h` |
| `scheduler.timezone` | `America/New_York` |
| `scheduler.backup_daily.enabled` | `true` |
| `scheduler.backup_daily.schedule` | `0 2 * * *` |
| `scheduler.backup_hourly.enabled` | `false` |
| `scheduler.backup_hourly.schedule` | `@hourly` |
| `scheduler.blocklist_update.enabled` | `true` |
| `scheduler.blocklist_update.schedule` | `0 4 * * *` |
| `scheduler.blocklist_update.retry_on_fail` | `true` |
| `scheduler.blocklist_update.retry_delay` | `1h` |
| `scheduler.cve_update.enabled` | `true` |
| `scheduler.cve_update.schedule` | `0 5 * * *` |
| `scheduler.cve_update.retry_on_fail` | `true` |
| `scheduler.cve_update.retry_delay` | `5m` |
| `scheduler.database_check.enabled` | `true` |
| `scheduler.database_check.schedule` | `@every 1m` |
| `scheduler.disk_check.enabled` | `true` |
| `scheduler.disk_check.schedule` | `@every 5m` |
| `scheduler.geoip_update.enabled` | `true` |
| `scheduler.geoip_update.schedule` | `0 3 * * 0` |
| `scheduler.geoip_update.retry_on_fail` | `true` |
| `scheduler.geoip_update.retry_delay` | `1h` |
| `scheduler.health_probe.enabled` | `true` |
| `scheduler.health_probe.schedule` | `@every 30s` |
| `scheduler.healthcheck_self.enabled` | `true` |
| `scheduler.healthcheck_self.schedule` | `@every 5m` |
| `scheduler.ip_block_cleanup.enabled` | `true` |
| `scheduler.ip_block_cleanup.schedule` | `@every 1m` |
| `scheduler.keyserver_retry.enabled` | `true` |
| `scheduler.keyserver_retry.schedule` | `@every 15m` |
| `scheduler.log_rotation.enabled` | `true` |
| `scheduler.log_rotation.schedule` | `0 0 * * *` |
| `scheduler.public_ip_refresh.enabled` | `true` |
| `scheduler.public_ip_refresh.schedule` | `@every 12h` |
| `scheduler.security_cleanup.enabled` | `true` |
| `scheduler.security_cleanup.schedule` | `30 3 * * *` |
| `scheduler.ssl_renewal.enabled` | `true` |
| `scheduler.ssl_renewal.schedule` | `0 3 * * *` |
| `scheduler.token_cleanup.enabled` | `true` |
| `scheduler.token_cleanup.schedule` | `@every 15m` |
| `scheduler.tor_health.enabled` | `true` |
| `scheduler.tor_health.schedule` | `@every 10m` |
| `scheduler.i2p_health.enabled` | `true` |
| `scheduler.i2p_health.schedule` | `@every 10m` |
| `scheduler.update_check.enabled` | `true` |
| `scheduler.update_check.schedule` | `0 6 * * *` |
| `server.security.encryption_key_version` | `1` |
| `server.security.encryption_key` | `<redacted>` |
| `web.headers.clear_site_data_execution_contexts` | `false` |
| `web.headers.clear_site_data_on_consent_withdrawal` | `true` |
| `web.headers.clear_site_data_on_token_revocation` | `true` |
| `server.security.headers.coep` | `unsafe-none` |
| `server.security.headers.content_security_policy` | `default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self' https:; connect-src 'self'; media-src 'self' blob:; worker-src 'self' blob:; manifest-src 'self'; frame-src 'self'; frame-ancestors 'self'; base-uri 'self'; form-action 'self'; object-src 'none'; upgrade-insecure-requests; report-to default; report-uri /api/v1/server/reports/csp` |
| `server.security.headers.coop` | `unsafe-none` |
| `server.security.headers.corp` | `cross-origin` |
| `server.security.headers.cross_domain_policies` | `none` |
| `server.security.headers.origin_agent_cluster` | `true` |
| `server.security.headers.referrer_policy` | `strict-origin-when-cross-origin` |
| `server.security.headers.sec_fetch_validation` | `true` |
| `server.security.headers.x_content_type_options` | `nosniff` |
| `server.security.headers.x_frame_options` | `SAMEORIGIN` |
| `server.security.headers.x_xss_protection` | `1; mode=block` |
| `server.security.hsts.enabled` | `true` |
| `server.security.hsts.include_subdomains` | `true` |
| `server.security.hsts.max_age_seconds` | `63072000` |
| `server.security.hsts.preload` | `true` |
| `server.security.installation_secret_previous_expires` | `<redacted>` |
| `server.security.installation_secret_previous` | `<redacted>` |
| `server.security.installation_secret` | `<redacted>` |
| `server.security.nel.enabled` | `true` |
| `server.security.nel.include_subdomains` | `true` |
| `server.security.nel.max_age_seconds` | `2592000` |
| `server.security.nel.sample_rate` | `1` |
| `server.security.reports.retention_days` | `365` |
| `server.seo.canonical` | `true` |
| `server.seo.default_description` | `A privacy-respecting metasearch engine` |
| `server.seo.default_title` | `Search` |
| `server.seo.keywords[0]` | `search` |
| `server.seo.keywords[1]` | `privacy` |
| `server.seo.keywords[2]` | `metasearch` |
| `server.seo.noindex` | `true` |
| `server.seo.opengraph.description` | `` |
| `server.seo.opengraph.enabled` | `true` |
| `server.seo.opengraph.image` | `` |
| `server.seo.opengraph.site_name` | `Search` |
| `server.seo.opengraph.type` | `website` |
| `server.seo.title_separator` | ` - ` |
| `server.seo.twitter.card` | `summary` |
| `server.seo.twitter.creator` | `` |
| `server.seo.twitter.enabled` | `true` |
| `server.seo.twitter.site` | `` |
| `server.ssl.auto_tls` | `false` |
| `server.ssl.cert` | `` |
| `server.ssl.enabled` | `false` |
| `server.ssl.key` | `<redacted>` |
| `server.ssl.letsencrypt.challenge` | `` |
| `server.ssl.letsencrypt.dns_credentials` | `{}` |
| `server.ssl.letsencrypt.dns_provider` | `` |
| `server.ssl.letsencrypt.email` | `` |
| `server.ssl.letsencrypt.enabled` | `false` |
| `server.ssl.letsencrypt.staging` | `false` |
| `server.ssl.min_version` | `TLS1.2` |
| `server.title` | `Search` |
| `server.token` | `<redacted>` |
| `server.tokens.cookie_max_age` | `1y` |
| `server.tokens.idle_purge_days` | `0` |
| `server.tokens.max_linked` | `25` |
| `server.tor.bandwidth_burst` | `2 MB` |
| `server.tor.bandwidth_rate` | `1 MB` |
| `server.tor.binary` | `` |
| `server.tor.bootstrap_timeout` | `180` |
| `server.tor.circuit_timeout` | `60` |
| `server.tor.close_circuit_on_stream_limit` | `true` |
| `server.tor.contact_email` | `` |
| `server.tor.expose` | `false` |
| `server.tor.max_circuits` | `32` |
| `server.tor.startup_timeout` | `60` |
| `server.tor.max_monthly_bandwidth` | `100 GB` |
| `server.tor.max_streams_per_circuit` | `100` |
| `server.tor.num_intro_points` | `3` |
| `server.tor.safe_logging` | `true` |
| `server.tor.use_network` | `false` |
| `server.tor.virtual_port` | `80` |
| `server.tracking.id` | `` |
| `server.tracking.type` | `` |
| `server.tracking.url` | `` |
| `server.update.auto_install` | `false` |
| `server.update.branch` | `stable` |
| `server.update.defer_days` | `0` |
| `server.user` | `search` |
| `server.privacy.consent.message` | default disclosure text |
| `server.privacy.consent.policy.url` | `/server/privacy` |
| `web.announcements.enabled` | `true` |
| `web.reports.rate_limit_per_minute` | `60` |
| `web.reports.rate_limit_per_ip_burst` | `10` |
| `web.llms.include_endpoints` | `true` |
| `web.llms.include_schemas` | `false` |
| `web.llms.custom_sections` | `[]` |
| `web.robots.allow[0]` | `/` |
| `web.robots.allow[1]` | `/api` |
| `web.security.contact` | `` |
| `web.security.expires` | one year after initialization (UTC; generated dynamically) |
| `web.security.keyservers[0]` | `https://keys.openpgp.org` |
| `web.security.publish_pgp_key` | `true` |
| `web.security.report_url` | `https://github.com/apimgr/search/security/advisories/new` |
| `tor.contact_email` | `` |
| `tor.onion_address` | `` |
| `web.csp.frame_src_extra` | `` |
| `web.headers.honor_dnt` | `false` |

`web.llms` controls the generated `/.well-known/llms.txt` and `/llms.txt` output. Endpoint listings default on and schemas default off. Up to ten custom sections may be appended; each title is 1–80 characters and each Markdown body is at most 4096 characters. HTML is escaped and links are limited to HTTPS or relative paths.

Cookie consent is always enabled because the server uses essential cookies for owner tokens, CSRF protection, and preferences.
