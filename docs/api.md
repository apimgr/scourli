# API Reference

Scourli provides both REST and GraphQL APIs for programmatic access.

Replace `https://YOUR_SERVER` in runnable examples with the public base URL of
the server you intend to use. Endpoint tables use relative paths so they apply
to any deployment.

Frontend routes honor `Accept` preferences in this order: JSON, HTML, then
plain text. With no explicit preference, `scourli-cli` receives JSON, text
browsers receive JavaScript-free HTML, recognized HTTP tools receive formatted
text, and requests with an empty or missing User-Agent default to browser HTML.
The text-browser variant preserves the server-rendered page content, links, and
forms while omitting script elements; a normal browser still receives the
interactive page.
API routes default to JSON; `.txt`, `Accept: text/plain`, or a known HTTP tool
selects plain text. Supported explicit `Accept` preferences take precedence
over client detection.

## Endpoints

| Endpoint | Method | Description |
|----------|--------|-------------|
| `/healthz` | GET | Optional public health alias; enabled by `healthz.root.enabled` |
| `/server/docs/swagger` | GET | Swagger UI |
| `/api/{api_version}/server/swagger` | GET | Versioned OpenAPI specification (JSON) |
| `/api/{api_version}` | GET | Versioned API discovery document; same envelope as `/api/autodiscover` |
| `/api/swagger` | GET | OpenAPI specification for the current API version (JSON) |
| `/server/docs/graphql` | GET | GraphiQL interactive explorer for read-only queries |
| `/api/graphql` | GET, POST | Read-only GraphQL query endpoint, unversioned alias |
| `/api/{api_version}/server/graphql` | GET, POST | Read-only GraphQL query endpoint, versioned canonical |
| `/server/help/mcp` | GET | MCP client help page |
| `/server/privacy` | GET | Privacy policy and configured data practices |
| `/server/ccpa` | POST | Record a CCPA sale opt-out when `privacy.data.sold` is enabled |
| `/api/mcp`, `/mcp` | POST | MCP direct aliases |
| `/api/{api_version}/server/mcp` | POST | Versioned MCP endpoint |
| `/api/{api_version}/cli/binaries/{filename}` | GET | Verified, operator-provisioned CLI binary; optional operator Bearer auth |
| `/api/{api_version}/server/backup/test` | POST | Verify one named archive or the default backup set; operator Bearer auth |
| `/server/metrics[/{service}]` | GET | Internal metrics services (per-service bearer token required) |

### Public docs routes

Interactive API documentation is served under the `/server/docs/*` and OpenAPI
namespaces:

| Route | Method | Description |
|-------|--------|-------------|
| `/server/docs/swagger` | GET | Swagger UI |
| `/api/{api_version}/server/swagger` | GET | Versioned OpenAPI 3 specification |
| `/api/swagger` | GET | OpenAPI 3 specification for the current API version |
| `/server/docs/graphql` | GET | GraphiQL explorer for read-only queries |

The documentation pages serve bundled Swagger UI 5.36.0 and GraphiQL 6.0.1,
including their CSS and fonts. GraphiQL's Monaco integration uses bundled
editor and JSON workers from Monaco Editor 0.57.0 and the GraphQL worker from
monaco-graphql 2.0.1. The GraphiQL page bootstrap configures these workers from
same-origin static assets; the pages do not load third-party browser assets
from external origins. Upstream license texts are included beside the bundled
assets.

### Unversioned aliases

Convenience aliases that map to the canonical versioned handlers:

| Alias | Canonical | Description |
|-------|-----------|-------------|
| `/api/healthz` | `/api/{api_version}/server/healthz` | Health check |
| `/api/graphql` | `/api/{api_version}/server/graphql` | GraphQL query endpoint |
| `/api/mcp`, `/mcp` | `/api/{api_version}/server/mcp` | MCP Streamable HTTP endpoint |

### Machine-only endpoints

These endpoints are for clients and operators, not browser navigation:

| Endpoint | Method | Description |
|----------|--------|-------------|
| `/api/{api_version}/server/auth/check` | GET | Validate a bearer token and return its kind; requires `Authorization: Bearer` |
| `/api/{api_version}/server/source-details` | GET | List sanitized remote data source failures; requires the operator Bearer token |
| `/api/{api_version}/server/backup/test` | POST | Verify backup archives without restoring; requires the operator Bearer token |
| `/api/{api_version}/server/healthz.txt` | GET | Health status as flat `key: value` text; also accepts `Accept: text/plain` on the JSON route |
| `/api/autodiscover` | GET | Machine-readable server metadata (see [Integrations](integrations.md)) |

## REST API

Requests may include `X-Request-ID` as a UUID v4. Scourli validates the value,
returns the canonical ID in the `X-Request-ID` response header, and propagates
it to request-scoped downstream calls. Missing or invalid values are replaced
with a generated UUID v4.

### Search

#### `GET /api/{api_version}/search`

Perform a search query.

**Query Parameters:**

| Parameter | Type | Required | Description |
|-----------|------|----------|-------------|
| `q` | string | Yes | Search query |
| `page` | int | No | Page number (default: 1) |
| `limit` | int | No | Results per page (default: 250, max: 250) |
| `category` | string | No | Search category |
| `lang` | string | No | Language code (e.g., `en`) |
| `region` | string | No | ISO country or region code |
| `safe_search` | int | No | Safe search level: `0` off, `1` moderate (default), `2` strict |
| `time_range` | string | No | `any`, `hour`, `day`, `week`, `month`, `year`, or `custom` |
| `time_from`, `time_to` | date | For `custom` | Inclusive date bounds in `YYYY-MM-DD` format |
| `engines` | string | No | Comma-separated or repeated engine names |

**Example Request:**

```bash
curl -q -LSsf "https://YOUR_SERVER/api/{api_version}/search?q=privacy&limit=10&region=us&time_range=week&engines=google,bing"
```

Use `POST /api/{api_version}/search` to keep the query out of the request URL. Send a JSON
object with `query` and any of `category`, `page`, `limit`, `language`,
`region`, `safe_search`, `time_range`, `time_from`, `time_to`, and `engines`.
Custom ranges require both date bounds, and the request body is capped
at 1 MiB.

```bash
curl -q -LSsf -X POST https://YOUR_SERVER/api/{api_version}/search \
  -H 'Content-Type: application/json' \
  -d '{"query":"privacy","limit":10,"region":"us","time_range":"week","engines":["google","bing"]}'
```

**Example Response:**

```json
{
  "ok": true,
  "data": {
    "query": "privacy",
    "category": "general",
    "results": [
      {
        "title": "Privacy - Wikipedia",
        "url": "https://en.wikipedia.org/wiki/Privacy",
        "description": "Privacy is the ability of an individual...",
        "engine": "duckduckgo"
      }
    ],
    "engines": ["duckduckgo"]
  },
  "pagination": {"page": 1, "limit": 10, "total": 100, "pages": 10},
  "meta": {"version": "v1", "process_time_ms": 12.5}
}
```

Image-category results also return `image_url`, `image_width`, `image_height`,
`image_format`, and `file_size` when the upstream engine provides those values.
With the image proxy enabled (the default), both `thumbnail` and `image_url`
are signed same-origin `/image-proxy` URLs; clients should render those values
directly instead of loading images from upstream services.

Video results also include `duration` (seconds), `view_count`, and `author`.
YouTube supplies privacy-enhanced `embed_url` metadata. PeerTube supplies a
same-origin `preview_url` for public MP4/WebM files served by PeerTube.TV; the
server fetches file metadata only for local videos and proxies bounded byte
ranges so the browser never contacts the provider directly. Clients must reject
external preview URLs and retain the static thumbnail when no eligible clip is
present.

### Suggestions

#### `GET /api/{api_version}/autocomplete`

Get search suggestions.

**Query Parameters:**

| Parameter | Type | Required | Description |
|-----------|------|----------|-------------|
| `q` | string | Yes | Partial search query |

**Example Request:**

```bash
curl -q -LSsf "https://YOUR_SERVER/api/{api_version}/autocomplete?q=priv"
```

**Example Response:**

```json
{
  "ok": true,
  "data": [
    "privacy",
    "privacy policy",
    "private",
    "privacy settings"
  ]
}
```

### Other Public Endpoints

Replace `{api_version}` in route names and command examples with
`data.api.current_version` from `GET /api/autodiscover`. The following public
REST endpoints are available under `/api/{api_version}/`. JSON
responses use the canonical `{"ok": true, "data": {...}}` envelope unless a
row documents a bodyless response; `.txt` representations return plain text.
The list includes both reads and state-changing operations, which are marked in
their descriptions.

| Endpoint | Method | Description |
|----------|--------|-------------|
| `/api/{api_version}/homepage` | GET | Localized homepage model shared with `/`; returns title, description, badge, lead component, actions, stats, and sections in the standard success envelope |
| `/api/{api_version}/search/related` | GET | Related searches for a query (`q`) |
| `/api/{api_version}/instant` | GET | Instant answer for a query (`q`) |
| `/api/{api_version}/direct/{type}/{term}` | GET | Full-page direct answers (calculator, conversions, etc.) |
| `/api/{api_version}/categories` | GET | Available search categories |
| `/api/{api_version}/engines` | GET | Search engine list and automatic runtime availability/health |
| `/api/{api_version}/engines/{engine_id}` | GET | Details for a single engine |
| `/api/{api_version}/bangs` | GET | Bang shortcut definitions (filter with `category`); bang entries associated with local engines reflect their availability/cooldown state |
| `/api/{api_version}/widgets` | GET | Available instant-answer widgets (filter with `category`) |
| `/api/{api_version}/widgets/{widget_id}` | GET | Data for a single widget (e.g. `clock`, `weather`) |
| `/api/{api_version}/server/help/mcp` | GET | MCP connection guidance and the currently available tool list |
| `/api/{api_version}/server/preferences` | GET, POST | Read or update guest preferences |
| `/api/{api_version}/server/preferences/widgets` | GET, POST | Read or update this device's consented homepage widget order |
| `/api/{api_version}/server/preferences/tools` | GET | Available tools metadata and browser-local storage declaration |
| `/api/{api_version}/server/preferences/sync` | GET | Export guest preferences as a URL and short code |
| `/api/{api_version}/server/preferences/sync/import` | GET | State-changing: validate guest preferences from query values or a code and set cookies only when this device has accepted preference-cookie consent |
| `/api/{api_version}/server/about` | GET | About page source (`title`, localized `content`, `format`: `markdown`, `html`, or `text`); attributes City data to DB-IP (CC BY 4.0), while Country and ASN data use PDDL |
| `/api/{api_version}/server/privacy` | GET | Structured privacy data: summary, cookie categories, sharing, tracking, retention, third parties, CCPA state, and dynamic content |
| `/api/{api_version}/server/dpo` | GET | Data Protection Officer contact (`name`, `email`, `privacy_url`) |
| `/api/{api_version}/server/terms` | GET | Terms source (`title`, localized `content`, `format`: `markdown`, `html`, or `text`) |
| `/api/{api_version}/server/help` | GET | Localized Markdown help (`title`, `content`, `format`, and registry-ordered `pages`) |
| `/api/{api_version}/server/contact` | GET, POST | Contact information and message submission (JSON) |
| `/api/{api_version}/server/security` | GET | Security contacts in preference order, expiry, PGP metadata, and public page links |
| `/api/{api_version}/server/security/policy` | GET | Configured disclosure policy Markdown |
| `/api/{api_version}/server/security/thanks` | GET | Opt-in acknowledgments for disclosed reports |
| `/api/{api_version}/server/reports/{name}` | POST | Public intake for `csp`, `nel`, `default`, `deprecation`, `intervention`, `crash`, or `error`; accepts the AI-defined report media type per name, shares a per-IP token bucket, returns bodyless 204 for supported payloads or bodyless 429 with `Retry-After` |

The engine endpoints are read-only. Their `enabled` field reports automatic
runtime availability based on provider prerequisites and health; operators
cannot enable or disable engines through configuration or an API. A legacy
`engines.<id>.enabled` config key is ignored with one warning and preserved in
the source file.

The public About and Terms endpoints return operator-authored source from
`branding.content.about` and `branding.content.terms` when
configured. Language maps use the resolved request language, then their
`default` entry. Supported formats are returned as `markdown`, `html`, or
`text`; the source is never returned as rendered HTML. Without an entry, the
handlers return the built-in Markdown derived from the project identity and
terms defaults. Empty, oversized, or unsupported entries use the built-in
content. Supported content placeholders are expanded before the source is
returned, and each source body is limited to 256 KiB.

The Privacy endpoint mirrors the dynamic policy configuration rather than
returning rendered page HTML; its API object follows the structured schema
defined by AI.md PART 12 and includes `extension`, the sanitized,
language-resolved `branding.content.privacy` HTML or an empty string. Its
`data` object always contains `summary`
(`data_stored_on_server`, `data_sold`, `user_control`), `cookies` (`essential`,
`preferences`, `analytics`, each with `enabled` and `description`), `data`
(`sold`, `stored_on_server`, `sharing`), `tracking` (`enabled`, `type`,
`type_name`), `retention` (`period`, `export_available`, `deletion_available`),
`third_party.services`, `ccpa` (`applicable`, `opt_out_url`, `user_opted_out`),
and `content` (`consent_message`, `data_usage`). The analytics description,
consent message, data usage and CCPA values reflect the current configuration
and request cookie. `retention.period` uses the resolved request language when
the configured value is a language map, then `default`; an empty value uses the
localized built-in retention text.

The server-rendered `/server/privacy` page displays the configured privacy
notice. When `privacy.data.sold` is false, it displays the no-sale notice and
does not show an opt-out control. When true, the page includes a CCPA opt-out
form that posts to `/server/ccpa`; the preferences page exposes the same
control and both routes update the same opt-out cookie.

`GET /api/{api_version}/server/contact` reports whether the form is enabled, its public
abuse email (never the admin address), the security-policy URL, and the active
form fields. It also returns a CAPTCHA descriptor. For the default `simple`
provider, the descriptor includes a single-use `challenge_id` and arithmetic
`question`; submit the answer as `captcha_answer`. reCAPTCHA and hCaptcha
descriptors include the public `site_key`, and submissions include the
provider's response token. A CAPTCHA is required on every submission.

For a standard contact message, `POST` accepts `name` (100 characters), `email`
(254), `subject` (200), `message` (5000), and the CAPTCHA fields. The message is
queued for the configured general contact recipient, falling back to the admin
recipient. Invalid input or a missing/expired CAPTCHA returns `400`; disabled
contact or unavailable delivery returns a standard API error.

When `GET` receives a currently valid `security_id`, `security_mode` is true
and the returned `fields` describe the coordinated-disclosure form instead of
the standard subject and message fields. Its submission additionally accepts
`researcher_gpg` (up to 16,384 characters, or 2,048 for an HTTPS URL),
`affected_component` (255), `affected_endpoint` (2,048), `severity` (`critical`,
`high`, `medium`, `low`, or `informational`), `summary` (200),
`steps_to_reproduce` (10,000), `impact` (5,000), optional `suggested_fix`
(5,000), `cve_requested`, `disclosure_days`, `credit_preference`, optional
`credit_name` or conditional `credit_handle` (100), and required
`agreed_to_disclosure`. Name and email remain required. Invalid or expired
security IDs use the standard contact form; security IDs are never returned in
errors or logs.

Contact form boolean request fields are strings parsed by the server's extended
boolean vocabulary (for example, `"true"`, `"yes"`, or `"1"`). Invalid values
return HTTP 422 with a field validation error.

`GET /api/{api_version}/server/dpo` is public and always returns the standard success
envelope. Its `email` uses `contact.dpo.email`, falling back to
`contact.general.email`; it is an empty string when neither is set.
The response never exposes the admin address. The matching HTML page is
`/server/dpo`.

```json
{
  "name": "Ada Lovelace",
  "email": "ada@example.org",
  "subject": "Search feedback",
  "message": "Please consider adding another search engine."
}
```

### Search Alerts

Search alerts are accountless and managed through unguessable manage and RSS tokens. Alerts activate at creation time without an email verification flow, following AI.md PART 17.

`GET /api/{api_version}/alerts` lists alert inventory and requires the operator bearer
token or an active system-owner linked token with read scope. `POST
/api/{api_version}/alerts` is public; an optional active read-write owner token
assigns the alert to that owner. When the request does not include an owner bearer
token, the response also returns an `owner_token`; save it if you want to manage
linked alerts through owner-scoped operations. The separate `manage_token` in the
response manages only that alert.

#### `GET /api/{api_version}/alerts`

List alerts for operator moderation. `page` defaults to `1`; `limit` defaults to
`250` and cannot exceed `250`. Both values must be positive integers.

```json
{
  "ok": true,
  "data": { "alerts": [] },
  "pagination": { "page": 1, "limit": 250, "total": 0, "pages": 0 }
}
```

#### `POST /api/{api_version}/alerts`

Create an alert subscription for a query.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `query` | string | Yes | Search query to monitor |
| `category` | string | Yes | Search category |
| `language` | string | No | Language filter (defaults to `en`) |
| `region` | string | No | Region filter |
| `engines` | array | No | Restrict the alert to selected engine names |
| `safe_search` | int | No | Safe search level (`0`, `1`, `2`) |
| `frequency` | string | Yes | `immediate`, `daily`, or `weekly` |
| `email` | string | Yes | Contact email for alert management and optional email notifications |
| `deliver_email` | string | No | Boolean text enabling email digests when SMTP is configured |
| `deliver_rss` | string | No | Boolean text enabling the private RSS feed |
| `deliver_webhook` | string | No | Boolean text enabling webhook delivery |
| `webhook_url` | string | No | Webhook destination when webhook delivery is enabled |

JSON boolean inputs are strings so the API accepts the same extended boolean
vocabulary as configuration. Invalid strings return HTTP 422.

The browser form uses checkboxes for delivery settings. Checkbox values follow
the server's boolean vocabulary (including HTML's `on` value); an invalid
non-empty boolean value receives HTTP 422.

**Example Response:**

```json
{
  "ok": true,
  "data": {
    "alert": {
      "ID": "6b6b4b8f31f40dc8309cc6b66c78cb80",
      "Email": "alerts@example.com",
      "Query": "golang release notes",
      "Category": "news",
      "Language": "en",
      "Region": "",
      "Engines": [],
      "SafeSearch": 1,
      "Frequency": "daily",
      "DeliverEmail": false,
      "DeliverRSS": true,
      "DeliverWebhook": false,
      "Status": "active",
      "BaseURL": "https://YOUR_SERVER"
    },
    "manage_url": "https://YOUR_SERVER/alerts/manage/MANAGE_TOKEN",
    "rss_url": "https://YOUR_SERVER/alerts/RSS_TOKEN.rss",
    "manage_token": "MANAGE_TOKEN",
    "rss_token": "RSS_TOKEN"
  }
}
```

#### `GET /api/{api_version}/alerts/new`

Return the public alert form's normalized query defaults, selected engine
options, delivery defaults, SMTP availability, and any localized form status
message. Optional query parameters are `q`, `category`, `language`, `region`,
`safe_search`, and `engines`. The response omits CSRF and page-layout fields and
uses `Cache-Control: private, no-store`.

#### `GET /api/{api_version}/alerts/created`

Consume the encrypted one-use result cookie created by the browser form. A
successful response includes the alert management and RSS URLs, plus any
one-time owner token, masked owner token, and webhook secret. The response is
`Cache-Control: no-store` and `Referrer-Policy: no-referrer`; missing, invalid,
or already-consumed cookies return a generic HTTP 404 response.

#### `GET /api/{api_version}/alerts/{token}`

Return alert details for a manage token, including the current manage and RSS URLs.

#### `PATCH /api/{api_version}/alerts/{token}`

Update alert query filters, delivery settings, or pause state. Send
`{"paused":"true"}` to pause or `{"paused":"false"}` to resume. Delivery and
pause booleans are string values using the extended boolean vocabulary; invalid
strings return HTTP 422. Settings updates return alert details; pause-only
updates return the resulting `paused` value.

#### `DELETE /api/{api_version}/alerts/{token}`

Delete an alert permanently.

#### `GET /api/{api_version}/alerts/{token}/rss`

Return the private RSS feed for an alert.

## Server Management API

Most server management endpoints require the operator token (`server.operator_token` in `secrets.yml`). Health checks are public and do not require a token.

### Authentication

Include the operator token in the Authorization header:

```bash
curl -q -LSsf -H "Authorization: Bearer YOUR_OPERATOR_TOKEN" \
  "https://YOUR_SERVER/api/{api_version}/alerts"
```

`GET /api/{api_version}/server/auth/check` accepts an operator, owner, or linked-token
bearer credential. A valid credential returns `200` with `data.kind` set to
`operator` or `owner`; a missing or invalid credential returns `401`. This
endpoint identifies the credential class but does not grant operator access.

### Backup verification

#### `POST /api/{api_version}/server/backup/test`

Requires the operator Bearer token. The request body may name one archive with
`backup_file`; the value must be a filename in the configured primary or
fallback backup directory. If omitted, the server verifies the newest full
backup and each present daily and hourly incremental, including each
incremental's base. A named archive is the only archive tested. The endpoint
never restores or changes live data.

Encrypted archives use `{PROJECT_NAME}_BACKUP_PASSWORD` from the server
environment. The request body does not accept a password, and the response
does not expose one. Results use HTTP `200` when verification ran, with
`data.passed` indicating whether every archive passed and `data.archives`
containing each filename and verification check. An unsafe filename returns
`422`; a missing named archive or missing default full backup returns `404`.
Responses use `Cache-Control: private, no-store`.

**Request:**

```json
{"backup_file":"scourli_backup_2026-12-30.tar.gz"}
```

Use `{}` to verify the default backup set.

**Response:**

```json
{
  "ok": true,
  "data": {
    "passed": true,
    "archives": [
      {
        "filename": "scourli_backup_2026-12-30.tar.gz",
        "verification": {
          "file_exists": true,
          "size_valid": true,
          "checksum_valid": true,
          "manifest_valid": true,
          "content_valid": true,
          "database_valid": true,
          "base_valid": true,
          "decrypt_valid": true,
          "all_passed": true
        }
      }
    ]
  },
  "meta": {"version":"v1"}
}
```

### Health

#### `GET /api/{api_version}/server/healthz`

Get server health status. This endpoint is public and also available at
`/server/healthz`. The root `/healthz` alias is disabled by default and can be
enabled with `healthz.root.enabled`.

`GET /api/{api_version}/server/healthz.txt` returns the same health data as flat
`key: value` lines. The JSON route also returns plain text when requested with
`Accept: text/plain`.

#### `GET /api/{api_version}/server/source-details`

Requires the operator Bearer token. Returns the latest gone or configuration
failure for each remote data source, including its source ID, failure kind,
HTTP status, sanitized URL, reason, and detection time. Credential-like URL
query values and URL user information are redacted. A successful source update
removes that source's failure from the response. The route uses
`Cache-Control: private, no-store`; these details are never included in public
health responses.

**Response:**

```json
{
  "project": {
    "name": "Scourli",
    "tagline": "Privacy-respecting metasearch",
    "description": ""
  },
  "status": "healthy",
  "version": "1.0.0",
  "go_version": "<runtime Go version>",
  "build": {"commit": "a1b2c3d", "date": "2026-01-01T00:00:00Z"},
  "uptime": "3d 14h 22m",
  "mode": "production",
  "db_type": "sqlite",
  "db_locality": "local",
  "timestamp": "2026-01-04T14:22:00Z",
  "features": {
    "tor": {"enabled": false, "running": false, "state": "disabled", "status": "disabled", "hostname": ""},
    "i2p": {"enabled": false, "running": false, "status": "disabled", "state": "disabled", "hostname": "", "provider": "none"},
    "geoip": "active",
    "cache": {"fallback": false}
  },
  "checks": {
    "database": "ok", "cache": "ok", "disk": "ok", "scheduler": "ok",
    "engine_duckduckgo": "ok", "engines": "ok", "geoip_country": "ok"
  },
  "stats": {
    "requests_total": 123456, "requests_24h": 789, "active_connections": 1,
    "engines_total": 12, "engines_healthy": 11
  }
}
```

When the configured Valkey/Redis rate-limit backend is unavailable, the response
always includes `features.cache.fallback` and sets it to `true`; `checks.cache`
is `error` and overall health is `degraded` while counters continue from their
persisted `server.db` snapshot in process memory. With no external cache outage,
the field is `false`.

The health probe itself contributes to `active_connections`, so that value is
at least `1` while this response is built. Health probes and `/server/metrics`
scrapes do not increment request totals. Component and project-stat keys are
registered dynamically and follow the fixed core fields in registration order;
disabled component checks are omitted. Tor and I2P include their lifecycle
`state`; their public `status` uses only the documented four-state values.
The database, cache, disk, and scheduler checks are refreshed by the scheduler
every 30 seconds. Health requests read the cached snapshot and do not run those
probes. `features.geoip` is always the literal string `active`; per-dataset
availability appears only in `checks.geoip_*`.

Health routes return HTTP 200 for `healthy`, `degraded`, and `restart_required`.
A `degraded` result means a non-critical dependency is unavailable while the
server can still do its core job; for example, some search engines may fail
while at least one remains available. HTTP 503 is reserved for `unhealthy`,
`maintenance`, and `shutting_down`.
`pending_restart` and `restart_reason` report configuration changes that need
a restart even when a higher-priority status determines the overall status.

When `status` is `maintenance`, the response includes a `maintenance` object
with `reason`, `message`, UTC `since`, and `self_healing` details (`enabled`,
`exhausted`, `attempts`, `last_attempt`, and `next_attempt`). Attempt timestamps
are UTC RFC 3339 strings, or `null` before the first attempt and after retry
exhaustion.

### Preferences and owner tokens

Preferences are guest browser cookies and require no account. `GET
/api/{api_version}/server/preferences` returns the current effective state:

```json
{"ok":true,"data":{"theme":"dark","lang":"en","prefs":{"units":"metric"}}}
```

`GET /api/{api_version}/server/preferences/sync` returns that state plus `url` and
`code`. `GET /api/{api_version}/server/preferences/sync/import` accepts direct query values,
a pasted full URL, a plain query string, or a padded or unpadded base64url
`code`; valid values are applied additively and invalid values are listed in
`ignored`. Application requires the request's existing preference-cookie
consent. Direct query values override `code` values by key. Codes are
limited to 2048 characters, imports consider at most 32 parameters, and each
value is limited to 64 characters. Invalid themes, language tags, and
documented preference enums are dropped; unknown preference keys use the
documented safe-character rule. Import and POST responses include `applied`
and `ignored`; export returns state plus `url` and `code`. The `prefs` object
uses bare preference keys, such as `units`, while import parameters use the
`search_pref_` cookie prefix. Export includes only `theme`, `lang`, and valid
app preference cookies. It never transfers consent, CCPA choices, build
stamps, session cookies, or owner credentials. Consent and CCPA fields are
never written through the API.

`POST /api/{api_version}/server/preferences` accepts JSON or form fields named `theme`,
`lang`, and `search_pref_{key}`. It applies a partial update and returns the
resulting state with `applied` and `ignored` arrays. It returns
`422 VALIDATION_FAILED` only when no supplied preference value is valid.
On the HTML preferences form, a non-empty `code` overrides the form values;
`code` is a web-form-only control and is ignored by the POST API. Use the GET
import endpoint when applying a sync code through the API.
Preferences API calls do not require authentication or CSRF tokens because
they can write only the caller's guest preference cookies. Preference cookies
are written only when that request already carries `cookie_consent` with
`preferences: true`. Without that consent, valid requested values are moved to
`ignored`, `applied` is empty, the current effective state is returned, and
`consent_required: true` is included. A `Sec-GPC: 1` request or an honored
`DNT: 1` request also blocks preference-cookie writes.

`GET /api/{api_version}/server/preferences/widgets` returns the effective ordered widget
IDs from this device's `search_widgets` cookie, or the configured defaults when
the cookie is absent. `POST` accepts either `{"widgets":["weather","clock"]}`
to set an order or `{"widget":"weather","direction":"up"}` to move one
enabled widget. An empty list explicitly disables homepage widgets. Unknown and
duplicate IDs in a submitted list are removed. The endpoint changes only this
device's cookie and does not include widget order in preference sync. Writes
require existing Preferences consent and are also blocked by GPC or configured
DNT handling; a blocked request returns the current order with
`consent_required: true`. A directional move with an unknown widget, invalid
direction, or out-of-range move returns `422 VALIDATION_FAILED`. Malformed JSON
returns `400`, and request bodies over 4 KiB return `413`.

`GET /api/{api_version}/server/preferences/tools` returns the public read-only descriptor
for the tools page: available bangs, categories, and the browser-local storage
status of custom bangs, filters, and OpenSearch settings. It does not read or
return visitor-local values.

Owner token management is available through the `/api/{api_version}/server/preferences/tokens`
routes and requires the primary owner bearer token. The routes list masked
tokens, create linked tokens, reveal or rotate the primary or a linked token,
update a linked token's name or expiry, and revoke linked tokens. List responses
use `data.primary`, `data.linked`, and `data.max_linked`; each token object has
`id`, `name`, `kind`, `token_masked`, `created_at`, `last_used_at`, `expires_at`,
and `status`. Create, reveal, rotate, and update return that same token object;
create/reveal/rotate additionally return the raw value in `linked_token`.
Revoke returns `{ "id": "<uuid>", "status": "revoked" }`. List and update
responses never contain raw token values, hashes, or encrypted values. Linked tokens
are intended for individual CLI, automation, or MCP clients and can be revoked
without rotating the primary token. These routes are never exposed as MCP tools.

| Method | Endpoint | Action |
|--------|----------|--------|
| GET | `/api/{api_version}/server/preferences/tokens` | List masked owner and linked tokens |
| POST | `/api/{api_version}/server/preferences/tokens` | Create a linked token |
| PATCH | `/api/{api_version}/server/preferences/tokens/{token_id}` | Update a linked token's name or expiry |
| DELETE | `/api/{api_version}/server/preferences/tokens/{token_id}` | Revoke a linked token |
| POST | `/api/{api_version}/server/preferences/tokens/{token_id}/reveal` | Reveal a linked token |
| POST | `/api/{api_version}/server/preferences/tokens/{token_id}/rotate` | Rotate a linked token |
| POST | `/api/{api_version}/server/preferences/tokens/primary` | Issue the initial primary owner token |
| POST | `/api/{api_version}/server/preferences/tokens/primary/reveal` | Reveal the primary token |
| POST | `/api/{api_version}/server/preferences/tokens/primary/rotate` | Rotate the primary token |
| DELETE | `/api/{api_version}/server/preferences/tokens/primary` | Revoke the primary token and delete its owner resources |

`POST /api/{api_version}/server/preferences/tokens/primary` issues a new owner credential
without authentication and returns it as `data.owner_token`; a request presenting
any already-valid owner token receives `409`. `DELETE
/api/{api_version}/server/preferences/tokens/primary` requires the primary bearer token and
`{"confirm":"<last four characters>"}`. It atomically deletes the owner, tokens,
and resources, returning deleted `tokens` and `resources` counts. A missing or
incorrect confirmation returns `400` and changes nothing. Sensitive issue,
reveal, rotate, and primary revoke requests use `limit.strict`.
Primary reveal and rotate responses also return their raw credential as
`data.owner_token` and set `Cache-Control: no-store`.
Creating a linked token returns the new raw credential once in
`data.linked_token`; store it securely because list responses contain masked
values only. Token objects include their `scope`. A linked token accepts
`scope: "read"` or `scope: "read-write"` (default `read-write`); primary tokens
always have `global` scope. `read` allows owner-resource reads, while
`read-write` also allows writes. Token-management routes require a `global`
primary token. A valid token below a route's required scope returns `403` with
`WWW-Authenticate: Bearer error="insufficient_scope"`. Presenting a valid owner
or linked token to an operator-only API route also returns `403`; missing or
invalid credentials return `401`.
Linked-token creation accepts `expires` (`never`, `7d`, `30d`, `90d`, or
`1y`) or a UTC `expires_on` date (`YYYY-MM-DD`), and rejects requests that
provide both. Omitting both creates a token that never expires. Updates accept
any of `name`, `expires`, or `expires_on`; omitted fields keep their current
values.

### MCP

The versioned MCP endpoint is `POST /api/{api_version}/server/mcp`; `/api/mcp` and `/mcp`
are direct aliases. Every request requires a valid bearer token, and tool
authorization follows the corresponding REST operation. The server accepts
only protocol revision `2026-07-28`; requests must provide matching protocol
version metadata, method headers, and (for named calls) `Mcp-Name`. `initialize`
handshakes are rejected. See
[Integrations](integrations.md#model-context-protocol-mcp) for request details.

## GraphQL API

GraphQL is query-only and exposes public read operations that are also available through the REST API. Owner-, operator-, and token-gated reads are REST-only. Writes use REST routes where the API defines them. Scheduler management is available only through the server's local maintenance CLI.

GraphQL type and field descriptions are translated for the request language,
including introspection results.
Eligible public GraphQL GET responses use `Cache-Control: public, max-age=30`;
POST, health, authenticated, cookie-bearing, and error responses use
`private, no-store` or `no-store` as appropriate.
REST JSON and text responses use `private, no-store` by default. The public
catalog reads `GET`/`HEAD /api/{api_version}/categories`, `/api/{api_version}/bangs`, and
`/api/{api_version}/engines` (including an individual engine) use
`Cache-Control: public, max-age=30` only when the request has no
`Authorization` or `Cookie` header and the response sets no cookie. Requests
with credentials or cookies stay `private, no-store`; errors use `no-store`.

- **GraphiQL UI** — `GET /server/docs/graphql`
- **Queries** — `GET` accepts a query plus optional JSON `variables` and
  `operationName` URL parameters. `POST` accepts a GraphQL JSON request body;
  the server-rendered explorer also submits a URL-encoded form to the same
  versioned endpoint and receives the rendered explorer with its result. A
  GET without `query` returns a short plain-text usage message.
  Both `/api/{api_version}/server/graphql` and `/api/graphql` reject mutations.
- Requests are limited to 64 KiB, 12 nested field levels, and 100 selected
  fields after fragment expansion. Requests exceeding these limits receive
  HTTP 400; bodies larger than 64 KiB receive HTTP 413.

### Query fields

- Query fields are generated from the listed public GET routes. The field name
  comes from the route's OpenAPI `operationId`: lowerCamelCase after removing a
  leading `get`, `list`, `read`, or `fetch`. Each field accepts the route's
  path and query parameters and returns the typed REST `data` object without
  its `{ok, data}` envelope. The exact field and argument list is available
  through GraphQL introspection and `src/graphql/schema.graphql`.
- The core search fields are `search(q:, category:, page:, limit:, safeSearch:,
  timeRange:, timeFrom:, timeTo:, region:, engines:, lang:)`,
  `relatedSearches(q:, limit:)`, `autocomplete(q:)`, `engines(limit:, offset:,
  sort:, order:)`, `engine(engineId:)`, `categories`, `bangs(category:, search:,
  limit:, offset:, sort:, order:)`, and `widgets(category:)`.
- Public server data uses individual REST-backed fields such as `health`,
  `aboutPage`, `privacyPolicy`, `dpoContact`, `helpPage`, `mcpHelp`,
  `termsOfService`, `security`, `securityPolicy`, `securityThanks`, and
  `preferenceTools`.
  The versioned health field exposes `checks` as `{name, status, message}`
  entries and `stats` as `{name, value}` entries so dynamic REST keys remain
  representable in GraphQL. Fields excluded from GraphQL include Binary
  responses, arbitrary JSON Document responses, token-gated reads,
  operator-only routes, visitor-personalized preference reads, the stateful
  contact challenge read, API description
  documents, GraphQL transport routes, redirect-only aliases, third-party
  compatibility paths, and the state-changing preference-import GET route.
  OpenAPI maps are represented as sorted `{key, value}` entry lists.
- REST errors become GraphQL errors with the REST error code and HTTP status in
  `extensions.code` and `extensions.status`.

The search result fields mirror REST: `title`, `url`, `description`, `engine`,
`score`, `category`, `thumbnail`, `imageUrl`, `imageWidth`, `imageHeight`,
`imageFormat`, `fileSize`, `duration`, `viewCount`, `author`, `embedUrl`,
`date`, and `domain`. Search response data includes `query`, `category`,
`results`, `searchTimeMs`, and `enginesUsed`; pagination metadata remains in the
REST response envelope and is not duplicated in the GraphQL result.

### Example query

```graphql
query Search($q: String!, $limit: Int) {
  search(q: $q, category: "general", limit: $limit) {
    query
    searchTimeMs
    enginesUsed
    results {
      title
      url
      engine
      thumbnail
    }
  }
}
```

```json
{"query":"query Search($q: String!, $limit: Int) { search(q: $q, limit: $limit) { query totalResults results { title url } } }","variables":{"q":"golang","limit":5}}
```

## Rate Limiting

API requests are rate limited. The default limits are:

- Read endpoints: 120 requests per 60 seconds
- Write endpoints: 10 requests per 60 seconds
- Health endpoints: 120 requests per 60 seconds
- Global per-client burst: 240 requests

Anonymous requests use the client IP; valid Bearer tokens use token identity
across REST and MCP. Failed authentication remains per-IP, and reaching the
five-failure/15-minute threshold locks that IP out (including valid tokens)
until its weighted window falls below the threshold. Strict token actions use
10 requests per 15 minutes per owner, or per IP for anonymous restore attempts.
Counters are stored in `server.db` by default, or updated atomically in
Valkey/Redis when configured. The `Retry-After` value is the number of seconds
until the active window boundary; reporting endpoints return an empty 429 body.

Rate-limited responses include `Retry-After`. Configure limits through
`limit` in `server.yml`; see [Configuration](configuration.md).

## Error Responses

All errors return a JSON response in canonical form:

```json
{
  "ok": false,
  "error": "RATE_LIMITED",
  "message": "Too many requests. Please wait before trying again."
}
```

Common error codes:

| Code | HTTP Status | Description |
|------|-------------|-------------|
| `BAD_REQUEST` | 400 | Invalid request parameters |
| `CONTENT_TOO_LARGE` | 413 | Request body exceeds the maximum allowed size |
| `VALIDATION_FAILED` | 400; 422 for preference writes | Request validation failed |
| `UNAUTHORIZED` | 401 | Missing or invalid authentication |
| `FORBIDDEN` | 403 | Insufficient permissions |
| `NOT_FOUND` | 404 | Resource not found |
| `RATE_LIMITED` | 429 | Rate limit exceeded (`Retry-After` header set) |
| `SERVER_ERROR` | 500 | Internal server error |
| `MAINTENANCE` | 503 | Server is in maintenance mode |

When explicit debug mode (`--debug` or `DEBUG=true`) is enabled, error
envelopes may include a `_debug` object with safe, category-specific context:
validation field and rule, CSRF check reason and sanitized origins, CORS origin
and resolved allow-list tier, rate-limit counters, or authentication failure
reason. It is omitted from successful responses and stripped from every
response when debug mode is off. Stack traces, credentials, tokens, sensitive
submitted values, and internal paths are never returned.
