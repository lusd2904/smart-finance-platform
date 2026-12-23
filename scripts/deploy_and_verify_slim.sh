#!/usr/bin/env bash
# Slim 栈部署与冒烟（与 deploy_and_verify.sh 相同，但使用 memory overlay）
# 用法: bash scripts/deploy_and_verify_slim.sh
# 顺序：配置校验 -> 构建镜像 -> 增量 SQL 迁移（严格 fail-fast）-> 滚动替换业务容器 -> 健康检查与前端 -> 冒烟与内存快照。
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=/dev/null
source "$(dirname "$0")/docker_host.sh"

export SFP_DATA_ROOT="${SFP_DATA_ROOT:-/workspace/sfp-data}"
bash scripts/sfp_data_init.sh

export COMPOSE_FILE="docker-compose.sentiment.yml:docker-compose.sentiment.slim.yml"
COMPOSE="docker compose"

echo "==> [0/6] compose config（slim + SFP_DATA_ROOT=${SFP_DATA_ROOT})"
$COMPOSE config >/dev/null

echo "==> [1/6] 构建 slim 业务与前端镜像（尚未替换运行中容器）"
$COMPOSE build \
  sfp-backend sentiment-trade-api \
  sfp-scheduler sentiment-market-read sfp-intel sentiment-data-api \
  sfp-market-worker sfp-quant-worker sfp-notify-worker sfp-algo \
  sentiment-frontend

echo "==> [2/6] 增量 SQL（构建完成后、替换业务容器之前，严格 fail-fast）"
MYSQL_PWD_VAL="${MYSQL_ROOT_PASSWORD:-}"
if [ -z "$MYSQL_PWD_VAL" ] && [ -f .env ]; then
  MYSQL_PWD_VAL="$(grep '^MYSQL_ROOT_PASSWORD=' .env | head -1 | cut -d= -f2- || true)"
fi
if [ -z "$MYSQL_PWD_VAL" ]; then
  MYSQL_PWD_VAL="$(docker exec sentiment-mysql printenv MYSQL_ROOT_PASSWORD 2>/dev/null || true)"
fi
if [ -z "$MYSQL_PWD_VAL" ]; then
  echo "!! 未找到 MYSQL_ROOT_PASSWORD，无法执行增量 SQL 迁移，中止部署（fail-closed）" >&2
  exit 1
fi
MYSQL_ROOT_PASSWORD="$MYSQL_PWD_VAL" python3 scripts/sql_migrate.py apply
echo "增量 SQL 同步完成"

echo "==> [3/6] 滚动替换 slim API / scheduler / Go workers / sfp-algo"
$COMPOSE up -d --no-deps --no-build \
  sfp-backend sentiment-trade-api \
  sfp-scheduler sentiment-market-read sfp-intel sentiment-data-api \
  sfp-market-worker sfp-quant-worker sfp-notify-worker sfp-algo

echo "==> [4/6] 等待平台 API 健康（最长 90s），再替换前端"
ok=""
for i in $(seq 1 30); do
  if curl -sf http://127.0.0.1:19099/readyz >/dev/null 2>&1; then ok=1; echo "sfp-backend ready"; break; fi
  sleep 3
done
[ -n "$ok" ] || { echo "sfp-backend 未就绪，查看日志: docker logs --tail 50 sfp-backend"; exit 1; }

for port in 19098 19097 19096 19095; do
  wok=""
  for i in $(seq 1 20); do
    if curl -sf "http://127.0.0.1:${port}/readyz" >/dev/null 2>&1; then wok=1; echo "worker :${port} ready"; break; fi
    sleep 3
  done
  [ -n "$wok" ] || echo "!! worker :${port} 尚未 ready"
done

mr_ok=""
for i in $(seq 1 20); do
  if docker exec sentiment-market-read wget -q --spider http://127.0.0.1:8080/readyz >/dev/null 2>&1; then
    mr_ok=1
    echo "sentiment-market-read ready"
    break
  fi
  sleep 3
done
[ -n "$mr_ok" ] || echo "!! sentiment-market-read 尚未 ready"

intel_ok=""
for i in $(seq 1 20); do
  if docker exec sfp-intel wget -q --spider http://127.0.0.1:8080/readyz >/dev/null 2>&1; then
    intel_ok=1
    echo "sfp-intel ready"
    break
  fi
  sleep 3
done
[ -n "$intel_ok" ] || echo "!! sfp-intel 尚未 ready"

da_ok=""
for i in $(seq 1 20); do
  if docker exec sentiment-data-api wget -q --spider http://127.0.0.1:8081/readyz >/dev/null 2>&1; then
    da_ok=1
    echo "sentiment-data-api ready"
    break
  fi
  sleep 3
done
[ -n "$da_ok" ] || echo "!! sentiment-data-api 尚未 ready"

trade_ok=""
for i in $(seq 1 20); do
  if docker exec sentiment-trade-api wget -q --spider http://127.0.0.1:8080/readyz >/dev/null 2>&1; then
    trade_ok=1
    echo "sentiment-trade-api ready"
    break
  fi
  sleep 3
done
[ -n "$trade_ok" ] || echo "!! sentiment-trade-api 尚未 ready"

$COMPOSE up -d --no-deps --no-build sentiment-frontend
front_ok=""
for i in $(seq 1 20); do
  if curl -sf http://127.0.0.1:12580/ >/dev/null 2>&1; then front_ok=1; echo "frontend healthy"; break; fi
  sleep 3
done
[ -n "$front_ok" ] || echo "!! 前端尚未返回 200，继续后续步骤"

echo "==> [5/6] 冒烟验证"
ADMIN_PWD_VAL="${ADMIN_PASSWORD:-}"
if [ -z "$ADMIN_PWD_VAL" ] && [ -f .env ]; then
  ADMIN_PWD_VAL="$(grep '^ADMIN_PASSWORD=' .env | head -1 | cut -d= -f2- || true)"
fi
TOKEN=""
if [ -n "$ADMIN_PWD_VAL" ]; then
TOKEN=$(ADMIN_PWD_VAL="$ADMIN_PWD_VAL" python3 -c 'import json,os; print(json.dumps({"username":"admin","password":os.environ["ADMIN_PWD_VAL"],"code":"","uuid":""}))' \
  | curl -s -X POST http://127.0.0.1:12580/prod-api/login \
    -H 'Content-Type: application/json' \
    -d @- \
  | python3 -c "import sys,json;d=json.load(sys.stdin);print((d.get('data') or {}).get('access_token') or (d.get('data') or {}).get('token') or '')" 2>/dev/null || true)
fi
if [ -n "$TOKEN" ]; then
  curl -sf -H "Authorization: Bearer $TOKEN" "http://127.0.0.1:12580/prod-api/market/heat/daily?market=CN" | head -c 120; echo
fi
echo "-- 前端首页: $(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:12580/)"

echo "==> [6/6] 内存快照"
docker stats --no-stream --format 'table {{.Name}}\t{{.MemUsage}}\t{{.MemPerc}}' 2>/dev/null | head -20 || true
