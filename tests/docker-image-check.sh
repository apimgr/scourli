#!/usr/bin/env bash
# @@License : MIT
# Verify the required runtime tools and Tor health contract for a built image.
set -eo pipefail

PROJECT_ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd -- "$PROJECT_ROOT"

PROJECT_NAME=$(sed -n '/^project_name:[[:space:]]*/ { s/^project_name:[[:space:]]*//; p; q; }' IDEA.md | tr -d '[:space:]')
PROJECT_ORG=$(sed -n '/^project_org:[[:space:]]*/ { s/^project_org:[[:space:]]*//; p; q; }' IDEA.md | tr -d '[:space:]')
INTERNAL_NAME=$(sed -n '/^internal_name:[[:space:]]*/ { s/^internal_name:[[:space:]]*//; p; q; }' IDEA.md | tr -d '[:space:]')
: "${PROJECT_NAME:?project_name was not resolved from IDEA.md or the repository}"
: "${PROJECT_ORG:?project_org was not resolved from IDEA.md or the repository}"
: "${INTERNAL_NAME:?internal_name was not resolved from IDEA.md or the repository}"
IMAGE=${1:-}
if [ -z "$IMAGE" ]; then
  echo "Usage: $0 IMAGE" >&2
  exit 64
fi

__random_suffix() {
  printf '%08x' "$(((RANDOM << 15) | RANDOM))"
}

command_check="${PROJECT_NAME}-$(__random_suffix)"
app_container="${PROJECT_NAME}-$(__random_suffix)"
TMP_ROOT="${TMPDIR:-$HOME/.local/tmp}"
PROJECT_TMP_DIR="$TMP_ROOT/$PROJECT_ORG/$INTERNAL_NAME"
mkdir -p "$PROJECT_TMP_DIR/runs"
runtime_dir=$(mktemp -d "$PROJECT_TMP_DIR/runs/$INTERNAL_NAME-XXXXXX")
chmod 700 "$runtime_dir"
mkdir -p "$runtime_dir/config" "$runtime_dir/data" "$runtime_dir/database"
chmod 700 "$runtime_dir/config" "$runtime_dir/data"
# Keep the mounted database root traversable; the service owns /data/db/sqlite.
chmod 755 "$runtime_dir/database"
cat >"$runtime_dir/config/server.yml" <<'EOF'
security:
  allowlist:
    - cidr: 127.0.0.1
      description: Local Docker image health probe
EOF
__cleanup() {
  local status=$?
  local cleanup_container
  trap - EXIT INT TERM
  docker stop "$app_container" >/dev/null 2>&1 || true
  docker rm "$app_container" >/dev/null 2>&1 || true
  case "$runtime_dir" in
    "$PROJECT_TMP_DIR/runs/$INTERNAL_NAME-"*)
      cleanup_container="$PROJECT_NAME-$(__random_suffix)"
      if timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
        --name "$cleanup_container" --user 0:0 --memory="${DOCKER_MEM:-4g}" \
        --cpus="${DOCKER_CPUS:-2}" --cpu-shares="${DOCKER_CPU_SHARES:-256}" --network none \
        --volume "$runtime_dir:/cleanup" --entrypoint chown "$IMAGE" \
        -R "$(id -u):$(id -g)" /cleanup; then
        rm -r -- "$runtime_dir" || status=1
      else
        echo "FAILED: could not restore ownership of image-check directory: $runtime_dir" >&2
        status=1
      fi
      ;;
    *)
      echo "Refusing to remove unexpected image-check directory: $runtime_dir" >&2
      status=1
      ;;
  esac
  exit "$status"
}
trap __cleanup EXIT INT TERM

__print_app_logs() {
  docker logs --tail 80 "$app_container" 2>&1 |
    sed -E 's/(Admin token \(shown once\): ).*/\1xxxxx/; s/(Operator Token: ).*/\1xxxxx/; s/(token: ).*(shown once)/\1xxxxx (shown once)/' >&2 || true
}

timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
  --name "$command_check" --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" --entrypoint sh "$IMAGE" -c \
  "for c in bash curl tor i2pd tini; do command -v \"\$c\" || exit 1; done"

bootstrap_wait=180
bootstrap_started=$SECONDS
docker run --detach --name "$app_container" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" --ulimit nofile=500000:500000 \
  --publish 127.0.0.1::80 \
  -v "$runtime_dir/config:/config/scourli" \
  -v "$runtime_dir/data:/data/scourli" \
  -v "$runtime_dir/database:/data/db" \
  "$IMAGE" >/dev/null
health_port=$(docker port "$app_container" 80/tcp | sed -n 's/.*://p')
if [ -z "$health_port" ]; then
  echo "FAILED: $IMAGE did not publish its health port" >&2
  exit 1
fi
health_url=''
health_poll_interval=30
health_response_file="$runtime_dir/health-response.json"
health_headers_file="$runtime_dir/health-response.headers"
health_status_file="$runtime_dir/health-response.status"
container_health_response_file="/tmp/$app_container-health-response.json"
container_health_headers_file="/tmp/$app_container-health-response.headers"
health_http_status=''
health_retry_after=0

__fetch_health() {
  local remaining_wait="$1"
  local request_timeout=$((remaining_wait - 1))
  if [ "$request_timeout" -gt 10 ]; then
    request_timeout=10
  fi
  [ "$request_timeout" -gt 0 ] || return 1
  : >"$health_response_file"
  : >"$health_headers_file"
  : >"$health_status_file"
  timeout -k 5 "$((request_timeout + 5))" docker exec "$app_container" \
    curl -q --noproxy '*' -LSs --max-time "$request_timeout" \
    -D "$container_health_headers_file" -H 'Accept: application/json' \
    -o "$container_health_response_file" -w '%{http_code}' "$health_url" \
    >"$health_status_file" 2>/dev/null || true
  docker cp "$app_container:$container_health_response_file" "$health_response_file" >/dev/null 2>&1 || true
  docker cp "$app_container:$container_health_headers_file" "$health_headers_file" >/dev/null 2>&1 || true
  health_http_status=$(<"$health_status_file")
  health_retry_after=$(awk 'tolower($1) == "retry-after:" && $2 ~ /^[0-9]+$/ { gsub("\r", "", $2); value = $2 } END { print value + 0 }' "$health_headers_file")
}

__schedule_next_health_poll() {
  local poll_started="$1"
  next_health_poll=$((poll_started + health_poll_interval))
}

__sleep_for_health_retry() {
  local deadline=$((bootstrap_started + bootstrap_wait))
  local remaining_wait=$((deadline - SECONDS))
  local sleep_duration=$((next_health_poll - SECONDS))
  if [ "$health_retry_after" -gt "$sleep_duration" ]; then
    sleep_duration=$health_retry_after
  fi
  [ "$remaining_wait" -gt 0 ] || return 1
  [ "$sleep_duration" -gt 0 ] || return 0
  if [ "$sleep_duration" -ge "$remaining_wait" ]; then
    sleep_duration=$((remaining_wait - 1))
  fi
  [ "$sleep_duration" -gt 0 ] || return 0
  sleep "$sleep_duration"
}

server_started=false
for _ in $(seq 1 "$bootstrap_wait"); do
  if ! docker inspect --format '{{.State.Running}}' "$app_container" 2>/dev/null | grep -q -- true; then
    docker logs "$app_container" 2>&1 | sed -E 's/(Admin token \(shown once\): ).*/\1xxxxx/; s/(Operator Token: ).*/\1xxxxx/; s/(token: ).*(shown once)/\1xxxxx (shown once)/' >&2 || true
    echo "FAILED: $IMAGE exited before /api/{api_version}/server/healthz became available" >&2
    exit 1
  fi
  if docker logs --tail 10 "$app_container" 2>/dev/null | grep -q -- '^started on '; then
    server_started=true
    break
  fi
  sleep 1
done

if [ "$server_started" != true ]; then
  echo "FAILED: $IMAGE did not finish server startup within ${bootstrap_wait}s" >&2
  exit 1
fi

api_version=''
discovery_response=''
discovery_status=''
for _ in $(seq 1 "$bootstrap_wait"); do
  if ! docker inspect --format '{{.State.Running}}' "$app_container" 2>/dev/null | grep -q -- true; then
    __print_app_logs
    echo "FAILED: $IMAGE exited before server API autodiscovery became available" >&2
    exit 1
  fi
  discovery_response=$(docker exec "$app_container" curl -q --noproxy '*' -LSs --max-time 2 \
    -H 'Accept: application/json' -w '\n%{http_code}' 'http://127.0.0.1:80/api/autodiscover' 2>&1 || true)
  discovery_status=${discovery_response##*$'\n'}
  discovery_body=${discovery_response%$'\n'*}
  api_version=$(printf '%s' "$discovery_body" | jq -er \
    '.data.api.current_version | select(type == "string" and test("^[a-z0-9]+$"))' 2>/dev/null || true)
  [ -n "$api_version" ] && break
  sleep 1
done
if [ -z "$api_version" ]; then
  __print_app_logs
  echo "FAILED: $IMAGE did not publish its API version through /api/autodiscover" >&2
  printf 'Last autodiscover HTTP status: %s\n' "${discovery_status:-unavailable}" >&2
  if printf '%s' "${discovery_body:-}" | jq -e . >/dev/null 2>&1; then
    printf '%s' "$discovery_body" | jq -c . >&2
  elif [ -n "${discovery_body:-}" ]; then
    printf '%s\n' "${discovery_body:0:500}" >&2
  fi
  exit 1
fi
health_url="http://127.0.0.1:80/api/$api_version/server/healthz"

server_limits=$(docker exec "$app_container" sh -c '
for process in /proc/[0-9]*; do
  [ -r "$process/comm" ] || continue
  IFS= read -r process_name <"$process/comm"
  [ "$process_name" = scourli ] || continue
  sed -n "s/^Max open files[[:space:]]*//p" "$process/limits"
  exit 0
done
exit 1
' 2>/dev/null) || server_limits=''
if [ -z "$server_limits" ]; then
  echo "FAILED: could not inspect the server process file-descriptor limits" >&2
  exit 1
fi
read -r nofile_soft nofile_hard _ <<<"$server_limits"
if [ -z "$nofile_soft" ] || [ "$nofile_soft" != "$nofile_hard" ]; then
  echo "FAILED: server soft file-descriptor limit $nofile_soft does not use its hard limit $nofile_hard" >&2
  exit 1
fi
if [ "$nofile_soft" != unlimited ] && [ "$nofile_soft" -lt 500000 ]; then
  echo "FAILED: server file-descriptor limit $nofile_soft is below the 500,000-connection requirement" >&2
  exit 1
fi

status=''
server_status=''
next_health_poll=$SECONDS
while true; do
  remaining_wait=$((bootstrap_started + bootstrap_wait - SECONDS))
  [ "$remaining_wait" -gt 1 ] || break
  poll_started=$SECONDS
  __fetch_health "$remaining_wait" || true
  health=$(<"$health_response_file")
  __schedule_next_health_poll "$poll_started"
  compact_health=$(printf '%s' "$health" | tr -d '[:space:]')
  status=$(printf '%s' "$compact_health" | sed -n 's/.*"features":{.*"tor":{[^}]*"status":"\([^"]*\)".*/\1/p')
  server_status=$(printf '%s' "$health" | jq -r '.status // empty' 2>/dev/null || true)
  core_ready=$(jq -e '.checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok"' "$health_response_file" >/dev/null 2>&1 && printf true || printf false)
  case "$server_status" in
    healthy | degraded | restart_required | unhealthy | maintenance | shutting_down)
      case "$status" in
        healthy | starting | unavailable)
          if [ "$status" != healthy ] || [ "$core_ready" = true ]; then
            break
          fi
          ;;
      esac
      ;;
  esac
  if ! __sleep_for_health_retry; then
    break
  fi
done

case "$server_status" in
  healthy | degraded | restart_required | unhealthy | maintenance | shutting_down) ;;
  *)
    echo "FAILED: $IMAGE did not return a usable server health status within ${bootstrap_wait}s (HTTP ${health_http_status:-unavailable}, status: ${server_status:-missing})" >&2
    exit 1
    ;;
esac

case "$status" in
  healthy | starting | unavailable) ;;
  *)
    echo "FAILED: $IMAGE did not serve a valid Tor status at /api/{api_version}/server/healthz within ${bootstrap_wait}s" >&2
    exit 1
    ;;
esac

if [ "$status" != healthy ]; then
  while true; do
    if ! __sleep_for_health_retry; then
      break
    fi
    remaining_wait=$((bootstrap_started + bootstrap_wait - SECONDS))
    [ "$remaining_wait" -gt 1 ] || break
    poll_started=$SECONDS
    __fetch_health "$remaining_wait" || true
    health=$(<"$health_response_file")
    __schedule_next_health_poll "$poll_started"
    compact_health=$(printf '%s' "$health" | tr -d '[:space:]')
    status=$(printf '%s' "$compact_health" | sed -n 's/.*"features":{.*"tor":{[^}]*"status":"\([^"]*\)".*/\1/p')
    server_status=$(printf '%s' "$health" | jq -r '.status // empty' 2>/dev/null || true)
    case "$server_status" in
      healthy | degraded | restart_required | unhealthy | maintenance | shutting_down) ;;
      *)
        echo "FAILED: $IMAGE reported invalid server health status '${server_status:-missing}'" >&2
        exit 1
        ;;
    esac
    case "$status" in
      healthy) break ;;
      starting | unavailable) ;;
      *)
        echo "FAILED: $IMAGE reported invalid Tor status '${status:-missing}'" >&2
        exit 1
        ;;
    esac
  done
fi

if [ "$status" = healthy ]; then
  if ! jq -e '
    .checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and
    .features.tor.enabled == true and .features.tor.status == "healthy"
  ' "$health_response_file" >/dev/null; then
    echo "FAILED: $IMAGE has a core health failure while Tor is healthy (overall status: ${server_status:-missing})" >&2
    jq '{status, degraded_reasons, checks, features}' "$health_response_file" >&2 || true
    __print_app_logs
    exit 1
  fi
  echo "✓ $IMAGE Tor hidden service is healthy"
else
  if curl -q -LSsf --connect-timeout 5 --max-time 10 https://github.com/ -o /dev/null; then
    echo "FAILED: $IMAGE Tor did not become healthy within ${bootstrap_wait}s despite outbound network access (status: $status)" >&2
    exit 1
  fi
  if [ "${REQUIRE_OVERLAY:-0}" = 1 ]; then
    echo "FAILED: $IMAGE Tor did not become healthy within ${bootstrap_wait}s (status: $status)" >&2
    exit 1
  fi
  echo "SKIP: no outbound network; $IMAGE Tor status is $status" >&2
fi
