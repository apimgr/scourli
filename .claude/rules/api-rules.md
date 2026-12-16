# API Rules (PART 13, 14, 15)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Publish internal/debug, metrics, health-control, or Tor-control routes in public OpenAPI/GraphQL inventories.
- Skip server-side input validation, authentication, authorization, or the canonical error envelope.
- Let route registration, handler behavior, OpenAPI, GraphQL, tests, and docs drift apart.
- Expose operator/owner data through public GraphQL or weaken TLS certificate validation.

## CRITICAL - ALWAYS DO
- Follow the exact health/version responses, API version, route naming, methods, content negotiation, schemas, and status codes from the current PARTs.
- Keep route and parameter inventories authoritative; update generated OpenAPI/GraphQL and their tests with each API change.
- Use the methoded route inventories as the source for drift checks; distinguish API, page, and internal routes exactly as PART 14 defines, including aliases and conditional mounts.
- Keep public GraphQL read-only and limited to the specified public data; operator and owner actions remain REST-only.
- Make TLS and certificate automation operator-configured, secure, and compatible with the specified ACME/Let's Encrypt flow.
- Keep DNS-01 credentials in the flat provider-variable map, encrypted in `secrets.yml`; validate by constructing the configured provider and never expose credential values.
- Validate request size, content type, body, query, and path parameters before handling.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| What is the public API version? | Use the single current AI.md-defined version and path prefix. | PART 13, 14 |
| Where are operator/owner actions exposed? | Versioned REST routes with the specified access controls. | PART 14 |
| Is public GraphQL writable? | No; it is read-only and excludes protected data. | PART 14 |
| Who controls TLS and Let's Encrypt? | The operator through the documented configuration. | PART 15 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Public route | API/page route intentionally exposed to visitors |
| Internal route | Operational endpoint excluded from public schema and docs |
| Content negotiation | Selecting the defined representation based on request headers/path |
| ACME | Certificate automation protocol used by the documented Let's Encrypt flow |

## QUICK REFERENCE
- Trace route registry → middleware → handler → schema → tests → docs.
- Keep health/version metadata consistent across binaries, API, and deployment surfaces.
- This file is a concise index; read the current complete applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 13, 14, 15.
