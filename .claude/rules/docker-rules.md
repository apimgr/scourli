# Docker Rules (PART 26)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Put Dockerfiles outside `docker/` or add a root-level Dockerfile.
- Create a Docker user or `USER` directive when the server must start privileged for its specified initialization/drop flow.
- Put secrets in image layers, build arguments, labels, or committed Compose defaults.
- Publish production images from a local Makefile target.

## CRITICAL - ALWAYS DO
- Follow the current multi-stage Dockerfile, target, tag, label, port, health-check, and runtime contracts in PART 26.
- Start the application as required for its own initialization and privilege drop; do not replace its process behavior with container-only privilege handling.
- Keep runtime dependencies minimal and use the specified image health command and status semantics.
- Keep Compose, image checks, deployment examples, security guidance, and actual image behavior synchronized.
- Verify runtime behavior and Tor health with the prescribed image checks.

## KEY DECISIONS (pre-answered)
| Question | Answer | Spec Reference |
|----------|--------|----------------|
| Where do Dockerfiles live? | Under `docker/`. | PART 26 |
| Who publishes images? | CI workflows; local Makefile builds do not publish. | PART 26, 27 |
| How is container health checked? | Run the server's specified `--status` command. | PART 13, 26 |

## TERMINOLOGY
| Term | Meaning |
|------|---------|
| Image target | The documented production or devel image build target |
| Runtime image | Multi-stage image containing the built binary and required runtime files |
| Health check | Container probe using the server's status contract |

## QUICK REFERENCE
- Keep image construction reproducible and secrets out of layers.
- Run image/runtime tests through the project gate and clean task-owned containers afterward.
- This file is a concise index; read the current complete applicable AI.md PART before acting.

---
For complete details, see AI.md PART 26.
