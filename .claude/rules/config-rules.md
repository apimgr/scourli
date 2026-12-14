# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Use a YAML config filename other than `server.yml`.
- Hardcode developer defaults or silently accept invalid configuration.
- Store secrets in plaintext or bypass the canonical secret handling.

## CRITICAL - ALWAYS DO
- Use the exact configuration keys and documented defaults from the current AI.md PART 5 key reference; `server.*` is limited to process identity settings.
- Write specification-based regression tests before implementation; preserve existing behavior while changing its form.
- Validate configuration at startup and on reload; keep all settings configurable.
- Support hot reload through the specified file watcher and preserve safe migration behavior.

## Key rules
- File config is `{config_dir}/server.yml`; split config follows the specified drop-in rules.
- On privileged Windows installs, `{config_dir}` is `%PROGRAMDATA%\{internal_org}\{internal_name}\config`; data remains under its separate `data` directory.
- Environment variables and CLI overrides follow the precedence defined in PART 5.
- Keep sample config, docs, migrations, and runtime schema aligned.

- This file is a concise navigation summary; read the complete current applicable AI.md PARTs and follow their cross-references before making changes.

For complete details, see AI.md PART 5, 6, 12.
