# Feature Rules (PART 17, 18, 19, 20, 21, 22)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Add premium tiers, paywalls, external cron, embedded GeoIP databases, or an unspecified GeoIP fallback.
- Let an optional remote data source or feature failure prevent normal server startup.
- Restore untrusted backup data without the specified authorization, limits, validation, and rollback.
- Expose metric log contents, target URLs, tenant identifiers, credentials, or raw errors.

## CRITICAL - ALWAYS DO
- Implement email and notification channels, configuration, and delivery failures exactly as specified.
- Include the required maintenance-entered, self-healing-exhausted, and maintenance-recovered templates; send only to `contact.admin.email`, with recovery email controlled by `maintenance.notify.on_exit`.
- Use the always-running built-in scheduler with persistent task state, startup catch-up, and per-task panic recovery; follow `scheduler_history` and audit rules exactly.
- Keep scheduled cookie signing key rotation enabled on the documented cadence and driven by `scheduler.cookie_key_rotation.schedule`.
- Use sapics/ip-location-db's specified release data; never embed it or use a MaxMind fallback. Maintain its databases with the built-in scheduler and fail open as specified.
- Keep metrics internal and read-only; require each service's separate bearer token by default, allowing unauthenticated access only with the explicit firewalled setting.
- Keep the Loki endpoint limited to its exact delivery-status contract; it never exposes logs, URLs, tenants, credentials, or raw errors.
- Encrypt backups, verify integrity, authorize restore, and rollback failed restores.
- Make update checks/install behavior honor the configured mode, verification, and restart contract.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Is scheduled work delegated to system cron? | No; use the built-in scheduler. | PART 18 |
| Does a successful scheduled run create an audit event? | No; record it in `scheduler_history` as specified. | PART 18 |
| Is GeoIP allowed to block requests when data is unavailable? | No; follow the fail-open risk-signal behavior. | PART 19 |
| Are metrics unauthenticated by default? | No; per-service bearer tokens are required unless the firewalled exception is explicitly enabled. | PART 20 |
| Are backup contents trusted on restore? | No; validate and authorize before applying. | PART 21 |
| Are all notification channels always enabled? | No; follow the documented channel configuration and defaults. | PART 17 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Scheduler history | Persistent record of successful scheduled runs, without an audit event |
| GeoIP database | Downloaded data from the specified sapics/ip-location-db source, maintained by the built-in scheduler |
| Metrics delivery status | Read-only service status; no external network probe or log content |
| Backup restore | Privileged state replacement governed by PART 21 validation and rollback |
| Update | Verified release lifecycle with the specified apply/restart behavior |

## QUICK REFERENCE
- Keep feature configuration, operator pages, API behavior, docs, and failure paths aligned.
- Do not infer provider or dataset behavior that IDEA.md/AI.md leaves undefined; record unresolved work.
- This file is a concise index; read the current complete applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 17, 18, 19, 20, 21, 22.
