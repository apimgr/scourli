#!/usr/bin/env bash
set -eo pipefail

# =============================================================================
# Container Entrypoint Script - MINIMAL
# Only: set env and exec the binary
# Binary handles: directories, permissions, user/group, Tor, etc.
# =============================================================================

APP_NAME="scourli"
APP_BIN="/usr/local/bin/${APP_NAME}"

# Export environment defaults (binary reads these)
export TZ="${TZ:-America/New_York}"
export CONFIG_DIR="${CONFIG_DIR:-/config/${APP_NAME}}"
export DATA_DIR="${DATA_DIR:-/data/${APP_NAME}}"
export CACHE_DIR="${CACHE_DIR:-/data/${APP_NAME}/cache}"
export LOG_DIR="${LOG_DIR:-/data/log/${APP_NAME}}"
export BACKUP_DIR="${BACKUP_DIR:-/data/backups/${APP_NAME}}"

__log() { echo "[entrypoint] $(date '+%Y-%m-%dT%H:%M:%S%z') $*"; }

# Use the inherited hard descriptor ceiling for the server's long-lived connections.
APP_NOFILE_SOFT="$(ulimit -Sn)"
APP_NOFILE_HARD="$(ulimit -Hn)"
if [ "$APP_NOFILE_SOFT" != "$APP_NOFILE_HARD" ]; then
  if ! ulimit -Sn "$APP_NOFILE_HARD"; then
    __log "Unable to use the inherited hard file-descriptor limit"
  fi
fi

# =============================================================================
# Start main application
# =============================================================================
__log "Starting ${APP_NAME}..."

# Build flags from environment
APP_FLAGS=(--address "${LISTEN:-[::]}" --port "${PORT:-80}")
if [ "${DEBUG:-false}" = "true" ]; then
  APP_FLAGS+=(--debug)
fi

# Start binary (binary handles ALL setup: dirs, perms, user/group, Tor, etc.)
exec "$APP_BIN" "${APP_FLAGS[@]}" "$@"
