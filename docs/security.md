# Security

Scourli is designed with security and privacy as primary concerns. This document outlines the security model and best practices.

## Security Model

### Authentication

- **Operator token** (`server.token` in `secrets.yml`) — auto-generated on first run; gates operator management endpoints
- **Per-resource tokens** — for search alerts and webhooks; stored as SHA-256 hashes
- **Owner and linked tokens** — owner-scoped credentials with persisted `read`, `read-write`, or `global` scope; linked tokens default to `read-write`, and token management requires the primary token's `global` scope
- **Bearer token authentication** for all protected API access
- **CSRF protection** on all cookie-authenticated browser forms
- **Rate limiting** to prevent abuse

There is no admin web UI, no login form, no session management, and no user accounts. Configuration is entirely file-based via `server.yml`.

### Transport Security

- **TLS/SSL** encryption
- **Let's Encrypt** integration (HTTP-01, TLS-ALPN-01, DNS-01)
- **HSTS** headers when SSL is enabled
- Dual-port HTTP requests use a safe `308 Permanent Redirect` to the configured HTTPS port. HTTP-01 challenges and loopback health checks remain on HTTP. Requests matched to the configured Tor or I2P address also remain on HTTP and do not receive HSTS.
- **Preference cookies** (`theme`, `lang`, and `{project_name}_pref_*`) use
  SameSite=Lax and remain JavaScript-readable so the preference controls work.
  They are set only with preferences consent and are Secure on HTTPS requests.
- **Owner-token cookies** are HttpOnly, Secure on HTTPS, and SameSite=Strict.
- A newly issued owner token is shown only on the page reached by its `303` response. A signed, destination-scoped, one-use cookie authorizes that page load; its nonce is persisted in `server.db`, and the response uses `Cache-Control: no-store`.
- **CSRF cookies** are JavaScript-readable for the double-submit flow and use
  SameSite=Strict, with Secure governed by the CSRF configuration.

CSRF values are stateless signed double-submit tokens. Each contains a 32-byte
random nonce and a 32-byte HMAC-SHA-256, encoded as 86-character unpadded
base64url. The HMAC uses the `csrf_token_secret` application secret and binds
the token to the current owner-token cookie. That secret is persisted in
`server.db`, rotates when `server.token` is regenerated, and rotates every 180
days.

### Security Headers

Scourli sets the following security headers on every response:

| Header | Value |
|--------|-------|
| `X-Frame-Options` | `SAMEORIGIN` |
| `X-Content-Type-Options` | `nosniff` |
| `X-XSS-Protection` | `1; mode=block` |
| `Referrer-Policy` | `strict-origin-when-cross-origin` |
| `Content-Security-Policy` | Restrictive policy |
| `Permissions-Policy` | All sensors locked; tracking proposals locked |

`Server-Timing` is emitted only when explicit debug mode is active. It reports
request-local database, template-render, and total durations for the browser's
network panel. Production responses never include this header, including error
responses.

### Public Response Sanitization

Public JSON serializers and rendered-page data use a shared output sanitizer.
JSON models expose only explicitly tagged fields; fields tagged `private`,
`internal`, or `sensitive` are omitted. Sensitive query parameters are removed
from URL fields, internal addresses and filesystem paths are redacted, and
message, sample, URL, and stack fields are bounded. Production output drops
fields tagged `dev_only`. Dynamic response objects use an explicit field
allow-list, so unexpected keys are discarded before encoding. State-changing
and credential-sensitive responses have a 100 ms minimum response time to
reduce timing-based enumeration.

The authenticated `/debug/vars` response is restricted to documented runtime
variable names before serialization; it does not expose arbitrary expvar names
or process arguments. Prometheus and Grafana metrics keep their required wire
formats while applying the same string sanitization before the response is
written.

Direct and instant answer HTML uses a separate allowlist that retains safe
same-origin forms, buttons, and the generated SVG primitives used by widgets.
It removes script, style, event-handler attributes, foreign SVG content, and
data-URL images before the template marks the content safe.

### Privacy

- **Full client IP retention** — access, security, audit, rate-limit, and abuse records retain the full normalized client IP; IPv6 addresses are never truncated or grouped by prefix
- **Third-party disclosure** — Scourli does not send the raw client IP in its
  server-side analytics data. A browser-connected third party may receive the
  visitor's network address; enabled services and data sent are listed on the
  privacy page. This includes the default RSS feeds and the remote providers
  used by the crypto, stock, sports, and nutrition widgets.
- **Debug logging** — request-body and SQL logging can expose sensitive data and should only be enabled in a controlled environment
- **Consent-based analytics** — analytics runs only when configured and after
  the visitor opts in; Scourli does not fingerprint visitors
- **Consent controls** — visitors can change preference and analytics consent from the privacy page; the granular dialog also submits as a normal form when JavaScript is unavailable
- **Image proxy** to prevent third-party tracking of search results
- **Encrypted backups** (AES-256-GCM, Argon2id KDF)

## Best Practices

### Enable SSL

Always use SSL in production:

```yaml
ssl:
  enabled: true
  letsencrypt:
    enabled: true
    email: "operator@example.com"
    domains:
      - "search.example.com"
```

### Operator Token

The operator token is auto-generated on first run and stored in `secrets.yml` with mode `0600`. Keep the secrets file private:

```bash
chmod 600 /etc/apimgr/scourli/secrets.yml
```

Backups include `secrets.yml` so restored instances retain their credentials,
but blank `server.token` and `backup.encryption.password` in the archive.
Restore keeps the target instance's operator token; if there is none, startup
generates a fresh token.

### Rate Limiting

Rate limiting is always on. Configure its limits:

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
  global_burst: 240
```

Anonymous requests are limited per IP and valid Bearer tokens per token.
Failed authentication is tracked per IP; after five failures in 15 minutes,
all requests from that IP receive `429` until the weighted window falls below
the limit. Failed comparisons against one existing token prefix are also
limited to 20 per 15-minute window, and failed authentication across all IPs
is limited to 1,000 per window. These two budgets apply only to failed
credentials, so a valid token is never rejected by them. Counters use
`server.db` and flush every 30 seconds; Valkey/Redis uses atomic updates with
persisted-memory fallback during an outage.

### IP Blocks and Allowlist

Configure permanent IP blocks with `security.blocked_ips` and trusted clients
with `security.allowlist`. Entries accept an IP or CIDR in `cidr` and an
optional description; the allowlist also accepts a bare IP string. Invalid
entries are skipped with one indexed warning. An allowlisted client takes
precedence over permanent blocks and downloaded blocklists.

Request flood detection counts requests entering rate limiting, including
requests answered with `429`, in a sliding 60-second window. It triggers when
one endpoint class exceeds ten times its configured limit normalized to 60
seconds, or all classes together exceed ten times `limit.global_burst`. The
server stores a one-hour temporary IP block in `server.db`, records
`abuse.request_flood`, and sends the `security_alert` email with the fixed
event value `Abuse Detection`. The one-minute IP-block cleanup task removes
expired rows, and the server also drops expired rows during startup. Allowlisting
an address releases its active temporary block.

### IP and Domain Blocklists

Missing enabled blocklist and CVE data is queued for a first-run refresh after the HTTP listener is ready; the refresh does not delay startup. GeoIP databases are loaded or downloaded during initialization and refreshed weekly by the built-in scheduler; blocklists refresh daily. The built-in `firehol_level1` source always filters IP addresses and CIDR ranges. Add operator-managed feeds under `security.blocklists.extra_sources` in `server.yml`:

```yaml
security:
  blocklists:
    enabled: true
    auto_update: true
    extra_sources:
      - id: phishing_domains
        type: domain
        url: https://feeds.example.net/domains.txt
        format: auto
        enabled: true
```

The built-in `firehol_level1` source is always active and cannot be disabled or removed. Additional sources use exactly `id`, `type`, `url`, `format`, and `enabled`: `id` is a unique lowercase identifier; `type` is `ip` or `domain`; `format` defaults to `auto` and accepts `plain`, `cidr`, or `hosts` (`cidr` and `hosts` require `type: ip`); and `url` must use HTTPS. Each connection resolves the host once, rejects private or special-use addresses, and connects to the validated address; redirects repeat those checks and reject credentials or fragments. IP feeds read the first field as an address or CIDR; `hosts` reads the first field as an address and ignores later hostnames. Domain feeds read one hostname per line; a leading `*.` matches subdomains but not the apex. Invalid lines are skipped and counted, but an update with no valid entries is rejected and leaves the previous file in use. Each source has its own last-success timestamp and health check; sources older than the fixed 72-hour freshness limit report `degraded`, as do sources that have never loaded. Configured CVE feeds use the same HTTPS-only, pinned-public-address policy.

### Regular Updates

Keep Scourli updated to receive security patches:

```bash
scourli --update yes
```

### Firewall Configuration

Metrics are internal operational endpoints. Do not proxy `/server/metrics`,
`/api/metrics`, `/api/{api_version}/server/metrics`, or their `/metrics` aliases to the
public internet. Restrict them at the reverse proxy or machine firewall to the
monitoring network. Each service also requires its own bearer token; token
authentication is defense in depth and does not replace network restrictions.

## Public Security Endpoints

The following endpoints are public (no authentication) and support responsible
disclosure and health monitoring:

| Endpoint | Purpose |
|----------|---------|
| `/.well-known/security.txt` | RFC 9116 security contact and policy |
| `/.well-known/pgp-key.asc` | PGP public key (returns `404` until a keypair exists) |
| `/.well-known/llms.txt` | Machine-readable summary for LLM agents |
| `/.well-known/change-password` | `404` because this project has no user passwords or account system |
| `/server/security` | Human-readable security overview and how to report |
| `/server/security/policy` | Full security/disclosure policy |
| `/server/security/thanks` | Publicly credited, completed disclosures |
| `/server/privacy` | Privacy policy, configured data practices, and the conditional CCPA opt-out form |
| `/server/ccpa` | Records the CCPA opt-out when data sales are enabled |
| `/api/{api_version}/server/security` | Ordered `{type, value}` disclosure contacts, expiry, PGP metadata (`url` and `fingerprint` are `null` when unavailable), request-resolved policy/thanks URLs, and `report_url` when the contact form is enabled (JSON) |
| `/api/{api_version}/server/security/policy` | Configured disclosure policy Markdown (JSON) |
| `/api/{api_version}/server/security/thanks` | Opt-in credits for disclosed reports (JSON) |
| `/api/{api_version}/server/reports/{name}` | Public, per-IP rate-limited browser security reports (CSP, NEL, and Reporting API) |
| `/server/contact` | Contact form (supports `security_id` deep links) |
| `/server/healthz` | Public health check |
| `/api/{api_version}/server/healthz` | Public health check (JSON) |

The scheduled NVD updater uses the JSON 2.0 data feeds, not the rate-limited
NVD API; no API key is required. It checks the `modified` feed daily and checks
year feeds when the last successful refresh is more than seven days old. Each
gzip feed is staged beside its final path, checked against its metadata sizes
and the SHA-256 of its uncompressed JSON, then moved into
`{data_dir}/security/cve/feeds/`. A failed refresh leaves the last valid
`nvd.json` in use. The health response includes this dataset when enabled. A
transient update failure or data older than 72 hours reports `degraded`; the
enabled Trivy database uses the `trivy_db` health check. A
permanent `404`/`410`, source configuration `401`/`403`/`405`, or a first load
with no valid data reports `error`. The scheduler attempts an update daily.
When `data.trivy.enabled` is true, that task also pulls the OCI database layer
from `data.trivy.source`, stages `trivy.db` and `metadata.json` beside the
destination, and swaps the validated directory into place. It skips the pull
while `NextUpdate` is in the future. The `trivy_db` health check is omitted
when Trivy is disabled; enabled checks report source configuration or permanent
not-found failures as `error`, transient failures or data older than 72 hours
as `degraded`, and a current database as `ok`.

Direct `cve:{id}` answers make a separate on-demand NVD API request with the
requested CVE identifier; they do not wait for or alter the scheduled feed
refresh. Failed direct lookups are omitted from the answer.

The contact form includes a honeypot and requires a single-use CAPTCHA on every
submission. The default `simple` challenge is served locally and works without
JavaScript, including over Tor. Operators may configure reCAPTCHA or hCaptcha
with their site and secret keys; secret keys stay server-side. Tor requests use
the built-in challenge even when an external provider is configured.

Form checkbox fields accept the configured boolean vocabulary, including the
standard HTML `on` value. A non-empty value that is not a recognized boolean
is rejected with HTTP 422 instead of silently disabling the option.

## Well-Known Namespace

Scourli serves a fixed set of `/.well-known/*` entries (listed above). Any
unrecognized `/.well-known/*` path returns `404`. Feature-gated entries such as
WebFinger, OpenID Provider Metadata, App Links, or Apple app-site-association are
**not** enabled for this project and are not served.

## Security Reporting

If you discover a security vulnerability, please report it responsibly:

1. **Do not** disclose publicly until fixed
2. Retrieve the security contact from `/.well-known/security.txt`
3. Use `/server/security` for a human-readable overview and reporting steps
4. Deep-link a specific report via `/server/contact?security_id=<id>`
5. Include steps to reproduce and allow time for a fix before disclosure

The full disclosure policy is published at `/server/security/policy`.

Browser security reports are sent with `POST` to `/api/{api_version}/server/reports/csp`,
`/api/{api_version}/server/reports/nel`, or `/api/{api_version}/server/reports/default`. The generic
`/api/{api_version}/server/reports/{name}` route accepts other Reporting API groups. The
handler accepts legacy `application/csp-report` and modern
`application/reports+json` bodies, returns `204 No Content`, and never echoes
report fields in its response. CSP security-log entries retain only the
directive token and a sanitized blocked-URI origin/category; paths, queries,
fragments, and raw bodies are excluded. Security report and audit entries retain
the full normalized client IP for investigation and abuse prevention. All report names
share the `web.reports` per-IP token bucket: 60 refill tokens per minute with a
burst capacity of 10 by default. Bodies larger than 64 KiB are discarded while
still receiving the required empty 204 response. The limiter uses the shared
atomic cache when available and falls back to process-local buckets when it is
not. CSP violations use `security.csp_violation` with only a directive token
and sanitized origin/category; other valid reports use
`security.browser_report` with the route, media type, report count, and full
normalized client IP, without retaining report payload fields.

The default security.txt contact is the project's GitHub private
vulnerability-reporting page. Operators can set `web.security.report_url`
and `web.security.contact`. PGP publication is controlled by
`web.security.publish_pgp_key`; manage the keypair with
`scourli --maintenance pgp generate`, `publish`, or `export public`.
Set `web.security.policy` to Markdown to replace the built-in disclosure
policy shown at `/server/security/policy` and returned by its API endpoint.

## Security Logs

Rate-limit violations, blocked requests, CSRF violations, and authentication
events are recorded in security or audit logs with the full normalized client
IP; authentication attempts may also include a user agent. Access logs omit
query strings and retain the full normalized client IP. Debug-only request-body and SQL
logging can expose sensitive data and should only be enabled in a controlled
environment.

## Tor Hidden Service

For enhanced privacy, Scourli automatically starts and manages an isolated Tor
process for its hidden service when a Tor binary is found on `PATH` or configured
in `tor.binary`. It does not attach to or manage the machine's system Tor
daemon. Install the Tor binary on the deployment machine yourself:

Run the package-manager command on the host yourself — not by AI. Install Tor
on the deployment machine.

```bash
# Install Tor
apt-get install tor

# Start Scourli — it launches its own Tor process and creates an .onion address
scourli
```

The .onion address is displayed in the startup banner.

When `tor.use_network` is enabled, Scourli routes its application-owned
search-engine requests through the managed Tor SOCKS listener and fails those
requests closed if Tor is unavailable. Requests to destinations supplied by a
visitor, including favicon lookup and image proxying, use their separate
validated direct transports and never use the app's Tor client.

Operators may also assign named SOCKS5 proxy chains to specific search
providers. Chain hop settings and credentials are saved to `secrets.yml`. A selected chain that
is missing or unavailable fails closed. Visitors cannot choose a proxy chain
or destination, and no inbound proxy listener is exposed.

## GeoIP Blocking

Block or allow traffic from specific countries (as a risk signal, not the sole gate):

```yaml
geoip:
  deny_countries:
    - CN
    - RU
```

GeoIP is always active and has no operator enable/disable setting. Its ASN,
country, and city databases load from `{data_dir}/security/geoip/`; legacy
`geoip.enabled` values are discarded during configuration migration.

Use `allow_countries` instead to allow only assigned ISO 3166-1 alpha-2 codes. If both lists are configured, `allow_countries` takes precedence. Both lists are empty by default. Invalid or unassigned codes are removed with a configuration warning. Named country-list presets may be stored under `geoip.presets` for reuse, but saving a preset never applies it: copy the codes into the deny or allow list and review them before saving. Presets are edited in `server.yml`; there is no preset API or bundled regulatory list.

The four databases come from the ip-location-db GitHub release assets: `origin-asn.mmdb` and `user-country.mmdb` (PDDL), plus `dbip-city-ipv4.mmdb` and `dbip-city-ipv6.mmdb` (DB-IP, CC BY 4.0). Downloads are validated as MMDB files using their exact source type, metadata, and a known public IP lookup; upstream checksum files are not used because they can mismatch the database. A failed or invalid download preserves the installed database. Transient or invalid downloads degrade only that GeoIP check; HTTP 404/410 and configuration failures 401/403/405 report `error`. GeoIP lookup failures fail open and do not bypass authentication or other security checks. The required visible City-data attribution appears on `/server/about` as <a href="https://db-ip.com/">IP Geolocation by DB-IP</a>.

Each database has its own freshness marker beside its MMDB file in
`{data_dir}/security/geoip/`, such as `country.last_updated` or
`dbip-city-ipv4.last_updated`. A successful replacement updates only that
database's marker; a failed source leaves its marker untouched. A database is
reported as degraded after its own marker is more than 21 days old, while its
last good data remains in use.

## Container Security

Run the following Docker command on the host yourself — not by AI.

When running in Docker:

- The container uses tini as init system for proper signal handling
- Alpine-based minimal attack surface
- Production is the default mode. Use `MODE=development` for development deployments; `MODE=debug` enables debug mode by default, and `DEBUG=false` disables debug endpoints.

```bash
docker run \
  --name scourli \
  -p 172.17.0.1:64580:80 \
  -v scourli_config:/config \
  -v scourli_data:/data \
  ghcr.io/apimgr/scourli:latest
```

Video preview clips must be same-origin WebM or MP4 files. Third-party embeds are not loaded; when a provider supplies no eligible clip, the static thumbnail remains available.
