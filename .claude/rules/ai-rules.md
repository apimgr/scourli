# AI Rules (PART 0, 1)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Guess when AI.md, IDEA.md, the repository, or a command can establish the answer.
- Implement before reading the complete relevant PART and following its cross-references.
- Modify AI.md, weaken a requirement, skip a test, or delete behavior to make a change pass.
- Leave stubs, partial implementations, TODO/FIXME/HACK markers, or commented-out code.
- Treat existing code, docs, or tracking files as more authoritative than AI.md.
- Invent a route contract from an IDEA.md route name; an incomplete contract is omitted and tracked until specified.

## CRITICAL - ALWAYS DO
- Treat AI.md as the read-only implementation source of truth and IDEA.md as product behavior.
- Read the relevant current PART before every task; finish the current section before following references, then return.
- Before editing, inventory the whole topic: list its terms, synonyms, paths, numbers, limits, and defining wording; search the project and AI.md; read every hit; classify it as change, keep (with reason), or reference; update every statement; search again and report the inventory and intentional keeps.
- Preserve established behavior while implementing the exact specified form; write specification-based regression tests first.
- Keep code, server-rendered pages, IDEA.md, README, API descriptions, and docs synchronized.
- Verify changes against the relevant PARTs and the FINAL CHECKPOINT; report only checks actually run.
- Record unresolved implementation findings in TODO.AI.md; record only verified internal AI.md contradictions in the separately designated template issue tracker.
- For an IDEA.md-only route, require its complete contract before building or documenting it; otherwise omit it and report the gap in TODO.AI.md.
- Route verified AI.md defects to the shared template inbox specified by AI.md, never to TODO.AI.md.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Which file defines implementation rules? | AI.md, read-only and authoritative. | PART 0 |
| Which file defines product behavior? | IDEA.md; it is the WHAT, while AI.md is the HOW. | PART 0 |
| What if the implementation or docs disagree with AI.md? | Correct the implementation/docs to AI.md; never change AI.md to fit them. | PART 0 |
| What if a material product decision is unspecified? | Ask only after checking AI.md, IDEA.md, and repository sources. | PART 0 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| AI.md | Read-only implementation specification and source of truth |
| IDEA.md | Product description, project variables, and business behavior |
| PART | A numbered AI.md implementation section; follow its cross-references and return |
| Operator | Person who deploys and manages the server using the CLI and configuration files |

## QUICK REFERENCE
- Follow the project TODO rules; TODO.AI.md tracks unfinished implementation work only.
- Preserve user work and use the repository's documented verification and commit workflow.
- Refresh all 13 `.claude/rules/*.md` summaries whenever AI.md is newer.
- This file is a concise index; read the current full applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 0, 1.
