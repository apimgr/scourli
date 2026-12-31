# Configuration

Scourli merges configuration from `server.yml`, optional ordered `server.d/`
drop-ins, and `secrets.yml`. Any non-secret setting may be placed in
`server.yml` or a drop-in; credentials belong in `secrets.yml`. Only the
environment variables documented below are read. Every-start environment
values override files, and command-line flags override both. Init-only
environment variables seed configuration on first run and are ignored later.
Run `scourli --maintenance config show` to print the merged values with the
source layer shown above each setting. Secret values and credential-bearing
connection URLs are masked.

## Files

Default location:
- Linux (root): `/etc/apimgr/scourli/server.yml`
- Linux (user): `~/.config/apimgr/scourli/server.yml`
- macOS (root): `/Library/Application Support/apimgr/scourli/server.yml`
- macOS (user): `~/Library/Application Support/apimgr/scourli/server.yml`
- Windows (administrator): `%ProgramData%\apimgr\scourli\config\server.yml`
- Windows (user): `%AppData%\apimgr\scourli\server.yml`
- FreeBSD (root): `/usr/local/etc/apimgr/scourli/server.yml`
- FreeBSD (user): `~/.config/apimgr/scourli/server.yml`
- Docker: `/config/scourli/server.yml`

On first run, Scourli creates a minimal `server.yml` and `secrets.yml` for
generated credentials. There is no admin web UI; configuration is file-only.

| File | Purpose |
|------|---------|
| `{config_dir}/server.yml` | Base configuration, created on first run |
| `{config_dir}/server.d/*.yml` | Optional ordered overrides; `*.yaml` files are also accepted |
| `{config_dir}/secrets.yml` | Credentials only |

## Precedence

The effective configuration is merged in this order, from lowest to highest:
built-in defaults, `server.yml`, each `server.d/*.yml` or `*.yaml` file in
byte-wise filename order, `secrets.yml`, every-start environment variables,
then command-line flags. Maps merge recursively by key. A scalar or list
replaces the lower value as a whole; lists are never appended.

For example, set `server.port` to `64580` in `server.yml`, `64581` in
`server.d/20-listener.yml`, and `64582` in `PORT`; `PORT` wins. A command-line
flag would override all three. `secrets.yml` is part of the layer order for
credential keys only and does not override this non-secret setting.

## Missing, empty, and invalid values

Missing and `null` values do not override lower layers. Empty strings, lists,
and maps also behave as missing unless the setting explicitly defines an empty
value. Invalid values are ignored with one warning naming the file, line, and
key; the lower layer applies. A malformed file contributes nothing at startup.
While the process is running, a malformed edit leaves that file's last valid
in-memory copy active. The source file is never rewritten to hide an error.

These settings define an empty value as meaningful; the behavior shown here
comes from AI.md PART 5. Other empty values fall through to the next lower
layer.

| Key | Meaning of empty |
|-----|------------------|
| `server.port` | Pick a free port in the 64xxx range on first run, then keep it. |
| `server.baseurl` | Serve from the root path. |
| `server.token` | Generate the operator token at first run and keep it in `secrets.yml`. |
| `db.driver` | Keep the SQLite default. |
| `db.url` | Use SQLite at `{db_dir}/server.db`. |
| `log.level` | Follow the configured mode. |
| `log.syslog.address` | Disable syslog forwarding. |
| `log.audit.group` | Do not grant a separate group access to the audit log. |
| `metrics.loki.url` | Disable Loki forwarding. |
| `ssl.key` | Use the key in `ssl.cert`. |
| `ssl.letsencrypt.email` | Use `contact.admin.email`. |
| `web.cors` | Send no CORS headers. |
| `web.ui.accent` | Use the built-in accent color. |
| `web.security.policy` | Use the built-in safe-harbor text. |
| `security.encryption_key` | Generate the key at first run. |
| `notify.email.smtp_host` | Autodetect a local SMTP server. |
| `notify.email.from_name` | Use the application title. |
| `notify.email.from_email` | Use `no-reply@{fqdn}`. |
| `notify.email.reply_to` | Do not set a Reply-To address. |
| `contact.admin.email` | Treat it as unset. |
| `contact.general.email` | Do not show a general contact address. |
| `update.cli_min_version` | Do not enforce a minimum CLI version. |
| `tor.contact_email` | Do not show a contact e-mail on Tor responses. |
| `tor.binary` | Detect the Tor binary automatically. |
| `i2p.binary` | Detect `i2pd` automatically. |
| `privacy.retention.period` | Show the localized built-in retention text. |
| `branding.content.{name}.body` | Omit the operator content entry and use built-in content. |

## Where changes are saved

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

Drop-ins accept only `*.yml` and `*.yaml` files in byte-wise filename order.
Hidden files, backups (`*.bak`, `*~`, `*.orig`), other extensions, and
subdirectories are ignored. Symlinked drop-ins are read through their links
only when their targets remain inside `server.d/`.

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

`proxy.trusted` accepts individual IP addresses and CIDR ranges for upstream
proxies. DNS names and malformed entries are ignored with a configuration
warning; resolve hostnames outside the server and configure their IP addresses
or CIDR ranges. `proxy.ip_header` defaults
to `auto`, which selects the first present header in this order:
`X-Forwarded-For`, `Forwarded`, `CF-Connecting-IP`, `True-Client-IP`,
`X-Real-IP`, and `X-Client-IP`. It may instead pin one of those header names;
only the pinned header is then read. Forwarded headers are honored only when the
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
`/api/{api_version}/server/help` endpoint returns localized Markdown with `title`,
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

On Tor and I2P pages, relative links and absolute links to the active overlay
host remain clickable. Links to clearnet hosts render as plain text, keeping
the visitor's browser on the overlay.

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

The username is required by the Reddit engine configuration. Outbound requests
use the server binary's canonical `scourli/{version}` User-Agent. When any
required OAuth value is missing, Reddit is omitted from searches. Search
requests use the authenticated API only.

### Server Settings

```yaml
server:
  # Example only: 64580 is a random first-run host value, not a default
  port: 64580

  # Dual-stack listener
  address: "[::]"

  # Application mode: production, development, or debug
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
HTTP, or `HTTP,HTTPS` / `HTTP:HTTPS` for dual listeners. Use `0:HTTPS` or any
falsey word in the first half for HTTPS-only mode; that mode binds no HTTP
listener and starts no HTTP redirect. Ports below `1024` require elevated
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

Preflight responses advertise the methods registered for the requested route,
plus `OPTIONS`. A preflight to an unmatched path returns `404` without CORS
headers.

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
Credential values are encrypted at rest in `secrets.yml`.

Scourli validates the provider credentials when the TLS manager starts and
reconstructs the provider immediately before each DNS-01 issuance. A startup
validation error is logged without preventing an existing valid certificate
from loading. If credentials are missing, cannot be decrypted, or become
invalid, issuance fails closed and does not switch to another ACME challenge.

TLS stays off by default. A certificate lookup runs only when HTTPS is active:
`ssl.enabled: true`, a single listener on port `443`, or the HTTPS listener in
the dual-port `server.port` form. Selecting port `443` or a dual-port value
does not turn `ssl.enabled` or Let's Encrypt on. If an HTTPS listener has no
usable certificate and Let's Encrypt is disabled, startup fails with the
checked paths; it never falls back to HTTP or creates a self-signed
certificate. HTTPS-only mode opens no HTTP listener or redirect. If HTTP-01 is
configured without an HTTP listener, Scourli uses TLS-ALPN-01 and logs one
warning; DNS-01 remains unchanged.

When both `ssl.cert` and `ssl.key` name a readable, valid pair, Scourli uses
that user-managed pair instead of automatic discovery. Otherwise it checks
these locations in order, accepting only an unexpired certificate that matches
the resolved public FQDN:

| Order | Certificate and key | Owner and renewal |
|-------|----------------------|------------------|
| 1 | `/etc/letsencrypt/live/domain/{fullchain.pem,privkey.pem}` | System-managed; Scourli does not renew it |
| 2 | `/etc/letsencrypt/live/{fqdn}/{fullchain.pem,privkey.pem}` | System-managed; Scourli does not renew it |
| 3 | `{config_dir}/ssl/letsencrypt/{fqdn}/{fullchain.pem,privkey.pem}` | Scourli-managed; renews when 30 days or fewer remain |
| 4 | `{config_dir}/ssl/local/{fqdn}/{cert.pem,key.pem}` | User-managed; manual renewal |

The daily `ssl_renewal` task checks Scourli-managed certificates at
`scheduler.ssl_renewal.schedule` (default `03:00`). The 30-day renewal window
is fixed. Let's Encrypt supports HTTP-01, TLS-ALPN-01, and DNS-01; HTTP-01
uses the existing HTTP listener and TLS-ALPN-01 the existing HTTPS listener.
Use DNS-01 when those challenge paths are unavailable or a wildcard
certificate is needed.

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
    prefix_requests: 20
    global_requests: 1000
  global_burst: 240
```

Rate limiting is always on; only its request and window limits are configurable.
Request counts and `global_burst` accept values from 1 through 1,000,000;
windows accept 1 through 86,400 seconds. The failed-authentication defaults
also include `prefix_requests: 20` and `global_requests: 1000`.
Anonymous clients are keyed by IP. Requests with a valid Bearer token are keyed
by token, while failed authentication and strict token actions use their own
per-IP or per-owner windows. Counters use the server database unless Valkey or
Redis is configured; external-cache outages fall back to persisted memory
counters.

### Logging

```yaml
log:
  level: info
  compress: false
  access:
    type: apache
    file: access.log
  audit:
    enabled: true
    type: json
    file: audit.log
    keep: none
    compress: ""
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

Access logs record the request path without its query string and retain the
full normalized client IP for investigation and abuse prevention. IPv6
addresses are never truncated or grouped by prefix.
Successful health checks are omitted unless `log_health_checks` is enabled.
Debug-only request-body and SQL logging can expose sensitive data; enable debug
logging only in a controlled environment.

Remote log delivery is disabled by default and runs asynchronously so collector
outages do not block requests. Loki sends batches to a full
`/loki/api/v1/push` URL; bearer tokens and Basic credentials belong in
`secrets.yml`, never in the URL. Syslog supports RFC 5424 over UDP, octet-counted
TCP, and TLS. Its address accepts a host, `host:port`, or an absolute Unix
socket path. A missing port defaults to `514` for UDP/TCP or `6514` for TLS;
Unix sockets use datagrams for UDP and streams for TCP, and are rejected with
TLS. TLS verifies the peer by default. Referenced CA and client
certificate files live under `config_dir/ssl/`; the client key must be mode
`0600` and is included in backups whenever configured. Each sink uses a bounded
queue and drops the newest event when full. Remote forwarding redacts sensitive
fields and configured secrets. Access, server, error, audit, and security logs
are forwarded by default; debug events reach a sink only when that sink's
`forward_debug` switch is true and debug mode is producing them.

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
  # Publish the .onion address on public surfaces only when enabled
  expose: false
```

When `use_network` is enabled, search-engine requests use the app-managed Tor
SOCKS listener. If Tor is unavailable, those requests fail closed instead of
falling back to the clearnet. User-supplied image proxy destinations use their
separate SSRF-checked transport and are never sent through the Tor client.

Named SOCKS5 chains can be assigned to individual search engines. Requests for
an engine with a selected chain fail closed if the chain is missing or cannot
connect; they never fall back to a direct connection.

Proxy chains are used only for application-owned provider requests. Visitor
input cannot select a chain or destination, and Scourli does not expose an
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
I2P settings use the root `i2p:` section. The address is omitted from public
health responses, the shared footer, the help page, and `/api/autodiscover`
unless `i2p.expose` is true. `tor.expose` applies the same rule to the Tor
address and controls the `Onion-Location` header on eligible clearnet HTML
responses.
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
1 hour, 6 hours, and 24 hours after timeouts, connection errors, HTTP 408,
429, or any 5xx response. A longer `Retry-After` value delays the next
attempt; other 3xx and 4xx responses are logged as permanent failures.
Retries reuse the same `X-Webhook-ID`, and each attempt gets a fresh
`X-Webhook-Timestamp`.

### Cache Settings

Search-result cache settings use the root `cache:` section:

```yaml
cache:
  type: memory
  ttl: 1h
```

Set `cache.type` to `none` to disable search-result caching. The health
endpoint still probes a small in-process cache so its required cache check
remains available; rate-limit counters continue to use `db` unless a
configured Redis or Valkey backend is temporarily unavailable.

The REST API uses its own `limit` parameter (default 250, maximum 250),
independent of browser result preferences.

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

Scourli and Wikipedia thumbnails are proxied through signed same-origin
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
| `PORT` | Listen port, `HTTP,HTTPS` / `HTTP:HTTPS`, or `0:HTTPS` for HTTPS-only; `--port` takes precedence, then this value, then the saved configuration | configured port (random `64000-64999` on first run) |
| `LISTEN` | Listen address; `--address` takes precedence, then this value, then the saved configuration | `[::]` |
| `MODE` | `production`, `development`, or explicit `debug` mode | `production` |
| `DEBUG` | Debug flag; `--debug` takes precedence | `false` |
| `PID_FILE` | PID file path; `--pid` takes precedence | platform default |
| `TZ` | Time zone used for server formatting | `America/New_York` |
| `NO_COLOR` | Disable ANSI color and emoji output when set to a non-empty value | unset |
| `TERM` | `dumb` disables ANSI color and terminal-control sequences and forces CLI mode | terminal-defined |
| `SCOURLI_OUTPUT_COLOR` | Server and CLI output preference (`auto`, `on`, `off`, or another truthy/falsey value) | automatic |
| `SCOURLI_OUTPUT_EMOJI` | Server and CLI emoji preference | unset (automatic) |

Any non-empty `NO_COLOR` disables both color and emojis and cannot be
overridden. `TERM=dumb` disables configured color and emojis; only
`--color=on` can enable ANSI color there. Output to pipes and files is always
plain.

Hostname resolution checks trusted-proxy URL headers, a valid request `Host`,
`DOMAIN`, `os.Hostname()`, the OS-provided `HOSTNAME`, then a public interface
IP. `DOMAIN` restricts accepted public hosts when set. `HOSTNAME` is an OS or
container value, not an application override. Saved `server.fqdn` is
informational and does not change resolution. If nothing resolves, Scourli
omits the public URL and logs one warning; it never substitutes `localhost`.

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

When `notify.email.smtp_host` is empty on first run, Scourli probes
local SMTP servers on ports 25, 465, and 587. It tries loopback, the Docker
bridge and default gateway, then the detected FQDN, public IPv4 address, and
`mail.`/`smtp.` hostnames. Each candidate must complete an SMTP EHLO handshake.
The first working host and port are used in memory for the current process;
Scourli does not write autodetected values to a configuration file, so it
repeats detection after a restart. TLS mode remains `auto`; explicitly
configured values stay saved. If no candidate responds, email features stay
disabled and startup continues. A configured host is checked at startup
instead. A failed check disables email and logs a warning; the server retries
at the next startup or configuration reload. These checks do not prevent the
server from starting.

With `SMTP_TLS=auto` (the default), port 465 uses implicit TLS. Other ports
connect in plaintext first and use STARTTLS if the server offers it. SMTP
credentials are sent only after TLS has been established. Explicit `tls`,
`starttls`, and `none` modes retain their configured behavior.
An invalid SMTP port value produces one warning and falls back to port `587`.

Email template overrides live in `{config_dir}/template/email/{template}.txt`.
Each file uses a `Subject:` line, a line containing `---`, and a plain-text body;
the server reads overrides at send time and falls back to its embedded default
when an override is missing. Invalid overrides are rejected and the embedded
default remains in use. Delete an override to restore the default. Run
`scourli --maintenance email test --dry-run` to preview and validate
all templates without sending, or `scourli --maintenance email test` to send a
test message when SMTP is available. The `security_report_ack` template is the
researcher receipt acknowledgment; it exposes only the application name, the
tracking ID, and the absolute one-shot status URL. It never includes submitted
report content and is sent once without queue retries. The
`security_report_status` template is the researcher-facing status notice; its
available data is limited to the tracking ID and status and never includes
submitted report content.
Overrides may use the shared email variables and variables documented for that
specific template. A variable belonging to a different template is rejected,
and the embedded default remains in use. Automatic request-flood alerts always
use the `security_alert` template with the fixed event value `Abuse Detection`;
they do not depend on the optional security-alert email switch.

Maintenance notifications use the `maintenance_entered`,
`self_healing_exhausted`, and `maintenance_recovered` templates. The first is
controlled by `maintenance.notify.on_enter`; recovery is controlled by
`maintenance.notify.on_exit`; the exhaustion notice is sent once when the
self-healing attempt limit is reached. These three messages require no
database and are sent only to `contact.admin.email`; there is no sender or
public-contact fallback. If the admin email is empty at exhaustion, the server
records that no message was sent in its error log and audit event.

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
| `DB_TYPE` | `sqlite`, `libsql`, `postgres`, `mysql` (`mariadb`), or `mssql`; used with the separate `DB_*` fields | `sqlite` |
| `DB_HOST` | Host for a remote database, or an absolute SQLite file path / `file:` URL | `localhost` |
| `DB_PORT` | Remote database port; empty uses the selected driver's default | unset |
| `DB_NAME` | Remote database name | `scourli` |
| `DB_USER` | Remote database username | `scourli` |
| `DB_PASSWORD` | Remote database password; saved to `secrets.yml` | unset |
| `DB_TOKEN` | libSQL authentication token; saved to `secrets.yml` | unset |
| `DATABASE_DRIVER` | Deprecated alias for `DB_TYPE`; used when `DB_TYPE` is unset | deprecated |
| `DATABASE_URL` | SQLite, libSQL, PostgreSQL, MySQL/MariaDB, or MSSQL connection string; the URL scheme selects the driver | `{data_dir}/db/server.db` |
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
| `APPLICATION_NAME` | Application title | `Scourli` |
| `APPLICATION_TAGLINE` | Application tagline | project default |

`DB_TYPE` takes precedence over its deprecated `DATABASE_DRIVER` alias. The
separate `DB_*` values seed their matching `db.*` settings only when
`DATABASE_URL` is unset; a connection URL takes precedence over the separate
host, port, name, username, and password fields. `DB_PASSWORD` and `DB_TOKEN`
are saved to `secrets.yml`.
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
`db.pool.max_open` sets its open-connection limit. Remote database drivers use
a shared connection pool and a local SQLite mirror. Server table and index
names use the `srv_` prefix on remote backends; SQL Server places them in the
`dbo` schema. Configuration and application queries use the same logical
names as SQLite.

PostgreSQL, MySQL/MariaDB, and MSSQL TLS behavior follows `db.sslmode` and the
connection-string options documented above. `db.ssl_ca`, `db.ssl_cert`, and
`db.ssl_key` configure a private CA or client certificate; relative paths
resolve inside `{config_dir}/ssl/`. These files are included in backups when
referenced. LibSQL always verifies TLS against the system trust store and has
no per-connection CA setting, so install a private CA in the host's trust
store for a self-hosted sqld certificate. Cache TLS uses its separate
`cache.tls_ca`, `cache.tls_cert`, and `cache.tls_key` settings.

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
    path: /var/lib/scourli/db/cache.db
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

### Command-scoped variables

| Variable | Read by | Description |
|----------|---------|-------------|
| `SCOURLI_BACKUP_PASSWORD` | `--maintenance restore`, `--maintenance backup test`, web/API backup verification | Password for non-interactive archive verification; the CLI prompts when unset, while web/API requests fail encrypted checks without it |
| `SCOURLI_BACKUP_PASSWORD_NEW` | `--maintenance restore` | New scheduled-backup password for an encrypted restore; otherwise the CLI prompts twice |

### Backup password

`backup.encryption.password` is stored in `secrets.yml` and supplies
the key for CLI and scheduled backup creation. Backup creation never prompts.
Restoring or testing an encrypted archive reads `SCOURLI_BACKUP_PASSWORD` when
set, otherwise it prompts in the terminal. The configured backup password is
not used for restore or test. Restoring an encrypted archive also requires a
new scheduled-backup password, read from `SCOURLI_BACKUP_PASSWORD_NEW` or
entered twice. The restore refuses an empty value and saves the new password
with the restored configuration before activating it.

```yaml
# secrets.yml
backup:
  encryption:
    password: "enc:v1:{encrypted_value}"
```

Backup retention values are validated without preventing startup. Invalid or
negative values use their defaults (`max_backups: 1`; optional keep counts: 0).
Falsey optional keep counts disable that bucket. Values above the recommended
warning thresholds are accepted and logged.

```yaml
output:
  color: auto
  emoji: true
```

Client-side (`scourli-cli` talking to a remote server):

| Variable | Description |
|----------|-------------|
| `SCOURLI_SERVER_PRIMARY` | Remote server base URL |
| `SCOURLI_TOKEN` | Client API token (never saved); takes precedence over `TOKEN` |
| `TOKEN` | Client API token when `SCOURLI_TOKEN` is unset (never saved) |
| `SCOURLI_SERVER_TIMEOUT` | Request timeout in seconds |
| `SCOURLI_OUTPUT_FORMAT` | Default output format (e.g. `table`, `json`) |
| `SCOURLI_OUTPUT_COLOR` | Color output mode (`auto`, `on`, `off`, or another truthy/falsey value) |
| `SCOURLI_OUTPUT_EMOJI` | Emoji output override (`true` or `false`) |

## Upgrading

Earlier releases used `yaml.d/`; when `server.d/` is absent, Scourli renames
that directory once. If both directories exist, `server.d/` wins. A read-only
configuration directory keeps using `yaml.d/` with a warning.

At startup, legacy configuration keys are renamed or removed in place in the
file where they were found; Scourli does not move ordinary settings between
files. Before changing a file, it writes a byte-for-byte `.bak` beside it
(for example, `server.yml.bak`). The backup is owner-only, replaced when that
file is migrated again, and never loaded as configuration. When migration
cannot write a source file, Scourli leaves it unchanged and reads supported
legacy aliases for that run with a warning. Examples include `server.tor.*`
to `tor.*`, `server.rate_limit.*` to `limit.*`, `server.logging.*` to `log.*`,
and `server.pages.*` to `page.*`.

## CLI Flags

```bash
scourli --help

Usage: scourli [options]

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
  --port PORT            Listen port, HTTP/HTTPS pair, or HTTPS-only pair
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

`scourli --help` is the authoritative and complete flag reference.


## Reference

### Notifications

Visitor notifications are limited to client-side toasts for actions taken by
that visitor and server-rendered announcement banners configured under
`web.announcements`. They never expose operator or server-internal events.
Operator events are written to structured logs and may be sent by email when
the event's `notify.email.events_*` switch is enabled and SMTP is available;
there is no notification center, history, or server-side notification store.
Scheduled task failures email immediately, then at most once per task every
24 hours while failures continue. A successful run resets the limit, and
retries do not send separate emails. Backup and SSL renewal failures use their
dedicated email templates instead of `scheduler_error`.

### Complete Configuration Defaults

The table below lists the canonical configuration keys and defaults from
AI.md PART 5. Secrets are never printed here; set them only through the
documented secret-management workflow. This index complements the operational
explanations above and follows the specification rather than legacy aliases.

Scheduler settings are in the root `scheduler:` section. It contains `timezone`,
`catch_up_window`, and one direct entry per task (there is no `tasks:` wrapper).
Each task accepts `enabled`, `schedule`, `retry_on_fail`, `retry_delay`, and
`timeout`; unless explicitly set, the deadline is the smaller of one hour and
half the gap between scheduled runs, with a ten-second minimum. It covers all
handler attempts and retry backoff. The four third-party update schedules are
randomized independently between 03:00 and 05:59 on first run and saved in
`server.yml`; GeoIP remains weekly. Only tasks marked skippable in
[AI.md PART 18](https://github.com/apimgr/scourli/blob/main/AI.md) can be disabled.
Blocklist and GeoIP retries default to `1h`; CVE retries default to `5m`.

| Key | Type | Default | Restart | Meaning |
|---|---|---|:---:|---|
| `server.port` | integer or string | `{random}` | Yes | One HTTP port, an `HTTP,HTTPS` / `HTTP:HTTPS` pair, or `0:HTTPS` / `none:HTTPS` for HTTPS-only; empty picks a free port in the 64xxx range at first run, then keeps it |
| `server.address` | string | `"[::]"` | Yes | Listen address; quote it, a bare `[::]` is a YAML list (default dual-stack) |
| `server.mode` | string | `production` | No | `production`, `development` or `debug` (explicit opt-in) |
| `server.fqdn` | string | `{hostname}` | No | Host name detected at first run, informational: `DOMAIN` fixes the public host |
| `server.api_version` | string | `v1` | No | API version prefix of `/api/{api_version}/` routes |
| `server.pid` | boolean | `true` | Yes | Create and check the PID file at start (false: none outside containers) |
| `server.daemonize` | boolean | `false` | Yes | Detach from the terminal at start (a service manager is the normal way) |
| `server.baseurl` | string | `/` | No | Path prefix when served below a sub-path; empty or `/` serves from the root |
| `server.token` | string | `(generated)` | No | Operator token (secret): generated at first run when empty, kept in `secrets.yml` |
| `config.dir` | string | `{config_dir}` | Yes | Configuration directory (`--config`, then `CONFIG_DIR`, then the platform default; the file locates itself through these, so the app never writes this key to the file, and a value an operator writes here is accepted but informational and never used to find the file) |
| `data.dir` | string | `{data_dir}` | Yes | Data directory (`--data`, then `DATA_DIR`, then this key) |
| `data.cve.source` | string | `"https://nvd.nist.gov/feeds/json/cve/2.0"` | No | Base URL of the NVD JSON 2.0 data feeds; the server verifies feed metadata and checksums and does not use an NVD API key |
| `data.trivy.enabled` | boolean | `false` | No | Aqua Trivy vulnerability database (optional, for container scanning) |
| `data.trivy.source` | string | `"ghcr.io/aquasecurity/trivy-db:2"` | No | Trivy database source (OCI layer, schema version 2) |
| `cache.dir` | string | `{cache_dir}` | Yes | Cache directory (`--cache`, then `CACHE_DIR`, then this key) |
| `cache.type` | string | `memory` | No | `none`, `memory`, `valkey` or `redis` (valkey or redis for an external cache) |
| `cache.url` | string | `""` | No | Connection URL; when set it wins over host, port, password and db |
| `cache.host` | string | `localhost` | No | Individual connection settings (alternative to url) |
| `cache.port` | integer | `6379` | No | Cache port |
| `cache.username` | string | `""` | No | ACL username (Redis 6+) |
| `cache.password` | string | `""` | No | Cache password (secret) |
| `cache.db` | integer | `0` | No | Cache database number |
| `cache.tls` | boolean | `false` | No | TLS settings (for secure connections) |
| `cache.tls_skip_verify` | boolean | `true` | No | true = accept any certificate (self-signed); a set `cache.tls_ca` with no mode stated verifies the certificate instead ("TLS", `verify-full`) |
| `cache.tls_ca` | string | `""` | No | Private CA and client certificate |
| `cache.tls_cert` | string | `""` | No | Client certificate for TLS |
| `cache.tls_key` | string | `""` | No | Client key for TLS |
| `cache.pool_size` | integer | `10` | No | Connection pool |
| `cache.min_idle` | integer | `2` | No | Minimum idle connections |
| `cache.timeout` | duration | `5s` | No | Operation timeout |
| `cache.prefix` | string | `"{project_name}:"` | No | Key prefix to avoid collisions (use unique prefix per app) |
| `cache.ttl` | duration | `1h` | No | Default TTL |
| `db.driver` | string | `sqlite` | Yes | `sqlite`, `libsql`/`turso`, `postgres`/`pgsql`/`postgresql`, `mysql`/`mariadb`, or `mssql`; empty keeps the SQLite default |
| `db.url` | string | `""` | Yes | Full connection URL; empty uses SQLite at `{db_dir}/server.db`; when set it wins over host, port, name, username and password; `${DATABASE_URL}` ties it to the environment |
| `db.token` | string | `""` | Yes | libSQL auth token (secret, kept in `secrets.yml`; "Secrets File") |
| `db.host` | string | `localhost` | Yes | Database host for remote drivers |
| `db.port` | string | `""` | Yes | Database port; empty uses the driver default (PostgreSQL `5432`, MySQL and MariaDB `3306`, SQL Server `1433`) |
| `db.name` | string | `{project_name}` | Yes | Database name |
| `db.username` | string | `{project_name}` | Yes | Database user |
| `db.password` | string | `""` | Yes | Database password (secret); `${DB_PASSWORD}` ties it to the environment |
| `db.sslmode` | string | `""` | Yes | `disable`, `prefer`, `require`, `verify-ca` or `verify-full`; empty: TLS only when the connection string asks for it |
| `db.ssl_ca` | string | `""` | Yes | Private CA file (not used by `libsql`) |
| `db.ssl_cert` | string | `""` | Yes | Client certificate file for mutual TLS |
| `db.ssl_key` | string | `""` | Yes | Client private key file for mutual TLS |
| `db.cache.path` | string | `{data_dir}/db/cache.db` | Yes | Local SQLite mirror file kept beside a remote primary database |
| `db.cache.sync_interval` | duration | `30s` | Yes | How often the mirror pulls changes from the remote |
| `db.cache.max_age` | duration | `1h` | Yes | Mirror age after which a read goes to the remote while it is reachable |
| `db.pool.max_open` | integer | `25` | Yes | Max open connections |
| `db.pool.max_idle` | integer | `5` | Yes | Max idle connections |
| `db.pool.max_lifetime` | duration | `5m` | Yes | Max connection lifetime |
| `db.pool.max_idle_time` | duration | `1m` | Yes | Max idle time before close |
| `log.dir` | string | `{log_dir}` | Yes | Log directory (`--log`, then `LOG_DIR`, then this key) |
| `log.level` | string | `""` | No | `debug`, `info`, `warn` or `error`; empty follows the mode |
| `log.access.type` | string | `apache` | No | Access log layout: `apache` (Combined), `apache_common`, `nginx`, `json` or `custom` |
| `log.access.file` | string | `access.log` | No | Access log file name inside `log.dir` |
| `log.access.custom` | string | `""` | No | Custom access layout using the `{...}` variables in AI.md PART 11; selecting `{query}` opts into logging the query string after sensitive parameter values are removed. This key takes precedence over `log.custom`, and the server appends the request ID if omitted |
| `log.error.file` | string | `error.log` | No | Error log file name inside `log.dir` |
| `log.custom` | string | `""` | No | Fallback custom access layout when `log.access.type` is `custom` and `log.access.custom` is empty |
| `log.rotate` | string | `weekly,50MB` | No | Rotation policy for every log: `never`, `daily`, `weekly`, `monthly`, `yearly`, `NMB`, `NGB`, or a time and size combined; the first reached trigger rotates |
| `log.keep` | string | `none` | No | Rotated files kept: `none` deletes immediately, `N` keeps N files, `Nd`, `Nw` and `Nm` keep by age, and `forever` never deletes |
| `log.compress` | boolean | `false` | No | Gzip rotated files for every log kind when retention keeps them; `log.audit.compress` overrides this for audit only |
| `log.access.rotate` | string | `monthly` | No | Rotation policy of the access log, overriding `log.rotate` |
| `log.server.type` | string | `text` | No | Server log format |
| `log.error.type` | string | `text` | No | Error log format |
| `log.audit.enabled` | boolean | `true` | No | Write the audit log |
| `log.audit.type` | string | `json` | No | Audit log format |
| `log.audit.rotate` | string | `daily` | No | Rotation policy of the audit log |
| `log.audit.compress` | boolean or empty | `""` | No | `true` or `false` overrides compression for the audit log; empty follows `log.compress` (only useful when audit retention keeps rotated files) |
| `log.security.type` | string | `fail2ban` | No | Security log format |
| `log.debug.enabled` | boolean | `false` | No | Debug log has an enabled flag since it's for troubleshooting only |
| `log.debug.type` | string | `text` | No | Debug log format |
| `log.protocol.{service_id}.{log_id}.file` | string | service-conventional filename | No | Unique safe basename inside `log.dir` for a declared service and stream; no path separators or traversal |
| `log.protocol.{service_id}.{log_id}.type` | string | service format default | No | Declared service-stream format; accepted values are the formats documented for that stream |
| `log.syslog.enabled` | boolean | `false` | No | requires a valid address when enabled |
| `log.syslog.forward_debug` | boolean | `false` | No | true also forwards the debug stream to this sink only |
| `log.syslog.address` | string | `""` | No | Syslog target: `host`, `host:port` (IPv6 literals use brackets), or an absolute Unix socket path; a missing port defaults to UDP/TCP `514` or TLS `6514`. Unix sockets support UDP datagrams and TCP streams only; empty disables syslog |
| `log.syslog.transport` | string | `udp` | No | `udp`, `tcp` or `tls` |
| `log.syslog.app_name` | string | `"{project_name}"` | No | Syslog APP-NAME |
| `log.syslog.facility` | string | `user` | No | Syslog facility |
| `log.syslog.tls_verify_peer` | boolean | `true` | No | Verify the syslog server certificate (TLS only) |
| `log.syslog.tls_ca_file` | string | `""` | No | CA bundle for the syslog server |
| `log.syslog.tls_client_cert_file` | string | `""` | No | Client certificate for mutual TLS to syslog |
| `log.syslog.tls_client_key_file` | string | `""` | No | Client key for mutual TLS to syslog |
| `log.audit.file` | string | `audit.log` | Yes | Audit log file name inside `log.dir` |
| `log.audit.keep` | string | `none` | No | Overrides `log.keep` for audit: `none`, `N`, `Nd`, `Nw`, `Nm`, or `forever` |
| `log.audit.group` | string | `""` | Yes | System mode: an existing group that may read the audit log; empty = none |
| `log.audit.include_user_agent` | boolean | `true` | No | Include request User-Agent values after removing controls and limiting to 256 UTF-8 bytes; omit them for system actors |
| `output.color` | string | `auto` | No | Color of the server's own terminal output: `auto`, or any truthy or falsey value (`--color`, `{PROJECT_NAME}_OUTPUT_COLOR`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `output.emoji` | string | unset | No | Truthy or falsey forces emojis on or off; unset is automatic (`{PROJECT_NAME}_OUTPUT_EMOJI`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `metrics.loki.url` | string | `""` | No | Loki push URL; empty = no Loki forwarding |
| `metrics.loki.token.push` | string | `""` | No | Bearer token sent to Loki on every push (secret, set by the operator, never generated) |
| `metrics.loki.token.pull` | string | `""` | No | Token that protects `/server/metrics/loki` (secret, generated into `secrets.yml` when unset) |
| `metrics.loki.enabled` | boolean | `false` | No | Forward logs to Loki; requires a valid `metrics.loki.url` |
| `metrics.loki.debug` | boolean | `false` | No | true also forwards the debug stream to this sink only |
| `metrics.loki.tenant` | string | `""` | No | Loki tenant ID (`X-Scope-OrgID`) |
| `metrics.loki.username` | string | `""` | No | secret for Basic authentication |
| `metrics.loki.password` | string | `""` | No | secret for Basic authentication |
| `metrics.loki.environment` | string | `""` | No | Value of the `environment` label |
| `metrics.enabled` | boolean | `true` | No | Serve the metrics endpoint |
| `metrics.root.enabled` | boolean | `true` | No | Also serve metrics at the root path |
| `metrics.allow_unauthenticated` | boolean | `false` | No | Skip metrics token checks, for firewalled internal networks only |
| `metrics.prometheus.token` | string | `""` | No | Per-service bearer tokens - generated into secrets.yml when unset |
| `metrics.grafana.token` | string | `""` | No | Bearer token for Grafana scrapes (secret) |
| `metrics.include_system` | boolean | `true` | No | Include system metrics (CPU, memory, disk) |
| `metrics.include_runtime` | boolean | `true` | No | Include runtime metrics |
| `metrics.duration_buckets` | list | `[0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10]` | No | Histogram buckets for request duration (seconds) |
| `metrics.size_buckets` | list | `[100, 1000, 10000, 100000, 1000000, 10000000]` | No | Histogram buckets for request size (bytes) |
| `ssl.enabled` | boolean | `false` | Yes | Serve HTTPS directly (false: plain HTTP behind a reverse proxy) |
| `ssl.letsencrypt.enabled` | boolean | `false` | No | Obtain and renew certificates from Let's Encrypt |
| `ssl.cert` | string | `""` | Yes | Manual certificate path (PEM, full chain; user managed, no auto-renewal); when set and loadable the pair is used INSTEAD of auto-detection |
| `ssl.key` | string | `""` | Yes | Manual private-key path (PEM); empty means the key is in the `ssl.cert` file; a key without `ssl.cert` is ignored with ONE warning; a pair that cannot be loaded is ONE warning and auto-detection applies ("Startup Never Fails") |
| `ssl.min_version` | string | `"TLS1.2"` | Yes | TLS1.2, TLS1.3 |
| `ssl.letsencrypt.email` | string | `""` | No | ACME account e-mail; empty uses `contact.admin.email` |
| `ssl.letsencrypt.challenge` | string | `http-01` | No | http-01, tls-alpn-01, dns-01 |
| `ssl.letsencrypt.staging` | boolean | `false` | No | Use staging server for testing |
| `ssl.letsencrypt.domains` | list | `[]` | No | Certificate domains |
| `ssl.letsencrypt.dns_provider` | string | `""` | No | DNS provider ID; used by the `dns-01` challenge only |
| `ssl.letsencrypt.dns_credentials` | map | `{}` | No | Provider credentials as `KEY: value` pairs (secrets) |
| `limit.read.requests` | integer | `120` | No | per minute per IP (per token when authenticated) |
| `limit.read.window` | integer | `60` | No | Window in seconds of the `read` class |
| `limit.write.requests` | integer | `10` | No | per minute per IP (per token when authenticated) |
| `limit.write.window` | integer | `60` | No | Window in seconds of the `write` class |
| `limit.health.requests` | integer | `120` | No | per minute per IP (per token when authenticated) (health/status endpoints) |
| `limit.health.window` | integer | `60` | No | Window in seconds of the `health` class |
| `limit.strict.requests` | integer | `10` | No | Token issue, reveal, rotate and revoke: requests per window |
| `limit.strict.window` | integer | `900` | No | Window in seconds of the `strict` class |
| `limit.auth_failures.requests` | integer | `5` | No | Failed authentications per IP before lockout |
| `limit.auth_failures.window` | integer | `900` | No | Window in seconds of the `auth_failures` class |
| `limit.auth_failures.prefix_requests` | integer | `20` | No | Failed comparisons against one stored `adm_`, `own_`, or `mtr_` token prefix, all IPs together |
| `limit.auth_failures.global_requests` | integer | `1000` | No | Failed attempts server-wide |
| `limit.global_burst` | integer | `240` | No | per minute per IP (per token when authenticated) (absolute ceiling across all endpoint types) |
| `limit.max_body_size` | size | `10MB` | No | Largest accepted request body |
| `limit.max_active_requests` | string | `CPU-scaled` | No | Optional override; omitted, it is `max(32, min(4096, logical CPUs × 64))` |
| `limit.read_timeout` | duration | `30s` | No | HTTP read timeout |
| `limit.write_timeout` | duration | `30s` | No | HTTP write timeout |
| `limit.idle_timeout` | duration | `120s` | No | HTTP keep-alive idle timeout |
| `compression.enabled` | boolean | `true` | No | Compress responses (gzip, brotli) when the client accepts it |
| `compression.level` | integer | `5` | No | Compression level 1-9 |
| `compression.types` | list | `[text/html, text/css, text/javascript, application/json, application/xml]` | No | MIME types to compress |
| `web.cors` | string | `"*"` | No | `*` remains literal and allows all origins without expanding from DOMAIN or learned hosts; `fqdn` adds the resolved FQDN, `remote` adds learned origins, and lists also include DOMAIN and learned origins; empty disables CORS |
| `web.hsts.enabled` | boolean | `true` | No | Send the `Strict-Transport-Security` header |
| `web.hsts.max_age_seconds` | integer | `63072000` | No | HSTS lifetime in seconds (2 years, preload-list eligible) |
| `web.hsts.include_subdomains` | boolean | `true` | No | Add `includeSubDomains` to the HSTS header |
| `web.hsts.preload` | boolean | `true` | No | Add `preload` to the HSTS header |
| `web.reports.rate_limit_per_minute` | integer | `60` | No | Public reports endpoints: refill rate per IP |
| `web.reports.rate_limit_per_ip_burst` | integer | `10` | No | Token-bucket capacity per IP |
| `web.headers.coop` | string | `"unsafe-none"` | No | Modern / privacy / cross-origin headers — see subsections below |
| `web.headers.coep` | string | `"unsafe-none"` | No | Cross-Origin-Embedder-Policy |
| `web.headers.corp` | string | `"cross-origin"` | No | Cross-Origin-Resource-Policy |
| `web.headers.origin_agent_cluster` | boolean | `true` | No | Send the `Origin-Agent-Cluster` header |
| `web.headers.cross_domain_policies` | string | `"none"` | No | X-Permitted-Cross-Domain-Policies |
| `web.headers.dns_prefetch_control` | string | `""` | No | "" = omit (browser default) |
| `web.headers.honor_sec_gpc` | boolean | `true` | No | Treat a `Sec-GPC: 1` request as an opt-out of sale and sharing |
| `web.headers.honor_dnt` | boolean | `false` | No | DNT is dead in modern browsers — off by default |
| `web.headers.sec_fetch_validation` | boolean | `true` | No | Reject cross-site state-changing requests on frontend routes only (a CSRF defense layer) |
| `web.headers.server_timing_in_debug_only` | boolean | `true` | No | never emit Server-Timing in production |
| `web.headers.clear_site_data_on_consent_withdrawal` | boolean | `true` | No | Send `Clear-Site-Data` when consent is withdrawn |
| `web.headers.clear_site_data_execution_contexts` | boolean | `false` | No | `true`: token-revocation responses also send `executionContexts`, which reloads open SPA tabs (Forget, which revokes nothing, never does) |
| `web.headers.nel_enabled` | boolean | `true` | No | Send Network Error Logging headers |
| `web.headers.nel_max_age_seconds` | integer | `2592000` | No | NEL `max_age` in seconds (30 days) |
| `web.headers.nel_include_subdomains` | boolean | `true` | No | NEL covers subdomains |
| `web.headers.nel_sample_rate` | number | `1.0` | No | 0.0..1.0 — sample failures to control volume |
| `web.csp.enabled` | boolean | `true` | No | Send the `Content-Security-Policy` header |
| `web.csp.mode` | string | `enforce` | No | enforce \| report-only |
| `web.csp.reports_enabled` | boolean | `true` | No | Accept and store CSP violation reports |
| `web.csp.reports_sample_rate` | number | `1.0` | No | Share of CSP violation reports that are stored, `0.0` to `1.0` |
| `web.robots.allow` | list | `[/, /api]` | No | `robots.txt` Allow lines |
| `web.robots.deny` | list | `[]` | No | `robots.txt` Disallow lines |
| `web.security.report_url` | string | `"https://github.com/{project_org}/{project_name}/security/advisories/new"` | No | Primary contact — GitHub private vulnerability reporting |
| `web.security.keyservers` | list | `- keys.openpgp.org` | No | PGP keyservers the security key is published to |
| `web.security.expires` | string | `"{1year}"` | No | Auto-calculated 1 year from generation |
| `web.llms.include_endpoints` | boolean | `true` | No | Auto-generate endpoint list from routes |
| `web.llms.include_schemas` | boolean | `false` | No | Include request/response schemas (verbose) |
| `web.llms.custom_sections` | list | `[]` | No | Sections appended after the generated ones, in this order |
| `web.custom_domains.enabled` | boolean | `true` | No | Accept names whose DNS points at the server (AI.md PART 14, "Custom Domains (DNS Only)") |
| `web.custom_domains.max` | integer | `50` | No | Maximum accepted names at once; `0` is unlimited. Custom-domain ACME orders are limited to one per hostname per minute and ten total per hour. |
| `web.ui.theme` | string | `dark` | No | Default theme for visitors without a theme cookie |
| `web.ui.accent` | string | `""` | No | Brand color `#RRGGBB`; empty = built-in |
| `web.announcements.enabled` | boolean | `true` | No | Show announcement banners |
| `web.announcements.messages` | list | `[]` | No | List of announcement messages |
| `web.csrf.enabled` | boolean | `true` | No | CSRF protection; disable only for an API-only deployment with no browser forms |
| `web.csrf.secure` | string | `auto` | No | `Secure` flag of the CSRF cookie: `auto` follows the scheme |
| `web.csrf.exempt_paths` | list | `[]` | No | Frontend paths exempt from CSRF (globs); `/api/**` never needs one |
| `web.headers.clear_site_data_on_token_revocation` | boolean | `true` | No | Send `Clear-Site-Data` when a token is revoked |
| `web.security.policy` | string | `""` | No | Disclosure policy page body (Markdown); empty uses the built-in safe-harbor text |
| `security.encryption_key` | string | `""` | No | Base64 key (32 bytes) for data at rest; empty = generated at first run (secret) |
| `security.encryption_key_version` | integer | `1` | No | Version of the at-rest key, raised by each rotation; kept in `secrets.yml` next to the key (not a secret itself) |
| `security.blocklists.enabled` | boolean | `true` | No | Master enable/disable for all blocklist enforcement |
| `security.blocklists.extra_sources` | list | `[]` | No | Blocklist sources the operator adds (the built-in firehol_level1 is always on) |
| `security.allowlist` | list | `[]` | No | IP/CIDR entries with optional descriptions; a bare IP string is also accepted |
| `security.reports.retention_days` | integer | `365` | No | Days closed security reports are kept |
| `security.blocked_ips` | list | `[]` | No | Permanent IP/CIDR blocks with an optional description; allowlisted clients take precedence |
| `import.max_archive_size` | string | `1G` | No | Largest archive accepted by a user-facing import (only when IDEA.md declares one) |
| `import.max_expanded_size` | string | `4G` | No | Largest total expanded size of an import |
| `import.max_files` | integer | `10000` | No | Most files in an import archive |
| `import.max_file_size` | string | `512M` | No | Largest single extracted file |
| `import.max_ratio` | integer | `100` | No | Largest expanded-to-compressed ratio (100 = 100:1) |
| `restore.max_archive_size` | size | `20GB` | No | Largest disaster-recovery archive file |
| `restore.max_expanded_size` | size | `50GB` | No | Largest total size of the expanded base plus incremental |
| `restore.max_files` | integer | `1000000` | No | Most entries in the expansion |
| `restore.max_path_length` | integer | `4096` | No | Longest entry path in bytes |
| `proxy.trusted` | list | `[]` | No | Additional IPs/CIDRs to trust (the always-trusted ranges are never listed here) |
| `proxy.ip_header` | string | `auto` | No | Header that carries the client IP |
| `url_detection.learning` | boolean | `true` | No | Enable smart domain learning |
| `url_detection.min_samples` | integer | `3` | No | Trusted-proxy requests before a learned host counts |
| `url_detection.sample_window` | duration | `5m` | No | Time window for pattern analysis (duration) |
| `url_detection.log_changes` | boolean | `true` | No | Log domain changes to application log |
| `url_detection.live_reload` | boolean | `true` | No | Allow live reload without restart |
| `token.cookie_max_age` | string | `1y` | No | Owner cookie lifetime; sliding, refreshed on use |
| `token.idle_purge_days` | integer | `0` | No | Delete owners with no resources after this many idle days; 0 = never |
| `token.max_linked` | integer | `25` | No | Most active linked tokens per owner |
| `notify.email.smtp_host` | string | `""` | No | SMTP host; empty autodetects a local server |
| `notify.email.smtp_port` | integer | `587` | No | SMTP port |
| `notify.email.smtp_username` | string | `""` | No | SMTP user |
| `notify.email.smtp_password` | string | `""` | No | SMTP password (secret) |
| `notify.email.smtp_tls` | string | `auto` | No | `auto`, `starttls`, `tls` or `none` |
| `notify.email.from_name` | string | `""` | No | Sender name; empty = the application title |
| `notify.email.from_email` | string | `""` | No | Sender address; empty = `no-reply@{fqdn}` |
| `notify.email.reply_to` | string | `""` | No | Reply-To address of outgoing e-mail; empty = none |
| `notify.database_error.enabled` | boolean | `true` | No | Notify on repeated database errors |
| `notify.database_error.failures` | integer | `3` | No | Failures before notifying |
| `notify.database_error.repeat` | duration | `24h` | No | Minimum time between repeats |
| `notify.disk_low.enabled` | boolean | `true` | No | Notify when free disk space is low |
| `notify.disk_low.threshold_percent` | integer | `85` | No | Used-space percent that triggers it |
| `notify.disk_low.repeat` | duration | `24h` | No | Minimum time between repeats |
| `notify.webui.position` | string | `top-right` | No | Toast position |
| `notify.webui.duration` | integer | `3` | No | Success and info toast seconds (0 = manual) |
| `notify.webui.warning_duration` | integer | `5` | No | Warning toast seconds (0 = manual) |
| `notify.email.events_startup` | boolean | `false` | No | E-mail on startup |
| `notify.email.events_shutdown` | boolean | `false` | No | E-mail on shutdown |
| `notify.email.events_backup_complete` | boolean | `false` | No | E-mail on backup complete |
| `notify.email.events_backup_failed` | boolean | `true` | No | E-mail on backup failed |
| `notify.email.events_ssl_expiring` | boolean | `true` | No | E-mail on ssl expiring |
| `notify.email.events_ssl_renewed` | boolean | `false` | No | E-mail on ssl renewed |
| `notify.email.events_ssl_renewal_failed` | boolean | `true` | No | E-mail on ssl renewal failed |
| `notify.email.events_security_alert` | boolean | `true` | No | E-mail on security alert |
| `notify.email.events_scheduler_error` | boolean | `true` | No | E-mail on scheduler error |
| `notify.email.events_update_available` | boolean | `false` | No | E-mail on update available |
| `notify.email.events_update_installed` | boolean | `true` | No | E-mail on update installed |
| `notify.email.events_update_failed` | boolean | `true` | No | E-mail on update failed |
| `notify.email.events_update_staged` | boolean | `true` | No | E-mail on update staged |
| `notify.email.events_ip_blocked` | boolean | `false` | No | E-mail on an IP block (through the `security_alert` template) |
| `contact.admin.email` | string | `"webmaster@{fqdn}"` | No | Server-internal recipient (RFC 2142 role mailbox, never public); empty is the same as unset. |
| `contact.admin.webhooks_telegram` | string | `""` | No | Telegram webhook URL for admin contact messages |
| `contact.admin.webhooks_discord` | string | `""` | No | Discord webhook URL for admin contact messages |
| `contact.admin.webhooks_slack` | string | `""` | No | Slack webhook URL for admin contact messages |
| `contact.admin.webhooks_generic` | string | `""` | No | Generic webhook URL for admin contact messages |
| `contact.security.email` | string | `"security@{fqdn}"` | No | RFC 2142 standard role mailbox |
| `contact.security.webhooks_telegram` | string | `""` | No | Telegram webhook URL for security contact messages |
| `contact.security.webhooks_discord` | string | `""` | No | Discord webhook URL for security contact messages |
| `contact.security.webhooks_slack` | string | `""` | No | Slack webhook URL for security contact messages |
| `contact.security.webhooks_generic` | string | `""` | No | Generic webhook URL for security contact messages |
| `contact.abuse.email` | string | `""` | No | RFC 2142 standard role mailbox is abuse@{fqdn} — opt in explicitly |
| `contact.abuse.webhooks_telegram` | string | `""` | No | Telegram webhook URL for abuse contact messages |
| `contact.abuse.webhooks_discord` | string | `""` | No | Discord webhook URL for abuse contact messages |
| `contact.abuse.webhooks_slack` | string | `""` | No | Slack webhook URL for abuse contact messages |
| `contact.abuse.webhooks_generic` | string | `""` | No | Generic webhook URL for abuse contact messages |
| `contact.dpo.name` | string | `""` | No | Data protection officer name |
| `contact.dpo.email` | string | `""` | No | Data protection officer e-mail |
| `contact.general.email` | string | `""` | No | General contact e-mail; empty = none |
| `contact.general.webhooks_telegram` | string | `""` | No | Telegram webhook URL for general contact messages |
| `contact.general.webhooks_discord` | string | `""` | No | Discord webhook URL for general contact messages |
| `contact.general.webhooks_slack` | string | `""` | No | Slack webhook URL for general contact messages |
| `contact.general.webhooks_generic` | string | `""` | No | Generic webhook URL for general contact messages |
| `scheduler.geoip_update.enabled` | boolean | `true` | No | Run the geoip update task |
| `scheduler.geoip_update.schedule` | string | random minute on Sunday from 03:00 to 05:59, saved at first run | No | Cron expression or `@every {duration}` |
| `scheduler.geoip_update.retry_on_fail` | boolean | `true` | No | Retry the geoip update task after a failure |
| `scheduler.geoip_update.retry_delay` | duration | `1h` | No | Wait before the retry |
| `scheduler.cookie_key_rotation.schedule` | string | `"20 3 * * *"` | No | Daily check for the 90-day cookie signing key rotation; this required task cannot be disabled and failed rotations retry at the next scheduled run |
| `scheduler.blocklist_update.enabled` | boolean | `true` | No | Run the blocklist update task |
| `scheduler.blocklist_update.schedule` | string | random minute from 03:00 to 05:59, saved at first run | No | Cron expression or `@every {duration}` |
| `scheduler.blocklist_update.retry_on_fail` | boolean | `true` | No | Retry the blocklist update task after a failure |
| `scheduler.blocklist_update.retry_delay` | duration | `1h` | No | Wait before the retry |
| `scheduler.cve_update.enabled` | boolean | `true` | No | Run the cve update task |
| `scheduler.cve_update.schedule` | string | random minute from 03:00 to 05:59, saved at first run | No | Cron expression or `@every {duration}` |
| `scheduler.cve_update.retry_on_fail` | boolean | `true` | No | Retry the cve update task after a failure |
| `scheduler.cve_update.retry_delay` | duration | `5m` | No | Wait before the retry |
| `scheduler.log_rotation.enabled` | boolean | `true` | No | Run the log rotation task |
| `scheduler.log_rotation.schedule` | string | `"0 0 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.token_cleanup.enabled` | boolean | `true` | No | Run the token cleanup task |
| `scheduler.token_cleanup.schedule` | string | `"@every 15m"` | No | Cron expression or `@every {duration}` |
| `scheduler.backup_daily.enabled` | boolean | `true` | No | Run the backup daily task |
| `scheduler.backup_daily.schedule` | string | `"0 2 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.ssl_renewal.enabled` | boolean | `true` | No | Run the ssl renewal task |
| `scheduler.ssl_renewal.schedule` | string | `"0 3 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.healthcheck_self.enabled` | boolean | `true` | No | GET the server health endpoint over the bound loopback listener every five minutes (200 and maintenance 503 succeed; 10-second timeout) |
| `scheduler.healthcheck_self.schedule` | string | `"@every 5m"` | No | Cron expression or `@every {duration}` |
| `scheduler.tor_health.enabled` | boolean | `true` | No | Run the tor health task |
| `scheduler.tor_health.schedule` | string | `"@every 10m"` | No | Cron expression or `@every {duration}` |
| `scheduler.{id}.timeout` | duration | Smaller of `1h` and half the gap between runs, with a `10s` minimum | No | Per-task run deadline covering handler attempts and retry backoff; when it expires, the run fails with the configured timeout |
| `scheduler.timezone` | string | `America/New_York` | No | Timezone of scheduled tasks |
| `scheduler.catch_up_window` | duration | `1h` | No | Catch-up window |
| `scheduler.update_check.schedule` | string | random minute from 03:00 to 05:59, saved at first run | No | Cron expression or `@every {duration}` |
| `scheduler.update_check.enabled` | boolean | `true` | No | Run the update check task |
| `scheduler.public_ip_refresh.schedule` | string | `"@every 12h"` | No | Cron expression or `@every {duration}` |
| `scheduler.public_ip_refresh.enabled` | boolean | `true` | No | Run the public ip refresh task |
| `scheduler.keyserver_retry.schedule` | string | `"@every 15m"` | No | Cron expression or `@every {duration}` |
| `scheduler.keyserver_retry.enabled` | boolean | `true` | No | Run the keyserver retry task |
| `scheduler.backup_hourly.schedule` | string | `"@hourly"` | No | Cron expression or `@every {duration}` |
| `scheduler.backup_hourly.enabled` | boolean | `false` | No | Run the backup hourly task |
| `scheduler.database_check.schedule` | string | `"@every 1m"` | No | Cron expression or `@every {duration}` |
| `scheduler.disk_check.schedule` | string | `"@every 5m"` | No | Cron expression or `@every {duration}` |
| `scheduler.security_cleanup.enabled` | boolean | `true` | No | Run the security cleanup task |
| `scheduler.security_cleanup.schedule` | string | `"30 3 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.ip_block_cleanup.enabled` | boolean | `true` | No | Run the ip block cleanup task |
| `scheduler.ip_block_cleanup.schedule` | string | `"@every 1m"` | No | Cron expression or `@every {duration}` |
| `scheduler.health_probe.enabled` | boolean | `true` | No | Run the health probe task |
| `scheduler.health_probe.schedule` | string | `"@every 30s"` | No | Cron expression or `@every {duration}` |
| `scheduler.i2p_health.enabled` | boolean | `true` | No | Run the i2p health task |
| `scheduler.i2p_health.schedule` | string | `"@every 10m"` | No | Cron expression or `@every {duration}` |
| `scheduler.disk_check.enabled` | boolean | `true` | No | Run the disk check task |
| `scheduler.database_check.enabled` | boolean | `true` | No | Run the database check task |
| `maintenance.self_healing.retry_interval` | duration | `30s` | No | Time between recovery attempts |
| `maintenance.self_healing.max_attempts` | integer | `0` | No | Attempts before giving up; 0 = unlimited |
| `maintenance.cleanup.disk_threshold` | integer | `90` | No | Start cleanup above this used-disk percent |
| `maintenance.cleanup.log_retention_days` | integer | `7` | No | Days of logs kept by cleanup |
| `maintenance.notify.on_enter` | boolean | `true` | No | Notify when maintenance mode starts |
| `maintenance.notify.on_exit` | boolean | `true` | No | Notify when maintenance mode ends |
| `backup.dir` | string | `{backup_dir}` | Yes | Backup directory (`--backup`, then `BACKUP_DIR`, then this key) |
| `backup.encryption.password` | string | `""` | No | Backup password (secret, kept in `secrets.yml`); when set, backups are encrypted with it |
| `backup.encryption.enabled` | boolean | `false` | No | Derived and read-only: `true` exactly when a backup password is set |
| `backup.retention.max_backups` | integer | `1` | No | Most backups kept (1-365) |
| `backup.retention.keep_weekly` | integer | `0` | No | Weekly backups kept (0-52) |
| `backup.retention.keep_monthly` | integer | `0` | No | Monthly backups kept (0-12) |
| `backup.retention.keep_yearly` | integer | `0` | No | Yearly backups kept (0-10) |
| `backup.retention.max_total_size` | string | `"10%"` | No | Hard cap on the total size of all backups |
| `cli.binary_download.dir` | string | `{data_dir}/cli` | No | Directory holding the release files the server distributes (a directory: a change needs a restart) |
| `cli.binary_download.require_auth` | boolean | `false` | No | `true`: the CLI binary download needs an `Authorization: Bearer` token; `false`: it is public |
| `update.branch` | string | `stable` | No | Release channel |
| `update.auto_install` | boolean | `false` | No | Install updates the update check finds (false: notify only) |
| `update.defer_days` | integer | `0` | No | Adopt a release only after it is this many days old (0-365) |
| `update.cli_min_version` | string | `""` | No | Lowest CLI version the server accepts; empty = no minimum |
| `tor.enabled` | boolean | `true` | No | Truthy or falsy: start the hidden service when the `tor` binary exists; false never starts Tor |
| `tor.contact_email` | string | `""` | No | E-mail shown on Tor responses; empty = none |
| `tor.binary` | string | `""` | No | Path to Tor binary (auto-detected if empty) Leave empty for auto-detection (recommended) |
| `tor.expose` | boolean | `false` | No | Publish the `.onion` address on public health, footer, help, autodiscovery, and eligible clearnet HTML responses |
| `tor.use_network` | boolean | `false` | No | Send outbound requests through Tor |
| `i2p.enabled` | boolean | `false` | No | Truthy or falsy; the default is true in an application container and false elsewhere |
| `i2p.expose` | boolean | `false` | No | Publish the `.b32.i2p` address on public health, footer, help, and autodiscovery surfaces |
| `i2p.binary` | string | `""` | No | Path of `i2pd`; empty = detect |
| `i2p.sam_address` | string | `""` | No | External SAM bridge `host:port`, used only when no `i2pd` binary exists |
| `geoip.deny_countries` | list | `[]` | No | Block assigned ISO 3166-1 alpha-2 codes; invalid or unassigned codes are removed with a warning |
| `geoip.allow_countries` | list | `[]` | No | Allow only assigned ISO 3166-1 alpha-2 codes (wins over deny); invalid or unassigned codes are removed with a warning |
| `geoip.unknown_behavior` | string | `allow` | No | `allow` or `block` requests whose successful lookup has no country |
| `geoip.tor_behavior` | string | `allow` | No | `allow` or `block` requests classified as Tor by the active onion Host |
| `geoip.content_restrictions` | map | `{}` | No | Must remain empty: this project has no eligible stable public content resources; non-empty entries are removed with a warning |
| `geoip.presets` | map | `{}` | No | Named country lists reused in allow and deny; invalid or unassigned codes are removed with a warning |
| `privacy.data.sold` | boolean | `false` | No | Declare that user data is sold (true selects the sale notice) |
| `privacy.data.stored_on_server` | boolean | `true` | No | Where is user data stored? All data on this server (not third-party cloud) |
| `privacy.data.sharing` | list | `[{condition: analytics, when: "Tracking configured (tracking.type set) AND user consents", data: "Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it"}, {condition: email, when: "SMTP configured for sending emails", data: "Email address, message content"}, {condition: user_initiated, when: "User explicitly shares content (social buttons, exports)", data: "Whatever user chooses to share"}]` | No | When data MAY be shared with third parties |
| `privacy.retention.period` | string | `""` | No | How long user data is kept (shown on the privacy page; empty = the translated built-in text) |
| `privacy.retention.export_available` | boolean | `true` | No | Can users export their data? |
| `privacy.retention.deletion_available` | boolean | `true` | No | Can users delete their account? |
| `privacy.consent.show_until_acknowledged` | boolean | `true` | No | Show the banner until the visitor acts |
| `privacy.consent.message` | string | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold."` | No | Non-essential cookies and tracking are OPT-IN |
| `privacy.consent.message_if_sold` | string | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy."` | No | Banner message when `privacy.data.sold` is `true` (dynamic) |
| `privacy.consent.policy_text` | string | `"Privacy Policy"` | No | Privacy policy link |
| `privacy.consent.policy_url` | string | `"/server/privacy"` | No | Privacy policy URL |
| `privacy.consent.policy_version` | string | `"1"` | No | Policy version recorded with every consent event |
| `privacy.consent.buttons_decline` | string | `"Decline"` | No | Decline button text |
| `privacy.consent.buttons_accept` | string | `"I Agree"` | No | Accept button text |
| `privacy.consent.show_preferences` | boolean | `true` | No | Show "Manage Preferences" link for granular control |
| `privacy.consent.preferences_text` | string | `"Manage Preferences"` | No | Preferences link text |
| `privacy.cookies.preferences_enabled` | boolean | `true` | No | Offer the preferences cookie category |
| `privacy.cookies.analytics_enabled` | boolean | `true` | No | Offer the analytics cookie category |
| `privacy.third_party.services` | list | `[]` | No | Third-party disclosures; an entry with the same service name overrides the automatic row, and an empty `policy_url` is shown as unavailable |
| `compliance.gdpr` | boolean | `false` | No | All disabled by default - enable individually |
| `compliance.ccpa` | boolean | `false` | No | Declare CCPA compliance |
| `compliance.hipaa` | boolean | `false` | No | Declare HIPAA compliance |
| `compliance.soc2` | boolean | `false` | No | Declare SOC2 compliance |
| `compliance.pci_dss` | boolean | `false` | No | Declare PCI_DSS compliance |
| `compliance.iso27001` | boolean | `false` | No | Declare ISO27001 compliance |
| `compliance.fedramp` | boolean | `false` | No | Declare FEDRAMP compliance |
| `compliance.lgpd` | boolean | `false` | No | Declare LGPD compliance |
| `compliance.pipeda` | boolean | `false` | No | Declare PIPEDA compliance |
| `compliance.appi` | boolean | `false` | No | Declare APPI compliance |
| `compliance.pdpa` | boolean | `false` | No | Declare PDPA compliance |
| `tracking.type` | string | `""` | No | `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare` or `none` |
| `tracking.id` | string | `""` | No | Tracking/Site ID (format depends on type) |
| `tracking.url` | string | `""` | No | Self-hosted analytics URL (required for matomo, piwik, owa, umami) |
| `third_party.maps.enabled` | boolean | `false` | No | The project's source sets the default |
| `third_party.maps.provider` | string | `openstreetmap` | No | openstreetmap or custom |
| `third_party.maps.tile_url` | string | `"https://tile.openstreetmap.org/{z}/{x}/{y}.png"` | No | Map tile URL template |
| `third_party.maps.attribution` | string | `"© OpenStreetMap contributors"` | No | Map attribution text |
| `third_party.maps.proxy` | boolean | `false` | No | `true`: the server fetches the tiles and no browser contacts the provider (required for Tor and I2P visitors) |
| `third_party.maps.geocoder_url` | string | `"https://nominatim.openstreetmap.org"` | No | Geocoder URL |
| `branding.title` | string | `"{app_name}"` | No | Display name from IDEA.md `app_name` (falls back to `project_name`) |
| `branding.tagline` | string | `""` | No | Short slogan: one string, or a map of language tag to string |
| `branding.description` | string | `""` | No | Longer description for SEO/about |
| `branding.favicon` | string | `""` | No | https URL, data |
| `branding.logo` | string | `""` | No | https URL, data |
| `branding.content.{name}.format` | string | `md` | No | `md` (default), `html` or `txt`; `header` and `footer` are `html` only. `{name}` is `header`, `about`, `privacy`, `terms` or `footer` ("Page Content") |
| `branding.content.{name}.body` | string | (empty) | No | One string for every language, or a map from language code to string with an optional `default` key (`{ default: ..., fr: ... }`); empty or absent means no entry: the built-in content alone |
| `seo.keywords` | list | `[]` | No | Meta keywords (list) |
| `seo.author` | string | `""` | No | Author/organization name |
| `seo.og_image` | string | `""` | No | OpenGraph image URL for social sharing |
| `seo.twitter_handle` | string | `""` | No | Twitter @handle for cards |
| `seo.title_separator` | string | `" - "` | No | Separator between the title and the tagline in <title> |
| `seo.meta_tags` | map | `{}` | No | Extra <meta name="..." content="..."> tags |
| `seo.canonical` | string | `""` | No | Absolute https URL that replaces the request origin in canonical and og:url links |
| `seo.noindex` | boolean | `false` | No | true = every page is marked noindex,nofollow (a private instance) |
| `seo.opengraph.enabled` | boolean | `true` | No | false = no og:* tags |
| `seo.opengraph.type` | string | `website` | No | og:type |
| `seo.opengraph.site_name` | string | `""` | No | og:site_name |
| `seo.twitter.enabled` | boolean | `true` | No | false = no twitter:* tags |
| `seo.twitter.card` | string | `summary_large_image` | No | summary or summary_large_image |
| `seo.twitter.creator` | string | `""` | No | @handle of the content creator |
| `seo.verification.google` | string | `""` | No | Google Search Console verification code |
| `seo.verification.bing` | string | `""` | No | Bing Webmaster Tools |
| `seo.verification.yandex` | string | `""` | No | Yandex Webmaster |
| `seo.verification.baidu` | string | `""` | No | Baidu Webmaster |
| `seo.verification.pinterest` | string | `""` | No | Pinterest verification |
| `seo.verification.facebook` | string | `""` | No | Facebook domain verification |
| `seo.verification.custom` | list | `[]` | No | Custom meta tags (see below) |
| `seo.sitemap.max_urls` | integer | `50000` | No | Sitemap protocol limit |
| `seo.sitemap.include_images` | boolean | `false` | No | Add <image:image> entries for each page's images (see "Sitemap images") |
| `seo.feed.max_items` | integer | `50` | No | Entries per feed |
| `seo.feed.title` | string | `""` | No | Channel/feed title |
| `page.contact.enabled` | boolean | `true` | No | Enable the report form (security, abuse, DMCA, privacy) |
| `page.contact.captcha` | string | `simple` | No | Captcha type: `simple`, `recaptcha` or `hcaptcha` |
| `page.contact.captcha_site_key` | string | `""` | No | Provider keys, required only for recaptcha and hcaptcha (ignored for simple) |
| `page.contact.captcha_secret_key` | string | `""` | No | Captcha secret (secret) |
| `page.contact.success_message` | string | `"Thank you for your message. We'll respond soon."` | No | Success message after form submission |
| `page.help.content` | string | `""` | No | Help page content (markdown supported) Project-specific - must be defined per application |
| `page.help.mcp` | string | `""` | No | MCP help section (#project), appended after the base MCP help sections |
| `i18n.default_language` | string | `en` | No | Language used when the visitor has no preference |
| `i18n.available_languages` | list | `[en, es, fr, de, it, ar]` | No | Languages offered in the language picker (enabled languages); the shown default is the required minimum, and every extra locale the project embeds and registers is added to it |
| `debug.pprof` | boolean | `true` | No | Serve pprof under `/debug/pprof/` in debug mode |
| `debug.log_queries` | boolean | `true` | No | Log SQL queries in debug mode |
| `debug.log_cache` | boolean | `true` | No | Log cache operations in debug mode |
| `debug.log_bodies` | boolean | `false` | No | Log request and response bodies in debug mode |
| `debug.max_body_log_size` | size | `10KB` | No | Largest body logged |
| `debug.block_profile_rate` | integer | `1` | No | Block profile rate (0 = off) |
| `debug.mutex_profile_fraction` | integer | `1` | No | Mutex profile fraction (0 = off) |
| `debug.runtime_endpoints` | boolean | `true` | No | Serve runtime endpoints in debug mode |
| `healthz.root.enabled` | boolean | `false` | No | Also mount `/healthz` on the same handler as `/server/healthz` |

### Project-specific keys from IDEA.md

These credentials extend the server key reference for Scourli-specific
providers. They are optional; an unavailable provider is omitted or reports an
unknown reputation result as described below.

| Key | Type | Default | Restart | Meaning |
|---|---|---|:---:|---|
| `engines.reddit.client_id` | string | `unset` | No | Reddit OAuth application client ID; required before Reddit search is available |
| `engines.reddit.contact_username` | string | `unset` | No | Required operator Reddit username; outbound User-Agent follows the server binary identity |
| `engines.reddit.client_secret` | string (secret) | `unset` | No | Reddit OAuth application secret; keep in `secrets.yml` |
| `search.safe.google_safe_browsing_api_key` | string (secret) | `unset` | No | Optional Google Safe Browsing credential for domain reputation checks; keep in `secrets.yml` |
| `search.safe.phishtank_api_key` | string (secret) | `unset` | No | Optional PhishTank credential for domain reputation checks; keep in `secrets.yml` |
| `search.widgets.tracking.api_key` | string (secret) | `unset` | No | Optional 17TRACK credential for live package status; keep in `secrets.yml`. Without it, tracking number detection and carrier links stay local |

`web.llms` controls the generated `/.well-known/llms.txt` and `/llms.txt` output. Endpoint listings default on and schemas default off. Up to ten custom sections may be appended; each title is 1–80 characters and each Markdown body is at most 4096 characters. HTML is escaped and links are limited to HTTPS or relative paths.

Cookie consent is always enabled because the server uses essential cookies for owner tokens, CSRF protection, and preferences.
