#!/usr/bin/env bash
# FIX 2026-11-22 (E5/S11/S7b): 生成新的强随机密钥并打印（不会修改任何 .env 文件）。
# 用法：bash scripts/fix-20261122-rotate-secrets.sh
# 轮换流程（建议每 90 天或人员变动 / 疑似泄露时执行）：
#   1. 运行本脚本生成新值；
#   2. 手工更新 .env / .env.dockersentiment（文件权限 chmod 600，切勿提交 git）；
#   3. MySQL：ALTER USER 'sfp_app'@'%' IDENTIFIED BY '<新密码>';（见 sql/fix-20261122-db-least-privilege.sql）
#   4. Redis：CONFIG SET requirepass '<新密码>' 后滚动重启依赖服务，再持久化到配置；
#   5. JWT_SECRET_KEY 轮换会让所有用户重新登录；
#   6. CREDENTIAL_ENCRYPTION_KEY 轮换必须先完成"重新加密"迁移（见 docs/fix-20261122-credential-key-migration.md），否则存量券商凭据无法解密；
#   7. INTERNAL_JOB_TOKEN 轮换需同时更新 sfp-backend / trade-api / workers 并重启。
set -euo pipefail
gen() { openssl rand -base64 "${1:-32}" | tr -d '\n=+/' | cut -c1-"${2:-40}"; }
echo "# ---- 生成时间: $(date '+%F %T') ----"
echo "MYSQL_APP_PASSWORD=$(gen 48 40)"
echo "MYSQL_RO_PASSWORD=$(gen 48 40)"
echo "REDIS_PASSWORD=$(gen 48 40)"
echo "JWT_SECRET_KEY=$(gen 64 64)"
echo "INTERNAL_JOB_TOKEN=$(gen 48 48)"
echo "METRICS_TOKEN=$(gen 48 40)"
echo "# CREDENTIAL_ENCRYPTION_KEY 仅在完成重新加密迁移时更换："
echo "CREDENTIAL_ENCRYPTION_KEY_NEXT=$(gen 64 64)"
