# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Invent keys, defaults, environment overrides, or precedence.
- Store secrets in `server.yml`, expose runtime configuration through an API/admin UI, or read unlisted environment variables as overrides.
- Turn an invalid configuration value into a startup failure when AI.md defines fallback to a lower layer or the built-in default.
- Write configuration, secret, cache, or data files outside the specified paths or permissions.

## CRITICAL - ALWAYS DO
- Use the exact keys, types, defaults, and allowed values in the current AI.md PART 5 reference.
- Keep `server.yml`, `server.d/` drop-ins, and `secrets.yml` as the file-only configuration surfaces; reload them using the specified file watcher.
- Follow AI.md's closed environment-variable list and read-time/precedence rules; every-start variables override files, init-only values seed files once.
- Validate values and cross-field constraints at startup and reload; ignore invalid configuration values with the specified single warning and lower-layer fallback, keeping startup available except for the explicitly fatal file permission/path cases.
- Keep `cache.ttl` separate from the fixed per-content cache TTLs, honor kind-specific `log.*.custom` formats before `log.custom`, and use the documented fallback layout with one warning when a custom format is empty.
- Treat `MODE=debug` as an explicit mode that defaults the separate debug flag on; explicit `--debug` or non-empty `DEBUG` wins, and every debug route remains operator-token protected.
- Use only current configuration keys and final database schemas; old settings are not migrated and installations below the active reset cutoff are reset for operator reconfiguration.
- Follow mode-specific behavior from PART 6 and process identity/privilege boundaries from PART 12.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Is there a runtime configuration API or admin UI? | No; configuration is file-only. | PART 5 |
| Where do secrets go? | `secrets.yml` with the specified restrictive permissions. | PART 5 |
| Can any environment variable override any setting? | No; only the exact declared variables and documented operator references apply. | PART 5 |
| How are application modes selected? | By the documented mode detection and precedence, never by guessed defaults. | PART 6 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| `server.yml` | Main operator-managed configuration file |
| `server.d/` | Supported configuration drop-ins |
| `secrets.yml` | Separate file for secret values |
| Init-only variable | Read once to seed configuration; subsequent changes do not override files |
| Every-start variable | Read each start and has the documented precedence over file values |

## QUICK REFERENCE
- Read the PART 5 key reference before changing configuration behavior.
- Preserve exact path, ownership, mode, reload, and reset requirements.
- This file is a concise index; read the current complete applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 5, 6, 12.
