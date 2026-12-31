# Integrations

Scourli supports several machine-readable integration protocols for CLI tools,
browser plugins, automation, and monitoring agents.

## Autodiscovery

The `/api/autodiscover` endpoint (non-versioned, per spec) returns machine-readable
server metadata for CLI clients, agent tools, and other software that needs to
discover the server's capabilities automatically.

```bash
curl -q -LSsf https://YOUR_SERVER/api/autodiscover
```

### Response fields

| Field | Description |
|-------|-------------|
| `name` | Project name |
| `version` | Running server version |
| `api.current_version` | Current API version prefix (`v1`) |
| `urls` | Clearnet origins: the request origin first, followed by configured `DOMAIN` entries and learned reverse-proxy hosts, deduplicated. It is empty when no origin resolves and on Tor requests. Overlay hosts never appear here; an I2P request may still list configured or learned clearnet origins. |
| `onion`, `i2p` | Hidden-service addresses, only when explicitly exposed |
| `cli_versions` | Verified CLI binaries by platform, each with `version` and `sha256` |
| `cli_min_version` | Minimum supported `scourli-cli` version; empty means no minimum |

The response uses the standard `{ "ok": true, "data": { ... } }` envelope.
The server does not publish settings, a configuration schema, or a feature
list. The CLI carries its own configuration.

To let a server distribute CLI updates, provision the release artifacts in
`{data_dir}/cli/`: `scourli-cli-{os}-{arch}[.exe]`, `version.txt`, and
`sha256.txt`. The server recomputes each binary's SHA-256 before publishing it
or serving `GET /api/{api_version}/cli/binaries/scourli-cli-{os}-{arch}`. Set
`cli.binary_download.dir` in `server.yml` or a `server.d/` drop-in to override
the directory,
or set `cli.binary_download.require_auth: true` there to require the operator
Bearer token. Downloads are public by default. `update.cli_min_version` in the
same configuration layer optionally rejects older clients; it defaults to
empty, which
enforces no minimum.

The CLI client (`scourli-cli`) reads this endpoint on every startup to check for
updates and enforce `cli_min_version`.

## Search Bar Widget

Add a native HTML form to another site to send searches to a Scourli instance.
Replace `https://YOUR_SERVER` with the instance's public base URL. Change the input ID if the
page already uses `search-query`:

```html
<form action="https://YOUR_SERVER/search" method="get" role="search">
  <label for="search-query">Search</label>
  <input id="search-query" type="search" name="q" required>
  <button type="submit">Search</button>
</form>
```

The browser submits the query using the same public search route as the main
site. The form works without JavaScript and loads no third-party scripts or
iframes. The instance's normal search privacy and result preferences apply.

## OpenSearch

Scourli ships a standard OpenSearch description file at `/opensearch.xml`.
Modern browsers (Chrome, Firefox, Edge, Safari) can import this file so users
can set Scourli as a browser search engine directly from the address bar.

```xml
<!-- The browser discovers the description via this <link> tag in the HTML head -->
<link rel="search"
      type="application/opensearchdescription+xml"
      title="Search"
      href="/opensearch.xml" />
```

No configuration is required. The OpenSearch description is generated
dynamically and always reflects the running instance's base URL.

## Alert Webhooks

Search alerts can deliver results to a webhook endpoint in addition to
email and RSS. Configure a webhook URL when creating an alert:

```bash
# Via API
curl -q -LSsf -X POST https://YOUR_SERVER/api/{api_version}/alerts \
  -H "Content-Type: application/json" \
  -d '{
    "query": "golang security",
    "category": "general",
    "frequency": "daily",
    "email": "alerts@example.com",
    "deliver_webhook": true,
    "webhook_url": "https://hooks.example.com/ingest"
  }'
```

When webhook delivery is enabled, the create response includes
`webhook_secret`. The alert creation page displays the same value. Save it
securely: the secret is encrypted at rest and is also available through the
alert's private management page and API response. Anyone with the management
link can access it, so treat that link and the secret as credentials.

### Webhook payload

```json
{
  "alert": {
    "id": "<opaque-id>",
    "query": "golang security",
    "category": "general",
    "frequency": "daily",
    "manage_url": "https://YOUR_SERVER/alerts/manage/<token>"
  },
  "results": [
    {
      "title": "...",
      "url": "https://...",
      "snippet": "..."
    }
  ],
  "sent_at": "2025-01-15T03:00:00Z"
}
```

The request includes `X-Search-Alert-Signature: sha256=<hex>`, an HMAC-SHA256
signature over the exact JSON request body using the alert's webhook secret.
Webhook requests use the configured retry count and retry delay from
`search.alerts.webhook_max_retries` and
`search.alerts.webhook_retry_delay_minutes`. Those settings apply only when a
transport error proves the request was never written to the peer. HTTP
responses and ambiguous or post-write errors are final because alert webhook
POSTs do not have a receiver-honored idempotency key.

## Alert RSS Feeds

Each alert has a unique private RSS feed URL. The server returns the RSS URL
when the alert is created, and the accountless management page shows the URL
for an existing alert. Keep the URL private: possession of its unguessable
token grants access to that alert's feed. Email verification is not required.

RSS feeds are compatible with any standard RSS reader (Feedly, NetNewsWire,
Miniflux, etc.) and support the Atom 1.0 and RSS 2.0 formats.
The CLI can write a feed to standard output with
`scourli-cli alerts rss RSS_TOKEN`; use the feed's RSS token, not its manage
token.

## Prometheus Metrics

Scourli exposes Prometheus and Grafana dashboard services under
`/server/metrics`, `/api/{api_version}/server/metrics`, `/api/metrics`, and (by default)
`/metrics`. Metrics are enabled by default, but each service requires its own
bearer token. Configure `metrics.prometheus.token` for Prometheus,
`metrics.grafana.token` for the dashboard, and
`metrics.loki.token.pull` for outbound Loki delivery status. Keep all metrics
endpoints internal and do not expose them through a public reverse proxy.
The `/server/metrics/loki` endpoint returns local delivery status only and never
probes Loki or returns log lines, destination URLs, or credentials.
The Grafana dashboard's titles, descriptions, and query legends use the
request's selected language (`?lang=`, the `lang` cookie, then
`Accept-Language`).
The Prometheus output includes live scourli-cache hits, misses, size, bytes, and
evictions under the fixed `cache="search"` label, plus search duration by
category and engine request/error counters. Optional system and Go runtime
series are omitted when their corresponding `include_system` or
`include_runtime` setting is false.
`scourli_remote_log_dropped_events_total{sink="loki|syslog"}` counts events
dropped before delivery by an enabled remote log sink, including queue overflow
and shutdown deadlines.

```yaml
# prometheus.yml scrape config
scrape_configs:
  - job_name: scourli
    static_configs:
      - targets: ['localhost:64580']
    metrics_path: /server/metrics
    authorization:
      credentials: 'your-prometheus-service-token'
```

The token is sent in the `Authorization` header. Empty service tokens disable
that service and return `403`; query-string tokens are not accepted. The
`metrics.allow_unauthenticated` escape hatch is only for a
firewalled internal network. See [Configuration](configuration.md) for all
metrics settings.

## GraphQL

Scourli exposes a read-only GraphQL API. The interactive GraphiQL explorer is
served at `GET /server/docs/graphql`. Both `/api/{api_version}/server/graphql` and the
direct `/api/graphql` alias accept queries over GET or POST. GET uses `query`
and optional JSON `variables` and `operationName` URL parameters. POST accepts
JSON query requests; the versioned endpoint also accepts the explorer's
URL-encoded form submission and returns the rendered result page. Mutations
are unsupported.
Core search, autocomplete, instant-answer, direct-answer, and health fields use the same services as REST; inspect the live GraphiQL schema for current query arguments and response fields. REST-only operations remain documented in the REST API reference.
Schema type and field descriptions follow the request language, including in
GraphQL introspection responses.

```bash
curl -q -LSsf -X POST https://YOUR_SERVER/api/{api_version}/server/graphql \
  -H "Content-Type: application/json" \
  -d '{"query": "{ search(q: \"golang\") { results { title url } } }"}'
```

## Model Context Protocol (MCP)

Scourli exposes an MCP Streamable HTTP endpoint backed by the REST API. It uses
JSON-RPC over `POST`; there is no stdio mode or separate MCP service. The
canonical endpoint is `/api/{api_version}/server/mcp`, with direct aliases at `/api/mcp`
and `/mcp`. MCP is always enabled; there is no configuration, environment, or
CLI switch for disabling it.

Every MCP request requires a valid bearer token. Use an owner or linked token
for owner-scoped access; operator-only tools require the operator token. For a
client, create a separate linked token at
`/server/preferences/tokens` and send it in the `Authorization: Bearer ...`
header. Do not use the operator token for an MCP client. Cookies are ignored.
Tool availability follows the caller's permissions, and token-management
operations are not exposed as tools.

The server renders connection instructions and the current tool list at
`/server/help/mcp`. It accepts only revision `2026-07-28`. Each POST must include
`MCP-Protocol-Version: 2026-07-28`, a matching `Mcp-Method` header, and the
same protocol version under `params._meta["io.modelcontextprotocol/protocolVersion"]`.
Calls to `tools/call`, `resources/read`, and `prompts/get` also require a
matching `Mcp-Name` header. `initialize` handshakes and other protocol revisions
receive `UnsupportedProtocolVersionError`; MCP has no session ID.
See the [MCP specification](https://modelcontextprotocol.io/specification).

## Discovery and web standards

| Route | Purpose |
|-------|---------|
| `/api/autodiscover` | Machine-readable server, API, and CLI compatibility metadata |
| `/opensearch.xml` | OpenSearch description, when OpenSearch is enabled |
| `/feed.xml` | Atom 1.0 feed of recent public searches (`GET` and `HEAD`) |
| `/rss.xml` | RSS 2.0 feed of the same recent public searches (`GET` and `HEAD`) |
| `/.well-known/llms.txt` and `/llms.txt` | Machine-readable API and capability summary |
| `/.well-known/security.txt` | RFC 9116 security contact and disclosure details |
| `/.well-known/pgp-key.asc` | Published security-report encryption key, when configured |
| `/.well-known/change-password` | `404` because this project has no user passwords or account system |
| `/robots.txt` | Crawler guidance |
| `/sitemap.xml` | Public-page sitemap |

The Atom and RSS feeds list the same recent queries and timestamps, never
results, client addresses, users, or sessions. Queries matching sensitive
patterns are dropped before they enter the feed. Empty Atom feeds use the
response-generation time for the required feed-level `updated` element; empty
RSS feeds omit `lastBuildDate`. Both feeds are always served;
`seo.feed.max_items` controls their entry limit.

Scourli does not enable WebFinger, OpenID Provider Metadata, Android App Links,
or Apple app-site-association endpoints. Unknown `/.well-known/*` paths return
`404`. See [Security](security.md) for the security-reporting endpoints and
configuration.

## Security.txt / Well-Known

Scourli serves a `/.well-known/security.txt` file for responsible disclosure.
Operators configure the contact and PGP publication settings under
`web.security` in `server.yml` or any `server.d/` drop-in. Manage the keypair with
`scourli --maintenance pgp`; see [Security](security.md) for details. On Tor,
the file contains the onion contact form and optional `tor.contact_email` only;
if both are unavailable, Scourli returns `404` instead of publishing clearnet
contacts.
