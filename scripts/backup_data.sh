#!/usr/bin/env bash
# MySQL 逻辑备份到本地目录（默认仓库 backups/，可用 BACKUP_DIR 覆盖）。
# InfluxDB 已下线，不再执行 influx backup。不 down 容器、不删命名卷。
# SKIP_CD=1：不切到仓库根（容器内只挂载 scripts/ 时使用）。
set -euo pipefail
if [ "${SKIP_CD:-}" != "1" ]; then
  cd "$(dirname "$0")/.."
fi
OUT="${BACKUP_DIR:-$PWD/backups}"
STAMP="$(date +%F_%H%M%S)"
mkdir -p "$OUT"

MYSQL_PWD_VAL="${MYSQL_ROOT_PASSWORD:-}"
if [ -z "$MYSQL_PWD_VAL" ] && [ -f .env ]; then
  MYSQL_PWD_VAL="$(grep '^MYSQL_ROOT_PASSWORD=' .env | head -1 | cut -d= -f2- || true)"
fi
if [ -z "$MYSQL_PWD_VAL" ]; then
  MYSQL_PWD_VAL="$(docker exec sentiment-mysql printenv MYSQL_ROOT_PASSWORD 2>/dev/null || true)"
fi
if [ -z "$MYSQL_PWD_VAL" ]; then
  echo "缺少 MYSQL_ROOT_PASSWORD" >&2
  exit 1
fi

echo "==> MySQL dump (gzip)"
docker exec -e MYSQL_PWD="$MYSQL_PWD_VAL" sentiment-mysql \
  mysqldump -uroot --single-transaction --routines --triggers "sentiment-ai" \
  | gzip > "$OUT/mysql-$STAMP.sql.gz"

echo "完成: $OUT/mysql-$STAMP.sql.gz"
