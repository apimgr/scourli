# Project SPEC

Project: scourli
Role: Efficient loader for AI.md

Reset cutoff: `202612310712` (recorded from the current AI.md specification).

`AI.md` is the read-only source of implementation rules; `IDEA.md` defines product behavior and project variables. Read both before implementation, then read the relevant `.claude/rules/` and AI.md PARTs. Never guess when requirements are unclear; preserve user changes and keep docs in sync.

## Before ANY Code Change

Search and read the code, tests, and complete relevant AI.md PART first. Before editing, inventory the whole topic: list its terms, synonyms, paths, numbers, limits, and defining wording; search the project and AI.md; read every hit; classify it as change, keep (with reason), or reference; update every statement; then search again and report the inventory and intentional keeps.

Terminology: server = `scourli`; required client = `scourli-cli`; operator = person managing the server through CLI and `server.yml`.

For complete implementation details, follow `AI.md`. Project-specific business logic belongs in `IDEA.md`. Keep this file a short loader; `CLAUDE.md` must be its byte-identical copy.
