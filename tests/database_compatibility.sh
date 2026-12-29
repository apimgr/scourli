#!/bin/sh
set -eu

PROJECT_ROOT=$(CDPATH='' cd "$(dirname -- "$0")/.." && pwd)
cd -- "$PROJECT_ROOT"

if ! command -v docker >/dev/null 2>&1; then
  echo 'ERROR: Docker is required for database compatibility checks.' >&2
  exit 69
fi

__read_idea_value() {
  [ -r IDEA.md ] || return 0
  sed -n "/^$1:[[:space:]]*/ { s/^$1:[[:space:]]*//; p; q; }" IDEA.md | tr -d '[:space:]'
}

PROJECT_NAME=$(__read_idea_value project_name)
PROJECT_ORG=$(__read_idea_value project_org)
INTERNAL_NAME=$(__read_idea_value internal_name)
if [ -z "$PROJECT_NAME" ] || [ -z "$PROJECT_ORG" ] || [ -z "$INTERNAL_NAME" ]; then
  echo 'ERROR: project_name, project_org, and internal_name are required in IDEA.md.' >&2
  exit 1
fi

TMP_ROOT=${TMPDIR:-$HOME/.local/tmp}
PROJECT_TMP_DIR="$TMP_ROOT/$PROJECT_ORG/$INTERNAL_NAME"
RUNS_DIR="$PROJECT_TMP_DIR/runs"
mkdir -p "$RUNS_DIR" "$PROJECT_TMP_DIR/go/mod" "$PROJECT_TMP_DIR/go/build"
RUN_DIR=$(mktemp -d "$RUNS_DIR/$INTERNAL_NAME-XXXXXX")
chmod 700 "$RUN_DIR"
RUN_ID=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
RUN_NAME="$PROJECT_NAME-$RUN_ID"
NETWORK="$RUN_NAME"
CONTAINERS=

__cleanup() {
  for container in $CONTAINERS; do
    if docker inspect "$container" >/dev/null 2>&1; then
      docker rm --force -- "$container" >/dev/null
    fi
  done
  if docker network inspect "$NETWORK" >/dev/null 2>&1; then
    docker network rm "$NETWORK" >/dev/null
  fi
  if [ -d "$RUN_DIR" ]; then
    CLEANUP_CONTAINER="$RUN_NAME-cleanup"
    docker run --rm --no-healthcheck --name "$CLEANUP_CONTAINER" --user 0:0 --network none \
      -v "$RUN_DIR:/cleanup" --entrypoint /bin/sh casjaysdev/go:latest \
      -c 'find /cleanup -mindepth 1 -maxdepth 1 -exec rm -r -- {} +'
    rmdir "$RUN_DIR"
  fi
}
trap __cleanup 0
trap 'exit 130' INT
trap 'exit 143' TERM

docker network create "$NETWORK" >/dev/null

__start_container() {
  START_NAME=$1
  START_ALIAS=$2
  START_IMAGE=$3
  shift 3
  CONTAINERS="$CONTAINERS $START_NAME"
  docker run --detach --rm --name "$START_NAME" --network "$NETWORK" --network-alias "$START_ALIAS" "$@" "$START_IMAGE" >/dev/null
}

__container_ip() {
  docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1"
}

__wait_for_db() {
  WAIT_KIND=$1
  WAIT_NAME=$2
  WAIT_ATTEMPT=0
  while [ "$WAIT_ATTEMPT" -lt 240 ]; do
    case "$WAIT_KIND" in
      postgres)
        if docker exec "$WAIT_NAME" pg_isready -U postgres -d postgres >/dev/null 2>&1; then return 0; fi
        ;;
      mysql)
        WAIT_ADMIN=mysqladmin
        if docker exec "$WAIT_NAME" "$WAIT_ADMIN" ping -h 127.0.0.1 -u root --silent >/dev/null 2>&1; then return 0; fi
        ;;
      mariadb)
        WAIT_ADMIN=mariadb-admin
        if docker exec "$WAIT_NAME" "$WAIT_ADMIN" ping -h 127.0.0.1 -u root --silent >/dev/null 2>&1; then return 0; fi
        ;;
      mssql)
        WAIT_SQLCMD=/opt/mssql-tools18/bin/sqlcmd
        if ! docker exec "$WAIT_NAME" test -x "$WAIT_SQLCMD" >/dev/null 2>&1; then
          WAIT_SQLCMD=/opt/mssql-tools/bin/sqlcmd
        fi
        if docker exec "$WAIT_NAME" "$WAIT_SQLCMD" -S localhost -U sa -P "$MSSQL_PASSWORD" -C -Q 'SELECT 1' >/dev/null 2>&1; then return 0; fi
        ;;
      *)
        return 2
        ;;
    esac
    WAIT_ATTEMPT=$((WAIT_ATTEMPT + 1))
    sleep 1
  done
  printf 'ERROR: %s did not become ready.\n' "$WAIT_KIND" >&2
  docker logs --tail 40 "$WAIT_NAME" >&2 || true
  return 1
}

__run_check() {
  CHECK_LABEL=$1
  CHECK_DRIVER=$2
  CHECK_DSN=$3
  CHECK_CONTAINER="$RUN_NAME-go-$CHECK_LABEL"
  printf 'Checking %s database date/time compatibility...\n' "$CHECK_LABEL"
  docker run --rm --no-healthcheck --name "$CHECK_CONTAINER" --network "$NETWORK" \
    --user "$(id -u):$(id -g)" \
    -v "$PROJECT_ROOT:/app" \
    -v "$PROJECT_TMP_DIR/go/mod:/usr/local/share/go/pkg/mod" \
    -v "$PROJECT_TMP_DIR/go/build:/usr/local/share/go/cache" \
    -v "$RUN_DIR:/database-compatibility" \
    -w /app \
    -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
    -e GOMODCACHE=/usr/local/share/go/pkg/mod \
    -e GOCACHE=/usr/local/share/go/cache \
    -e TMPDIR=/database-compatibility \
    -e "SCOURLI_DATABASE_COMPAT_DRIVER=$CHECK_DRIVER" \
    -e "SCOURLI_DATABASE_COMPAT_DSN=$CHECK_DSN" \
    --entrypoint /bin/sh casjaysdev/go:latest \
    -c 'go test -tags dbcompat -count=1 -run "^TestDatabaseCompatibility$" ./src/database'
}

__start_container "$RUN_NAME-libsql" libsql ghcr.io/tursodatabase/libsql-server:latest
probe_name="$RUN_NAME-libsql-probe"
CONTAINERS="$CONTAINERS $probe_name"
probe_status=$(docker run --rm --name "$probe_name" --network "$NETWORK" curlimages/curl:8.12.1 \
  -q -LSs --retry 120 --retry-connrefused --retry-delay 1 --max-time 2 \
  --output /dev/null -w '%{http_code}' http://libsql:8080/)
case "$probe_status" in
  [1-5][0-9][0-9]) ;;
  *)
    printf 'ERROR: libSQL returned an invalid readiness status %s.\n' "$probe_status" >&2
    exit 1
    ;;
esac
libsql_ip=$(__container_ip "$RUN_NAME-libsql")
__run_check libsql libsql "http://$libsql_ip:8080"

__start_container "$RUN_NAME-postgres" postgres postgres:17-alpine \
  -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_USER=postgres -e POSTGRES_DB=postgres
__wait_for_db postgres "$RUN_NAME-postgres"
postgres_ip=$(__container_ip "$RUN_NAME-postgres")
__run_check postgres pgx "postgres://postgres@$postgres_ip:5432/postgres?sslmode=disable"

__start_container "$RUN_NAME-mysql" mysql mysql:8.4 \
  -e MYSQL_ALLOW_EMPTY_PASSWORD=yes -e MYSQL_ROOT_HOST=% -e MYSQL_DATABASE=database_compat
__wait_for_db mysql "$RUN_NAME-mysql"
mysql_ip=$(__container_ip "$RUN_NAME-mysql")
__run_check mysql mysql "mysql://root@$mysql_ip:3306/database_compat?parseTime=true"

__start_container "$RUN_NAME-mariadb" mariadb mariadb:11 \
  -e MARIADB_ALLOW_EMPTY_ROOT_PASSWORD=1 -e MARIADB_ROOT_HOST=% -e MARIADB_DATABASE=database_compat
__wait_for_db mariadb "$RUN_NAME-mariadb"
mariadb_ip=$(__container_ip "$RUN_NAME-mariadb")
__run_check mariadb mysql "mariadb://root@$mariadb_ip:3306/database_compat?parseTime=true"

MSSQL_PASSWORD="Aa1!$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
__start_container "$RUN_NAME-mssql" mssql mcr.microsoft.com/mssql/server:2022-latest \
  --memory="${MSSQL_MEM:-4g}" -e ACCEPT_EULA=Y -e MSSQL_PID=Developer -e "MSSQL_SA_PASSWORD=$MSSQL_PASSWORD"
__wait_for_db mssql "$RUN_NAME-mssql"
mssql_ip=$(__container_ip "$RUN_NAME-mssql")
mssql_sqlcmd=/opt/mssql-tools18/bin/sqlcmd
if ! docker exec "$RUN_NAME-mssql" test -x "$mssql_sqlcmd" >/dev/null 2>&1; then
  mssql_sqlcmd=/opt/mssql-tools/bin/sqlcmd
fi
docker exec "$RUN_NAME-mssql" "$mssql_sqlcmd" -S localhost -U sa -P "$MSSQL_PASSWORD" -C \
  -Q "IF DB_ID(N'database_compat') IS NULL CREATE DATABASE [database_compat];" >/dev/null
__run_check mssql sqlserver "sqlserver://sa:$MSSQL_PASSWORD@$mssql_ip:1433?database=database_compat&encrypt=disable"

__run_check sqlite sqlite ''
printf 'All database compatibility checks passed.\n'
