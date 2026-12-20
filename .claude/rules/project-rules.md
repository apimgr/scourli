# Project Rules (PART 2, 3, 4)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Put source, generated documentation, build output, or runtime data in a disallowed location.
- Guess project variables, official-site values, licenses, or third-party attribution.
- Store runtime artifacts, credentials, build output, or test output in the checkout.
- Change `internal_name` or `internal_org` during an ordinary rename.
- Claim imported or generated material as owner-owned original content without the owner's explicit declaration.

## CRITICAL - ALWAYS DO
- Follow the required directory layout and exact OS-specific config/data/cache/log/backup paths.
- Keep product requirements in IDEA.md and implementation rules in AI.md.
- Use the shared path and directory implementations; resolve values from IDEA.md and runtime detection rather than hardcoding development values.
- Preserve provenance, license terms, and required attribution for dependencies, assets, datasets, and generated content.
- Keep build products and runtime data under the project-scoped temp or runtime locations specified by AI.md.
- Write specification-based tests before implementation and preserve existing behavior.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Where does project source live? | Under the prescribed `src/` language layout. | PART 3 |
| Where do docs and test scripts live? | `docs/` and repository-root `tests/`, respectively. | PART 3 |
| Are project paths freely chosen? | No; use AI.md's platform-specific path table and shared helpers. | PART 4 |
| Is a license selected by guesswork? | No; follow the project specification and its attribution rules. | PART 2 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Project name | Mutable user-facing repository and binary name |
| Internal name | Stable on-disk identity from IDEA.md, changed only by an explicit rename or fork setup |
| Generated asset | Output produced from tracked source or a documented generator |
| Runtime artifact | Database, cache, log, build, test, or other execution output, not project source |

## QUICK REFERENCE
- Server binary: `scourli`; required companion client: `scourli-cli`.
- Source is in `src/`; docs in `docs/`; repository test scripts in `tests/`; Docker files in `docker/`.
- Search for reusable implementations and check allowed/forbidden paths before creating files.
- This file is a concise index; read the current complete applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 2, 3, 4.
