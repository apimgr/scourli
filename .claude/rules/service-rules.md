# Service Rules (PART 23, 24)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Require root for routine server operation or continue privileged work after the required drop.
- Guess platform service-manager behavior or alter host service configuration as an application workaround.
- Run application work that needs privilege after the final privilege drop.

## CRITICAL - ALWAYS DO
- Complete only the specified privileged setup, then drop to the dedicated runtime identity before normal service work.
- Detect supported service managers and follow their exact platform paths, unit names, users, and commands.
- Keep install/status/start/stop/restart behavior safe, idempotent, reversible, and documented.
- Print actionable service commands without silently mutating host service state.
- Test the lifecycle in the prescribed isolated OS environment.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Does normal operation require root? | No; only documented initialization may require privilege. | PART 23 |
| Can the process retain privilege after setup? | No; perform the specified privilege drop. | PART 23 |
| May the app change host service state automatically? | Only as explicitly specified for the requested service operation. | PART 24 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Privileged initialization | Narrow setup work completed before privilege drop |
| Runtime identity | Dedicated unprivileged account used by the server |
| Service manager | Supported OS component that controls service lifecycle |

## QUICK REFERENCE
- Use AI.md's platform-specific service/path table; do not rely on host guesses.
- Preserve no-root operation after privilege drop and clear operator instructions.
- This file is a concise index; read the current complete applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 23, 24.
