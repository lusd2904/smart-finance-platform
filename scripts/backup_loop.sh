#!/usr/bin/env bash
# 立刻备份一次，然后每 86400 秒再备份，直到进程被停。
# 由 compose 服务 sfp-backup 调用；也可本机: bash scripts/backup_loop.sh
set -euo pipefail
SCRIPT_DIR="$(CDPATH='' cd -- "$(dirname "$0")" && pwd)"
INTERVAL_SECONDS="${BACKUP_INTERVAL_SECONDS:-86400}"

while true; do
  rc=0
  bash "$SCRIPT_DIR/backup_data.sh" || rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "backup failed ($rc)" >&2
  fi
  sleep "$INTERVAL_SECONDS"
done
