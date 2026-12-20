# Binary Rules (PART 7, 8, 32)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Enable CGO or build Go binaries directly on the host.
- Omit the required companion client, supported target, canonical name, or specified CLI behavior.
- Hardcode a Go version in docs/examples or embed build metadata outside the AI.md allowlist.
- Make the client assume the official website is a running server.

## CRITICAL - ALWAYS DO
- Build with `CGO_ENABLED=0` in the prescribed Go container and `GOFLAGS=-buildvcs=false`.
- Provide the `scourli` server and required `scourli-cli` client; follow each binary's CLI, help, output, error, and config contract.
- Build all eight OS/architecture combinations required by PART 7.
- Embed only the specified version, commit, build epoch, and official-site fields; derive runtime date as specified.
- Keep client commands aligned across CLI, TUI, and GUI where PART 32 requires shared behavior.
- Protect client configuration paths and files with exact OS-specific permissions; use explicit configured server URLs.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| What binaries are required? | `scourli` and `scourli-cli`. | PART 7, 8, 32 |
| Which targets are built? | Linux, macOS, Windows, and FreeBSD, each for amd64 and arm64. | PART 7 |
| Where are Go builds run? | In the maintained Go toolchain container with CGO disabled. | PART 7 |
| Does the client contact the official website by default? | No; use the explicit/configured server URL. | PART 32 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Server | Main `scourli` binary, runs as the service |
| Client | Required `scourli-cli` binary, with the PART 32 CLI/TUI/GUI surfaces |
| Build epoch | Canonical embedded build timestamp input used to derive runtime build date |

## QUICK REFERENCE
- Keep flags, help, completions, errors, translations, and docs synchronized.
- Read PART 32 before changing client commands or mode-specific behavior.
- This file is a concise index; read the current complete applicable AI.md PARTs before acting.

---
For complete details, see AI.md PART 7, 8, 32.
