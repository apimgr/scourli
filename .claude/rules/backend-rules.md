# Backend Rules (PART 9, 10, 11, 31)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Leak raw errors, credentials, tokens, private request data, or secret-bearing URLs to clients or logs.
- Use bcrypt, plaintext credential storage, unparameterized queries, or non-constant-time credential comparisons.
- Hold shared state locks during network requests, retries, or backoff waits.
- Let an invalid remote database configuration silently fall back to SQLite or another driver.
- Make Tor or I2P a required condition for normal application startup or turn the proxy into a visitor-selected relay.

## CRITICAL - ALWAYS DO
- Use the PART 9 error envelope, status, retry, cache TTL, invalidation, and failure behavior.
- Treat the PART 9 per-content TTL table as fixed; `cache.ttl` applies only to project-owned entries that specify no TTL, and API response caching is limited to identical public responses.
- Keep all database operations parameterized and behind the specified store and final-schema layer; do not add schema migrations.
- Support SQLite plus only the remote drivers and aliases listed in PART 10; remote drivers use the specified local SQLite mirror and recovery behavior.
- Hash account login passwords with Argon2id where accounts exist, encrypt backup passwords at rest, and hash API tokens with SHA-256.
- Redact secrets from diagnostics; apply CSRF, XSS, SSRF, IDOR, and path-traversal protections.
- Preserve the current PART 11 credential timing and identity rules, including the fixed response-time floor and opaque public resource identifiers; never echo raw credentials or their full-token hashes.
- Enable Tor by default when its binary is available; keep I2P off by default outside the specified container mode and require its documented provider/SAM configuration.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| How are login passwords stored? | Argon2id hashes, only where login accounts are defined. | PART 11 |
| How are backup passwords stored? | Encrypted at rest; never plaintext or hashed as a substitute. | PART 11 |
| How are API tokens stored? | SHA-256 hash, with raw values delivered only as specified. | PART 11 |
| Does a remote database failure switch to SQLite? | No; follow the specified failure and recovery behavior. | PART 10 |
| Is Tor/I2P required for startup? | No; follow their independent defaults and provider availability. | PART 31 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Typed error | Stable internal error category mapped to the specified public response |
| Local mirror | SQLite copy used by remote database drivers under the configured data path |
| Operator token | Server-management credential handled under PART 11's token rules |
| Tor hidden service | Optional inbound onion service and application-owned outbound SOCKS support |

## QUICK REFERENCE
- Read the relevant security, database, and overlay-network subsection before changing any of these flows.
- Validate and authorize on the server; never trust client state for security decisions.
- This file is a concise index; read the current complete applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 9, 10, 11, 31.
