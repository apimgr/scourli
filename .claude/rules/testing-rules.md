# Testing Rules (PART 28, 29, 30)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Run Go builds, tests, package managers, or project executables on the host.
- Let tests use uncontrolled external services or leave output in tracked source.
- Weaken/delete tests to make changes pass, omit accessible/no-JS pages, or claim checks not run.
- Leave ReadTheDocs content, translation keys, locale parity, or accessibility checks out of the required gates.

## CRITICAL - ALWAYS DO
- Define the success check, write spec-based regression coverage, and run it through the official wrapper and isolated toolchain.
- Keep coverage at the AI.md floor and run the complete project `make test`/lint gates before commit as specified.
- Use local controlled service fixtures for integration tests and place artifacts under the project-scoped temp root outside the checkout.
- Check generated API/schema output and strict MkDocs/docs validation through their documented gates.
- Preserve localization parity, language fallback, accessible labels/contrast, responsive layout, and server-rendered behavior.
- Ensure every message key named by AI.md examples, templates, and rules exists in English and every shipped locale; keep all binaries on the same embedded locale files and use literal named-token interpolation, never printf-style formats.
- Run browser E2E at the prescribed point and verify no-JavaScript core flows as well as enhanced flows.
- Keep performance capacity and soak acceptance separate from routine tests and follow the exact resource/time limits.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Where do Go tests and lint run? | In the prescribed container/VM via the session gate wrapper. | PART 28 |
| Where do test/build outputs go? | Project-scoped external temp storage, removed when complete. | PART 28 |
| Are docs and localization optional checks? | No; strict docs, locale, accessibility, and page checks are part of compliance. | PART 29, 30 |
| Is a successful compile sufficient? | No; verify observable required behavior and the complete gate. | PART 28, FINAL |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Regression test | Spec-derived test that fails before the behavior fix and passes after it |
| Controlled integration | Test using the project-prescribed isolated service and bounded fixtures |
| No-JS tier | Server-rendered behavior with JavaScript disabled |
| Soak acceptance | Separate long-duration stability test with the PART 1/28 criteria |

## QUICK REFERENCE
- Use `bash "$HOME/.codex/hooks/test-lint-run.sh" {test|lint|both} -- <command>`.
- Use Docker/VM for project toolchains; host checks are limited to approved static text checkers.
- This file is a concise index; read the current complete applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 28, 29, 30.
