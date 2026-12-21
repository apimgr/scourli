#!/usr/bin/env bash
# Generate API snapshots in a disposable copy and compare them with source.
set -eo pipefail

PROJECT_ROOT=${PROJECT_ROOT:-$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)}
PROJECT_NAME=$(sed -n '/^project_name:[[:space:]]*/ { s/^project_name:[[:space:]]*//; p; q; }' "$PROJECT_ROOT/IDEA.md" | tr -d '[:space:]')
PROJECT_ORG=$(sed -n '/^project_org:[[:space:]]*/ { s/^project_org:[[:space:]]*//; p; q; }' "$PROJECT_ROOT/IDEA.md" | tr -d '[:space:]')
INTERNAL_NAME=$(sed -n '/^internal_name:[[:space:]]*/ { s/^internal_name:[[:space:]]*//; p; q; }' "$PROJECT_ROOT/IDEA.md" | tr -d '[:space:]')
: "${PROJECT_NAME:?project_name was not resolved from IDEA.md}"
: "${PROJECT_ORG:?project_org was not resolved from IDEA.md}"
: "${INTERNAL_NAME:?internal_name was not resolved from IDEA.md}"
PROJECT_TMP_DIR=${PROJECT_TMP_DIR:-${TMPDIR:-$HOME/.local/tmp}/${PROJECT_ORG}/${INTERNAL_NAME}}
if [ "$#" -gt 1 ] || { [ "$#" -eq 1 ] && [ "$1" != --update ]; }; then
  printf 'Usage: %s [--update]\n' "$0" >&2
  exit 64
fi
update=${1:-}
RUNS_DIR="$PROJECT_TMP_DIR/runs"
mkdir -p "$RUNS_DIR"
candidate=$(mktemp -d "$RUNS_DIR/${PROJECT_NAME}-generated-XXXXXX")

cleanup() {
  local status=$?
  trap - EXIT INT TERM
  case "$candidate" in
    "$RUNS_DIR"/"$PROJECT_NAME"-generated-*) rm -r -- "$candidate" || status=1 ;;
    *) printf 'Refusing to remove unexpected candidate directory: %s\n' "$candidate" >&2; status=1 ;;
  esac
  exit "$status"
}
trap cleanup EXIT INT TERM

cp -- "$PROJECT_ROOT/go.mod" "$candidate/go.mod"
cp -- "$PROJECT_ROOT/go.sum" "$candidate/go.sum"
cp -R -- "$PROJECT_ROOT/src" "$candidate/src"
cp -R -- "$PROJECT_ROOT/tests" "$candidate/tests"

(
  cd "$candidate"
  go mod tidy
  go mod download
  go run ./src/apigen
  go generate ./src/swagger/...
)

if [ "$update" = --update ]; then
  cp -- "$candidate/go.mod" "$PROJECT_ROOT/go.mod"
  cp -- "$candidate/go.sum" "$PROJECT_ROOT/go.sum"
  cp -- "$candidate/src/graphql/schema_generated.go" "$PROJECT_ROOT/src/graphql/schema_generated.go"
  cp -- "$candidate/src/graphql/schema.graphql" "$PROJECT_ROOT/src/graphql/schema.graphql"
  cp -- "$candidate/src/swagger/openapi.json" "$PROJECT_ROOT/src/swagger/openapi.json"
else
  diff -u "$PROJECT_ROOT/go.mod" "$candidate/go.mod"
  diff -u "$PROJECT_ROOT/go.sum" "$candidate/go.sum"
  diff -u "$PROJECT_ROOT/src/graphql/schema_generated.go" "$candidate/src/graphql/schema_generated.go"
  diff -u "$PROJECT_ROOT/src/graphql/schema.graphql" "$candidate/src/graphql/schema.graphql"
  diff -u "$PROJECT_ROOT/src/swagger/openapi.json" "$candidate/src/swagger/openapi.json"
fi
