# CI/CD Rules (PART 27)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Call Makefile targets from CI.
- Omit a required provider workflow, security gate, supported platform, or release artifact.
- Use mutable third-party GitHub Actions refs, excessive permissions, or secrets on untrusted fork code.
- Allow CI to publish credentials or release content containing unexpanded variables/placeholders.
- Exclude hand-written source from secret scanning or silently allow unverified findings.

## CRITICAL - ALWAYS DO
- Keep GitHub Actions, Gitea Actions, Forgejo Actions, GitLab CI, and Jenkins behavior aligned with PART 27.
- Use explicit commands, the documented Go/Docker toolchain, `CGO_ENABLED=0`, `GOFLAGS=-buildvcs=false`, and the canonical external cache paths.
- Use least-privilege job permissions and full-SHA pins for third-party GitHub Actions.
- Build all required targets and verify release checksums, SBOMs, notes, and provenance where supported.
- Validate `OFFICIAL_SITE` as a single-line HTTP(S) URL before it enters workflow environment files, build args, or linker flags; apply the same source precedence and validation in every provider.
- Pin container images in workflow and Compose policy checks, while allowing only the documented build-image placeholders and digest-pinned references.
- Run secret scanning on code-changing push/PR ranges and the scheduled full-history scan with AI.md's verified/unknown policy and narrow exclusions.
- Verify CI after every push and resolve failures before reporting completion.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Can CI invoke Makefile targets? | No; spell out commands in each workflow. | PART 25, 27 |
| Which providers are required? | GitHub, Gitea, Forgejo, GitLab, and Jenkins. | PART 27 |
| What is allowed in `.github/trufflehog-exclude.txt`? | Only the specified files/fixtures with documented reasons; never hand-written source. | PART 27, Secret Scan Job |
| What blocks a range secret scan? | Verified and unknown findings; inspect and inline-allowlist only reviewed true false positives. | PART 27 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Range scan | Secret scan of commits in a push/PR range; unknown findings block |
| Full-history scan | Scheduled/new-branch scan; verified findings block and unverified noise is reported |
| Generated-text guard | Workflow check preventing unresolved variables or spec placeholders from reaching releases |
| Ephemeral runner | Disposable CI worker that does not persist project execution state |

## QUICK REFERENCE
- Keep provider workflows in parity; only provider-specific syntax may differ.
- Check job results and external CI status after pushing.
- This file is a concise index; read the current complete applicable AI.md PART before acting.

---
For complete details, see AI.md PART 27.
