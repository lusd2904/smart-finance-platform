#!/usr/bin/env bash
# MySQL 逻辑备份到本地目录（默认仓库 backups/，可用 BACKUP_DIR 覆盖）。
# 原子落盘（.tmp -> 非空与 gzip -t 完整性校验 -> mv 生效）、按保留天数清理过期备份，并支持可选 RCLONE_REMOTE 异地上传。
# InfluxDB 已下线，不再执行 influx backup。不 down 容器、不删命名卷。
# SKIP_CD=1：不切到仓库根（容器内只挂载 scripts/ 时使用）。
set -euo pipefail
if [ "${SKIP_CD:-}" != "1" ]; then
  cd "$(dirname "$0")/.."
fi

OUT="${BACKUP_DIR:-$PWD/backups}"
RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-14}"
CONTAINER="${MYSQL_CONTAINER:-sentiment-mysql}"
DATABASE="${MYSQL_DATABASE:-sentiment-ai}"
STAMP="$(date +%F_%H%M%S)"
TARGET="$OUT/mysql-$STAMP.sql.gz"
TMP="$OUT/.mysql-$STAMP.sql.gz.tmp"

mkdir -p "$OUT"
cleanup() {
  rm -f "$TMP"
}
trap cleanup EXIT

MYSQL_PWD_VAL="${MYSQL_ROOT_PASSWORD:-}"
if [ -z "$MYSQL_PWD_VAL" ] && [ -f .env ]; then
  MYSQL_PWD_VAL="$(grep '^MYSQL_ROOT_PASSWORD=' .env | head -1 | cut -d= -f2- || true)"
fi
if [ -z "$MYSQL_PWD_VAL" ]; then
  MYSQL_PWD_VAL="$(docker exec "$CONTAINER" printenv MYSQL_ROOT_PASSWORD 2>/dev/null || true)"
fi
if [ -z "$MYSQL_PWD_VAL" ]; then
  echo "缺少 MYSQL_ROOT_PASSWORD" >&2
  exit 1
fi

echo "==> MySQL dump (gzip atomic -> .tmp)"
docker exec -e MYSQL_PWD="$MYSQL_PWD_VAL" "$CONTAINER" \
  mysqldump -uroot --single-transaction --routines --triggers "$DATABASE" \
  | gzip > "$TMP"

if [ ! -s "$TMP" ]; then
  echo "!! 备份文件为空: $TMP" >&2
  exit 1
fi

echo "==> 校验 gzip 完整性"
if ! gzip -t "$TMP"; then
  echo "!! gzip 完整性校验失败: $TMP" >&2
  exit 1
fi

mv "$TMP" "$TARGET"
echo "完成: $TARGET"

# 过期备份清理（默认保留 14 天）
if [[ "$RETENTION_DAYS" =~ ^[0-9]+$ ]] && [ "$RETENTION_DAYS" -gt 0 ]; then
  find "$OUT" -maxdepth 1 -type f -name 'mysql-*.sql.gz' -mtime "+$RETENTION_DAYS" -delete
fi

# 可选异地上传 hook（配置 RCLONE_REMOTE 时生效，如 s3:bucket/sfp-backups）
if [ -n "${RCLONE_REMOTE:-}" ]; then
  if ! command -v rclone >/dev/null 2>&1; then
    echo "!! 已配置 RCLONE_REMOTE 但未安装 rclone" >&2
    exit 1
  fi
  echo "==> 上传备份至 RCLONE_REMOTE (${RCLONE_REMOTE})"
  rclone copy "$TARGET" "$RCLONE_REMOTE"
  echo "异地上传完成: ${RCLONE_REMOTE}/$(basename "$TARGET")"
fi
