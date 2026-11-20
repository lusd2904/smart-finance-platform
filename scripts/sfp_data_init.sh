#!/usr/bin/env bash
# Create SFP bind-mount directories under SFP_DATA_ROOT (default /workspace/sfp-data).
# Layout: mysql/ (→ /var/lib/mysql), redis/ (→ /data). InfluxDB has been retired.
set -euo pipefail

ROOT="${SFP_DATA_ROOT:-/workspace/sfp-data}"
mkdir -p "$ROOT/redis" "$ROOT/mysql"
echo "==> data dirs ready under $ROOT (mysql/ and redis/)"

# MySQL official image runs as uid 999; empty dir must be writable on first init.
if [ -d "$ROOT/mysql" ]; then
  chmod 1777 "$ROOT/mysql" 2>/dev/null || true
fi

ls -la "$ROOT" 2>/dev/null || true
