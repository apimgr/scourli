#!/usr/bin/env bash
# @@License : MIT
# Per AI.md PART 28: the basic integration suite is Docker-only.
set -eo pipefail

PROJECT_ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd -- "$PROJECT_ROOT"

# The systemd integration suite is available separately as tests/incus.sh.
if ! command -v docker &>/dev/null; then
  echo "ERROR: Docker is required for the integration test suite." >&2
  exit 69
fi

echo "Running remote database integration tests..."
./tests/database.sh

echo "Running Docker integration tests..."
exec ./tests/docker.sh
