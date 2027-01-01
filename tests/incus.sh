#!/usr/bin/env bash
set -eo pipefail

PROJECT_ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd -- "$PROJECT_ROOT"

# Check if incus is available
if ! command -v incus &>/dev/null; then
  echo "ERROR: incus not found. Install incus or use tests/docker.sh" >&2
  exit 69
fi

if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: Docker is required to build binaries for Incus tests." >&2
  exit 69
fi

# Usage: tests/incus.sh [systemd|openrc|all]   (default: all)
# systemd runs in a Debian container, openrc in an Alpine container; each gets the full test run
MODE="${1:-all}"
case "$MODE" in
  systemd | openrc) MODES="$MODE" ;;
  all) MODES="systemd openrc" ;;
  *)
    echo "Usage: $0 [systemd|openrc|all]" >&2
    exit 2
    ;;
esac

# Resolve project identity from IDEA.md first, with the documented repository/path fallbacks.
__read_idea_value() {
  [ -r IDEA.md ] || return 0
  sed -n "/^$1:[[:space:]]*/ { s/^$1:[[:space:]]*//; p; q; }" IDEA.md | tr -d '[:space:]'
}

ORIGIN_URL=$(git remote get-url origin 2>/dev/null || true)
PROJECT_NAME=$(__read_idea_value project_name)
PROJECT_ORG=$(__read_idea_value project_org)
if [ -z "$PROJECT_NAME" ]; then
  PROJECT_NAME=$(printf '%s\n' "$ORIGIN_URL" | sed -E 's|.*/([^/]+)$|\1|; s/\.git$//')
fi
if [ -z "$PROJECT_ORG" ]; then
  PROJECT_ORG=$(printf '%s\n' "$ORIGIN_URL" | sed -E 's|.*[:/]([^/:]+)/[^/]+(\.git)?$|\1|')
fi
PROJECT_NAME=${PROJECT_NAME:-$(basename "$PWD")}
PROJECT_ORG=${PROJECT_ORG:-$(basename "$(dirname "$PWD")")}
IDEA_INTERNAL_NAME=$(__read_idea_value internal_name)
IDEA_INTERNAL_ORG=$(__read_idea_value internal_org)
INTERNAL_NAME=${IDEA_INTERNAL_NAME:-${INTERNAL_NAME:-$PROJECT_NAME}}
INTERNAL_ORG=${IDEA_INTERNAL_ORG:-${INTERNAL_ORG:-$PROJECT_ORG}}
__random_suffix() {
  od -An -N4 -tx1 /dev/urandom | tr -d ' \n'
}

CONTAINERS=()
TMP_BASE="${TMPDIR:-$HOME/.local/tmp}"
PROJECT_TMP_DIR="${PROJECT_TMP_DIR:-$TMP_BASE/$PROJECT_ORG/$INTERNAL_NAME}"
RUNS_DIR="$PROJECT_TMP_DIR/runs"
mkdir -p "$RUNS_DIR" "$PROJECT_TMP_DIR/go/mod" "$PROJECT_TMP_DIR/go/build"
chmod 700 "$RUNS_DIR"
INCUS_TMP=$(mktemp -d "$RUNS_DIR/$INTERNAL_NAME-XXXXXX")
BIN_DIR="$INCUS_TMP/bin"
mkdir -p "$BIN_DIR"
GO_CACHE="${GO_CACHE:-$PROJECT_TMP_DIR/go/mod}"
GO_BUILD="${GO_BUILD:-$PROJECT_TMP_DIR/go/build}"
export TMP_BASE PROJECT_TMP_DIR GO_CACHE GO_BUILD

# Incus images, one per init system: systemd uses the latest Debian stable, OpenRC uses the
# latest stable Alpine release (update both when new stable releases ship)
INCUS_IMAGE_SYSTEMD="images:debian/trixie"
INCUS_IMAGE_OPENRC="images:alpine/3.25"

# Resource caps for every instance (the counterparts of DOCKER_CPUS and DOCKER_MEM); override from the environment
INCUS_CPUS="${INCUS_CPUS:-2}"
INCUS_MEM="${INCUS_MEM:-4GiB}"

# CPU priority for a container (0 lowest, 10 highest, the Incus default); only matters while CPU is contended
INCUS_CPU_PRIORITY="${INCUS_CPU_PRIORITY:-2}"

# Ceilings in seconds: one quick exec step, a package install, and the whole remote test run; override from the environment
INCUS_OP_TIMEOUT="${INCUS_OP_TIMEOUT:-60}"
INCUS_INSTALL_TIMEOUT="${INCUS_INSTALL_TIMEOUT:-900}"
INCUS_RUN_TIMEOUT="${INCUS_RUN_TIMEOUT:-3600}"

__cleanup() {
  local c
  for c in "${CONTAINERS[@]}"; do incus delete "$c" --force 2>/dev/null || true; done
  case "$INCUS_TMP" in
    "$RUNS_DIR/$INTERNAL_NAME-"*) rm -r -- "$INCUS_TMP" ;;
    *)
      printf 'Refusing to remove unexpected temp directory: %s\n' "$INCUS_TMP" >&2
      return 1
      ;;
  esac
}
trap __cleanup EXIT INT TERM

echo "Building host-platform debug binaries in the toolchain container into $BIN_DIR..."
BUILD_VERSION=$(if [ -r release.txt ]; then tr -d '[:space:]' <release.txt; fi)
BUILD_VERSION=${BUILD_VERSION:-$(git rev-parse --short=7 HEAD 2>/dev/null || printf devel)}
BUILD_COMMIT=$(git rev-parse --short=7 HEAD 2>/dev/null || printf N/A)
BUILD_EPOCH=$(date -u +%s)
BUILD_SITE=$(if [ -r site.txt ]; then tr -d '\r\n' <site.txt; fi)
# shellcheck disable=SC2016
timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
  --name "${PROJECT_NAME}-$(__random_suffix)" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  -v "$PWD:/app" -v "$BIN_DIR:/out" \
  -v "$GO_CACHE:/usr/local/share/go/pkg/mod" -v "$GO_BUILD:/usr/local/share/go/cache" \
  -w /app -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  -e PROJECT_NAME="$PROJECT_NAME" -e BUILD_VERSION="$BUILD_VERSION" \
  -e BUILD_COMMIT="$BUILD_COMMIT" -e BUILD_EPOCH="$BUILD_EPOCH" -e BUILD_SITE="$BUILD_SITE" \
  casjaysdev/go:latest sh -ec '
    go mod download
    LDFLAGS="-X main.Version=$BUILD_VERSION -X main.CommitID=$BUILD_COMMIT -X main.BuildEpoch=$BUILD_EPOCH -X main.OfficialSite=$BUILD_SITE"
    go build -buildvcs=false -gcflags "all=-N -l" -ldflags "$LDFLAGS" -o "/out/$PROJECT_NAME" ./src
    if [ -d src/client ]; then
      go build -buildvcs=false -gcflags "all=-N -l" -ldflags "$LDFLAGS" -o "/out/$PROJECT_NAME-cli" ./src/client
    fi
  '

case "$BIN_DIR" in
  /*) TEST_BIN_PATH="$BIN_DIR" ;;
  *) TEST_BIN_PATH="$PWD/$BIN_DIR" ;;
esac
echo "Building the Tor owner SIGKILL integration test into $BIN_DIR..."
timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
  --name "${PROJECT_NAME}-$(__random_suffix)" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  -v "$PWD:/app" \
  -v "$TEST_BIN_PATH:/out" \
  -v "$GO_CACHE:/usr/local/share/go/pkg/mod" \
  -v "$GO_BUILD:/usr/local/share/go/cache" \
  -w /app -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  casjaysdev/go:latest go test -c -tags=integration -o /out/tor-owner.test ./src/service

REMOTE_LIB=$(
  cat <<'REMOTE_LIB_EOF'
INTERNAL_NAME="${INTERNAL_NAME:-$PROJECT_NAME}"
INTERNAL_ORG="${INTERNAL_ORG:-$PROJECT_ORG}"
FAILURES=0
__fail() { echo "✗ FAILED: $*" >&2; FAILURES=$((FAILURES + 1)); }
__pass() { echo "✓ $*"; }
__check() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then __pass "$d"; else __fail "$d"; fi; }
__check_not() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then __fail "$d"; else __pass "$d"; fi; }
__wait_for() { local n="$1" i; shift; for i in $(seq 1 "$n"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }
# Use distinct loopback client identities for broad route coverage; the rate-limit test uses one stable address.
CURL_SOURCE_INDEX=0
curl() {
    CURL_SOURCE_INDEX=$((CURL_SOURCE_INDEX + 1))
    local source_octet=$(((CURL_SOURCE_INDEX + BASHPID) % 253 + 2))
    if [ "${1:-}" = "-q" ]; then shift; fi
    command curl -q --interface "127.0.0.${source_octet}" "$@"
}
HIDDEN_BINARIES=()
__hide_binaries() {
    local binary
    for binary in "$@"; do
        if [ -e "$binary" ] || [ -L "$binary" ]; then
            mv -- "$binary" "${binary}.hidden"
            HIDDEN_BINARIES+=("$binary")
        fi
    done
}
__restore_binaries() {
    local binary
    for binary in "${HIDDEN_BINARIES[@]}"; do
        mv -- "${binary}.hidden" "$binary"
    done
    HIDDEN_BINARIES=()
}
TMP_ROOT="${TMPDIR:-$HOME/.local/tmp}/${PROJECT_ORG}/${INTERNAL_NAME}"
RUNS_DIR="$TMP_ROOT/runs"
mkdir -p "$RUNS_DIR"
TEST_TMP=$(mktemp -d "$RUNS_DIR/${INTERNAL_NAME}-XXXXXX")
chmod 0700 "$TEST_TMP"
__cleanup_test_tmp() {
    case "$TEST_TMP" in
        "$RUNS_DIR/$INTERNAL_NAME-"*) rm -r -- "$TEST_TMP" ;;
        *) echo "Refusing to remove unexpected test directory: $TEST_TMP" >&2; return 1 ;;
    esac
}
trap __cleanup_test_tmp EXIT INT TERM

# A configured service port is authoritative; first-run services may choose a runtime port and log it instead.
CONFIG_FILE="/etc/${INTERNAL_ORG}/${INTERNAL_NAME}/server.yml"
SERVER_LOG="/var/log/${INTERNAL_ORG}/${INTERNAL_NAME}/server.log"
# server.port is read inside the server: section at ANY indentation; a dual port such as "8090,8443" yields its first number
__port() {
    local configured
    configured=$(awk '/^server:/ {s=1; next} /^[^[:space:]#]/ {s=0} s && /^[[:space:]]+port:/ {v=$2; gsub(/[^0-9,]/, "", v); sub(/,.*/, "", v); print v; exit}' "$CONFIG_FILE" 2>/dev/null || true)
    if [[ "$configured" =~ ^[0-9]+$ ]] && ((configured > 0 && configured <= 65535)); then
        printf '%s\n' "$configured"
        return 0
    fi
    awk '/Listening on / {v=$NF; sub(/^.*:/, "", v); if (v ~ /^[0-9]+$/ && v > 0 && v <= 65535) active=v} END {if (active != "") print active}' "$SERVER_LOG" 2>/dev/null
}
__api_version() {
    curl -q -LSsf --max-time 10 -H 'Accept: application/json' \
        "http://localhost:$(__port)/api/autodiscover" \
        | jq -er '.data.api.current_version | select(test("^[a-z0-9]+$"))'
}
__api() { echo "http://localhost:$(__port)$API_PREFIX/server/healthz"; }
__api_base() { echo "http://localhost:$(__port)$API_PREFIX"; }
__api_route_inventory() {
    local base root spec_file route_file count=0 method path secured verb request_url request_path has_parameter body status
    base=$(__api_base)
    root="http://localhost:$(__port)"
    spec_file="$TEST_TMP/openapi.json"
    route_file="$TEST_TMP/api-routes.tsv"
    if ! curl -q -LSsf --max-time 20 -H 'Accept: application/json' "$base/server/swagger" -o "$spec_file"; then
        __fail "running binary OpenAPI route inventory is unavailable"
        return 1
    fi
    jq -r '
      . as $document
      | .paths | to_entries[] | . as $path
      | $path.value | to_entries[]
      | select(.key as $method | ["get", "post", "put", "patch", "delete"] | index($method))
      | [.key, $path.key, (((.value.security // $document.security // []) | length) > 0)]
      | @tsv
    ' "$spec_file" > "$route_file" || { fail "could not decode running binary OpenAPI routes"; return 1; }
    while IFS="$(printf '\t')" read -r method path secured; do
        [ -n "$method" ] || continue
        case "$path" in
            */mcp) count=$((count + 1)); continue ;;
        esac
        has_parameter=0
        case "$path" in *'{'*) has_parameter=1 ;; esac
        request_path=$(printf '%s' "$path" | sed -E 's/\{[^}]+\}/e2e-fixture/g')
        request_url="$root$request_path"
        verb=$(printf '%s' "$method" | tr '[:lower:]' '[:upper:]')
        body='{"query":"api inventory fixture","email":"api-inventory@example.invalid","frequency":"daily","deliver_rss":true,"name":"api-inventory","expires":"never","paused":false}'
        if [ "$method" = get ]; then
            case "$path" in
                */graphql) request_url="$root$request_path?query=%7Bhealth%7Bstatus%7D%7D" ;;
                *) request_url="$root$request_path?q=api+inventory&query=api+inventory&term=2%2B2&format=json&category=general" ;;
            esac
            status=$(curl -q -LSs --max-time 20 -H 'Accept: application/json' -o /dev/null -w '%{http_code}' "$request_url" || true)
        else
            status=$(curl -q -LSs --max-time 20 -X "$verb" -H 'Accept: application/json' -H 'Content-Type: application/json' \
                -d "$body" -o /dev/null -w '%{http_code}' "$request_url" || true)
        fi
        count=$((count + 1))
        if [ "$secured" = true ]; then
            [ "$status" = 401 ] || __fail "protected route $verb $path returned HTTP $status without credentials, expected 401"
            continue
        fi
        case "$status" in
            2??|400|409|422) ;;
            404)
                if [ "$has_parameter" -eq 1 ] || { [ "$method" = post ] && [ "$path" = "$API_PREFIX/server/contact" ]; }; then
                    :
                else
                    __fail "public route $verb $path returned 404"
                fi
                ;;
            *) __fail "public route $verb $path returned HTTP $status" ;;
        esac
    done < "$route_file"
    [ "$count" -gt 0 ] || __fail "running binary OpenAPI route inventory was empty"
    __pass "exercised $count canonical API routes from the running binary"
}
# The health helper asks for JSON: without an Accept header a curl client gets plain text and every jq check below would fail
__healthz() { curl -q -LSsf --max-time 10 -H 'Accept: application/json' "$(__api)"; }
__healthz_up() { __healthz | jq -e '.status' >/dev/null; }
__overlay() { __healthz | jq -r ".features.$1.$2"; }

# One set of service helpers per init system; the test steps are identical for both
if [ "$INIT_MODE" = "systemd" ]; then
    UNIT_FILE="/etc/systemd/system/${INTERNAL_NAME}.service"
    __svc_active()  { systemctl is-active --quiet "$INTERNAL_NAME"; }
    __svc_enabled() { systemctl is-enabled --quiet "$INTERNAL_NAME"; }
    __svc_pid()     { systemctl show -p MainPID --value "$INTERNAL_NAME"; }
else
    UNIT_FILE="/etc/init.d/${INTERNAL_NAME}"
    __svc_active()  { local service_status; service_status=$(rc-service "$INTERNAL_NAME" status 2>&1) || return 1; [[ "$service_status" == *started* ]]; }
    __svc_enabled() { local enabled_services; enabled_services=$(rc-update show default) || return 1; [[ "$enabled_services" == *"$INTERNAL_NAME"* ]]; }
    __svc_pid()     { cat "/var/run/${INTERNAL_ORG}/${INTERNAL_NAME}/${INTERNAL_NAME}.pid"; }
fi
__svc_stopped() { ! __svc_active; }
REMOTE_LIB_EOF
)

REMOTE_MAIN=$(
  cat <<'REMOTE_MAIN_EOF'
echo "=== [$INIT_MODE] Init system identity ==="
if [ "$INIT_MODE" = "systemd" ]; then
    __check "PID 1 is systemd" test "$(cat /proc/1/comm)" = "systemd"
else
    __check "OpenRC is running" test -d /run/openrc
    __check "no systemd in this container" test ! -d /run/systemd/system
fi

echo "=== Version Check ==="
${PROJECT_NAME} --version

echo "=== Help Check ==="
${PROJECT_NAME} --help

echo "=== Binary Info ==="
ls -lh /usr/local/bin/${PROJECT_NAME}
file /usr/local/bin/${PROJECT_NAME}

echo "=== [$INIT_MODE] Service install (--service --install also enables and starts) ==="
${PROJECT_NAME} --service --install
__check "service file installed at ${UNIT_FILE}" test -f "$UNIT_FILE"
if [ "$INIT_MODE" = "openrc" ]; then
    __check "init script starts with #!/sbin/openrc-run" awk 'NR == 1 { if ($0 == "#!/sbin/openrc-run") exit 0; exit 1 }' "$UNIT_FILE"
    __check "init script is executable" test -x "$UNIT_FILE"
    __check_not "init script is not a SysV script" grep -q -- 'BEGIN INIT INFO' "$UNIT_FILE"
fi
__check "service enabled at boot" __svc_enabled
__check "service active after install" __wait_for 30 __svc_active
API_VERSION=$(__api_version)
API_PREFIX="/api/$API_VERSION"
__check "health endpoint answers after install" __wait_for 60 __healthz_up
__check "service account exists" getent passwd "$INTERNAL_NAME"
__check "server runs as the service account after the privilege drop" test "$(stat -c %U /proc/$(__svc_pid))" = "$INTERNAL_NAME"

echo "=== [$INIT_MODE] Service restart ==="
OLD_PID=$(__svc_pid)
${PROJECT_NAME} --service restart
__check "service active after restart" __wait_for 30 __svc_active
__check "health endpoint answers after restart" __wait_for 60 __healthz_up
__check "restart replaced the process" test "$(__svc_pid)" != "$OLD_PID"

echo "=== [$INIT_MODE] Service stop and start ==="
${PROJECT_NAME} --service stop
__check "service stopped" __wait_for 30 __svc_stopped
__check_not "health endpoint is down while stopped" curl -q -LSsf --max-time 3 "$(__api)"
${PROJECT_NAME} --service start
__check "service active after start" __wait_for 30 __svc_active
__check "health endpoint answers after start" __wait_for 60 __healthz_up

echo "=== API Endpoint Tests ==="
# JSON response (default)
curl -q -LSsf "http://localhost:$(__port)$API_PREFIX/server/healthz" || __fail "$API_PREFIX/server/healthz"
# .txt extension (plain text)
curl -q -LSsf "http://localhost:$(__port)$API_PREFIX/server/healthz.txt" || __fail "$API_PREFIX/server/healthz.txt"
# Accept: application/json
curl -q -LSsf -H 'Accept: application/json' http://localhost:$(__port)/server/healthz || __fail "Accept JSON"
# Accept: text/plain
curl -q -LSsf -H 'Accept: text/plain' http://localhost:$(__port)/server/healthz || __fail "Accept text/plain"

echo "=== Operator-token Authentication Tests ==="
SECRETS_FILE="/etc/${INTERNAL_ORG}/${INTERNAL_NAME}/secrets.yml"
OPERATOR_TOKEN=$(awk '/^server:/ {s=1; next} /^[^[:space:]#]/ {s=0} s && /^[[:space:]]+operator_token:/ {sub(/^[[:space:]]+operator_token:[[:space:]]*/, ""); gsub(/^\047|\047$|^\042|\042$/, ""); print; exit}' "$SECRETS_FILE")
OPERATOR_ROUTE="$(__api_base)/alerts"
__http_status() {
    local label="$1" want="$2" url="$3" token="${4:-}" status
    if [ -n "$token" ]; then
        status=$(curl -q -LSsf --max-time 10 -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $token" "$url" 2>/dev/null || true)
    else
        status=$(curl -q -LSsf --max-time 10 -o /dev/null -w '%{http_code}' "$url" 2>/dev/null || true)
    fi
    printf '%s\n' "$status"
    if [ "$status" = "$want" ]; then __pass "$label ($status)"; else __fail "$label returned HTTP $status, expected $want"; fi
}
__check "operator token was loaded from secrets.yml" test -n "$OPERATOR_TOKEN"
__http_status "missing operator token rejected" 401 "$OPERATOR_ROUTE" >/dev/null
__http_status "wrong operator token rejected" 401 "$OPERATOR_ROUTE" "adm_invalid_test_token" >/dev/null
__http_status "operator token accepted" 200 "$OPERATOR_ROUTE" "$OPERATOR_TOKEN" >/dev/null
PRIMARY_STATUS=$(curl -q -LSsf --max-time 15 -H 'Accept: application/json' -H 'Content-Type: application/json' -d '{"query":"incus operator auth test","email":"incus-test@example.invalid","frequency":"daily","deliver_rss":"true"}' -o "$TEST_TMP/primary-alert.json" -w '%{http_code}' "$(__api_base)/alerts" 2>/dev/null || true)
OWNER_TOKEN=$(jq -r '.data.owner_token // empty' "$TEST_TMP/primary-alert.json" 2>/dev/null || true)
if [ "$PRIMARY_STATUS" = "201" ] && [ -n "$OWNER_TOKEN" ]; then
    __pass "owner token issued by the test alert for authorization coverage (201)"
    __http_status "valid owner token forbidden on operator route" 403 "$OPERATOR_ROUTE" "$OWNER_TOKEN" >/dev/null
    LINKED_STATUS=$(curl -q -LSsf --max-time 15 -X POST -H 'Accept: application/json' -H "Authorization: Bearer $OWNER_TOKEN" -H 'Content-Type: application/json' -d '{"name":"incus-test","expires":"never"}' -o "$TEST_TMP/linked-token.json" -w '%{http_code}' "$(__api_base)/server/preferences/tokens" 2>/dev/null || true)
    LINKED_TOKEN=$(jq -r '.data.linked_token // empty' "$TEST_TMP/linked-token.json" 2>/dev/null || true)
    if [ "$LINKED_STATUS" = "201" ] && [ -n "$LINKED_TOKEN" ]; then
        __pass "linked token issued for authorization coverage (201)"
        __http_status "valid linked token forbidden on operator route" 403 "$OPERATOR_ROUTE" "$LINKED_TOKEN" >/dev/null
    else
        __fail "linked token creation returned HTTP $LINKED_STATUS"
    fi
else
    PRIMARY_BODY_BYTES=$(wc -c <"$TEST_TMP/primary-alert.json" 2>/dev/null || printf '0')
    PRIMARY_BODY_PREFIX=$(od -An -tx1 -N16 "$TEST_TMP/primary-alert.json" 2>/dev/null | tr -d '\n' | tr -s ' ')
    PRIMARY_JSON_ERROR=$(jq -c '{ok, error, message, data_type: (.data | type), data_keys: ((.data // {}) | if type == "object" then keys else [] end)}' "$TEST_TMP/primary-alert.json" 2>&1 >/dev/null | head -c 160 || true)
    __fail "primary owner token creation returned HTTP $PRIMARY_STATUS (body_bytes=$PRIMARY_BODY_BYTES, prefix_hex=$PRIMARY_BODY_PREFIX, json_error=$PRIMARY_JSON_ERROR)"
fi
ALERT_MANAGE_TOKEN=$(jq -r '.data.manage_token // empty' "$TEST_TMP/primary-alert.json" 2>/dev/null || true)
ALERT_RSS_TOKEN=$(jq -r '.data.rss_token // empty' "$TEST_TMP/primary-alert.json" 2>/dev/null || true)
if [ -z "$ALERT_MANAGE_TOKEN" ] || [ -z "$ALERT_RSS_TOKEN" ]; then
    ALERT_DIAGNOSTIC=$(jq -c '{ok, error, message, data_type: (.data | type), data_keys: ((.data // {}) | if type == "object" then keys else [] end)}' "$TEST_TMP/primary-alert.json" 2>/dev/null || printf 'invalid-or-empty-json')
    __fail "alert creation did not return management and RSS tokens ($ALERT_DIAGNOSTIC)"
else
    curl -q -LSsf --max-time 20 "http://localhost:$(__port)/alerts/manage/$ALERT_MANAGE_TOKEN" -o /dev/null \
        && __pass "Alert management page renders" \
        || __fail "Alert management page"
    RSS_STATUS=$(curl -q -LSsf --max-time 15 -o "$TEST_TMP/alert.rss" -w '%{http_code}' \
        "http://localhost:$(__port)$API_PREFIX/alerts/$ALERT_RSS_TOKEN/rss" 2>/dev/null || true)
    if [ "$RSS_STATUS" = "200" ] && grep -q -- '<rss' "$TEST_TMP/alert.rss"; then
        __pass "private alert RSS feed returns XML"
    else
        __fail "private alert RSS feed returned HTTP $RSS_STATUS or invalid XML"
    fi
    __http_status "read alert by management token" 200 "$(__api_base)/alerts/$ALERT_MANAGE_TOKEN" >/dev/null
    PATCH_STATUS=$(curl -q -LSsf --max-time 10 -X PATCH -H 'Content-Type: application/json' \
        -d '{"paused":"true"}' -o /dev/null -w '%{http_code}' "$(__api_base)/alerts/$ALERT_MANAGE_TOKEN" 2>/dev/null || true)
    if [ "$PATCH_STATUS" = "200" ]; then __pass "pause alert"; else __fail "pause alert returned HTTP $PATCH_STATUS"; fi
    PATCH_STATUS=$(curl -q -LSsf --max-time 10 -X PATCH -H 'Content-Type: application/json' \
        -d '{"paused":"false"}' -o /dev/null -w '%{http_code}' "$(__api_base)/alerts/$ALERT_MANAGE_TOKEN" 2>/dev/null || true)
    if [ "$PATCH_STATUS" = "200" ]; then __pass "resume alert"; else __fail "resume alert returned HTTP $PATCH_STATUS"; fi
    DELETE_STATUS=$(curl -q -LSsf --max-time 10 -X DELETE -o /dev/null -w '%{http_code}' \
        "$(__api_base)/alerts/$ALERT_MANAGE_TOKEN" 2>/dev/null || true)
    if [ "$DELETE_STATUS" = "204" ]; then __pass "delete alert"; else __fail "delete alert returned HTTP $DELETE_STATUS"; fi
    __http_status "deleted alert token is rejected" 404 "$(__api_base)/alerts/$ALERT_MANAGE_TOKEN" >/dev/null
fi
QUERY_STATUS=$(curl -q -LSsf --max-time 10 -o /dev/null -w '%{http_code}' "${OPERATOR_ROUTE}?token=${OPERATOR_TOKEN}" 2>/dev/null || true)
if [ "$QUERY_STATUS" = "401" ]; then __pass "query-string operator token rejected (401)"; else __fail "query-string operator token returned HTTP $QUERY_STATUS"; fi

echo "=== Project-Specific Endpoint Tests ==="
# The project's public search features are part of the required integration suite.
curl -q -LSsf --max-time 30 "$(__api_base)/search?q=test" -o /dev/null || __fail "Scourli API"
curl -q -LSsf --max-time 20 "$(__api_base)/autocomplete?q=test" -o /dev/null || __fail "Autocomplete API"
curl -q -LSsf --max-time 20 "$(__api_base)/engines" -o /dev/null || __fail "Engine catalog API"
curl -q -LSsf --max-time 20 "$(__api_base)/search/related?q=test" -o /dev/null || __fail "Related search API"
curl -q -LSsf --max-time 20 "$(__api_base)/categories" -o /dev/null || __fail "Category catalog API"
curl -q -LSsf --max-time 20 "$(__api_base)/bangs" -o /dev/null || __fail "Bang catalog API"
curl -q -LSsf --max-time 20 "$(__api_base)/instant?q=2+2" -o /dev/null || __fail "Instant answer API"
__api_route_inventory || true

echo "=== Frontend Content Negotiation Tests ==="
HTML_HEADERS=$(curl -q -LSsf --max-time 20 -H 'Accept: text/html' -D - -o /dev/null "http://localhost:$(__port)/")
if printf '%s\n' "$HTML_HEADERS" | grep -i -- '^Content-Type: text/html' >/dev/null; then
  __pass "browser Accept header receives HTML"
else
  __fail "browser Accept header did not receive HTML"
fi
curl -q -LSsf --max-time 20 "http://localhost:$(__port)/search?q=test" -o /dev/null || __fail "Search page"
curl -q -LSsf --max-time 20 "http://localhost:$(__port)/server/preferences" -o /dev/null || __fail "Preferences page"
curl -q -LSsf --max-time 20 "http://localhost:$(__port)/server/about" -o /dev/null || __fail "About page"
# MUST test ALL endpoints from IDEA.md - both API and frontend
# Test FULL CRUD if project has CRUD operations
#
# Example for jokes API (API routes with .txt extension):
#   curl -q -LSsf "http://localhost:$(__port)/api/{api_version}/jokes/random" || fail "API JSON"
#   curl -q -LSsf "http://localhost:$(__port)/api/{api_version}/jokes/random.txt" || fail "API .txt"
#   curl -q -LSsf -H 'Accept: text/plain' "http://localhost:$(__port)/api/{api_version}/jokes/random" || fail "API Accept text"
#
# Example for jokes frontend (smart detection, no .txt - test with text for simplicity):
#   JOKE=$(curl -q -LSsf http://localhost:$(__port)/jokes/random)
#   if echo "$JOKE" | grep "Why" >/dev/null; then pass "Frontend text works"; else fail "Frontend text"; fi
#   curl -q -LSsfI -H 'Accept: text/html' http://localhost:$(__port)/jokes/random | grep 'text/html' >/dev/null || fail "Frontend HTML"
#
# Example for open data CRUD (full test suite):
#   curl -q -LSsf "http://localhost:$(__port)/api/{api_version}/items" || fail "LIST items API"
#   curl -q -LSsf "http://localhost:$(__port)/api/{api_version}/items/1" || fail "GET item API JSON"
#   curl -q -LSsf "http://localhost:$(__port)/api/{api_version}/items/1.txt" || fail "GET item API .txt"
#   curl -q -LSsf -X POST -H 'Content-Type: application/json' -d '{"name":"test"}' "http://localhost:$(__port)/api/{api_version}/items" || fail "CREATE item API"
#   ITEMS=$(curl -q -LSsf http://localhost:$(__port)/items)
#
# Test ALL project-specific endpoints defined in IDEA.md

echo "=== Open API Smoke Test ==="
# No token needed for the public endpoints; MCP, metrics and token routes are checked separately (a missing token answers 401)
if curl -q -LSsf -H 'Accept: application/json' http://localhost:$(__port)/server/healthz | grep -- '"status"' >/dev/null; then __pass "Health endpoint works"; else __fail "Health endpoint"; fi

echo "=== Binary Rename Tests ==="
# Binaries show the ACTUAL name in --help/--version (not hardcoded)
cp "/usr/local/bin/${PROJECT_NAME}" "$TEST_TMP/renamed-server"
chmod +x "$TEST_TMP/renamed-server"
if "$TEST_TMP/renamed-server" --help 2>&1 | grep -- 'renamed-server' >/dev/null; then
  __pass "Server binary rename works (--help shows actual name)"
else
  __fail "Server --help does not show renamed binary name"
fi

echo "=== Client Tests (if exists) ==="
if [ -f /usr/local/bin/${PROJECT_NAME}-cli ]; then
    ${PROJECT_NAME}-cli --version || __fail "CLI --version"
    ${PROJECT_NAME}-cli --help || __fail "CLI --help"

    cp "/usr/local/bin/${PROJECT_NAME}-cli" "$TEST_TMP/renamed-cli"
    chmod +x "$TEST_TMP/renamed-cli"
    if "$TEST_TMP/renamed-cli" --help 2>&1 | grep -- 'renamed-cli' >/dev/null; then __pass "CLI binary rename works"; else __fail "CLI --help does not show renamed binary name"; fi

    echo '--- CLI Full Functionality Tests ---'
    if [ -n "${LINKED_TOKEN:-}" ]; then
        CLI_TMP="$TEST_TMP/cli"
        mkdir -p "$CLI_TMP"
        chmod 0700 "$CLI_TMP"
        printf '%s' "$LINKED_TOKEN" > "$CLI_TMP/linked-token"
        chmod 0600 "$CLI_TMP/linked-token"
        cli_args=(--server "http://localhost:$(__port)" --token-file "$CLI_TMP/linked-token")
        if ${PROJECT_NAME}-cli "${cli_args[@]}" status > "$CLI_TMP/status" 2>&1; then
            __pass "CLI status command succeeds with linked token"
        elif grep -Eq -- '^status[[:space:]]+degraded$' "$CLI_TMP/status" && grep -Fq -- 'Error: server is unhealthy' "$CLI_TMP/status"; then
            if __healthz | jq -e '
                .status == "degraded" and (
                    ((.degraded_reasons // []) | length > 0) or
                    ([.checks[]? | select(. == "error" or . == "degraded")] | length > 0) or
                    .features.cache.fallback == true or .features.database.fallback == true
                )
            ' >/dev/null; then
                __pass "CLI status reports degraded health with a matching check or reason"
            else
                __fail "CLI status reported degraded health without a matching check or reason"
            fi
        else
            __fail "CLI status command returned neither healthy nor documented degraded output"
        fi
        if ${PROJECT_NAME}-cli "${cli_args[@]}" engines > "$CLI_TMP/read" 2>&1 && [ -s "$CLI_TMP/read" ]; then
            __pass "CLI read command returns engine data with linked token"
        else
            __fail "CLI read command failed with linked token"
        fi
        if ${PROJECT_NAME}-cli "${cli_args[@]}" alerts create query="incus-cli-auth-test" email="incus-cli@example.invalid" deliver_rss=true > "$CLI_TMP/write" 2>&1; then
            __pass "CLI write command creates an RSS alert with linked token"
        else
            __fail "CLI write command failed with linked token"
        fi
    else
        __fail "CLI functional checks require the linked token created by the operator-auth test"
    fi
else
    echo 'client not installed - skipping'
fi

echo "=== Agent Tests (if exists) ==="

echo "=== [$INIT_MODE] Tor hidden service (tor is installed in this container) ==="
DATA_ROOT="/var/lib/${INTERNAL_ORG}/${INTERNAL_NAME}"
CONF_ROOT="/etc/${INTERNAL_ORG}/${INTERNAL_NAME}"
__check "tor binary is installed" command -v tor
__check "features.tor.enabled is true" test "$(__overlay tor enabled)" = "true"
case "$(__overlay tor status)" in
    disabled|starting|healthy|unavailable) __pass "features.tor.status is one of the four contract words" ;;
    *) __fail "features.tor.status is not one of the four contract words" ;;
esac
# Bootstrap needs outbound network. REQUIRE_OVERLAY=1 makes a missing network a failure instead of a SKIP.
for _ in $(seq 1 "${TOR_WAIT:-300}"); do [ "$(__overlay tor status)" = "healthy" ] && break; sleep 1; done
if [ "$(__overlay tor status)" = "healthy" ]; then
    if [[ "$(__overlay tor hostname)" =~ ^[a-z2-7]{56}\.onion$ ]]; then __pass "tor hostname is a v3 onion address"; else __fail "tor hostname is not a v3 onion address"; fi
    __check "features.tor.running is true" test "$(__overlay tor running)" = "true"
    __check "checks.tor is ok" test "$(__healthz | jq -r '.checks.tor')" = "ok"
    __check "onion hostname file persisted" test -s "${DATA_ROOT}/tor/site/hostname"
    for d in "${CONF_ROOT}/tor" "${DATA_ROOT}/tor" "${DATA_ROOT}/tor/site"; do
        __check "$d is mode 700" test "$(stat -c %a "$d")" = "700"
    done
elif [ "${REQUIRE_OVERLAY:-0}" = "1" ]; then
    __fail "Tor did not become healthy within ${TOR_WAIT:-300}s"
else
    echo "SKIP: Tor did not bootstrap within ${TOR_WAIT:-300}s (no outbound network?). The contract is still checked." >&2
    case "$(__overlay tor status)" in
        starting) __check "starting maps to checks.tor ok" test "$(__healthz | jq -r '.checks.tor')" = "ok" ;;
        unavailable) __check "unavailable maps to checks.tor degraded" test "$(__healthz | jq -r '.checks.tor')" = "degraded" ;;
        *) __fail "Tor is neither starting nor unavailable while not healthy" ;;
    esac
fi
if __healthz | grep -Eq -- '/(etc|var|home|config|data)/'; then __fail "health response leaks a filesystem path"; else __pass "health response carries no filesystem path"; fi

echo "=== [$INIT_MODE] Tor missing binary (must be disabled, never an error) ==="
mapfile -t TOR_BINARIES < <(type -a -p tor 2>/dev/null || true)
TOR_BINARIES+=(/usr/bin/tor /usr/sbin/tor /usr/local/bin/tor /opt/local/bin/tor /opt/homebrew/bin/tor /usr/local/opt/tor/bin/tor /snap/bin/tor)
__hide_binaries "${TOR_BINARIES[@]}"
${PROJECT_NAME} --service restart
__wait_for 60 __healthz_up
__check "enabled is false without the binary" test "$(__overlay tor enabled)" = "false"
__check "running is false" test "$(__overlay tor running)" = "false"
__check "status is disabled" test "$(__overlay tor status)" = "disabled"
__check "hostname is empty" test -z "$(__overlay tor hostname)"
__check "checks.tor is omitted" test "$(__healthz | jq '(.checks | has("tor"))')" = "false"
__restore_binaries
${PROJECT_NAME} --service restart
__wait_for 60 __healthz_up

echo "=== [$INIT_MODE] I2P (off by default in a system container, i2pd is installed) ==="
__check "i2pd binary is installed" command -v i2pd
__check "server.yml is 0600 after start" test "$(stat -c %a "${CONF_ROOT}/server.yml")" = "600"
__check "features.i2p.enabled is false by default in a system container" test "$(__overlay i2p enabled)" = "false"
__check "status is disabled by default" test "$(__overlay i2p status)" = "disabled"
__check "checks.i2p is omitted by default" test "$(__healthz | jq '(.checks | has("i2p"))')" = "false"

echo "=== [$INIT_MODE] I2P enabled by a drop-in (opt-in, i2pd is installed) ==="
mkdir -p "${CONF_ROOT}/server.d"
printf 'server:\n  i2p:\n    enabled: true\n' > "${CONF_ROOT}/server.d/50-i2p.yml"
chown "${INTERNAL_NAME}:${INTERNAL_NAME}" "${CONF_ROOT}/server.d" "${CONF_ROOT}/server.d/50-i2p.yml"
chmod 0700 "${CONF_ROOT}/server.d"
chmod 0600 "${CONF_ROOT}/server.d/50-i2p.yml"
${PROJECT_NAME} --service restart
__wait_for 60 __healthz_up
__check "features.i2p.enabled is true after opting in" test "$(__overlay i2p enabled)" = "true"
case "$(__overlay i2p status)" in
    starting|healthy|unavailable) __pass "features.i2p.status is a contract word for an enabled network" ;;
    *) __fail "features.i2p.status is not valid for an enabled network" ;;
esac
for _ in $(seq 1 "${I2P_WAIT:-600}"); do [ "$(__overlay i2p status)" = "healthy" ] && break; sleep 1; done
__check "features.i2p.provider is i2pd after provider resolution" test "$(__overlay i2p provider)" = "i2pd"
if [ "$(__overlay i2p status)" = "healthy" ]; then
    if [[ "$(__overlay i2p hostname)" =~ ^[a-z2-7]{52}\.b32\.i2p$ ]]; then __pass "i2p hostname is a .b32.i2p address"; else __fail "i2p hostname is not a .b32.i2p address"; fi
    __check "features.i2p.running is true" test "$(__overlay i2p running)" = "true"
    __check "checks.i2p is ok" test "$(__healthz | jq -r '.checks.i2p')" = "ok"
    __check "destination key persisted" sh -c "find '${DATA_ROOT}/i2p/site' -type f -size +0 | grep -- . >/dev/null"
elif [ "${REQUIRE_OVERLAY:-0}" = "1" ]; then
    __fail "I2P did not become healthy within ${I2P_WAIT:-600}s"
else
    echo "SKIP: I2P did not build tunnels within ${I2P_WAIT:-600}s (no outbound network?). The contract is still checked." >&2
fi
if __healthz | grep -Eq -- '/(etc|var|home|config|data)/'; then __fail "health response leaks a filesystem path"; else __pass "health response carries no filesystem path"; fi

echo "=== [$INIT_MODE] I2P missing provider (enabled by the drop-in, no i2pd: disabled, never an error) ==="
mapfile -t I2PD_BINARIES < <(type -a -p i2pd 2>/dev/null || true)
I2PD_BINARIES+=(/usr/bin/i2pd /usr/sbin/i2pd /usr/local/bin/i2pd)
${PROJECT_NAME} --service stop
__check "server stopped before provider removal" __wait_for 30 __svc_stopped
__hide_binaries "${I2PD_BINARIES[@]}"
${PROJECT_NAME} --service start
__check "server active without the I2P provider" __wait_for 30 __svc_active
__i2p_disabled_without_provider() {
    __healthz | jq -e '.features.i2p.enabled == false and .features.i2p.status == "disabled" and .features.i2p.provider == "none" and (.checks | has("i2p") | not)' >/dev/null
}
if ! __wait_for 60 __i2p_disabled_without_provider; then
    printf 'Observed I2P state without provider: %s\n' "$(__healthz | jq -c '.features.i2p')" >&2
fi
__check "enabled is false without a provider" test "$(__overlay i2p enabled)" = "false"
__check "status is disabled" test "$(__overlay i2p status)" = "disabled"
__check "provider is none" test "$(__overlay i2p provider)" = "none"
__check "checks.i2p is omitted" test "$(__healthz | jq '(.checks | has("i2p"))')" = "false"
__restore_binaries
rm -f "${CONF_ROOT}/server.d/50-i2p.yml"
${PROJECT_NAME} --service restart
__wait_for 60 __healthz_up

[ "$FAILURES" -eq 0 ] || { echo "$FAILURES check(s) failed" >&2; exit 1; }
echo "=== [$INIT_MODE] Main tests passed ==="
REMOTE_MAIN_EOF
)

REMOTE_AFTER=$(
  cat <<'REMOTE_AFTER_EOF'
echo "=== [$INIT_MODE] Boot persistence (container was restarted) ==="
__check "service still enabled after reboot" __svc_enabled
__check "service came back after reboot" __wait_for 120 __svc_active
__check "health endpoint answers after reboot" __wait_for 120 __healthz_up

echo "=== [$INIT_MODE] Service disable (keeps the service file) ==="
${PROJECT_NAME} --service --disable
__check_not "service not enabled after --disable" __svc_enabled
__check "service not active after --disable" __wait_for 30 __svc_stopped
__check "service file kept after --disable" test -f "$UNIT_FILE"

echo "=== [$INIT_MODE] Service re-install ==="
${PROJECT_NAME} --service --install
__check "service enabled again" __svc_enabled
__check "service active again" __wait_for 30 __svc_active
__check "health endpoint answers again" __wait_for 60 __healthz_up

# Keep the burst check last among active-server requests so it does not throttle earlier endpoint coverage.
echo "=== Public API Rate Limit Test ==="
RATE_LIMIT_HIT=0
for _ in $(seq 1 300); do
    RATE_LIMIT_STATUS=$(command curl -q --interface 127.0.0.1 -LSs --max-time 2 -o /dev/null -w '%{http_code}' "$(__api)" 2>/dev/null || true)
    if [ "$RATE_LIMIT_STATUS" = 429 ]; then
        RATE_LIMIT_HIT=1
        break
    fi
done
if [ "$RATE_LIMIT_HIT" -eq 1 ]; then
    __pass "Public health endpoint returns 429 after the configured burst"
else
    __fail "Public health endpoint did not enforce its request limit"
fi

echo "=== [$INIT_MODE] Service uninstall (confirmation prompt answered with y) ==="
printf 'y\n' | ${PROJECT_NAME} --service --uninstall
__check_not "service file removed" test -e "$UNIT_FILE"
__check_not "service not enabled" __svc_enabled
__check "service not active" __wait_for 30 __svc_stopped
__check_not "data directory removed" test -d "/var/lib/${INTERNAL_ORG}/${INTERNAL_NAME}"

[ "$FAILURES" -eq 0 ] || { echo "$FAILURES check(s) failed" >&2; exit 1; }
echo "=== [$INIT_MODE] All tests passed ==="
REMOTE_AFTER_EOF
)

# Every exec step has a ceiling: iexec SECONDS CONTAINER COMMAND...
__iexec() {
  local secs="$1" container="$2"
  shift 2
  timeout "$secs" incus exec "$container" -- "$@"
}

# Run a script inside the container with the init mode and project names
# Every script fragment is its own argument: printf puts a newline after each one, because $(cat <<EOF) strips the trailing newline of a heredoc
__remote() {
  local container="$1" init="$2"
  shift 2
  printf '%s\n' "$@" | timeout "$INCUS_RUN_TIMEOUT" incus exec "$container" -- env INIT_MODE="$init" PROJECT_NAME="$PROJECT_NAME" PROJECT_ORG="$PROJECT_ORG" \
    INTERNAL_NAME="$INTERNAL_NAME" INTERNAL_ORG="$INTERNAL_ORG" REQUIRE_OVERLAY="${REQUIRE_OVERLAY:-0}" \
    TOR_WAIT="${TOR_WAIT:-300}" I2P_WAIT="${I2P_WAIT:-600}" bash -s
}

# Wait until the container accepts commands, its init system finished booting and the network is up
__wait_boot() {
  local container="$1" init="$2" state
  for _ in $(seq 1 60); do
    __iexec "$INCUS_OP_TIMEOUT" "$container" true 2>/dev/null && break
    sleep 1
  done
  if [ "$init" = "systemd" ]; then
    # "degraded" is normal in a container; only "starting" means boot is unfinished
    for _ in $(seq 1 90); do
      state=$(__iexec "$INCUS_OP_TIMEOUT" "$container" systemctl is-system-running 2>/dev/null || true)
      [ -n "$state" ] && [ "$state" != "starting" ] && break
      sleep 1
    done
  else
    for _ in $(seq 1 60); do
      __iexec "$INCUS_OP_TIMEOUT" "$container" test -d /run/openrc 2>/dev/null && break
      sleep 1
    done
  fi
  for _ in $(seq 1 60); do
    __iexec "$INCUS_OP_TIMEOUT" "$container" sh -c 'ip route | grep -- "^default" >/dev/null' 2>/dev/null && break
    sleep 1
  done
}

__run_mode() {
  local init="$1" image container
  if [ "$init" = "systemd" ]; then image="$INCUS_IMAGE_SYSTEMD"; else image="$INCUS_IMAGE_OPENRC"; fi
  container="${PROJECT_NAME}-$(__random_suffix)"
  CONTAINERS+=("$container")

  echo "=== [$init] Launching Incus container ($image) ==="
  incus launch "$image" "$container" -c limits.cpu="$INCUS_CPUS" -c limits.memory="$INCUS_MEM" -c limits.cpu.priority="$INCUS_CPU_PRIORITY"
  __wait_boot "$container" "$init"

  echo "=== [$init] Installing test tools, tor and i2pd ==="
  if [ "$init" = "systemd" ]; then
    __iexec "$INCUS_INSTALL_TIMEOUT" "$container" bash -c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl jq file tor i2pd' >/dev/null
    # The distro tor/i2pd services are NOT what is tested: the server runs its own dedicated, isolated instances (PART 31)
    __iexec "$INCUS_OP_TIMEOUT" "$container" systemctl disable --now tor.service tor@default.service i2pd.service 2>/dev/null || true
  else
    __iexec "$INCUS_INSTALL_TIMEOUT" "$container" sh -c 'apk add --no-cache bash curl jq file tor i2pd tzdata ca-certificates' >/dev/null
    __iexec "$INCUS_OP_TIMEOUT" "$container" sh -c 'rc-service tor stop; rc-service i2pd stop; rc-update del tor; rc-update del i2pd' 2>/dev/null || true
  fi

  echo "=== [$init] Copying binaries to container ==="
  incus file push "${BIN_DIR}/${PROJECT_NAME}" "$container/usr/local/bin/"
  __iexec "$INCUS_OP_TIMEOUT" "$container" chmod +x "/usr/local/bin/${PROJECT_NAME}"
  if [ -f "${BIN_DIR}/${PROJECT_NAME}-cli" ]; then
    incus file push "${BIN_DIR}/${PROJECT_NAME}-cli" "$container/usr/local/bin/"
    __iexec "$INCUS_OP_TIMEOUT" "$container" chmod +x "/usr/local/bin/${PROJECT_NAME}-cli"
  fi
  incus file push "${BIN_DIR}/tor-owner.test" "$container/usr/local/bin/"
  __iexec "$INCUS_OP_TIMEOUT" "$container" chmod +x /usr/local/bin/tor-owner.test

  echo "=== [$init] Running tests in Incus ==="
  __iexec "$INCUS_RUN_TIMEOUT" "$container" /usr/local/bin/tor-owner.test -test.run '^TestTorProcessExitsWhenOwnerReceivesSIGKILL$' -test.timeout 90s
  __remote "$container" "$init" "$REMOTE_LIB" "$REMOTE_MAIN"

  echo "=== [$init] Restarting the container (boot persistence) ==="
  incus restart "$container"
  __wait_boot "$container" "$init"
  __remote "$container" "$init" "$REMOTE_LIB" "$REMOTE_AFTER"
  incus delete "$container" --force
}

# One container per init system, run one after the other (never in parallel)
__run_mode_list() {
  local init
  for init in $MODES; do
    __run_mode "$init"
  done
}
__run_mode_list

echo "Incus tests completed successfully ($MODES)"
