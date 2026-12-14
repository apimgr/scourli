# Makefile Rules (PART 25)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Add Makefile targets outside `help`, `build`, `test`, `release`, `docker`, and `clean`.
- Call Makefile targets from CI/CD workflows.
- Build Go binaries on the host or write build/test outputs into the checkout.

## CRITICAL - ALWAYS DO
- Keep `help` as the default goal and make each allowed target match its AI.md contract.
- Run Go build/test/lint tools in the maintained Docker toolchain with CGO disabled and VCS stamping disabled.
- Keep module/build caches under the project-scoped temp directory and mount the canonical toolchain cache paths.
- Keep `test` coverage, vulnerability, generation, integration, and cleanup stages as specified.
- Keep cleanup targeted to generated resources owned by the task.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Is Makefile the CI interface? | No; CI uses explicit commands. | PART 25, 27 |
| What is the default target? | `help`. | PART 25 |
| Where do Go module/build caches live? | `$PROJECT_TMP_DIR/go/mod` and `$PROJECT_TMP_DIR/go/build`. | PART 25 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Local development target | One of the six specified Makefile goals |
| Project-scoped temp root | External-to-checkout location for build/test artifacts |

## QUICK REFERENCE
- Only one `make` invocation may run at a time for this project.
- Use the test/lint wrapper and prescribed container; clean task-owned artifacts afterward.
- This file is a concise index; read the current complete applicable AI.md PART before acting.

---
For complete details, see AI.md PART 25.
