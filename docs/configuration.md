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

The canonical configuration keys follow AI.md PART 5: `server.*` contains
process identity and listener settings; other settings use their named
sections such as `cache.*`, `db.*`, `log.*`, `privacy.*`, and `web.*`. The
sections below document settings with additional operational requirements;
the server validates configuration on load and reports invalid values without
exposing secrets. Invalid individual values use their lower-layer values or
built-in defaults with a warning. Configuration files are secured to 0600 and
`server.d/` to 0700. A drop-in that remains group- or world-writable when
permissions cannot be fixed is ignored. Read-only files with restrictive
permissions are used with one warning. Drop-in symlinks are followed only
when their targets remain inside `server.d/`.

`proxy.additional` accepts IP addresses, CIDR ranges, and DNS names for
upstream proxies. `proxy.client_ip_header` defaults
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
determines TLS when a URL is set; otherwise `cache.tls` controls it.
TLS defaults to accepting an unverified certificate. Set
`cache.tls_skip_verify: false` or configure `tls_ca` to verify the
certificate chain and host. `tls_cert` and `tls_key` configure a client
certificate; relative TLS file paths resolve inside `{config_dir}/ssl/`.
The CA, client certificate, and client key files are included in backups when
referenced, even if `--include-ssl` is omitted.

Credentials and key material are stored in the owner-only `secrets.yml` next
to `server.yml`, not in the ordinary configuration files.

MCP is always enabled and has no configuration switch.

`page.help.content` accepts a Markdown string for every language or a
language map. A map uses the request's resolved language, then its `default`
entry; when neither is available, the built-in help page is used. Invalid
content is reset to the built-in page with one configuration warning. The
`/api/v1/server/help` endpoint returns localized Markdown with `title`,
`content`, `format: markdown`, and the registry-ordered help `pages` list.

### Privacy settings

The root `privacy:` section controls the consent banner, optional cookie
categories, `/server/privacy`, and CCPA disclosure. Non-essential cookies and
tracking are opt-in; the essential category is fixed and has no configuration
key. When `privacy.data.sold` is false, the privacy page shows a no-sale notice;
when true, it offers the CCPA opt-out form. Empty banner labels use the
visitor's translated locale text. Configured text is plain text and is escaped
when rendered.

Privacy values are validated at startup and every hot reload. Invalid values
fall through to the next configuration layer or the built-in default with one
warning naming the key. Consent text and retention periods are limited to 2000
characters; sharing fields to 500; button and preferences labels to 40; policy
text to 80; policy versions to 1–32 ASCII letters, digits, dots, underscores,
or hyphens. Policy URLs must be a single-slash relative path or HTTPS. At most
20 sharing entries and 50 third-party services are allowed; service labels and
data descriptions are limited to 200 characters and service policy links must
use HTTPS. The server retains full client IP addresses in its own logs and
security records for investigation and blocking; it does not send the address
to analytics providers.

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

`branding.logo`, `branding.favicon`, and `seo.og_image`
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
`seo.verification`. Provider values are checked against the format and
length required by AI.md; invalid values are ignored with a configuration
warning. Custom tags accept exactly the `name` or `property` attribute plus a
non-empty `content` value of at most 256 characters; invalid entries are
omitted. Values are escaped by the HTML template before rendering.

```yaml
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
`cli` settings and `update` settings in the merged configuration.

```yaml
cli:
  binary_download:
    dir: "{data_dir}/cli"
    require_auth: false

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
  # Example only: 64580 is a random first-run host value, not a default
  port: 64580

  # Dual-stack listener
  address: "[::]"

  # Application mode: production or development
  mode: production

  # Public URL path prefix for the application
  baseurl: "/"

  # Fully qualified domain name (detected at first run)
  fqdn: "search.example.com"

  api_version: v1
  pid: true
  daemonize: false

  # Operator token (auto-generated on first run)
  token: ""
```

Without a saved port, a host install selects an available port in `64000-64999`
and stores it; an application container defaults to port `80`. Set one port for
HTTP, or `HTTP,HTTPS` for dual listeners. Ports below `1024` require elevated
privileges; an interactive run may offer to relaunch with elevation, while a
port of `1024` or higher runs without it.

### Request Limits

`limit.max_active_requests` caps executing request handlers. When
omitted, the cap is `max(32, min(4096, logical CPUs × 64))`. A configured value
must be from 1 through 65,536; invalid values warn and use the default. At the
cap, new requests receive HTTP 503 with `Retry-After: 1` and are rejected
immediately without a waiting queue. Changing the cap takes effect on config
reload without interrupting requests already in progress.

```yaml
limit:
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

`web.cors` controls cross-origin access. Its default `"*"` allows every
origin; credentials are not emitted for a wildcard origin. Set `fqdn`,
`remote`, or an explicit origin list to restrict access, or set it to an empty
value to disable CORS headers. Trusted proxy hosts are handled as specified in
AI.md PART 16.

```yaml
web:
  cors: "*"
```

### SSL/TLS Settings

```yaml
ssl:
  enabled: false
  cert: ""
  key: ""
  min_version: TLS1.2
  auto_tls: false
  letsencrypt:
    enabled: false
    email: "operator@example.com"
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
limit:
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
log:
  level: info
  access:
    type: apache
    file: access.log
  audit:
    enabled: true
    type: json
    file: audit.log
    keep: none
    group: ""
  syslog:
    enabled: false
    address: ""
    transport: udp
    tls_verify_peer: true

metrics:
  loki:
    enabled: false
    url: ""
    tenant: ""
    username: ""
    password: ""
    token:
      push: ""
      pull: ""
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
are forwarded by default; debug forwarding follows `log.debug.enabled`.

### Compliance standards

Each supported standard is independently disabled by default. Enabling any
standard requires encrypted backups and makes the compliance report show its
effective retention controls.

Audit log retention uses `log.audit.keep` (or the shared log default
when unset). Enabling GDPR, CCPA, SOC 2, or PCI DSS raises retention to at
least one year; HIPAA raises it to six years; ISO 27001 raises it to three
years. The longest minimum among enabled standards applies, even when the
configured keep value is shorter. `forever` remains in effect.

```yaml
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

Tor settings use the root `tor:` section in `server.yml`.

```yaml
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
proxy:
  chains:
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
`I2P_ENABLED=true|false` seeds `i2p.enabled`; later changes to the
environment variable are ignored. Set `i2p.enabled` in `server.yml` to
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
I2P settings use the root `i2p:` section; its address is omitted from
`/api/autodiscover` unless `i2p.expose` is true.
If managed `i2pd` does not open its SAM port during startup, the server makes
three additional attempts after 30, 60, and 120 seconds. After those fail, the
eepsite remains unavailable until the scheduled `i2p_health` task (every ten
minutes) tries again. Loss of an established SAM session uses its separate
5-second-to-5-minute exponential recovery schedule.
When a persisted I2P destination is available, email templates receive it as
`{i2p_address}` and `http://{i2p_address}` as `{i2p_url}`; both remain empty
before the destination is available or when I2P is disabled.

```yaml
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
page:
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
`contact.<role>.webhooks_{telegram,discord,slack,mattermost,pushover,gotify,generic}`
in `server.yml`; keep signing secrets in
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

cache:
  type: memory
  ttl: 1h
```

Set `cache.type` to `none` to disable search-result caching. The health
endpoint still probes a small in-process cache so its required cache check
remains available; rate-limit counters continue to use `db` unless a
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
metrics:
  enabled: true
  root:
    enabled: true
  allow_unauthenticated: false
  prometheus:
    token: ""
  grafana:
    token: ""
  loki:
    token:
      pull: ""
  include_system: true
  include_runtime: true
```

Metrics are enabled by default. Prometheus, Grafana, and Loki status each use a
generated bearer token from `secrets.yml`; send it only in `Authorization: Bearer ...`.
Query-string tokens are rejected.
The root `/metrics` aliases are enabled by default. Set
`metrics.root.enabled: false` to disable them. The
`allow_unauthenticated` option is only for a firewalled internal network.

See [Integrations](integrations.md) for a Prometheus scrape example.
The `/server/metrics/loki` endpoint reports local outbound Loki delivery state;
it does not contact Loki or expose log content or destination details.

### Image Proxy

Search and Wikipedia thumbnails are proxied through signed same-origin
`/image-proxy` URLs to prevent third-party tracking and open-relay use. The
proxy accepts public HTTPS sources on port 443, rejects redirects and private
or reserved IP addresses, and serves validated PNG, JPEG, GIF, or WebP images.
The response limit is 10 MiB and the request timeout is 30 seconds; the
browser referrer is never forwarded to the image source. AI.md defines no
`server.yml` setting for this behavior.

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
`url_detection`. Learning defaults to enabled, requires three samples
within five minutes before inferring a wildcard, and updates URL/CORS state
immediately. Only host headers from configured or built-in trusted proxies are
observed. A configured multi-domain list takes precedence; with one `DOMAIN`,
only learned subdomains of its base domain are accepted. Set `learning: false`
to disable observation or `live_reload: false` to keep learned patterns from
affecting inferred base and wildcard values. A trusted forwarded host still
controls the URL for its own request.

```yaml
url_detection:
  learning: true
  min_samples: 3
  sample_window: 5m
  log_changes: true
  live_reload: true
```

### SMTP initialization and autodetection

When `notify.email.smtp_host` is empty on first run, Search probes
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
PID file, and `server.pid: false` disables PID-file handling outside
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
| `I2P_ENABLED` | Initial value for `i2p.enabled` | false outside containers; container default applies when unset |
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
`cache.tls_ca` setting is separate.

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

`backup.encryption.password` is stored in `secrets.yml` and supplies
the key for CLI and scheduled backup creation. Backup creation never prompts.
Restoring or testing an encrypted archive reads `SEARCH_BACKUP_PASSWORD` when
set, otherwise it prompts in the terminal. The configured backup password is
not used for restore or test.

```yaml
# secrets.yml
backup:
  encryption:
    password: "{strong_password}"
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

The table below lists the canonical configuration keys and defaults from
AI.md PART 5. Secrets are never printed here; set them only through the
documented secret-management workflow. This index complements the operational
explanations above and follows the specification rather than legacy aliases.

Scheduler settings are in the root `scheduler:` section. It contains `timezone`,
`catch_up_window`, and one direct entry per task (there is no `tasks:` wrapper).
Each task accepts `enabled`, `schedule`, `retry_on_fail`, `retry_delay`, and
`timeout`; task timeouts default to `1h`. Only tasks marked skippable in
[AI.md PART 18](https://github.com/apimgr/search/blob/main/AI.md) can be disabled.
Blocklist and GeoIP retries default to `1h`; CVE retries default to `5m`.

| Key | Default |
|---|---|
| `server.port` | `{random}` |
| `server.address` | `"[::]"` |
| `server.mode` | `production` |
| `server.fqdn` | `{hostname}` |
| `server.api_version` | `v1` |
| `server.pid` | `true` |
| `server.daemonize` | `false` |
| `server.baseurl` | `/` |
| `server.token` | `(generated)` |
| `config.dir` | `{config_dir}` |
| `data.dir` | `{data_dir}` |
| `data.cve.source` | `"https://services.nvd.nist.gov/rest...` |
| `data.cve.api_key` | `""` |
| `data.trivy.enabled` | `false` |
| `data.trivy.source` | `"ghcr.io/aquasecurity/trivy-db:2"` |
| `cache.dir` | `{cache_dir}` |
| `cache.type` | `memory` |
| `cache.url` | `""` |
| `cache.host` | `localhost` |
| `cache.port` | `6379` |
| `cache.username` | `""` |
| `cache.password` | `""` |
| `cache.db` | `0` |
| `cache.tls` | `false` |
| `cache.tls_skip_verify` | `true` |
| `cache.tls_ca` | `""` |
| `cache.tls_cert` | `""` |
| `cache.tls_key` | `""` |
| `cache.pool_size` | `10` |
| `cache.min_idle` | `2` |
| `cache.timeout` | `5s` |
| `cache.prefix` | `"{project_name}:"` |
| `cache.ttl` | `1h` |
| `db.driver` | `sqlite` |
| `db.url` | `""` |
| `db.token` | `""` |
| `db.cache.path` | `{data_dir}/db/cache.db` |
| `db.cache.sync_interval` | `30s` |
| `db.cache.max_age` | `1h` |
| `db.pool.max_open` | `25` |
| `db.pool.max_idle` | `5` |
| `db.pool.max_lifetime` | `5m` |
| `db.pool.max_idle_time` | `1m` |
| `log.dir` | `{log_dir}` |
| `log.level` | `""` |
| `log.access.type` | `apache` |
| `log.access.file` | `access.log` |
| `log.error.file` | `error.log` |
| `log.custom` | `""` |
| `log.rotate` | `weekly,50MB` |
| `log.keep` | `none` |
| `log.access.rotate` | `monthly` |
| `log.server.type` | `text` |
| `log.error.type` | `text` |
| `log.audit.enabled` | `true` |
| `log.audit.type` | `json` |
| `log.audit.rotate` | `daily` |
| `log.audit.compress` | `false` |
| `log.security.type` | `fail2ban` |
| `log.debug.enabled` | `false` |
| `log.debug.type` | `text` |
| `log.syslog.enabled` | `false` |
| `log.syslog.forward_debug` | `false` |
| `log.syslog.address` | `""` |
| `log.syslog.transport` | `udp` |
| `log.syslog.app_name` | `"{project_name}"` |
| `log.syslog.facility` | `user` |
| `log.syslog.tls_verify_peer` | `true` |
| `log.syslog.tls_ca_file` | `""` |
| `log.syslog.tls_client_cert_file` | `""` |
| `log.syslog.tls_client_key_file` | `""` |
| `log.audit.file` | `audit.log` |
| `log.audit.keep` | `none` |
| `log.audit.group` | `""` |
| `log.audit.include_user_agent` | `true` |
| `log.include_debug` | `false` |
| `output.color` | `auto` |
| `output.emoji` | unset |
| `metrics.loki.url` | `""` |
| `metrics.loki.token.push` | `""` |
| `metrics.loki.token.pull` | `""` |
| `metrics.loki.enabled` | `false` |
| `metrics.loki.debug` | `false` |
| `metrics.loki.tenant` | `""` |
| `metrics.loki.username` | `""` |
| `metrics.loki.password` | `""` |
| `metrics.loki.environment` | `""` |
| `metrics.enabled` | `true` |
| `metrics.root.enabled` | `true` |
| `metrics.allow_unauthenticated` | `false` |
| `metrics.prometheus.token` | `""` |
| `metrics.grafana.token` | `""` |
| `metrics.include_system` | `true` |
| `metrics.include_runtime` | `true` |
| `metrics.duration_buckets` | `[0.001, 0.005, 0.01, 0.025, 0.05, 0...` |
| `metrics.size_buckets` | `[100, 1000, 10000, 100000, 1000000,...` |
| `ssl.enabled` | `false` |
| `ssl.letsencrypt.enabled` | `false` |
| `ssl.cert` | `""` |
| `ssl.key` | `""` |
| `ssl.min_version` | `"TLS1.2"` |
| `ssl.letsencrypt.email` | `""` |
| `ssl.letsencrypt.challenge` | `http-01` |
| `ssl.letsencrypt.staging` | `false` |
| `ssl.letsencrypt.domains` | `[]` |
| `ssl.letsencrypt.dns_provider` | `""` |
| `ssl.letsencrypt.dns_credentials_{NAME}` | (provider) |
| `ssl.letsencrypt.dns_credentials` | `{}` |
| `ssl.letsencrypt.dns_credentials_DNSUPDATE_NAMESERVER` | `"ns1.example.com:53"` |
| `ssl.letsencrypt.dns_credentials_DNSUPDATE_TSIG_KEY` | `"acme"` |
| `ssl.letsencrypt.dns_credentials_DNSUPDATE_TSIG_ALGORITHM` | `"hmac-sha256."` |
| `ssl.letsencrypt.dns_credentials_DNSUPDATE_TSIG_SECRET` | `"{base64_secret}"` |
| `limit.read.requests` | `120` |
| `limit.read.window` | `60` |
| `limit.write.requests` | `10` |
| `limit.write.window` | `60` |
| `limit.health.requests` | `120` |
| `limit.health.window` | `60` |
| `limit.strict.requests` | `10` |
| `limit.strict.window` | `900` |
| `limit.auth_failures.requests` | `5` |
| `limit.auth_failures.window` | `900` |
| `limit.auth_failures.prefix_requests` | `20` |
| `limit.auth_failures.global_requests` | `1000` |
| `limit.global_burst` | `240` |
| `limit.max_body_size` | `10MB` |
| `limit.max_active_requests` | `CPU-scaled` |
| `limit.read_timeout` | `30s` |
| `limit.write_timeout` | `30s` |
| `limit.idle_timeout` | `120s` |
| `compression.enabled` | `true` |
| `compression.level` | `5` |
| `compression.types` | `- text/html - text/css - text/javas...` |
| `web.cors` | `"*"` |
| `web.hsts.enabled` | `true` |
| `web.hsts.max_age_seconds` | `63072000` |
| `web.hsts.include_subdomains` | `true` |
| `web.hsts.preload` | `true` |
| `web.reports.rate_limit_per_minute` | `60` |
| `web.reports.rate_limit_per_ip_burst` | `10` |
| `web.headers.coop` | `"unsafe-none"` |
| `web.headers.coep` | `"unsafe-none"` |
| `web.headers.corp` | `"cross-origin"` |
| `web.headers.origin_agent_cluster` | `true` |
| `web.headers.cross_domain_policies` | `"none"` |
| `web.headers.dns_prefetch_control` | `""` |
| `web.headers.honor_sec_gpc` | `true` |
| `web.headers.honor_dnt` | `false` |
| `web.headers.sec_fetch_validation` | `true` |
| `web.headers.server_timing_in_debug_only` | `true` |
| `web.headers.clear_site_data_on_consent_withdrawal` | `true` |
| `web.headers.clear_site_data_execution_contexts` | `false` |
| `web.headers.nel_enabled` | `true` |
| `web.headers.nel_max_age_seconds` | `2592000` |
| `web.headers.nel_include_subdomains` | `true` |
| `web.headers.nel_sample_rate` | `1.0` |
| `web.csp.enabled` | `true` |
| `web.csp.mode` | `enforce` |
| `web.csp.reports_enabled` | `true` |
| `web.csp.reports_sample_rate` | `1.0` |
| `web.robots.allow` | `- / - /api` |
| `web.robots.deny` | `- /server/{admin_path}` |
| `web.security.report_url` | `"https://github.com/{project_org}/{...` |
| `web.security.keyservers` | `- keys.openpgp.org` |
| `web.security.expires` | `"{1year}"` |
| `web.llms.include_endpoints` | `true` |
| `web.llms.include_schemas` | `false` |
| `web.llms.custom_sections` | `[]` |
| `web.ui.theme` | `dark` |
| `web.ui.accent` | `""` |
| `web.announcements.enabled` | `true` |
| `web.announcements.messages` | `[]` |
| `web.csrf.enabled` | `true` |
| `web.csrf.secure` | `auto` |
| `web.csrf.exempt_paths` | `[]` |
| `web.headers.clear_site_data_on_token_revocation` | `true` |
| `web.security.policy` | `""` |
| `security.encryption_key` | `""` |
| `security.encryption_key_version` | `1` |
| `security.blocklists.enabled` | `true` |
| `security.blocklists.extra_sources` | `[]` |
| `security.allowlist` | `# IPv4 - cidr: 10.0.0.0/8 descripti...` |
| `security.reports.retention_days` | `365` |
| `security.blocked_ips` | `[]` |
| `import.max_archive_size` | `1G` |
| `import.max_expanded_size` | `4G` |
| `import.max_files` | `10000` |
| `import.max_file_size` | `512M` |
| `import.max_ratio` | `100` |
| `restore.max_archive_size` | `20GB` |
| `restore.max_expanded_size` | `50GB` |
| `restore.max_files` | `1000000` |
| `restore.max_path_length` | `4096` |
| `proxy.trusted` | `[]` |
| `proxy.ip_header` | `auto` |
| `url_detection.learning` | `true` |
| `url_detection.min_samples` | `3` |
| `url_detection.sample_window` | `5m` |
| `url_detection.log_changes` | `true` |
| `url_detection.live_reload` | `true` |
| `token.cookie_max_age` | `1y` |
| `token.idle_purge_days` | `0` |
| `token.max_linked` | `25` |
| `notify.email.smtp_host` | `""` |
| `notify.email.smtp_port` | `587` |
| `notify.email.smtp_username` | `""` |
| `notify.email.smtp_password` | `""` |
| `notify.email.smtp_tls` | `auto` |
| `notify.email.from_name` | `""` |
| `notify.email.from_email` | `""` |
| `notify.email.reply_to` | `""` |
| `notify.database_error.enabled` | `true` |
| `notify.database_error.failures` | `3` |
| `notify.database_error.repeat` | `24h` |
| `notify.disk_low.enabled` | `true` |
| `notify.disk_low.threshold_percent` | `85` |
| `notify.disk_low.repeat` | `24h` |
| `notify.webui.position` | `top-right` |
| `notify.webui.duration` | `3` |
| `notify.webui.warning_duration` | `5` |
| `notify.email.events_startup` | `false` |
| `notify.email.events_shutdown` | `false` |
| `notify.email.events_backup_complete` | `false` |
| `notify.email.events_backup_failed` | `true` |
| `notify.email.events_ssl_expiring` | `true` |
| `notify.email.events_ssl_renewed` | `false` |
| `notify.email.events_ssl_renewal_failed` | `true` |
| `notify.email.events_security_alert` | `true` |
| `notify.email.events_scheduler_error` | `true` |
| `notify.email.events_update_available` | `false` |
| `notify.email.events_update_installed` | `true` |
| `notify.email.events_update_failed` | `true` |
| `notify.email.events_update_staged` | `true` |
| `notify.email.events_ip_blocked` | `false` |
| `contact.admin.email` | `"webmaster@{fqdn}"` |
| `contact.admin.webhooks_telegram` | `""` |
| `contact.admin.webhooks_discord` | `""` |
| `contact.admin.webhooks_slack` | `""` |
| `contact.admin.webhooks_generic` | `""` |
| `contact.security.email` | `"security@{fqdn}"` |
| `contact.security.webhooks_telegram` | `""` |
| `contact.security.webhooks_discord` | `""` |
| `contact.security.webhooks_slack` | `""` |
| `contact.security.webhooks_generic` | `""` |
| `contact.abuse.email` | `""` |
| `contact.abuse.webhooks_telegram` | `""` |
| `contact.abuse.webhooks_discord` | `""` |
| `contact.abuse.webhooks_slack` | `""` |
| `contact.abuse.webhooks_generic` | `""` |
| `contact.dpo.name` | `""` |
| `contact.dpo.email` | `""` |
| `contact.general.email` | `""` |
| `contact.general.webhooks_telegram` | `""` |
| `contact.general.webhooks_discord` | `""` |
| `contact.general.webhooks_slack` | `""` |
| `contact.general.webhooks_generic` | `""` |
| `scheduler.geoip_update.enabled` | `true` |
| `scheduler.geoip_update.schedule` | `"0 3 * * 0"` |
| `scheduler.geoip_update.retry_on_fail` | `true` |
| `scheduler.geoip_update.retry_delay` | `1h` |
| `scheduler.blocklist_update.enabled` | `true` |
| `scheduler.blocklist_update.schedule` | `"0 4 * * *"` |
| `scheduler.blocklist_update.retry_on_fail` | `true` |
| `scheduler.blocklist_update.retry_delay` | `1h` |
| `scheduler.cve_update.enabled` | `true` |
| `scheduler.cve_update.schedule` | `"0 5 * * *"` |
| `scheduler.cve_update.retry_on_fail` | `true` |
| `scheduler.cve_update.retry_delay` | `5m` |
| `scheduler.log_rotation.enabled` | `true` |
| `scheduler.log_rotation.schedule` | `"0 0 * * *"` |
| `scheduler.token_cleanup.enabled` | `true` |
| `scheduler.token_cleanup.schedule` | `"@every 15m"` |
| `scheduler.backup_daily.enabled` | `true` |
| `scheduler.backup_daily.schedule` | `"0 2 * * *"` |
| `scheduler.ssl_renewal.enabled` | `true` |
| `scheduler.ssl_renewal.schedule` | `"0 3 * * *"` |
| `scheduler.healthcheck_self.enabled` | `true` |
| `scheduler.healthcheck_self.schedule` | `"@every 5m"` |
| `scheduler.tor_health.enabled` | `true` |
| `scheduler.tor_health.schedule` | `"@every 10m"` |
| `scheduler.timezone` | `America/New_York` |
| `scheduler.catch_up_window` | `1h` |
| `scheduler.update_check.schedule` | `"0 6 * * *"` |
| `scheduler.update_check.enabled` | `true` |
| `scheduler.public_ip_refresh.schedule` | `"@every 12h"` |
| `scheduler.public_ip_refresh.enabled` | `true` |
| `scheduler.keyserver_retry.schedule` | `"@every 15m"` |
| `scheduler.keyserver_retry.enabled` | `true` |
| `scheduler.backup_hourly.schedule` | `"@hourly"` |
| `scheduler.backup_hourly.enabled` | `false` |
| `scheduler.database_check.schedule` | `"@every 1m"` |
| `scheduler.disk_check.schedule` | `"@every 5m"` |
| `scheduler.security_cleanup.enabled` | `true` |
| `scheduler.security_cleanup.schedule` | `"30 3 * * *"` |
| `scheduler.ip_block_cleanup.enabled` | `true` |
| `scheduler.ip_block_cleanup.schedule` | `"@every 1m"` |
| `scheduler.health_probe.enabled` | `true` |
| `scheduler.health_probe.schedule` | `"@every 30s"` |
| `scheduler.i2p_health.enabled` | `true` |
| `scheduler.i2p_health.schedule` | `"@every 10m"` |
| `scheduler.disk_check.enabled` | `true` |
| `scheduler.database_check.enabled` | `true` |
| `maintenance.self_healing.retry_interval` | `30s` |
| `maintenance.self_healing.max_attempts` | `0` |
| `maintenance.cleanup.disk_threshold` | `90` |
| `maintenance.cleanup.log_retention_days` | `7` |
| `maintenance.notify.on_enter` | `true` |
| `maintenance.notify.on_exit` | `true` |
| `backup.dir` | `{backup_dir}` |
| `backup.encryption.password` | `""` |
| `backup.encryption.enabled` | `true` |
| `backup.retention.max_backups` | `1` |
| `backup.retention.keep_weekly` | `0` |
| `backup.retention.keep_monthly` | `0` |
| `backup.retention.keep_yearly` | `0` |
| `backup.retention.max_total_size` | `"10%"` |
| `cli.binary_download.dir` | `{data_dir}/cli` |
| `cli.binary_download.require_auth` | `false` |
| `update.branch` | `stable` |
| `update.auto_install` | `false` |
| `update.defer_days` | `0` |
| `update.cli_min_version` | `""` |
| `tor.enabled` | `true` |
| `tor.contact_email` | `""` |
| `tor.binary` | `""` |
| `tor.expose` | `false` |
| `tor.use_network` | `false` |
| `i2p.enabled` | `false` |
| `i2p.expose` | `false` |
| `i2p.binary` | `""` |
| `i2p.sam_address` | `""` |
| `geoip.deny_countries` | `[]` |
| `geoip.allow_countries` | `[]` |
| `geoip.unknown_behavior` | `allow` |
| `geoip.tor_behavior` | `allow` |
| `geoip.content_restrictions` | `{}` |
| `geoip.presets` | `{}` |
| `privacy.data.sold` | `false` |
| `privacy.data.stored_on_server` | `true` |
| `privacy.data.sharing` | `- condition: "analytics" when: "Tra...` |
| `privacy.retention.period` | `""` |
| `privacy.retention.export_available` | `true` |
| `privacy.retention.deletion_available` | `true` |
| `privacy.consent.show_until_acknowledged` | `true` |
| `privacy.consent.message` | `"In accordance with the EU GDPR law...` |
| `privacy.consent.message_if_sold` | `"In accordance with the EU GDPR law...` |
| `privacy.consent.policy_text` | `"Privacy Policy"` |
| `privacy.consent.policy_url` | `"/server/privacy"` |
| `privacy.consent.policy_version` | `"1"` |
| `privacy.consent.buttons_decline` | `"Decline"` |
| `privacy.consent.buttons_accept` | `"I Agree"` |
| `privacy.consent.show_preferences` | `true` |
| `privacy.consent.preferences_text` | `"Manage Preferences"` |
| `privacy.cookies.preferences_enabled` | `true` |
| `privacy.cookies.analytics_enabled` | `true` |
| `privacy.third_party.services` | `[]` |
| `compliance.gdpr` | `false` |
| `compliance.ccpa` | `false` |
| `compliance.hipaa` | `false` |
| `compliance.soc2` | `false` |
| `compliance.pci_dss` | `false` |
| `compliance.iso27001` | `false` |
| `compliance.fedramp` | `false` |
| `compliance.lgpd` | `false` |
| `compliance.pipeda` | `false` |
| `compliance.appi` | `false` |
| `compliance.pdpa` | `false` |
| `tracking.type` | `""` |
| `tracking.id` | `""` |
| `tracking.url` | `""` |
| `third_party.maps.enabled` | `false` |
| `third_party.maps.provider` | `openstreetmap` |
| `third_party.maps.tile_url` | `"https://tile.openstreetmap.org/{z}...` |
| `third_party.maps.attribution` | `"© OpenStreetMap contributors"` |
| `third_party.maps.proxy` | `false` |
| `third_party.maps.geocoder_url` | `"https://nominatim.openstreetmap.org"` |
| `branding.title` | `"{project_name}"` |
| `branding.tagline` | `""` |
| `branding.description` | `""` |
| `branding.favicon` | `""` |
| `branding.logo` | `""` |
| `branding.content.{name}.format` | `md` |
| `branding.content.{name}.body` | (empty) |
| `seo.keywords` | `[]` |
| `seo.author` | `""` |
| `seo.og_image` | `""` |
| `seo.twitter_handle` | `""` |
| `seo.title_separator` | `" - "` |
| `seo.meta_tags` | `{}` |
| `seo.canonical` | `""` |
| `seo.noindex` | `false` |
| `seo.opengraph.enabled` | `true` |
| `seo.opengraph.type` | `website` |
| `seo.opengraph.site_name` | `""` |
| `seo.twitter.enabled` | `true` |
| `seo.twitter.card` | `summary_large_image` |
| `seo.twitter.creator` | `""` |
| `seo.verification.google` | `""` |
| `seo.verification.bing` | `""` |
| `seo.verification.yandex` | `""` |
| `seo.verification.baidu` | `""` |
| `seo.verification.pinterest` | `""` |
| `seo.verification.facebook` | `""` |
| `seo.verification.custom` | `[]` |
| `seo.sitemap.max_urls` | `50000` |
| `seo.sitemap.include_images` | `false` |
| `seo.feed.max_items` | `50` |
| `seo.feed.title` | `""` |
| `page.contact.enabled` | `true` |
| `page.contact.captcha` | `simple` |
| `page.contact.captcha_site_key` | `""` |
| `page.contact.captcha_secret_key` | `""` |
| `page.contact.success_message` | `"Thank you for your message. We'll ...` |
| `page.help.content` | `""` |
| `page.help.mcp` | `""` |
| `i18n.default_language` | `en` |
| `i18n.available_languages` | `[en, es, fr, de, it, ar]` |
| `debug.pprof` | `true` |
| `debug.log_queries` | `true` |
| `debug.log_cache` | `true` |
| `debug.log_bodies` | `false` |
| `debug.max_body_log_size` | `10KB` |
| `debug.block_profile_rate` | `1` |
| `debug.mutex_profile_fraction` | `1` |
| `debug.runtime_endpoints` | `true` |
| `healthz.root.enabled` | `false` |

`web.llms` controls the generated `/.well-known/llms.txt` and `/llms.txt` output. Endpoint listings default on and schemas default off. Up to ten custom sections may be appended; each title is 1–80 characters and each Markdown body is at most 4096 characters. HTML is escaped and links are limited to HTTPS or relative paths.

Cookie consent is always enabled because the server uses essential cookies for owner tokens, CSRF protection, and preferences.
