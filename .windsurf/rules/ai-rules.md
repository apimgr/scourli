---
trigger: model_decision
description: "Apply ai rules when its AI.md topics are relevant."
---

# AI Rules (PART 0, 1)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Guess when the specification, product definition, or repository can answer.
- Implement before reading the complete relevant PART and following its cross-references.
- Modify AI.md or add unspecified behavior.
- Leave stubs, partial implementations, or TODO/FIXME/HACK markers.

## CRITICAL - ALWAYS DO
- Treat AI.md as the read-only implementation source of truth and IDEA.md as product behavior.
- Before editing, inventory the whole topic: list its terms, synonyms, paths, numbers, limits, and defining wording; search the project and AI.md; read every hit; classify it as change, keep (with reason), or reference; update every statement; search again and report the inventory and intentional keeps.
- Keep implementation, IDEA.md, README, API descriptions, and docs synchronized.
- Finish the current section before following references, then return to the original section.
- Verify changes against the relevant PARTs and FINAL CHECKPOINT.

## Key rules
- Read relevant PARTs completely before changes; ask only when a material product decision is absent.
- Search for reusable code and preserve existing user changes.
- Do not claim checks that were not run.

- This file is a concise navigation summary; read the complete current applicable AI.md PARTs and follow their cross-references before making changes.

For complete details, see AI.md PART 0, 1.
