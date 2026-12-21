#!/usr/bin/env bash
set -euo pipefail

PROJECT_ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd -- "$PROJECT_ROOT"

if ! command -v docker >/dev/null 2>&1; then
  echo 'ERROR: Docker is required for remote database integration tests.' >&2
  exit 69
fi

__read_idea_value() {
  [ -r IDEA.md ] || return 0
  sed -n "/^$1:[[:space:]]*/ { s/^$1:[[:space:]]*//; p; q; }" IDEA.md | tr -d '[:space:]'
}

PROJECT_NAME=$(__read_idea_value project_name)
PROJECT_ORG=$(__read_idea_value project_org)
INTERNAL_NAME=$(__read_idea_value internal_name)
: "${PROJECT_NAME:=${PWD##*/}}"
: "${PROJECT_ORG:=$(basename "$(dirname "$PWD")")}"
: "${INTERNAL_NAME:=$PROJECT_NAME}"

__random_suffix() {
  od -An -N4 -tx1 /dev/urandom | tr -d ' \n'
}

TMP_BASE="${TMPDIR:-$HOME/.local/tmp}"
PROJECT_TMP_DIR="$TMP_BASE/$PROJECT_ORG/$INTERNAL_NAME"
RUNS_DIR="$PROJECT_TMP_DIR/runs"
mkdir -p "$RUNS_DIR" "$PROJECT_TMP_DIR/go/mod" "$PROJECT_TMP_DIR/go/build"
chmod 700 "$RUNS_DIR"
TEST_TMP=$(mktemp -d "$RUNS_DIR/${INTERNAL_NAME}-database-XXXXXX")
chmod 700 "$TEST_TMP"

RUN_NAME="${PROJECT_NAME}-$(__random_suffix)"
NETWORK="$RUN_NAME"
CONTAINERS=()
NETWORK_CREATED=0
TEST_DB_PASSWORD="Aa9_$(__random_suffix)Zx"

__cleanup() {
  local status=$?
  trap - EXIT INT TERM
  for container in "${CONTAINERS[@]}"; do
    if docker container inspect "$container" >/dev/null 2>&1; then
      docker rm --force "$container" >/dev/null 2>&1 || status=1
    fi
  done
  if [ "$NETWORK_CREATED" -eq 1 ]; then
    if docker network inspect "$NETWORK" >/dev/null 2>&1; then
      docker network rm "$NETWORK" >/dev/null 2>&1 || status=1
    fi
  fi
  case "$TEST_TMP" in
    "$RUNS_DIR/${INTERNAL_NAME}-database-"*)
      if ! rm -r -- "$TEST_TMP"; then
        printf 'ERROR: failed to remove database test directory %s\n' "$TEST_TMP" >&2
        status=1
      fi
      ;;
    *)
      printf 'ERROR: refusing to remove unexpected database test directory %s\n' "$TEST_TMP" >&2
      status=1
      ;;
  esac
  exit "$status"
}
trap __cleanup EXIT INT TERM

if ! docker network create --internal "$NETWORK" >/dev/null; then
  echo "ERROR: could not create isolated database test network $NETWORK" >&2
  exit 1
fi
NETWORK_CREATED=1

__container_ip() {
  docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1"
}

__wait_for_service() {
  local kind="$1" container="$2" ready=0
  for _ in $(seq 1 120); do
    case "$kind" in
      postgres)
        if docker exec "$container" pg_isready -U scourli_test -d scourli_test >/dev/null 2>&1; then ready=1; fi
        ;;
      mysql)
        if docker exec "$container" mysqladmin ping -h 127.0.0.1 -u root -p"$TEST_DB_PASSWORD" --silent >/dev/null 2>&1; then ready=1; fi
        ;;
      mssql)
        local sqlcmd=/opt/mssql-tools18/bin/sqlcmd
        if ! docker exec "$container" test -x "$sqlcmd" >/dev/null 2>&1; then
          sqlcmd=/opt/mssql-tools/bin/sqlcmd
        fi
        if docker exec "$container" "$sqlcmd" -S localhost -U sa -P "$TEST_DB_PASSWORD" -C -Q 'SELECT 1' >/dev/null 2>&1; then ready=1; fi
        ;;
      *)
        printf 'ERROR: unsupported database service %s\n' "$kind" >&2
        return 1
        ;;
    esac
    [ "$ready" -eq 1 ] && break
    sleep 1
  done
  if [ "$ready" -ne 1 ]; then
    docker logs "$container" >&2 2>/dev/null || true
    printf 'ERROR: %s did not become ready within 120 seconds\n' "$kind" >&2
    return 1
  fi
}

__run_integration_test() {
  local driver="$1" dsn="$2" test_container
  test_container="${PROJECT_NAME}-$(__random_suffix)"
  CONTAINERS+=("$test_container")
  timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
    --name "$test_container" \
    --network "$NETWORK" \
    --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
    --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
    -v "$PWD:/app" \
    -v "$PROJECT_TMP_DIR/go/mod:/usr/local/share/go/pkg/mod" \
    -v "$PROJECT_TMP_DIR/go/build:/usr/local/share/go/cache" \
    -v "$TEST_TMP:/database-tests" \
    -w /app \
    -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e GOPROXY=off \
    -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache \
    -e TMPDIR=/database-tests \
    -e "SCOURLI_DB_INTEGRATION_DRIVER=$driver" \
    -e "SCOURLI_DB_INTEGRATION_DSN=$dsn" \
    casjaysdev/go:latest \
    go test -tags integration -count=1 -v -run '^TestRemoteDatabaseIntegration$' ./src/database
}

echo '=== libSQL remote database integration ==='
libsql_container="$RUN_NAME-libsql"
CONTAINERS+=("$libsql_container")
docker run --detach --rm --name "$libsql_container" --network "$NETWORK" --network-alias libsql \
  --memory="${LIBSQL_MEM:-2g}" --cpus="${DATABASE_CPUS:-2}" \
  ghcr.io/tursodatabase/libsql-server:latest >/dev/null
libsql_ip=$(__container_ip "$libsql_container")
probe_container="${PROJECT_NAME}-$(__random_suffix)"
CONTAINERS+=("$probe_container")
probe_http_status=$(docker run --rm --name "$probe_container" --network "$NETWORK" \
  curlimages/curl:8.12.1 -q -LSs --retry 120 --retry-connrefused --retry-delay 1 --max-time 2 \
  --output /dev/null -w '%{http_code}' "http://$libsql_ip:8080/")
case "$probe_http_status" in
  [1-5][0-9][0-9]) ;;
  *)
    printf 'ERROR: libSQL readiness probe returned invalid HTTP status %s\n' "$probe_http_status" >&2
    exit 1
    ;;
esac
__run_integration_test libsql "http://$libsql_ip:8080"

echo '=== PostgreSQL remote database integration ==='
postgres_container="$RUN_NAME-postgres"
CONTAINERS+=("$postgres_container")
docker run --detach --rm --name "$postgres_container" --network "$NETWORK" --network-alias postgres \
  --memory="${DATABASE_MEM:-2g}" --cpus="${DATABASE_CPUS:-2}" \
  -e POSTGRES_USER=scourli_test -e POSTGRES_PASSWORD="$TEST_DB_PASSWORD" -e POSTGRES_DB=scourli_test \
  postgres:17-alpine >/dev/null
__wait_for_service postgres "$postgres_container"
postgres_ip=$(__container_ip "$postgres_container")
postgres_scheme='postgres'
postgres_protocol="${postgres_scheme}://"
postgres_user='scourli_test'
postgres_credentials="${postgres_user}:${TEST_DB_PASSWORD}"
postgres_authority="${postgres_credentials}@${postgres_ip}:5432"
__run_integration_test postgres "${postgres_protocol}${postgres_authority}/scourli_test?sslmode=disable"

echo '=== MySQL remote database integration ==='
mysql_container="$RUN_NAME-mysql"
CONTAINERS+=("$mysql_container")
docker run --detach --rm --name "$mysql_container" --network "$NETWORK" --network-alias mysql \
  --memory="${DATABASE_MEM:-2g}" --cpus="${DATABASE_CPUS:-2}" \
  -e MYSQL_ROOT_PASSWORD="$TEST_DB_PASSWORD" -e MYSQL_DATABASE=scourli_test \
  -e MYSQL_USER=scourli_test -e MYSQL_PASSWORD="$TEST_DB_PASSWORD" \
  mysql:8.4 >/dev/null
__wait_for_service mysql "$mysql_container"
mysql_ip=$(__container_ip "$mysql_container")
__run_integration_test mysql "mysql://scourli_test:$TEST_DB_PASSWORD@$mysql_ip:3306/scourli_test?ssl=false"

echo '=== SQL Server remote database integration ==='
mssql_container="$RUN_NAME-mssql"
CONTAINERS+=("$mssql_container")
docker run --detach --rm --name "$mssql_container" --network "$NETWORK" --network-alias mssql \
  --memory="${MSSQL_MEM:-4g}" --cpus="${DATABASE_CPUS:-2}" \
  -e ACCEPT_EULA=Y -e MSSQL_PID=Developer -e MSSQL_SA_PASSWORD="$TEST_DB_PASSWORD" \
  mcr.microsoft.com/mssql/server:2022-latest >/dev/null
__wait_for_service mssql "$mssql_container"
sqlcmd=/opt/mssql-tools18/bin/sqlcmd
if ! docker exec "$mssql_container" test -x "$sqlcmd" >/dev/null 2>&1; then
  sqlcmd=/opt/mssql-tools/bin/sqlcmd
fi
docker exec "$mssql_container" "$sqlcmd" -S localhost -U sa -P "$TEST_DB_PASSWORD" -C \
  -Q "IF DB_ID(N'scourli_test') IS NULL CREATE DATABASE [scourli_test];" >/dev/null
mssql_ip=$(__container_ip "$mssql_container")
__run_integration_test mssql "sqlserver://sa:$TEST_DB_PASSWORD@$mssql_ip:1433?database=scourli_test&encrypt=disable"

echo 'All remote database integration tests passed.'
