#!/usr/bin/env bash
# Smart Finance Platform 生产运维巡检与双通道告警脚本（脱敏 IaC 模板）
#
# 功能（全程无 SSH，基于 /var/run/sfp_leader 与 HTTP/DB/Redis/本地备份巡检）：
#   1. 公网入口可达性检查（SFP_PUBLIC_URL）
#   2. 基于 sfp_leader 解析主节点内网地址，无 SSH 检查主节点 :19099/health 与 /readyz
#   3. 本机及可选三机（v6/v7/v8 via node_exporter）根盘使用率检查
#   4. MySQL 逻辑备份时效检查（超过 26 小时或备份为空告警）
#   5. Redis 死信队列非空检查（sfp:job:dead:{market,quant,llm}，支持 redis-cli 或 /metrics 降级）
#   6. MySQL 未决 unknown 委托订单检查（trade_order_intent / plat_auto_trade_decision / quant_daily_list_item）
#   7. MySQL sfp_cluster_leader 调度器主节点租约停滞检查（租约过期、刷新超时或 heartbeat_seq 停滞）
#   8. 告警推送：同时支持飞书自定义机器人 Webhook 与 Bark（level=timeSensitive, group=SFP-运维告警）
#
# 配置来源：全部从 /etc/sfp-alert.env 读取（可通过 SFP_ALERT_ENV_FILE 覆盖），严禁硬编码密钥或真实 IP。
set -euo pipefail

ALERT_ENV_FILE="${SFP_ALERT_ENV_FILE:-/etc/sfp-alert.env}"
if [ -f "$ALERT_ENV_FILE" ]; then
  set -a
  # shellcheck source=/dev/null
  source "$ALERT_ENV_FILE"
  set +a
fi

# ===== 默认参数（均由 /etc/sfp-alert.env 覆盖）=====
SFP_PUBLIC_URL="${SFP_PUBLIC_URL:-}"
SFP_LEADER_FILE="${SFP_LEADER_FILE:-/var/run/sfp_leader}"
SFP_NODES="${SFP_NODES:-}"
SFP_BACKEND_PORT="${SFP_BACKEND_PORT:-19099}"
SFP_MARKET_WORKER_PORT="${SFP_MARKET_WORKER_PORT:-19097}"
SFP_QUANT_WORKER_PORT="${SFP_QUANT_WORKER_PORT:-19096}"
SFP_NOTIFY_WORKER_PORT="${SFP_NOTIFY_WORKER_PORT:-19095}"
SFP_METRICS_TOKEN="${SFP_METRICS_TOKEN:-}"
SFP_NODE_EXPORTER_PORT="${SFP_NODE_EXPORTER_PORT:-}"

SFP_DISK_WARN_PCT="${SFP_DISK_WARN_PCT:-85}"
SFP_BACKUP_DIR="${SFP_BACKUP_DIR:-/var/backups/sfp}"
SFP_BACKUP_MAX_AGE_HOURS="${SFP_BACKUP_MAX_AGE_HOURS:-26}"

SFP_MYSQL_HOST="${SFP_MYSQL_HOST:-}"
SFP_MYSQL_PORT="${SFP_MYSQL_PORT:-3306}"
SFP_MYSQL_USER="${SFP_MYSQL_USER:-}"
SFP_MYSQL_PASSWORD="${SFP_MYSQL_PASSWORD:-}"
SFP_MYSQL_DATABASE="${SFP_MYSQL_DATABASE:-sentiment-ai}"
SFP_LEASE_LOCK_NAME="${SFP_LEASE_LOCK_NAME:-sfp-scheduler}"
SFP_LEASE_STALE_SECONDS="${SFP_LEASE_STALE_SECONDS:-180}"

SFP_REDIS_HOST="${SFP_REDIS_HOST:-}"
SFP_REDIS_PORT="${SFP_REDIS_PORT:-6379}"
SFP_REDIS_PASSWORD="${SFP_REDIS_PASSWORD:-}"
SFP_REDIS_DB="${SFP_REDIS_DB:-2}"

FEISHU_WEBHOOK_URL="${FEISHU_WEBHOOK_URL:-}"
FEISHU_WEBHOOK_SECRET="${FEISHU_WEBHOOK_SECRET:-}"
BARK_SERVER_URL="${BARK_SERVER_URL:-}"
BARK_DEVICE_KEY="${BARK_DEVICE_KEY:-}"
BARK_GROUP="${BARK_GROUP:-SFP-运维告警}"
BARK_LEVEL="${BARK_LEVEL:-timeSensitive}"

SFP_ALERT_STATE_DIR="${SFP_ALERT_STATE_DIR:-/var/tmp/sfp-healthcheck-state}"
SFP_ALERT_COOLDOWN_SECONDS="${SFP_ALERT_COOLDOWN_SECONDS:-1800}"
mkdir -p "$SFP_ALERT_STATE_DIR"

ISSUES=0
HOST_TAG="$(hostname -s 2>/dev/null || echo sfp-node)"
NOW_TS="$(date +%s)"

is_configured() {
  local val="${1:-}"
  [ -n "$val" ] || return 1
  case "$val" in
    *"<"*">"*|*CHANGE_ME*) return 1 ;;
  esac
  return 0
}

send_feishu() {
  local title="$1"
  local body="$2"
  is_configured "$FEISHU_WEBHOOK_URL" || return 0

  local payload
  payload="$(FEISHU_TITLE="$title" FEISHU_BODY="$body" FEISHU_SECRET="$FEISHU_WEBHOOK_SECRET" python3 - <<'PY'
import base64, hashlib, hmac, json, os, time

title = os.environ["FEISHU_TITLE"]
body = os.environ["FEISHU_BODY"]
secret = os.environ.get("FEISHU_SECRET", "").strip()
data = {"msg_type": "text", "content": {"text": f"[{title}]\n{body}"}}
if secret and "<" not in secret:
    ts = str(int(time.time()))
    sig = base64.b64encode(hmac.new(f"{ts}\n{secret}".encode("utf-8"), b"", hashlib.sha256).digest()).decode("ascii")
    data["timestamp"] = ts
    data["sign"] = sig
print(json.dumps(data, ensure_ascii=False))
PY
  )"
  curl -fsS --max-time 8 -X POST "$FEISHU_WEBHOOK_URL" \
    -H "Content-Type: application/json; charset=utf-8" \
    -d "$payload" >/dev/null 2>&1 || echo "WARN: 飞书告警投递失败" >&2
}

send_bark() {
  local title="$1"
  local body="$2"
  is_configured "$BARK_SERVER_URL" || return 0
  is_configured "$BARK_DEVICE_KEY" || return 0

  local endpoint="${BARK_SERVER_URL%/}/push"
  local payload
  payload="$(BARK_KEY="$BARK_DEVICE_KEY" BARK_TITLE="$title" BARK_BODY="$body" BARK_LVL="$BARK_LEVEL" BARK_GRP="$BARK_GROUP" python3 - <<'PY'
import json, os

print(json.dumps({
    "device_key": os.environ["BARK_KEY"],
    "title": os.environ["BARK_TITLE"],
    "body": os.environ["BARK_BODY"],
    "level": os.environ["BARK_LVL"],
    "group": os.environ["BARK_GRP"],
}, ensure_ascii=False))
PY
  )"
  curl -fsS --max-time 8 -X POST "$endpoint" \
    -H "Content-Type: application/json; charset=utf-8" \
    -d "$payload" >/dev/null 2>&1 || echo "WARN: Bark 告警投递失败" >&2
}

emit_alert() {
  local key="$1"
  local title="$2"
  local body="$3"
  ISSUES=$((ISSUES + 1))

  local stamp_file="${SFP_ALERT_STATE_DIR}/${key}.ts"
  local last_ts=0
  if [ -f "$stamp_file" ]; then
    last_ts="$(cat "$stamp_file" 2>/dev/null || echo 0)"
  fi
  if [ $((NOW_TS - last_ts)) -lt "$SFP_ALERT_COOLDOWN_SECONDS" ]; then
    echo "ALERT(suppressed ${key}): ${title} | ${body}" >&2
    return 0
  fi

  printf '%s\n' "$NOW_TS" > "$stamp_file"
  echo "ALERT(${key}): ${title} | ${body}" >&2
  send_feishu "$title" "巡检节点: ${HOST_TAG}\n${body}"
  send_bark "$title" "[${HOST_TAG}] ${body}"
}

clear_alert() {
  local key="$1"
  rm -f "${SFP_ALERT_STATE_DIR}/${key}.ts"
}

resolve_node_ip() {
  local target="$1"
  if [ -z "$target" ]; then
    return 1
  fi
  local pair name ip
  IFS=',' read -r -a pairs <<< "$SFP_NODES"
  for pair in "${pairs[@]}"; do
    name="${pair%%=*}"
    ip="${pair#*=}"
    if [ "$name" = "$target" ] && is_configured "$ip"; then
      printf '%s\n' "$ip"
      return 0
    fi
  done
  return 1
}

# ===== 1. 解析 sfp_leader 并无 SSH 探活主节点 :19099/health =====
LEADER_NODE=""
LEADER_IP=""
check_leader_backend() {
  if [ ! -f "$SFP_LEADER_FILE" ]; then
    emit_alert "leader_file_missing" "SFP 缺少 sfp_leader 文件" "未找到 ${SFP_LEADER_FILE}，无法定位当前主节点"
    return 0
  fi

  local line tok1 tok2
  line="$(head -n 1 "$SFP_LEADER_FILE" | tr -d '\r' | xargs || true)"
  tok1="$(printf '%s' "$line" | awk '{print $1}')"
  tok2="$(printf '%s' "$line" | awk '{print $2}')"

  if [ -n "$tok2" ] && is_configured "$tok2"; then
    LEADER_NODE="$tok1"
    LEADER_IP="$tok2"
  elif is_configured "$tok1"; then
    if [[ "$tok1" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
      LEADER_NODE="$tok1"
      LEADER_IP="$tok1"
    else
      LEADER_NODE="$tok1"
      LEADER_IP="$(resolve_node_ip "$tok1" || true)"
    fi
  fi

  if ! is_configured "$LEADER_IP"; then
    emit_alert "leader_ip_unresolved" "SFP 主节点地址解析失败" "sfp_leader 内容=${line:-<empty>}，未在 SFP_NODES 中找到有效内网 IP"
    return 0
  fi

  local health_url="http://${LEADER_IP}:${SFP_BACKEND_PORT}/health"
  local ready_url="http://${LEADER_IP}:${SFP_BACKEND_PORT}/readyz"
  if curl -fsS --max-time 5 "$health_url" >/dev/null 2>&1 && curl -fsS --max-time 5 "$ready_url" >/dev/null 2>&1; then
    clear_alert "leader_file_missing"
    clear_alert "leader_ip_unresolved"
    clear_alert "leader_backend_down"
    echo "OK: 主节点 ${LEADER_NODE} :${SFP_BACKEND_PORT}/health & /readyz 正常"
  else
    emit_alert "leader_backend_down" "SFP 主节点后端探活失败" "主节点 ${LEADER_NODE} 内网 :${SFP_BACKEND_PORT}/health 或 /readyz 不可达，请检查容器与轮换状态"
  fi
}

# ===== 2. 公网入口可达性检查（无 SSH）=====
check_public_url() {
  is_configured "$SFP_PUBLIC_URL" || return 0
  local code
  code="$(curl -sS -o /dev/null -w '%{http_code}' --max-time 8 "${SFP_PUBLIC_URL%/}/" 2>/dev/null || echo "000")"
  if [[ "$code" =~ ^(200|301|302|304)$ ]]; then
    clear_alert "public_url_down"
    echo "OK: 公网入口返回 HTTP ${code}"
  else
    emit_alert "public_url_down" "SFP 公网入口异常" "公网探活 ${SFP_PUBLIC_URL} 返回 HTTP ${code}"
  fi
}

# ===== 3. 本机与可选三机（v6/v7/v8）根盘使用率检查 =====
check_disks() {
  local local_pct
  local_pct="$(df -P / | awk 'NR==2 {gsub(/%/,"",$5); print $5}')"
  if [ -n "$local_pct" ] && [ "$local_pct" -ge "$SFP_DISK_WARN_PCT" ]; then
    emit_alert "disk_root_local" "SFP 本机根盘告警" "节点 ${HOST_TAG} 根盘 / 使用率 ${local_pct}% >= 阈值 ${SFP_DISK_WARN_PCT}%"
  else
    clear_alert "disk_root_local"
    echo "OK: 本机根盘使用率 ${local_pct:-0}%"
  fi

  # 若三机部署了 node_exporter，则无 SSH 通过 HTTP 抓取三机根盘使用率
  if is_configured "$SFP_NODE_EXPORTER_PORT" && [ -n "$SFP_NODES" ]; then
    local pair name ip pct
    IFS=',' read -r -a pairs <<< "$SFP_NODES"
    for pair in "${pairs[@]}"; do
      name="${pair%%=*}"
      ip="${pair#*=}"
      is_configured "$ip" || continue
      pct="$(curl -fsS --max-time 5 "http://${ip}:${SFP_NODE_EXPORTER_PORT}/metrics" 2>/dev/null | python3 - <<'PY' || true
import re, sys
avail = size = None
for line in sys.stdin:
    if line.startswith("#"):
        continue
    if 'mountpoint="/"' in line and 'fstype!="rootfs"' not in line:
        if line.startswith("node_filesystem_avail_bytes{"):
            m = re.search(r'\s([0-9.eE+-]+)\s*$', line)
            if m:
                avail = float(m.group(1))
        elif line.startswith("node_filesystem_size_bytes{"):
            m = re.search(r'\s([0-9.eE+-]+)\s*$', line)
            if m:
                size = float(m.group(1))
if avail is not None and size and size > 0:
    print(int(round((1.0 - avail / size) * 100)))
PY
      )"
      if [ -z "$pct" ]; then
        emit_alert "disk_node_${name}_unreachable" "SFP 节点 ${name} 磁盘指标不可达" "无法从节点 ${name}:${SFP_NODE_EXPORTER_PORT}/metrics 获取根盘使用率"
      elif [ "$pct" -ge "$SFP_DISK_WARN_PCT" ]; then
        emit_alert "disk_node_${name}" "SFP 节点 ${name} 根盘告警" "节点 ${name} 根盘 / 使用率 ${pct}% >= 阈值 ${SFP_DISK_WARN_PCT}%"
      else
        clear_alert "disk_node_${name}_unreachable"
        clear_alert "disk_node_${name}"
        echo "OK: 节点 ${name} 根盘使用率 ${pct}%"
      fi
    done
  fi
}

# ===== 4. MySQL 备份时效检查（>26h 告警）=====
check_mysql_backup() {
  [ -d "$SFP_BACKUP_DIR" ] || {
    echo "INFO: 跳过备份时效检查（目录 ${SFP_BACKUP_DIR} 不存在）"
    return 0
  }

  local latest
  latest="$(find "$SFP_BACKUP_DIR" -maxdepth 2 -type f \( -name 'mysql*.sql.gz' -o -name 'mysql*.sql.zst' \) -printf '%T@ %p\n' 2>/dev/null | sort -nr | head -n 1 || true)"
  if [ -z "$latest" ]; then
    # 兼容 macOS/BSD find（不支持 -printf）
    latest="$(python3 - "$SFP_BACKUP_DIR" <<'PY'
import pathlib, sys
root = pathlib.Path(sys.argv[1])
files = [p for p in root.rglob("mysql*.sql.*") if p.is_file() and (p.name.endswith(".gz") or p.name.endswith(".zst"))]
if files:
    best = max(files, key=lambda p: p.stat().st_mtime)
    print(f"{int(best.stat().st_mtime)} {best}")
PY
    )"
  fi

  if [ -z "$latest" ]; then
    emit_alert "mysql_backup_missing" "SFP MySQL 备份缺失" "目录 ${SFP_BACKUP_DIR} 下未找到任何 mysql*.sql.gz 备份文件"
    return 0
  fi

  local mtime_float mtime_sec file_path age_sec max_age_sec file_size
  mtime_float="$(printf '%s' "$latest" | awk '{print $1}')"
  mtime_sec="${mtime_float%%.*}"
  file_path="$(printf '%s' "$latest" | cut -d' ' -f2-)"
  age_sec=$((NOW_TS - mtime_sec))
  max_age_sec=$((SFP_BACKUP_MAX_AGE_HOURS * 3600))
  file_size="$(wc -c < "$file_path" | tr -d ' ')"

  if [ "$file_size" -le 0 ]; then
    emit_alert "mysql_backup_empty" "SFP MySQL 备份文件为空" "最新备份 $(basename "$file_path") 大小为 0 字节"
  elif [ "$age_sec" -gt "$max_age_sec" ]; then
    local age_h=$((age_sec / 3600))
    emit_alert "mysql_backup_stale" "SFP MySQL 备份超时" "最新备份 $(basename "$file_path") 距今约 ${age_h} 小时（阈值 ${SFP_BACKUP_MAX_AGE_HOURS} 小时）"
  else
    clear_alert "mysql_backup_missing"
    clear_alert "mysql_backup_empty"
    clear_alert "mysql_backup_stale"
    echo "OK: MySQL 最新备份 $(basename "$file_path") 距今 $((age_sec / 3600))h（size=${file_size}B）"
  fi
}

# ===== 5. Redis 死信队列检查（直连 redis-cli 或通过主节点 /metrics 降级）=====
check_dead_letters() {
  if is_configured "$SFP_REDIS_HOST" && command -v redis-cli >/dev/null 2>&1; then
    local total=0 detail="" q len
    for q in market quant llm; do
      if is_configured "$SFP_REDIS_PASSWORD"; then
        len="$(REDISCLI_AUTH="$SFP_REDIS_PASSWORD" redis-cli -h "$SFP_REDIS_HOST" -p "$SFP_REDIS_PORT" -n "$SFP_REDIS_DB" --raw LLEN "sfp:job:dead:${q}" 2>/dev/null | tr -d '\r' || echo "")"
      else
        len="$(redis-cli -h "$SFP_REDIS_HOST" -p "$SFP_REDIS_PORT" -n "$SFP_REDIS_DB" --raw LLEN "sfp:job:dead:${q}" 2>/dev/null | tr -d '\r' || echo "")"
      fi
      if [[ "$len" =~ ^[0-9]+$ ]]; then
        total=$((total + len))
        if [ "$len" -gt 0 ]; then
          detail="${detail} ${q}=${len}"
        fi
      fi
    done
    if [ "$total" -gt 0 ]; then
      emit_alert "redis_dead_letters" "SFP 任务死信队列非空" "Redis 死信总数 ${total}（${detail# }），请排查失败任务"
    else
      clear_alert "redis_dead_letters"
      echo "OK: Redis 死信队列为空"
    fi
    return 0
  fi

  # 降级：通过当前主节点各 worker 的 /metrics 无 SSH 读取 sfp_job_dead_letters
  if is_configured "$LEADER_IP"; then
    local total=0 detail="" item name port val
    for item in "market:${SFP_MARKET_WORKER_PORT}" "quant:${SFP_QUANT_WORKER_PORT}" "llm:${SFP_NOTIFY_WORKER_PORT}"; do
      name="${item%%:*}"
      port="${item##*:}"
      if is_configured "$SFP_METRICS_TOKEN"; then
        val="$(curl -fsS --max-time 4 -H "Authorization: Bearer ${SFP_METRICS_TOKEN}" "http://${LEADER_IP}:${port}/metrics" 2>/dev/null | awk '/^sfp_job_dead_letters\{/{print int($2); exit}' || true)"
      else
        val="$(curl -fsS --max-time 4 "http://${LEADER_IP}:${port}/metrics" 2>/dev/null | awk '/^sfp_job_dead_letters\{/{print int($2); exit}' || true)"
      fi
      if [[ "$val" =~ ^[0-9]+$ ]] && [ "$val" -gt 0 ]; then
        total=$((total + val))
        detail="${detail} ${name}=${val}"
      fi
    done
    if [ "$total" -gt 0 ]; then
      emit_alert "redis_dead_letters" "SFP 任务死信队列非空" "Worker 指标观测到死信总数 ${total}（${detail# }），请排查失败任务"
    else
      clear_alert "redis_dead_letters"
      echo "OK: Worker /metrics 死信队列为空"
    fi
  fi
}

# ===== 6 & 7. MySQL unknown 委托订单 + sfp_cluster_leader 租约停滞检查 =====
mysql_query() {
  local sql="$1"
  if command -v mysql >/dev/null 2>&1; then
    MYSQL_PWD="$SFP_MYSQL_PASSWORD" mysql \
      -h "$SFP_MYSQL_HOST" -P "$SFP_MYSQL_PORT" -u "$SFP_MYSQL_USER" \
      -N -B --connect-timeout=5 "$SFP_MYSQL_DATABASE" -e "$sql"
    return $?
  fi
  SFP_SQL="$sql" python3 - <<'PY'
import os, pymysql
conn = pymysql.connect(
    host=os.environ["SFP_MYSQL_HOST"],
    port=int(os.environ.get("SFP_MYSQL_PORT", "3306")),
    user=os.environ["SFP_MYSQL_USER"],
    password=os.environ["SFP_MYSQL_PASSWORD"],
    database=os.environ.get("SFP_MYSQL_DATABASE", "sentiment-ai"),
    charset="utf8mb4",
    connect_timeout=5,
    read_timeout=5,
)
try:
    with conn.cursor() as cur:
        cur.execute(os.environ["SFP_SQL"])
        for row in cur.fetchall():
            print("\t".join("" if c is None else str(c) for c in row))
finally:
    conn.close()
PY
}

check_mysql_unknown_and_lease() {
  if ! is_configured "$SFP_MYSQL_HOST" || ! is_configured "$SFP_MYSQL_USER" || ! is_configured "$SFP_MYSQL_PASSWORD"; then
    echo "INFO: 未配置 MySQL 巡检凭据，跳过 unknown 订单与租约停滞检查"
    return 0
  fi

  # 6. 三张委托表未决 unknown 订单统计（兼容缺表）
  local tbl cnt unknown_total=0 unknown_detail=""
  for tbl in trade_order_intent plat_auto_trade_decision quant_daily_list_item; do
    cnt="$(mysql_query "SELECT IF((SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='${tbl}')>0, (SELECT COUNT(*) FROM ${tbl} WHERE status='unknown'), 0)" 2>/dev/null | head -n 1 || echo "")"
    if [[ "$cnt" =~ ^[0-9]+$ ]] && [ "$cnt" -gt 0 ]; then
      unknown_total=$((unknown_total + cnt))
      unknown_detail="${unknown_detail} ${tbl}=${cnt}"
    fi
  done
  if [ "$unknown_total" -gt 0 ]; then
    emit_alert "mysql_unknown_orders" "SFP 存在结果未知 (unknown) 委托订单" "未决 unknown 订单共 ${unknown_total} 笔（${unknown_detail# }），请确认 reconcile_unknown_orders 自动对账进展"
  else
    clear_alert "mysql_unknown_orders"
    echo "OK: MySQL 无未决 unknown 委托订单"
  fi

  # 7. sfp_cluster_leader 调度器租约停滞检查
  local lease_row
  lease_row="$(mysql_query "SELECT holder_id, epoch, IFNULL(heartbeat_seq, 0), IF(lease_until > UTC_TIMESTAMP(), 1, 0), TIMESTAMPDIFF(SECOND, updated_at, UTC_TIMESTAMP()) FROM sfp_cluster_leader WHERE lock_name='${SFP_LEASE_LOCK_NAME}' LIMIT 1" 2>/dev/null | head -n 1 || true)"
  if [ -z "$lease_row" ]; then
    emit_alert "scheduler_lease_missing" "SFP 调度器租约记录缺失" "sfp_cluster_leader 中未找到 lock_name=${SFP_LEASE_LOCK_NAME} 记录"
    return 0
  fi

  local holder epoch seq valid age_s
  IFS=$'\t' read -r holder epoch seq valid age_s <<< "$lease_row"
  local seq_file="${SFP_ALERT_STATE_DIR}/lease_seq.state"
  local prev_seq="" prev_ts=0
  if [ -f "$seq_file" ]; then
    IFS=' ' read -r prev_seq prev_ts < "$seq_file" || true
  fi

  if [ "${valid:-0}" != "1" ]; then
    emit_alert "scheduler_lease_stale" "SFP 调度器主节点租约已过期" "lock=${SFP_LEASE_LOCK_NAME} holder=${holder} epoch=${epoch} seq=${seq} 已过期（updated ${age_s}s 前）"
  elif [[ "${age_s:-0}" =~ ^[0-9]+$ ]] && [ "$age_s" -gt "$SFP_LEASE_STALE_SECONDS" ]; then
    emit_alert "scheduler_lease_stale" "SFP 调度器租约长时间未刷新" "lock=${SFP_LEASE_LOCK_NAME} holder=${holder} epoch=${epoch} seq=${seq} 已 ${age_s}s 未更新（阈值 ${SFP_LEASE_STALE_SECONDS}s）"
  elif [ -n "$prev_seq" ] && [ "$seq" = "$prev_seq" ] && [ $((NOW_TS - prev_ts)) -gt "$SFP_LEASE_STALE_SECONDS" ]; then
    emit_alert "scheduler_lease_stale" "SFP 调度器心跳序号停滞" "lock=${SFP_LEASE_LOCK_NAME} holder=${holder} epoch=${epoch} heartbeat_seq 停滞在 ${seq} 超过 ${SFP_LEASE_STALE_SECONDS}s"
  else
    clear_alert "scheduler_lease_missing"
    clear_alert "scheduler_lease_stale"
    if [ "$seq" != "$prev_seq" ] || [ ! -f "$seq_file" ]; then
      printf '%s %s\n' "$seq" "$NOW_TS" > "$seq_file"
    fi
    echo "OK: 调度器租约正常 (holder=${holder}, epoch=${epoch}, seq=${seq}, age=${age_s}s)"
  fi
}

main() {
  check_leader_backend
  check_public_url
  check_disks
  check_mysql_backup
  check_dead_letters
  check_mysql_unknown_and_lease

  if [ "$ISSUES" -gt 0 ]; then
    echo "巡检完成：发现 ${ISSUES} 项异常" >&2
    exit 1
  fi
  echo "巡检完成：全部健康"
}

main "$@"
