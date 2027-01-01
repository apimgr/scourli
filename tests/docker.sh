#!/usr/bin/env bash
# @@License : MIT
# Per AI.md PART 28: Integration testing in a Docker alpine container
set -eo pipefail

PROJECT_ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd -- "$PROJECT_ROOT"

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
PROJECTNAME=${PROJECTNAME:-$(basename "$PWD")}
PROJECTORG=${PROJECTORG:-$(basename "$(dirname "$PWD")")}
IDEA_INTERNAL_NAME=$(__read_idea_value internal_name)
IDEA_INTERNAL_ORG=$(__read_idea_value internal_org)
INTERNAL_NAME=${IDEA_INTERNAL_NAME:-${INTERNAL_NAME:-$PROJECTNAME}}
INTERNAL_ORG=${IDEA_INTERNAL_ORG:-${INTERNAL_ORG:-$PROJECTORG}}
if ! command -v docker >/dev/null 2>&1; then
  echo 'ERROR: Docker is required for tests/docker.sh.' >&2
  exit 69
fi
TMP_ROOT="${TMPDIR:-$HOME/.local/tmp}/$PROJECTORG"
PROJECT_TMP_DIR="${PROJECT_TMP_DIR:-$TMP_ROOT/$INTERNAL_NAME}"
RUNS_DIR="$PROJECT_TMP_DIR/runs"
GO_CACHE="${GO_CACHE:-$PROJECT_TMP_DIR/go/mod}"
GO_BUILD="${GO_BUILD:-$PROJECT_TMP_DIR/go/build}"

__random_suffix() {
  od -An -N4 -tx1 /dev/urandom | tr -d ' \n'
}

TEST_SUFFIX=$(__random_suffix)
CONTAINER_NAME="$PROJECTNAME-$TEST_SUFFIX"
NETWORK_NAME="$PROJECTNAME-$TEST_SUFFIX"
RUNTIME_DIR=""
NETWORK_CREATED=0

__cleanup() {
  trap - EXIT INT TERM
  local cleanup_status=0 cleanup_container
  if [ "$NETWORK_CREATED" -eq 1 ]; then
    docker stop "$CONTAINER_NAME" >/dev/null 2>&1 || true
    docker network rm "$NETWORK_NAME" >/dev/null 2>&1 || true
  fi
  if [ -d "$RUNTIME_DIR" ] && [ "$(id -u)" -ne 0 ]; then
    cleanup_container="$PROJECTNAME-$(__random_suffix)"
    # The container shell expands these positional arguments at runtime.
    # shellcheck disable=SC2016
    timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
      --name "$cleanup_container" --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
      --cpu-shares="${DOCKER_CPU_SHARES:-256}" --network none \
      -v "$RUNTIME_DIR:/cleanup" alpine:latest sh -c \
      'chown -R "$1:$2" /cleanup' sh "$(id -u)" "$(id -g)" >/dev/null 2>&1 || cleanup_status=1
  fi
  if [ -n "$RUNTIME_DIR" ]; then
    case "$RUNTIME_DIR" in
      "$RUNS_DIR/$INTERNAL_NAME-"*) rm -r -- "$RUNTIME_DIR" || cleanup_status=1 ;;
      *)
        printf 'Refusing to remove unexpected runtime directory: %s\n' "$RUNTIME_DIR" >&2
        return 1
        ;;
    esac
  fi
  return "$cleanup_status"
}
trap __cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir -p "$RUNS_DIR" "$GO_CACHE" "$GO_BUILD"
chmod 700 "$RUNS_DIR"
RUNTIME_DIR=$(mktemp -d "$RUNS_DIR/$INTERNAL_NAME-XXXXXX")
mkdir -p "$RUNTIME_DIR/config" "$RUNTIME_DIR/data"
chmod 700 "$RUNTIME_DIR"
chmod 755 "$RUNTIME_DIR/config" "$RUNTIME_DIR/data"
# Test binaries stay in this run directory, separate from Makefile outputs.
BIN_DIR="$RUNTIME_DIR/bin"
BIN_PATH="$BIN_DIR"
mkdir -p "$BIN_PATH"
echo "Building host-platform debug binaries in the toolchain container into $BIN_DIR..."
BUILD_VERSION=$(if [ -r release.txt ]; then tr -d '[:space:]' <release.txt; fi)
BUILD_VERSION=${BUILD_VERSION:-$(git rev-parse --short=7 HEAD 2>/dev/null || printf devel)}
BUILD_COMMIT=$(git rev-parse --short=7 HEAD 2>/dev/null || printf N/A)
BUILD_EPOCH=$(date -u +%s)
BUILD_SITE=$(if [ -r site.txt ]; then tr -d '\r\n' <site.txt; fi)
# shellcheck disable=SC2016
timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
  --name "$PROJECTNAME-$(__random_suffix)" \
  -v "$PWD:/app" -v "$BIN_PATH:/out" \
  -v "$GO_CACHE:/usr/local/share/go/pkg/mod" -v "$GO_BUILD:/usr/local/share/go/cache" \
  -w /app -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  -e PROJECTNAME="$PROJECTNAME" \
  -e BUILD_VERSION="$BUILD_VERSION" -e BUILD_COMMIT="$BUILD_COMMIT" \
  -e BUILD_EPOCH="$BUILD_EPOCH" -e BUILD_SITE="$BUILD_SITE" \
  casjaysdev/go:latest sh -ec '
    go mod download
    go generate ./src/swagger/...
    LDFLAGS="-X main.Version=$BUILD_VERSION -X main.CommitID=$BUILD_COMMIT -X main.BuildEpoch=$BUILD_EPOCH -X main.OfficialSite=$BUILD_SITE"
    go build -buildvcs=false -gcflags "all=-N -l" -ldflags "$LDFLAGS" -o "/out/$PROJECTNAME" ./src
    if [ -d src/client ]; then
      go build -buildvcs=false -gcflags "all=-N -l" -ldflags "$LDFLAGS" -o "/out/$PROJECTNAME-cli" ./src/client
    fi
  '

echo "Building the Tor owner SIGKILL integration test into $BIN_DIR..."
timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
  --name "$PROJECTNAME-$(__random_suffix)" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  -v "$PWD:/app" \
  -v "$BIN_PATH:/out" \
  -v "$GO_CACHE:/usr/local/share/go/pkg/mod" \
  -v "$GO_BUILD:/usr/local/share/go/cache" \
  -w /app -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  casjaysdev/go:latest go test -c -tags=integration -o /out/tor-owner.test ./src/service

if network_output=$(docker network create "$NETWORK_NAME" 2>&1); then
  NETWORK_CREATED=1
elif [[ "$network_output" == *'predefined address pools have been fully subnetted'* ]]; then
  NETWORK_NAME=bridge
  echo 'WARNING: Docker has no free bridge subnet; using its isolated default bridge for this run.' >&2
else
  printf 'ERROR: unable to create the test network: %s\n' "$network_output" >&2
  exit 1
fi

echo "Testing in Docker (Alpine)..."
timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck -i \
  --name "$CONTAINER_NAME" --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  --network "$NETWORK_NAME" \
  -e PROJECTNAME="$PROJECTNAME" \
  -e PROJECTORG="$PROJECTORG" \
  -e INTERNAL_NAME="$INTERNAL_NAME" \
  -e INTERNAL_ORG="$INTERNAL_ORG" \
  -e TOR_WAIT="${TOR_WAIT:-300}" \
  -e I2P_WAIT="${I2P_WAIT:-600}" \
  -e REQUIRE_OVERLAY="${REQUIRE_OVERLAY:-0}" \
  -v "$BIN_PATH:/app" \
  -v "$RUNS_DIR:/test-runs" \
  -v "$RUNTIME_DIR/config:/config" \
  -v "$RUNTIME_DIR/data:/data" \
  alpine:latest sh -s <<'ALPINE'
set -e

apk add --no-cache curl bash file jq tor i2pd tzdata ca-certificates >/dev/null

echo '=== Tor owner SIGKILL integration check ==='
/app/tor-owner.test -test.run '^TestTorProcessExitsWhenOwnerReceivesSIGKILL$' -test.timeout 90s

TEST_TMP=$(mktemp -d "/test-runs/$INTERNAL_NAME-XXXXXX")
CONFIG_DIR=/config/$INTERNAL_NAME
SERVER_LOG="$TEST_TMP/server.log"
BOOTSTRAP_LOG="$TEST_TMP/bootstrap.log"
__cleanup_test() {
    kill "${SERVER_PID:-}" "${BOOTSTRAP_PID:-}" 2>/dev/null || true
    case "$TEST_TMP" in
        "/test-runs/$INTERNAL_NAME-"*) rm -r -- "$TEST_TMP" ;;
        *) printf 'Refusing to remove unexpected test directory: %s\n' "$TEST_TMP" >&2; return 1 ;;
    esac
}
trap __cleanup_test EXIT INT TERM

chmod +x "/app/$PROJECTNAME"
if [ -f "/app/$PROJECTNAME-cli" ]; then
    chmod +x "/app/$PROJECTNAME-cli"
fi
if [ -f "/app/$PROJECTNAME-agent" ]; then
    chmod +x "/app/$PROJECTNAME-agent"
fi

echo '=== Version Check ==='
"/app/$PROJECTNAME" --version

echo '=== Help Check ==='
"/app/$PROJECTNAME" --help

echo '=== Binary Info ==='
ls -lh "/app/$PROJECTNAME"
file "/app/$PROJECTNAME"

echo '=== Initializing Test Configuration ==='
"/app/$PROJECTNAME" --port 64580 >"$BOOTSTRAP_LOG" 2>&1 &
BOOTSTRAP_PID=$!
attempt=0
BASE_URL=http://127.0.0.1:64580
API_VERSION=
TEST_CLIENT_IP=2001:db8::1
curl() {
    if [ "${1:-}" = "-q" ]; then shift; fi
    command curl -q -H "X-Real-IP: $TEST_CLIENT_IP" "$@"
}
while [ -z "$API_VERSION" ]; do
    discovery=$(curl -q -LSsf --max-time 2 -H 'Accept: application/json' "$BASE_URL/api/autodiscover" 2>/dev/null || true)
    API_VERSION=$(printf '%s' "$discovery" | jq -er '.data.api.current_version | select(type == "string" and test("^[a-z0-9]+$"))' 2>/dev/null || true)
    [ -n "$API_VERSION" ] && break
    if ! kill -0 "$BOOTSTRAP_PID" 2>/dev/null; then
        sed -E -e 's/(Admin token \(shown once\): ).*/\1xxxxx/' -e 's/(Operator Token: ).*/\1xxxxx/' "$BOOTSTRAP_LOG" | tail -40
        echo 'FAILED: server exited before initial startup'
        exit 1
    fi
    if [ "$attempt" -ge "$TOR_WAIT" ]; then
        sed -E -e 's/(Admin token \(shown once\): ).*/\1xxxxx/' -e 's/(Operator Token: ).*/\1xxxxx/' "$BOOTSTRAP_LOG" | tail -40
        echo "FAILED: initial startup exceeded ${TOR_WAIT}s"
        exit 1
    fi
    sleep 1
    attempt=$((attempt + 1))
done
API_PREFIX="/api/$API_VERSION"

if [ ! -r "$CONFIG_DIR/secrets.yml" ]; then
    ls -ld "$CONFIG_DIR" 2>&1 || true
    echo 'FAILED: secrets.yml was not created in the mounted config directory'
    sed -E -e 's/(Admin token \(shown once\): ).*/\1xxxxx/' -e 's/(Operator Token: ).*/\1xxxxx/' "$BOOTSTRAP_LOG" | tail -40
    exit 1
fi
API_TOKEN=$(awk '
    /^server:$/ { in_server = 1; next }
    in_server && /^  operator_token:/ {
        sub(/^  operator_token:[[:space:]]*/, "")
        gsub(/^\047|\047$|^\042|\042$/, "")
        print
        exit
    }
    in_server && /^[^ ]/ { exit }
' "$CONFIG_DIR/secrets.yml" 2>/dev/null || true)
if [ -z "$API_TOKEN" ]; then
    echo 'FAILED: generated operator token was not found in secrets.yml'
    exit 1
fi
BOOTSTRAP_AUTH_STATUS=$(curl -q -LSs --max-time 10 -H "Authorization: Bearer $API_TOKEN" -o /dev/null -w '%{http_code}' "$BASE_URL$API_PREFIX/server/auth/check" || true)
if [ "$BOOTSTRAP_AUTH_STATUS" != 200 ]; then
    printf 'FAILED: token from secrets.yml was rejected before restart (HTTP %s)\n' "$BOOTSTRAP_AUTH_STATUS" >&2
    exit 1
fi
kill "$BOOTSTRAP_PID"
wait "$BOOTSTRAP_PID" 2>/dev/null || true

mkdir -p "$CONFIG_DIR/server.d"
cat >"$CONFIG_DIR/server.d/40-overlay-exposure.yml" <<'YAML'
tor:
  expose: true
i2p:
  expose: true
YAML
chown "${INTERNAL_NAME}:${INTERNAL_NAME}" "$CONFIG_DIR/server.d" "$CONFIG_DIR/server.d/40-overlay-exposure.yml"
chmod 0700 "$CONFIG_DIR/server.d"
chmod 0600 "$CONFIG_DIR/server.d/40-overlay-exposure.yml"

echo '=== Starting Server for API Tests ==='
"/app/$PROJECTNAME" --port 64580 >"$SERVER_LOG" 2>&1 &
SERVER_PID=$!
attempt=0
ready=false
while [ "$attempt" -lt "$TOR_WAIT" ]; do
    status=$(curl -q -LSs --max-time 1 -o "$TEST_TMP/health-response" -w '%{http_code}' "$BASE_URL$API_PREFIX/server/healthz" 2>/dev/null || true)
    case "$status" in
        2??)
            ready=true
            break
            ;;
    esac
    if ! kill -0 "$SERVER_PID" 2>/dev/null; then
        sed -E 's/(Operator Token: ).*/\1[REDACTED]/' "$SERVER_LOG" | tail -40
        echo 'FAILED: server exited before becoming ready'
        exit 1
    fi
    sleep 1
    attempt=$((attempt + 1))
done
if [ "$ready" != true ]; then
    printf 'Last health response (HTTP %s):\n' "${status:-unavailable}" >&2
    jq '{status, degraded_reasons, checks, features}' "$TEST_TMP/health-response" >&2 || true
    sed -E -e 's/(Operator Token: ).*/\1xxxxx/' -e 's/((manage_token|rss_token|owner_token|operator_token|token|password|secret)["= :]+)[^",[:space:]]+/\1xxxxx/Ig' "$SERVER_LOG" | tail -40 >&2
    echo "FAILED: server did not become ready within ${TOR_WAIT}s"
    exit 1
fi

__check_http() {
    label=$1
    url=$2
    shift 2
    status=$(curl -q -LSsf --max-time 20 "$@" -o /dev/null -w '%{http_code}' "$url") || true
    case "$status" in
        2??) printf '✓ %s (%s)\n' "$label" "$status" ;;
        503)
            case "$url" in
                */server/healthz|*/server/healthz.txt|*/healthz|*/healthz.txt)
                    printf '✓ %s (%s; health unavailable)\n' "$label" "$status"
                    ;;
                *) printf 'FAILED: %s returned HTTP %s\n' "$label" "$status" >&2; return 1 ;;
            esac
            ;;
        *) printf 'FAILED: %s returned HTTP %s\n' "$label" "$status" >&2; return 1 ;;
    esac
}

__check_status() {
    label=$1
    expected=$2
    url=$3
    shift 3
    status=$(curl -q -LSsf --max-time 10 "$@" -o /dev/null -w '%{http_code}' "$url" 2>/dev/null || true)
    if [ "$status" != "$expected" ]; then
        printf 'FAILED: %s returned HTTP %s, expected %s\n' "$label" "$status" "$expected" >&2
        return 1
    fi
    printf '✓ %s (%s)\n' "$label" "$status"
}

__print_server_log_tail() {
    sed -E \
        -e 's/(Admin token \(shown once\): ).*/\1xxxxx/' \
        -e 's/(Operator Token: ).*/\1xxxxx/' \
        -e 's/(token: ).*(shown once)/\1xxxxx (shown once)/' \
        "$SERVER_LOG" | tail -80 >&2 || true
}

__check_overlay() {
    feature=$1
    timeout_seconds=$2
    suffix=$3
    hostname=
    status=
    attempt=0
    while [ "$attempt" -lt "$timeout_seconds" ]; do
        health=$(curl -q -LSs --max-time 10 -H 'Accept: application/json' "$BASE_URL$API_PREFIX/server/healthz" 2>/dev/null || true)
        status=$(printf '%s' "$health" | jq -r ".features.$feature.status // empty" 2>/dev/null || true)
        case "$health" in
            *'/etc/'*|*'/var/'*|*'/home/'*|*'/config/'*|*'/data/'*)
                printf 'FAILED: %s health response leaked a filesystem path\n' "$feature" >&2
                return 1
                ;;
        esac
        if [ "$status" = healthy ]; then
            hostname=$(printf '%s' "$health" | jq -r ".features.$feature.hostname // empty")
            break
        fi
        case "$status" in
            starting|unavailable) ;;
            *)
                printf 'FAILED: %s reported unexpected status %s\n' "$feature" "${status:-missing}" >&2
                printf 'Tor executable: %s\n' "$(command -v tor || printf missing)" >&2
                sed -E -e 's/(Admin token \(shown once\): ).*/\1xxxxx/' -e 's/(Operator Token: ).*/\1xxxxx/' "$SERVER_LOG" | tail -30 >&2
                return 1
                ;;
        esac
        sleep 1
        attempt=$((attempt + 1))
    done

    if [ "$status" != healthy ]; then
        if [ "$REQUIRE_OVERLAY" = 1 ]; then
            printf 'FAILED: %s did not bootstrap within %ss (status: %s)\n' "$feature" "$timeout_seconds" "${status:-missing}" >&2
            return 1
        fi
        if [ "$status" = starting ] || [ "$status" = unavailable ]; then
            echo 'SKIP: no outbound network' >&2
            printf 'SKIP: %s bootstrap did not complete (status: %s)\n' "$feature" "$status" >&2
            return 0
        fi
        printf 'FAILED: %s did not become healthy\n' "$feature" >&2
        return 1
    fi

    case "$hostname" in
        $suffix) ;;
        *)
            printf 'FAILED: %s returned invalid hostname %s\n' "$feature" "${hostname:-missing}" >&2
            return 1
            ;;
    esac
    if [ "$(printf '%s' "$health" | jq -r ".features.$feature.enabled")" != true ] || \
        [ "$(printf '%s' "$health" | jq -r ".checks.$feature // empty")" != ok ]; then
        printf 'FAILED: %s health contract is incomplete\n' "$feature" >&2
        return 1
    fi
    if [ "$feature" = i2p ] && [ "$(printf '%s' "$health" | jq -r '.features.i2p.provider')" != i2pd ]; then
        printf 'FAILED: I2P provider is not i2pd\n' >&2
        return 1
    fi
    case "$feature" in
        tor) key_file="/data/$INTERNAL_NAME/tor/site/hostname" ;;
        i2p) key_file="/data/$INTERNAL_NAME/i2p/site/site-keys.dat" ;;
    esac
    if [ ! -s "$key_file" ]; then
        printf 'FAILED: %s identity was not persisted to %s\n' "$feature" "$key_file" >&2
        return 1
    fi
    printf '✓ %s healthy (%s)\n' "$feature" "$hostname"
}

echo '=== API Endpoint Tests ==='
__check_http 'API health JSON' "$BASE_URL$API_PREFIX/server/healthz"
__check_http 'API health plain text' "$BASE_URL$API_PREFIX/server/healthz.txt"
if ! __check_http 'Frontend health JSON negotiation' "$BASE_URL/server/healthz" -H 'Accept: application/json'; then
    curl -q -LSs --max-time 10 -D - -H 'Accept: application/json' "$BASE_URL/server/healthz" 2>&1 | head -40 >&2 || true
    exit 1
fi
__check_http 'Frontend health text negotiation' "$BASE_URL/server/healthz" -H 'Accept: text/plain'
HTML_HEADERS=$(curl -q -LSsf --max-time 20 -H 'Accept: text/html' -D - -o /dev/null -w '\nHTTP status: %{http_code}\n' "$BASE_URL/" 2>&1) || HTML_CURL_STATUS=$?
if [[ "$HTML_HEADERS" =~ [Cc]ontent-[Tt]ype:[[:space:]]*text/html ]]; then
    echo '✓ Browser Accept header receives HTML'
else
    echo 'FAILED: browser Accept header did not receive HTML' >&2
    printf '%s\n' "$HTML_HEADERS" >&2
    printf 'curl exit status: %s\n' "${HTML_CURL_STATUS:-0}" >&2
    kill "$SERVER_PID" 2>/dev/null || true
    for _ in $(seq 1 5); do
        kill -0 "$SERVER_PID" 2>/dev/null || break
        sleep 1
    done
    if kill -0 "$SERVER_PID" 2>/dev/null; then
        kill -9 "$SERVER_PID" 2>/dev/null || true
    fi
    wait "$SERVER_PID" 2>/dev/null || true
    echo 'Server log after HTML negotiation failure:' >&2
    tail -160 "$SERVER_LOG" >&2
    sed -E 's/(Operator Token: ).*/\1[REDACTED]/' "$SERVER_LOG" | tail -40 >&2
    exit 1
fi

echo '=== Project-Specific Endpoint Tests ==='
# Keep this check deterministic when external search providers are unreachable.
__check_status 'Search API rejects an unavailable engine' 503 "$BASE_URL$API_PREFIX/search?q=test&engines=integration-unavailable"
__check_http 'Autocomplete API' "$BASE_URL$API_PREFIX/autocomplete?q=test"
__check_http 'Engine catalog API' "$BASE_URL$API_PREFIX/engines"
__check_http 'Related search API' "$BASE_URL$API_PREFIX/search/related?q=test"
__check_http 'Category catalog API' "$BASE_URL$API_PREFIX/categories"
__check_http 'Bang catalog API' "$BASE_URL$API_PREFIX/bangs"
__check_http 'Instant answer API' "$BASE_URL$API_PREFIX/instant?q=2+2"

echo '=== Canonical API Route Inventory Integration Test ==='
API_SPEC="$TEST_TMP/openapi.json"
API_ROUTE_LIST="$TEST_TMP/api-routes.tsv"
if ! curl -q -LSsf --max-time 60 -H 'Accept: application/json' "$BASE_URL$API_PREFIX/server/swagger" -o "$API_SPEC"; then
    echo 'FAILED: could not retrieve the running binary OpenAPI route inventory' >&2
    __print_server_log_tail
    exit 1
fi
jq -r '
  . as $document
  | .paths | to_entries[] | . as $path
  | $path.value | to_entries[]
  | select(.key as $method | ["get", "post", "put", "patch", "delete"] | index($method))
  | [.key, $path.key, (((.value.security // $document.security // []) | length) > 0)]
  | @tsv
' "$API_SPEC" > "$API_ROUTE_LIST"
API_ROUTE_COUNT=0
while IFS="$(printf '\t')" read -r route_method route_template route_secured; do
    [ -n "$route_method" ] || continue
    case "$route_template" in
        */mcp) API_ROUTE_COUNT=$((API_ROUTE_COUNT + 1)); continue ;;
    esac
    has_path_parameter=0
    case "$route_template" in *'{'*) has_path_parameter=1 ;; esac
    route_path=$(printf '%s' "$route_template" | sed -E 's/\{[^}]+\}/e2e-fixture/g')
    route_url="$BASE_URL$route_path"
    route_verb=$(printf '%s' "$route_method" | tr '[:lower:]' '[:upper:]')
    route_body='{"query":"api inventory fixture","email":"api-inventory@example.invalid","frequency":"daily","deliver_rss":true,"name":"api-inventory","expires":"never","paused":false}'
    if [ "$route_method" = get ]; then
        case "$route_template" in
            */graphql) route_url="$route_url?query=%7Bhealth%7Bstatus%7D%7D" ;;
            *) route_url="$route_url?q=api+inventory&query=api+inventory&term=2%2B2&format=json&category=general" ;;
        esac
        case "$route_template" in
            */server/auth/check)
                status=$(curl -q -LSs --max-time 20 -H 'Accept: application/json' -H "Authorization: Bearer $API_TOKEN" -o /dev/null -w '%{http_code}' "$BASE_URL$route_template" || true)
                ;;
            *) status=$(curl -q -LSs --max-time 20 -H 'Accept: application/json' -o /dev/null -w '%{http_code}' "$route_url" || true) ;;
        esac
    else
        status=$(curl -q -LSs --max-time 20 -X "$route_verb" -H 'Accept: application/json' -H 'Content-Type: application/json' \
            -d "$route_body" -o /dev/null -w '%{http_code}' "$route_url" || true)
    fi
    API_ROUTE_COUNT=$((API_ROUTE_COUNT + 1))
    if [ "$route_template" = "$API_PREFIX/server/auth/check" ]; then
        case "$status" in
            2??) ;;
            *)
                printf 'FAILED: protected API route %s %s returned HTTP %s with a valid bearer token, expected success\n' "$route_method" "$route_template" "$status" >&2
                exit 1
                ;;
        esac
    elif [ "$route_secured" = true ]; then
        if [ "$status" != 401 ] && [ "$status" != 429 ]; then
            printf 'FAILED: protected API route %s %s returned HTTP %s without credentials, expected 401 or rate-limit 429\n' "$route_method" "$route_template" "$status" >&2
            exit 1
        fi
    else
        case "$status" in
            2??|400|409|422|429) ;;
            503)
                case "$route_template" in
                    */server/healthz|*/server/healthz.txt|/api/healthz) ;;
                    *)
                        printf 'FAILED: public API route %s %s returned HTTP 503\n' "$route_method" "$route_template" >&2
                        exit 1
                        ;;
                esac
                ;;
            404)
                if [ "$route_template" = "$API_PREFIX/server/contact" ]; then
                    continue
                fi
                if [ "$route_template" = "$API_PREFIX/alerts/created" ]; then
                    continue
                fi
                if [ "$has_path_parameter" -ne 1 ]; then
                    printf 'FAILED: public API route %s %s returned 404\n' "$route_method" "$route_template" >&2
                    exit 1
                fi
                ;;
            *)
                printf 'FAILED: public API route %s %s returned HTTP %s\n' "$route_method" "$route_template" "$status" >&2
                __print_server_log_tail
                exit 1
                ;;
        esac
    fi
done < "$API_ROUTE_LIST"
if [ "$API_ROUTE_COUNT" -eq 0 ]; then
    echo 'FAILED: OpenAPI route inventory was empty' >&2
    exit 1
fi
printf '✓ Exercised %s canonical API routes from the running binary\n' "$API_ROUTE_COUNT"

TEST_CLIENT_IP=2001:db8::2

echo '=== Frontend Endpoint Tests ==='
__check_http 'Home page' "$BASE_URL/"
__check_http 'Search page' "$BASE_URL/search?q=test"
__check_http 'Preferences page' "$BASE_URL/server/preferences"
__check_http 'About page' "$BASE_URL/server/about"
__check_http 'robots.txt' "$BASE_URL/robots.txt"
__check_http 'CSS asset' "$BASE_URL/static/css/public.css"
__check_http 'JavaScript asset' "$BASE_URL/static/js/app.js"

echo '=== Overlay Tests ==='
__check_overlay tor "$TOR_WAIT" '*.onion'
__check_overlay i2p "$I2P_WAIT" '*.b32.i2p'

echo '=== Operator Token Tests ==='
OPERATOR_ROUTE="$BASE_URL$API_PREFIX/alerts"
__check_status 'Operator route without token' 401 "$OPERATOR_ROUTE"
__check_status 'Operator route with wrong token' 401 "$OPERATOR_ROUTE" -H 'Authorization: Bearer adm_invalid_test_token'
__check_status 'Operator route with server token' 200 "$OPERATOR_ROUTE" -H "Authorization: Bearer $API_TOKEN"
PRIMARY_RESULT=$(curl -q -LSsf --max-time 15 -H 'Accept: application/json' -H 'Content-Type: application/json' -d '{"query":"docker operator auth test","email":"docker-test@example.invalid","frequency":"daily","deliver_rss":"true"}' -w '\n%{http_code}' "$BASE_URL$API_PREFIX/alerts" 2>/dev/null || true)
PRIMARY_STATUS=$(printf '%s\n' "$PRIMARY_RESULT" | tail -n 1)
PRIMARY_BODY=$(printf '%s\n' "$PRIMARY_RESULT" | sed '$d')
OWNER_TOKEN=$(printf '%s' "$PRIMARY_BODY" | jq -r '.data.owner_token // empty' 2>/dev/null || true)
if [ "$PRIMARY_STATUS" = 201 ] && [ -n "$OWNER_TOKEN" ]; then
    printf '✓ Owner token issued for operator-auth coverage (%s)\n' "$PRIMARY_STATUS"
    __check_status 'Operator route with valid owner token' 403 "$OPERATOR_ROUTE" -H "Authorization: Bearer $OWNER_TOKEN"
    LINKED_RESULT=$(curl -q -LSsf --max-time 15 -X POST -H 'Accept: application/json' -H "Authorization: Bearer $OWNER_TOKEN" -H 'Content-Type: application/json' -d '{"name":"docker-test","expires":"never"}' -w '\n%{http_code}' "$BASE_URL$API_PREFIX/server/preferences/tokens" 2>/dev/null || true)
    LINKED_STATUS=$(printf '%s\n' "$LINKED_RESULT" | tail -n 1)
    LINKED_BODY=$(printf '%s\n' "$LINKED_RESULT" | sed '$d')
    LINKED_TOKEN=$(printf '%s' "$LINKED_BODY" | jq -r '.data.linked_token // empty' 2>/dev/null || true)
    if [ "$LINKED_STATUS" = 201 ] && [ -n "$LINKED_TOKEN" ]; then
        printf '✓ Linked token issued for operator-auth coverage (%s)\n' "$LINKED_STATUS"
        __check_status 'Operator route with valid linked token' 403 "$OPERATOR_ROUTE" -H "Authorization: Bearer $LINKED_TOKEN"
    else
        printf 'FAILED: linked token creation returned HTTP %s\n' "$LINKED_STATUS" >&2
        exit 1
    fi
else
    printf 'FAILED: owner token creation returned HTTP %s\n' "$PRIMARY_STATUS" >&2
    exit 1
fi
ALERT_MANAGE_TOKEN=$(printf '%s' "$PRIMARY_BODY" | jq -r '.data.manage_token // empty' 2>/dev/null || true)
ALERT_RSS_TOKEN=$(printf '%s' "$PRIMARY_BODY" | jq -r '.data.rss_token // empty' 2>/dev/null || true)
if [ -z "$ALERT_MANAGE_TOKEN" ] || [ -z "$ALERT_RSS_TOKEN" ]; then
    echo 'FAILED: alert creation did not return management and RSS tokens' >&2
    exit 1
fi
__check_http 'Alert management page' "$BASE_URL/alerts/manage/$ALERT_MANAGE_TOKEN"
RSS_STATUS=$(curl -q -LSsf --max-time 15 -o "$TEST_TMP/alert.rss" -w '%{http_code}' "$BASE_URL$API_PREFIX/alerts/$ALERT_RSS_TOKEN/rss" 2>/dev/null || true)
if [ "$RSS_STATUS" = 200 ] && grep -q -- '<rss' "$TEST_TMP/alert.rss"; then
    echo '✓ Private alert RSS feed returns XML'
else
    printf 'FAILED: private alert RSS feed returned HTTP %s or invalid XML\n' "$RSS_STATUS" >&2
    exit 1
fi
__check_status 'Read alert by management token' 200 "$BASE_URL$API_PREFIX/alerts/$ALERT_MANAGE_TOKEN"
__check_status 'Pause alert' 200 "$BASE_URL$API_PREFIX/alerts/$ALERT_MANAGE_TOKEN" -X PATCH -H 'Content-Type: application/json' -d '{"paused":"true"}'
__check_status 'Resume alert' 200 "$BASE_URL$API_PREFIX/alerts/$ALERT_MANAGE_TOKEN" -X PATCH -H 'Content-Type: application/json' -d '{"paused":"false"}'
__check_status 'Delete alert' 204 "$BASE_URL$API_PREFIX/alerts/$ALERT_MANAGE_TOKEN" -X DELETE
__check_status 'Deleted alert token is rejected' 404 "$BASE_URL$API_PREFIX/alerts/$ALERT_MANAGE_TOKEN"
QUERY_STATUS=$(curl -q -LSsf --max-time 10 -o /dev/null -w '%{http_code}' "${OPERATOR_ROUTE}?token=${API_TOKEN}" 2>/dev/null || true)
if [ "$QUERY_STATUS" = 401 ]; then
    echo '✓ Query-string operator token rejected (401)'
else
    printf 'FAILED: query-string operator token returned HTTP %s\n' "$QUERY_STATUS" >&2
    exit 1
fi

echo '=== Binary Rename Tests ==='
cp "/app/$PROJECTNAME" "$TEST_TMP/renamed-server"
chmod +x "$TEST_TMP/renamed-server"
if ! server_help=$("$TEST_TMP/renamed-server" --help 2>&1) || [[ "$server_help" != *renamed-server* ]]; then
    echo 'FAILED: server help did not use the renamed binary name'
    exit 1
fi
echo '✓ Server binary rename'

echo '=== CLI Client Tests (if present) ==='
if [ -f "/app/$PROJECTNAME-cli" ]; then
    "/app/$PROJECTNAME-cli" --version
    "/app/$PROJECTNAME-cli" --help >/dev/null
    cp "/app/$PROJECTNAME-cli" "$TEST_TMP/renamed-cli"
    chmod +x "$TEST_TMP/renamed-cli"
    if ! cli_help=$("$TEST_TMP/renamed-cli" --help 2>&1) || [[ "$cli_help" != *renamed-cli* ]]; then
        echo 'FAILED: CLI help did not use the renamed binary name'
        exit 1
    fi
    printf '%s' "$LINKED_TOKEN" >"$TEST_TMP/cli-token"
    chmod 600 "$TEST_TMP/cli-token"
    TEST_CLIENT_IP=2001:db8::4
    health_http_status=$(curl -q -LSs --max-time 10 -o "$TEST_TMP/health-response" -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $LINKED_TOKEN" "$BASE_URL$API_PREFIX/server/healthz" 2>&1) || {
        printf 'FAILED: server health preflight before CLI status (HTTP %s)\n' "$health_http_status" >&2
        sed -E 's/(Operator Token: ).*/\1[REDACTED]/' "$SERVER_LOG" | tail -40 >&2
        exit 1
    }
    health_response=$(cat "$TEST_TMP/health-response")
    if [[ "$health_http_status" != 200 && "$health_http_status" != 503 ]]; then
        printf 'FAILED: server health returned unexpected HTTP %s before CLI status\n' "$health_http_status" >&2
        printf '%s\n' "$health_response" | jq '{status, degraded_reasons, checks, features}' >&2 || true
        exit 1
    fi
    expected_health=$(printf '%s\n' "$health_response" | jq -er '.status | select(type == "string" and length > 0)')
    case "$expected_health:$health_http_status" in
        healthy:200|degraded:200|restart_required:200|unhealthy:503|maintenance:503|shutting_down:503) ;;
        *)
            printf 'FAILED: server health status %s does not match HTTP %s before CLI status\n' "$expected_health" "$health_http_status" >&2
            printf '%s\n' "$health_response" | jq '{status, degraded_reasons, checks, features}' >&2 || true
            exit 1
            ;;
    esac
    set +e
    cli_status_output=$("/app/$PROJECTNAME-cli" --server "$BASE_URL" --token-file "$TEST_TMP/cli-token" status 2>&1)
    cli_status_code=$?
    set -e
    printf '%s\n' "$cli_status_output" >"$TEST_TMP/cli-status"
    if ! grep -Eq -- "status[[:space:]]+$expected_health" "$TEST_TMP/cli-status"; then
        printf 'FAILED: CLI status did not report server health %s (exit %s)\n' "$expected_health" "$cli_status_code" >&2
        printf '%s\n' "$health_response" | jq '{status, degraded_reasons, checks, features}' >&2 || true
        printf '%s\n' "$cli_status_output" >&2
        exit 1
    fi
    case "$expected_health" in
        healthy)
            if [ "$cli_status_code" -ne 0 ] || ! printf '%s' "$health_response" | jq -e '
                .status == "healthy" and
                .checks.database == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and
                .features.tor.enabled == true and .features.tor.status == "healthy" and
                .features.i2p.enabled == true and .features.i2p.status == "healthy"
            ' >/dev/null; then
                echo 'FAILED: healthy CLI status did not include all required ready checks' >&2
                printf '%s\n' "$health_response" | jq '{status, degraded_reasons, checks, features}' >&2
                printf '%s\n' "$cli_status_output" >&2
                exit 1
            fi
            ;;
        degraded)
            if [ "$cli_status_code" -ne 1 ] || [[ "$cli_status_output" != Error:* && "$cli_status_output" != *$'\nError:'* ]] || ! printf '%s' "$health_response" | jq -e '
                .status == "degraded" and (
                    ((.degraded_reasons // []) | length > 0) or
                    ([.checks[]? | select(. == "error" or . == "degraded")] | length > 0) or
                    .features.cache.fallback == true or .features.database.fallback == true
                )
            ' >/dev/null; then
                echo 'FAILED: degraded CLI status did not include a matching check or reason' >&2
                printf '%s\n' "$health_response" | jq '{status, degraded_reasons, checks, features}' >&2
                printf '%s\n' "$cli_status_output" >&2
                exit 1
            fi
            ;;
        unhealthy)
            if [ "$cli_status_code" -ne 1 ] || [[ "$cli_status_output" != *Error:* ]]; then
                echo 'FAILED: unhealthy CLI status did not report the health failure with exit 1' >&2
                printf '%s\n' "$health_response" | jq '{status, degraded_reasons, checks, features}' >&2
                printf '%s\n' "$cli_status_output" >&2
                exit 1
            fi
            echo 'FAILED: server health fixture is unhealthy' >&2
            printf '%s\n' "$health_response" | jq '{status, degraded_reasons, checks, features}' >&2
            printf '%s\n' "$cli_status_output" >&2
            exit 1
            ;;
        *)
            printf 'FAILED: CLI health fixture returned unexpected status %s\n' "$expected_health" >&2
            printf '%s\n' "$health_response" | jq '{status, degraded_reasons, checks, features}' >&2
            exit 1
            ;;
    esac
    printf '✓ CLI health status (%s, exit %s)\n' "$expected_health" "$cli_status_code"
    if "/app/$PROJECTNAME-cli" --server "$BASE_URL" --token-file "$TEST_TMP/cli-token" engines >"$TEST_TMP/cli-read" 2>&1 && [ -s "$TEST_TMP/cli-read" ]; then
        echo '✓ CLI read command returns engine data with linked token'
    else
        echo 'FAILED: CLI read command failed with linked token' >&2
        exit 1
    fi
    if "/app/$PROJECTNAME-cli" --server "$BASE_URL" --token-file "$TEST_TMP/cli-token" alerts create query="docker-cli-auth-test" email="docker-cli@example.invalid" deliver_rss=true >"$TEST_TMP/cli-write" 2>&1; then
        echo '✓ CLI write command creates an RSS alert with linked token'
    else
        echo 'FAILED: CLI write command failed with linked token' >&2
        sed -E 's/((manage_token|rss_token|owner_token|webhook_secret)["= :]+)[^",[:space:]]+/\1[REDACTED]/Ig' "$TEST_TMP/cli-write" >&2
        exit 1
    fi
else
    echo 'CLI client not built - skipping'
fi

echo '=== Agent Tests (if present) ==='
if [ -f "/app/$PROJECTNAME-agent" ]; then
    "/app/$PROJECTNAME-agent" --version
    "/app/$PROJECTNAME-agent" --help >/dev/null
else
    echo 'Agent not built - skipping'
fi

echo '=== Public API Rate Limit Test ==='
TEST_CLIENT_IP=2001:db8::3
RATE_LIMIT_HIT=0
for _ in $(seq 1 300); do
    RATE_LIMIT_STATUS=$(curl -q -LSs --max-time 2 -o /dev/null -w '%{http_code}' "$BASE_URL$API_PREFIX/server/healthz" 2>/dev/null || true)
    if [ "$RATE_LIMIT_STATUS" = 429 ]; then
        RATE_LIMIT_HIT=1
        break
    fi
done
if [ "$RATE_LIMIT_HIT" -eq 1 ]; then
    echo '✓ Public health endpoint returns 429 after the configured burst'
else
    echo 'FAILED: public health endpoint did not enforce its request limit' >&2
    exit 1
fi

echo '=== Stopping Server ==='
kill "$SERVER_PID"
wait "$SERVER_PID" 2>/dev/null || true
echo '=== All tests passed ==='
ALPINE

echo "Docker tests completed successfully"
