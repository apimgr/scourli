# Development Guide

This guide covers how to contribute to Scourli development.

## Prerequisites

- Git
- Docker (required; Go commands run in `casjaysdev/go:latest`)
- Make

## Getting Started

### Clone the Repository

```bash
git clone https://github.com/apimgr/scourli.git
cd scourli
```

### Build

```bash
# Build debug binaries for the host and all 8 release platforms
make build

# Build production artifacts, source archive, and checksums locally
make release

# Verify generated GraphQL SDL and OpenAPI snapshots without changing the checkout
PROJECT_TMP_DIR="${TMPDIR:-$HOME/.local/tmp}/apimgr/scourli"
mkdir -p "$PROJECT_TMP_DIR/go/mod" "$PROJECT_TMP_DIR/go/build" "$PROJECT_TMP_DIR/runs"
docker run --rm --no-healthcheck \
  -v "$PWD:/app" \
  -v "$PROJECT_TMP_DIR:$PROJECT_TMP_DIR" \
  -v "$PROJECT_TMP_DIR/go/mod:/usr/local/share/go/pkg/mod" \
  -v "$PROJECT_TMP_DIR/go/build:/usr/local/share/go/cache" \
  -w /app \
  -e PROJECT_TMP_DIR="$PROJECT_TMP_DIR" \
  -e GOMODCACHE=/usr/local/share/go/pkg/mod \
  -e GOCACHE=/usr/local/share/go/cache \
  -e CGO_ENABLED=0 \
  -e GOFLAGS=-buildvcs=false \
  casjaysdev/go:latest bash scripts/check-generated.sh

# Build Docker image
make docker
```

OpenAPI and GraphQL artifacts are generated from their source annotations or
schema. Do not edit `src/swagger/openapi.json` or
`src/graphql/schema_generated.go` by hand. CI and verification use
`scripts/check-generated.sh` to generate candidates under the project temp root
and compare them with the checked-in snapshots. The same check runs the module
tidy operation against the disposable copy and compares `go.mod` and `go.sum`,
so routine build, test, and release targets never rewrite tracked files. After
reviewing an intentional module or API snapshot update, pass `--update` to
promote the candidate files.

The Makefile bind-mounts the project-scoped module and build caches at
`/usr/local/share/go/pkg/mod` and `/usr/local/share/go/cache`, and explicitly
sets `GOMODCACHE` and `GOCACHE` to those paths in every Go toolchain container.
CI jobs use the same canonical Go cache locations in their isolated containers;
they may start cold. Jenkins mounts the canonical project temp root. GitLab
configures no `cache:` because its cache paths must be relative to the checkout;
its jobs build cold and keep temporary data under the external project temp root.
The forbidden `.ci-tmp` path is ignored as a safeguard and is never created. API
generation always runs against a disposable source copy and never rewrites
tracked files during CI.
The local release source archive excludes GitHub, Gitea, and Forgejo workflow
metadata along with VCS and build output.

### Run Tests

```bash
make test
```

### Debug Diagnostics

Use `--debug` or `DEBUG=true` to enable operator diagnostics. Every `/debug/*`
endpoint still requires the operator Bearer token. Query and cache diagnostics
are controlled by `debug.log_queries` and `debug.log_cache`.
HTTP header previews require debug mode; request and response body previews
also require `debug.log_bodies: true` and are limited by
`debug.max_body_log_size` (10 KB by default). Credentials, tokens,
cookies, and sensitive structured body fields are omitted or redacted.

## Project Structure

```
search/
├── docker/              # Docker configuration
│   ├── Dockerfile
│   ├── docker-compose.yml
│   └── rootfs/          # Container filesystem overlay
├── docs/                # Documentation
├── scripts/             # Build and install scripts
├── src/                 # Go source code
│   ├── api/             # REST API handlers
│   ├── backup/          # Backup/restore functionality
│   ├── client/          # CLI client
│   ├── config/          # Configuration handling
│   ├── database/        # Database layer
│   ├── email/           # Email functionality
│   ├── geoip/           # GeoIP lookup
│   ├── graphql/         # GraphQL handlers
│   ├── instant/         # Instant answers
│   ├── logging/         # Logging system
│   ├── model/           # Data models
│   ├── scheduler/       # Task scheduler
│   ├── search/          # Search aggregation
│   │   ├── engine/      # Search engine implementations
│   │   └── bang/        # Bang command handling
│   ├── server/          # HTTP server
│   ├── service/         # Service management
│   ├── ssl/             # TLS/SSL handling
│   ├── widget/          # Search widgets
│   └── main.go          # Server entry point
├── tests/               # Integration tests
├── go.mod
├── go.sum
├── Makefile
└── README.md
```

## Adding a New Search Engine

1. Add the implementation under `src/search/engine/` and satisfy the `search.Engine` interface in `src/search/engine.go`.
2. Register it in `src/search/engine/registry.go` and connect provider prerequisites or credentials through the existing engine configuration path. Registered engines have no operator enable/disable setting; runtime availability is automatic.
3. Add parser tests using local fixtures in `src/search/engine/testdata/`; tests must not depend on live search providers.

## Code Style

- Follow standard Go formatting (`gofmt`)
- Use meaningful variable and function names
- Add comments for exported functions
- Keep functions small and focused

### Linting

`make test` runs `go vet`, `staticcheck`, `govulncheck`, `shellcheck`, and
`shfmt` inside the Go toolchain container before running the Go tests and
coverage check. The same target then runs `tests/run_tests.sh` for binary and
integration checks.

## Testing

`make test` runs the Go package suite in the maintained Go toolchain container,
enforces the project coverage threshold, and runs `tests/run_tests.sh`. This
includes unit and route tests, locale consistency checks, live integration
checks against libSQL, PostgreSQL, MySQL, and SQL Server, and the configured
binary integration suite. The separate Incus system integration and browser
E2E scripts remain manual checks.

The coverage floor defaults to 60%. An optional `coverage_minimum` in the
`IDEA.md` project variables can raise the floor but cannot lower it.

```bash
make test
```

Environment-specific runners are available in `tests/`:

```bash
tests/run_tests.sh   # Remote database matrix and Docker integration suite
tests/database.sh    # Remote database matrix
tests/docker.sh      # Docker
tests/incus.sh [systemd|openrc|all]  # Incus service integration suite; default: all
tests/e2e.sh         # browser end-to-end, on demand
```

### Manual connection-capacity and soak acceptance

The connection-capacity check and its 2-minute steady-load soak are one
explicit manual acceptance run. The separate 24-hour long soak runs only when
the user explicitly requests it. Neither run is part of `make test`.
`tests/performance` opens real HTTP/1.1
connections to the existing `/server/healthz` endpoint, asks for JSON, and
requires a successful health response on every connection. It also measures
the p99 at 1% of the selected target, caps connection creation at 5,000 per
second, and writes a mode-0600 JSON result outside the checkout.

Run the generator in a container separate from the server container on the
same Docker host. Give it the allowlisted source IPs, a `nofile` limit adequate
for its sockets, `--pid=host`, and read-only mounts of host `/proc` and
`/sys/fs/cgroup`; pass the server process host PID from `docker top`. The
runner rejects more than 28,000 connections per source address, a ramp above
5,000 per second, non-HTTP/1.1 keep-alive responses, and any URL other than
the existing `/server/healthz` path. It does not change server or per-IP
limits.

The container entrypoint raises the server process's soft `nofile` limit to
its inherited hard ceiling before the server starts. It does not change that
hard ceiling or any host limit; the report records both server-process limits.

The report captures the shared host CPU count, total and available memory,
kernel connection settings from the host network namespace, and the generator
network namespace settings. It also captures each process's RSS, open
descriptors, thread count, `nofile` limits, and cgroup CPU/memory limits. It
samples each process at the end of the hold warm-up and every 30 seconds through
the full-target hold. After the hold, it closes connections beyond the 10% soak
share in steps of at most 5,000 per second. Once those closes are reclaimed, it
waits through the soak's first 10%, records a separate soak baseline, then
samples every 30 seconds through the steady-load phase. It checks each phase
against its own baseline and fails if RSS, open descriptors, threads, or
generator goroutines leave the 10% band, show a rising trend, or either process
restarts. The report records both phase targets, durations, warm-ups, request
rates, resource samples, source addresses, valid/failed responses, categorized
dial/initial-request/keep-alive failures, p99 values, and the first failed
criterion. Reports are written
with mode 0600 to a unique `runs/scourli-XXXXXX` directory under the
project-scoped OS temporary root.

Before each run, create its report directory and a mode-0600 snapshot of the
server host's kernel settings. The generator container's `/proc/sys/net` view
belongs to its bridge network namespace, so this sidecar keeps the host values
distinct from the generator settings in the JSON report:

```bash
PROJECT_TMP_DIR="${TMPDIR:-$HOME/.local/tmp}/apimgr/scourli"
mkdir -p "$PROJECT_TMP_DIR/runs"
RUN_DIR="$(mktemp -d "$PROJECT_TMP_DIR/runs/scourli-XXXXXX")"
python3 - "$RUN_DIR/host-kernel-settings.json" <<'PY'
import json
import pathlib
import sys

settings = {
    "nf_conntrack_count": "/proc/sys/net/netfilter/nf_conntrack_count",
    "nf_conntrack_max": "/proc/sys/net/netfilter/nf_conntrack_max",
    "ip_local_port_range": "/proc/sys/net/ipv4/ip_local_port_range",
    "tcp_max_syn_backlog": "/proc/sys/net/ipv4/tcp_max_syn_backlog",
    "somaxconn": "/proc/sys/net/core/somaxconn",
    "netdev_max_backlog": "/proc/sys/net/core/netdev_max_backlog",
    "file_max": "/proc/sys/fs/file-max",
    "nr_open": "/proc/sys/fs/nr_open",
}
snapshot = {name: pathlib.Path(path).read_text().strip() for name, path in settings.items()}
output = pathlib.Path(sys.argv[1])
output.write_text(json.dumps(snapshot, sort_keys=True) + "\n")
output.chmod(0o600)
PY
```

The generator accepts `-connections`, `-baseline`, `-ramp-per-second`, `-hold`,
`-soak`, `-soak-only`, `-baseline-hold`, `-warmup`, `-request-interval`,
`-idle-timeout`, `-server-pid`, `-url`, `-source-ips`,
`-host-kernel-settings`, and `-report`. Point the kernel-settings flag at the
sidecar created in the run directory. The 500,000-connection acceptance uses
500,000 connections, a 5,000 connection baseline, a 3-minute hold by default
(the allowed range is 2–3 minutes), an 18-second warm-up (the first 10% of the
default hold), and the default 5,000-per-second ramp. It then closes to the
50,000-connection soak share and keeps that share open and sending for 2 minutes.
The separate 24-hour long soak, only when explicitly requested, uses
`-connections 50000 -baseline 500 -soak 24h -soak-only`; its soak warm-up is
2 hours 24 minutes, followed by 24 hours at 5,000 open connections. With a
120-second idle timeout, set the request interval to 30 seconds; its 15–45
second jitter stays below half the idle timeout.

Keep build artifacts, logs, and each JSON result under
`${TMPDIR:-$HOME/.local/tmp}/apimgr/scourli/`, outside the checkout. Focused
runner tests use `go test ./tests/performance`. The opt-in
`TestManualPerformanceAcceptance` entry point runs the same binary under a
bounded Go test timeout when `RUN_MANUAL_PERFORMANCE=1`,
`PERF_RUNNER_BINARY`, and `PERF_RUNNER_ARGS` are set; never set those variables
for routine tests.

The Docker and Incus binary suites read the running server's OpenAPI document.
They request every declared API method/path, check public dispatch, and verify
protected-route behavior. The token-check endpoint is called with the configured
server token and must confirm its kind. The Incus service suite runs its public
API rate-limit burst assertion after endpoint coverage to avoid throttling the
other checks. Its route checks rotate source addresses across
`127.0.0.2`–`127.0.0.254`; the final public burst check uses stable address
`127.0.0.1`, keeping its rate-limit client identity separate. The route
inventory accepts HTTP 404 for the optional contact endpoint, while the health
smoke check requests JSON explicitly. CLI status accepts the documented
degraded-health report and exit behavior. The browser suite starts one
dedicated child-process server on port 64000–64999, records its PID and log,
and stops and waits for that process during teardown. Its local `httptest`
servers are limited to provider and page fixtures.

Set `PWA_SCREENSHOT_DIR=1` when invoking `tests/e2e.sh` to capture the PWA
install-dialog screenshots. The script writes them under its project-scoped
temporary output directory and removes them when it exits.
Server-side outbound GET requests retry transient network failures and HTTP
503 responses up to five attempts, waiting 1, 2, 4, and 8 seconds between
attempts. Client errors and non-GET requests are not retried.
The browser runtime exposes its rendered build stamp to the client and sends
the same stamp in `X-Build` responses. App and service-worker requests have
bounded abort timeouts; safe GET requests retry during restarts, respect
`Retry-After`, and show a non-blocking reconnect notice. Widget polling also
backs off from one second to 30 seconds with jitter during failures. A new
build reload waits for active requests and is deferred while a form contains
edits. A 10-second boot watchdog clears service-worker registrations and caches
once per tab; if the next boot still stalls, it displays the localized
offline-recovery panel.
The E2E runner accepts `E2E_TEST_TIMEOUT` (default `120m`), `DOCKER_TIMEOUT`
(default `9000` seconds), `DOCKER_MEM` (default `4g`), `DOCKER_CPUS` (default
`2`), and `DOCKER_CPU_SHARES` (default `256`) to tune test duration and
container resources.
The browser suite uses an internal-only Docker network; if Docker has exhausted
its bridge address pools, it falls back to Docker's built-in `none` network,
which keeps Chromium and the test process isolated from public hosts. Its Go
test container uses `/out/tmp` for compiler scratch inside the mounted,
project-scoped run directory. Test output stays outside the repository. Shared
Go module and build caches default to
`$PROJECT_TMP_DIR/go/mod/` and `$PROJECT_TMP_DIR/go/build/`; set `GO_CACHE` or
`GO_BUILD` to override either cache location. Each invocation's disposable
output remains under `$PROJECT_TMP_DIR/runs/` and is removed on exit.

`tests/docker.sh` creates a project-scoped run directory for its config, data,
and host-platform debug binaries, plus an isolated Docker network, then removes
those runtime artifacts on exit. Its binary output is isolated from Makefile
outputs under `$PROJECT_TMP_DIR/go/bin/`.
If Docker cannot allocate a new bridge because its address pools are exhausted,
the test uses Docker's existing default bridge. It builds and runs the Tor
owner SIGKILL check in its Tor-equipped container, and checks Tor and I2P bootstrap;
when outbound network access is unavailable, those checks are skipped unless
`REQUIRE_OVERLAY=1` is set. `TOR_WAIT` and `I2P_WAIT` set the bootstrap wait
limits in seconds (defaults: 300 and 600).
`tests/incus.sh` builds host-platform debug binaries directly in its run-scoped
temporary directory, uses the shared Go module/build caches, and keeps runtime
config/data under `$PROJECT_TMP_DIR/runs/`. It runs the Tor owner SIGKILL check
in each Tor-equipped systemd/OpenRC container. Missing-provider checks hide and
restore discovered and common executable paths so alternate `PATH` aliases do
not make a removed provider appear installed. Provider status assertions run
after provider resolution. For the missing-I2P-provider check, the runner stops
the server before hiding provider binaries, then starts it with those binaries
hidden. It waits for the complete disabled/no-provider health state before
asserting it, and prints the observed I2P state if it does not settle. The
runner removes the temporary runtime directory and test instances on exit. It
uses the shared Incus default profile,
`incusbr0` network, and default storage pool. Its optional first
argument selects `systemd`, `openrc`, or `all` (the default). `INCUS_CPUS` (default `2`),
`INCUS_MEM` (default `4GiB`), and `INCUS_CPU_PRIORITY` (default `2`) set
container resources. `INCUS_OP_TIMEOUT`, `INCUS_INSTALL_TIMEOUT`, and
`INCUS_RUN_TIMEOUT` default to `60`, `900`, and `3600` seconds respectively.
The runner uses the configured `server.port` when it is valid; otherwise, it
discovers the active port from the server log's `Listening on` message.
`tests/docker.sh` and `tests/incus.sh` default `DOCKER_TIMEOUT` to `3600`
seconds for Docker operations. Both use the shared Go module/build caches at
`$PROJECT_TMP_DIR/go/mod/` and `$PROJECT_TMP_DIR/go/build/`; `GO_CACHE` and
`GO_BUILD` override them.

## Pull Request Process

1. Fork the repository
2. Create a feature branch: `git checkout -b feature/my-feature`
3. Make your changes
4. Run tests: `make test`
5. Commit with a descriptive message
6. Push to your fork
7. Open a pull request

### Commit Message Format

```
type: short description

Longer description if needed.

Fixes #123
```

Types: `feat`, `fix`, `docs`, `style`, `refactor`, `test`, `chore`

## Release Process

Releases are automated via GitHub Actions:

1. Update version in `release.txt`
2. Create a tag: `git tag v1.0.0`
3. Push the tag: `git push origin v1.0.0`
4. GitHub Actions will build and publish releases

## Docker Development

Use the Makefile targets for image builds. Development and test commands use
the maintained Go toolchain image; they do not require a local Go installation.
For the production and development image workflows, follow the repository's
Makefile targets and Docker documentation rather than invoking `docker build`
directly.

Both final images include `bash`, `curl`, `tor`, `i2pd`, `tini`, `tzdata`, and
CA certificates. `make docker` runs `tests/docker-image-check.sh` for the local
production image; CI runs the same check for each production and development
image. The check creates temporary config, data,
and database mounts, verifies required commands, then probes
`/api/{api_version}/server/healthz` for JSON from inside the running container after
verifying health-port publication. It waits
up to `HEALTH_WAIT` seconds (30 by default) for the health endpoint and up to
`TOR_WAIT` seconds (180 by default)
for Tor health. A remaining `starting` or `unavailable` status is skipped only
when an outbound connectivity probe also fails; with network access it fails.
`REQUIRE_OVERLAY=1` makes a healthy Tor status mandatory even without network
access. `Dockerfile.dev` sets
`MODE=development`; the production image leaves `MODE` unset and uses the
server's production default.

For local builds, `site.txt` takes precedence as the explicit source for the
embedded official site URL; otherwise set `OFFICIAL_SITE` in the environment.
If neither is provided, there is no embedded server default. The CLI checks
`--server`, `SCOURLI_SERVER_PRIMARY`, `DOMAIN` with optional `PORT`, and
`server.primary`; an interactive CLI opens its setup wizard when none resolves,
while non-interactive use needs one of those server sources.
`make docker` loads a host-platform image into the local image store and never
publishes it. `REGISTRY` selects the local image tag prefix; CI/CD publishes
multi-platform images.

| Make variable | Purpose | Default |
|---------------|---------|---------|
| `VERSION` | Local binary version; explicit environment value, then non-empty `release.txt`, then the short Git commit ID | Derived |
| `OFFICIAL_SITE` | Explicit embedded site URL when `site.txt` is absent | Empty |
| `REGISTRY` | Local image tag prefix used by `make docker` | `ghcr.io/apimgr/scourli` |
| `PROJECT_TMP_DIR` | Stable project-scoped build, cache, and run root | `${TMPDIR:-$HOME/.local/tmp}/apimgr/scourli` |
| `BINDIR` | Local and cross-platform build output directory | `$PROJECT_TMP_DIR/go/bin/` |
| `RELDIR` | Local production release output directory | `$PROJECT_TMP_DIR/go/release/` |
| `GO_CACHE` | Shared Go module cache | `$PROJECT_TMP_DIR/go/mod/` |
| `GO_BUILD` | Shared project Go build cache | `$PROJECT_TMP_DIR/go/build/` |

CI/CD definitions are kept for GitHub Actions (`.github/workflows/`), GitLab
(`.gitlab-ci.yml`), Gitea (`.gitea/workflows/`), Forgejo
(`.forgejo/workflows/`), and Jenkins (`Jenkinsfile`). Each provider builds the
supported server and CLI platforms, runs the project checks, and publishes its
corresponding release or container artifacts. Jenkins schedules the binary
devel release at 03:00 UTC and the devel container at 04:00 UTC; timer-specific
stage gates prevent either scheduled run from repeating the other job. Main
branch pushes still run both. Stable and beta release workflows verify that the
triggering tag exists and points to the checked-out commit before building or
publishing; release tags are never moved or recreated.

CI jobs that build images or otherwise touch runner state must use ephemeral
runners. Do not use a developer machine or a persistent self-hosted runner;
configure Gitea, Forgejo, and Jenkins workers to be disposable for each job.

For Jenkins, install and enable the SCM Skip plugin so commit messages ending
in `[skip ci]` skip the pipeline as required for markdown-only changes. Set
`GIT_FQDN`, `GIT_CREDENTIALS_ID`, and `REGISTRY` for the selected provider in
the `Jenkinsfile`. Jenkins binds that credential only inside trusted Docker
publishing stages, so fork pull request builds receive no registry token.

## Documentation

Documentation is built with MkDocs:

```bash
# Install dependencies
pip install -r docs/requirements.txt

# Serve locally
mkdocs serve

# Build
mkdocs build
```

## Getting Help

- Open an issue on GitHub
- Check existing issues and discussions
- Read the documentation
