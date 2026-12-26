#!/usr/bin/env bash
# @@License : MIT
# Per AI.md PART 28 "Browser E2E Testing": Docker-wrapped entry point for the
# browser end-to-end suite (all three tiers). Standalone, developer-initiated
# (beta testing, pre-release, after major frontend work) — NOT invoked by
# run_tests.sh and NOT part of the commit gate. No Makefile target exists for
# it; the six-target set (PART 25) is fixed.
#
# The suite runs `go test -tags e2e ./tests/e2e/...` inside a casjaysdev/go
# container and drives Chromium through a chromedp/headless-shell sidecar:
#   - Tier 1 (SSR, net/http): needs no browser, runs regardless.
#   - Tiers 2/3 (chromedp): attach to the sidecar over CDP via CHROMEDP_WS.
# Chromium in the test container itself is not required — the browser lives in
# the sidecar image and the tests talk to it over the shared Docker network.
set -eo pipefail

PROJECT_ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd -- "$PROJECT_ROOT"

if ! command -v docker >/dev/null 2>&1; then
  echo 'ERROR: Docker is required for the browser E2E suite.' >&2
  exit 69
fi

__read_idea_value() {
  [ -r IDEA.md ] || return 0
  sed -n "/^$1:[[:space:]]*/ { s/^$1:[[:space:]]*//; p; q; }" IDEA.md | tr -d '[:space:]'
}

ORIGIN_URL=$(git remote get-url origin 2>/dev/null || true)
PROJECTNAME=$(__read_idea_value project_name)
PROJECTORG=$(__read_idea_value project_org)
if [ -z "$PROJECTNAME" ]; then
  PROJECTNAME=$(printf '%s\n' "$ORIGIN_URL" | sed -E 's|.*/([^/]+)$|\1|; s/\.git$//')
fi
if [ -z "$PROJECTORG" ]; then
  PROJECTORG=$(printf '%s\n' "$ORIGIN_URL" | sed -E 's|.*[:/]([^/:]+)/[^/]+(\.git)?$|\1|')
fi
PROJECTNAME=${PROJECTNAME:-${PWD##*/}}
PROJECTORG=${PROJECTORG:-${PWD%/*}}
PROJECTORG=${PROJECTORG##*/}
INTERNAL_NAME=$(__read_idea_value internal_name)
INTERNAL_NAME=${INTERNAL_NAME:-$PROJECTNAME}
__random_suffix() {
  od -An -N4 -tx1 /dev/urandom | tr -d ' \n'
}
NET="${PROJECTNAME}-$(__random_suffix)"
SIDECAR="${PROJECTNAME}-$(__random_suffix)"
TEST_CONTAINER="${PROJECTNAME}-$(__random_suffix)"
HOST_TMP_ROOT="${TMPDIR:-$HOME/.local/tmp}"
PROJECT_TMP_DIR="${HOST_TMP_ROOT}/${PROJECTORG}/${INTERNAL_NAME}"
GO_CACHE="${GO_CACHE:-${PROJECT_TMP_DIR}/go/mod}"
GO_BUILD="${GO_BUILD:-${PROJECT_TMP_DIR}/go/build}"
mkdir -p "$GO_CACHE" "$GO_BUILD" "${PROJECT_TMP_DIR}/runs"

# Project-scoped temp run directory per AI.md PART 28 for ephemeral output.
E2E_TMP=""
NETWORK_CREATED=0
SIDECAR_STARTED=0
# ShellCheck does not recognize cleanup functions invoked through trap.
# shellcheck disable=SC2329
__cleanup() {
  local status=$?
  trap - EXIT INT TERM
  if [ "$SIDECAR_STARTED" -eq 1 ]; then
    docker stop "$SIDECAR" >/dev/null 2>&1 || true
    docker rm "$SIDECAR" >/dev/null 2>&1 || true
  fi
  if [ "$NETWORK_CREATED" -eq 1 ]; then
    docker network rm "$NET" >/dev/null 2>&1 || true
  fi
  if [ -n "$E2E_TMP" ]; then
    case "$E2E_TMP" in
      "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-"*)
        if [ "$status" -eq 0 ]; then
          rm -r -- "$E2E_TMP"
        else
          printf 'Preserving E2E failure artifacts: %s\n' "$E2E_TMP" >&2
        fi
        ;;
      *)
        printf 'Refusing to remove unexpected test directory: %s\n' "$E2E_TMP" >&2
        return 1
        ;;
    esac
  fi
  return "$status"
}
trap __cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

E2E_TMP=$(mktemp -d "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX")
chmod 0700 "$E2E_TMP"
mkdir -p "$E2E_TMP/tmp"

# Resolve Go modules before creating the isolated network. The test process
# itself runs with GOPROXY=off and cannot reach external hosts.
timeout -k 30 "${DOCKER_TIMEOUT:-9000}" docker run --rm --no-healthcheck \
  --name "${PROJECTNAME}-$(__random_suffix)" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  -v "$PWD:/app" \
  -v "$GO_CACHE:/usr/local/share/go/pkg/mod" \
  -v "$GO_BUILD:/usr/local/share/go/cache" \
  -w /app \
  -e CGO_ENABLED=0 \
  -e GOFLAGS=-buildvcs=false \
  casjaysdev/go:latest go mod download

# Sidecar: the internal-only network prevents both Chromium and the test
# process from reaching public hosts. The test joins the sidecar namespace, so
# CDP remains available over loopback without publishing a host port.
if network_output=$(docker network create --internal "$NET" 2>&1); then
  NETWORK_CREATED=1
elif printf '%s' "$network_output" | grep -qi -- 'predefined address pools have been fully subnetted'; then
  NET=none
  echo 'WARNING: Docker has no free internal subnet; using its isolated none network for this run.' >&2
else
  printf 'ERROR: unable to create the browser test network: %s\n' "$network_output" >&2
  exit 1
fi

echo "Starting chromedp/headless-shell sidecar..."
SIDECAR_STARTED=1
timeout -k 30 "${DOCKER_TIMEOUT:-9000}" docker run --rm --no-healthcheck \
  --name "$SIDECAR" --network "$NET" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  chromedp/headless-shell:latest >/dev/null 2>&1 &
SIDECAR_PID=$!

# Wait until Docker can attach a probe to the sidecar namespace.
for _ in $(seq 1 30); do
  if [ "$(docker inspect --format '{{.State.Running}}' "$SIDECAR" 2>/dev/null || true)" = true ]; then
    break
  fi
  sleep 0.5
done

# Probe from a temporary container in the sidecar namespace because the
# headless-shell image intentionally has no shell or diagnostic utilities.
# The container shell must expand variables and commands at runtime.
# shellcheck disable=SC2016
if ! timeout -k 30 "${DOCKER_TIMEOUT:-9000}" docker run --rm --no-healthcheck \
  --name "${PROJECTNAME}-$(__random_suffix)" --network "container:${SIDECAR}" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" alpine:latest sh -c '
  for _ in $(seq 1 30); do
    wget -q -O /dev/null http://127.0.0.1:9222/json/version && exit 0
    sleep 0.5
  done
  exit 1
'; then
  echo "FAILED: headless-shell sidecar did not come up on port 9222"
  exit 1
fi

# Chrome rejects non-local Host headers, so the test container shares the
# sidecar namespace and reaches CDP through loopback.
export CHROMEDP_WS="ws://127.0.0.1:9222"

echo "Running browser E2E suite (Tiers 1-3) in Docker..."
EXIT=0
timeout -k 30 "${DOCKER_TIMEOUT:-9000}" docker run --rm --no-healthcheck \
  --name "$TEST_CONTAINER" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  --network "container:${SIDECAR}" \
  -v "$PWD:/app" \
  -v "$GO_CACHE:/usr/local/share/go/pkg/mod" \
  -v "$GO_BUILD:/usr/local/share/go/cache" \
  -v "${HOST_TMP_ROOT}/${PROJECTORG}:${HOST_TMP_ROOT}/${PROJECTORG}" \
  -v "${E2E_TMP}:/out" \
  -w /app \
  -e CGO_ENABLED=0 \
  -e GOFLAGS=-buildvcs=false \
  -e GOPROXY=off \
  -e TMPDIR=/out/tmp \
  -e CONFIG_DIR=/out/config \
  -e DATA_DIR=/out/data \
  -e LOG_DIR=/out/log \
  -e CACHE_DIR=/out/cache \
  -e BACKUP_DIR=/out/backup \
  -e DATABASE_DIR=/out/database \
  -e CHROMEDP_WS \
  -e "PWA_SCREENSHOT_DIR=${PWA_SCREENSHOT_DIR:+/out/screenshots}" \
  -e E2E_ARTIFACT_DIR=/out/failures \
  casjaysdev/go:latest \
  go test -tags e2e -timeout "${E2E_TEST_TIMEOUT:-120m}" -count=1 -v "$@" ./tests/e2e/... || EXIT=$?

kill "$SIDECAR_PID" 2>/dev/null || true
wait "$SIDECAR_PID" 2>/dev/null || true

if [ "$EXIT" -ne 0 ]; then
  echo "FAILED: browser E2E suite reported failures (see output above)"
fi
exit "$EXIT"
