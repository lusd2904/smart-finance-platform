# Smart Finance Platform 生产运维 IaC 模板（Oracle `lustone` + 三机 Instabox `v6/v7/v8`）

本目录沉淀了生产高可用轮换、无 SSH 主动巡检与飞书/Bark 双通道告警的**脱敏 IaC 模板**。

> **安全红线**：本目录所有文件严禁包含任何真实密码、API Key、Webhook Token、Bark Device Key、真实 IP 或宿主机 SSH/隧道接入 Token。生产真实配置一律落在宿主机 `/etc/sfp-alert.env` 与 `/etc/sfp-rotate/config.json`（权限 `chmod 600`），严禁提交到 Git。

---

## 1. 生产拓扑与动态轮换规范

- **中心网关与数据节点（Oracle `lustone`）**：
  - 承载公网 HTTPS 反代（Nginx upstream 指向当前活跃计算节点）、持久化 MySQL 主库及逻辑备份（`>26h` 备份时效监控）。
  - 维护 `/var/run/sfp_leader`（内容格式：`<node_name> <tailscale_ip>`），作为无 SSH 巡检与轮换状态的本地真源。
- **三机计算工作节点（Instabox `v6` / `v7` / `v8`）**：
  - 通过 Tailscale 内网与 `lustone` 互联，运行 slim 容器栈（[deploy_and_verify_slim.sh](../../scripts/deploy_and_verify_slim.sh)）。
  - 定时调度层通过 MySQL `sfp_cluster_leader` 租约锁（含单调递增 `epoch` 与 `heartbeat_seq`）保证单主多备防双写。
  - 流量入口层由 `lustone` 上的 [rotate.py](sfp-rotate/rotate.py) 按优先级（`v6 -> v7 -> v8`）探活 `:19099/health` 与 `/readyz`，主节点故障时原子切换 Nginx upstream 并在 `nginx -t` 失败时自动回滚。

---

## 2. 关键安全与运行时环境变量规范

### 2.1 `CREDENTIAL_ENCRYPTION_KEY`（独立凭据加密密钥）

- 所有涉及券商/AI 敏感凭据加解密的容器（`sentiment-trade-api`、`sentiment-data-api`、`sfp-intel`、`sfp-market-worker`、`sfp-quant-worker`、`sfp-notify-worker`）统一通过根目录 `.env` 透传 `CREDENTIAL_ENCRYPTION_KEY`。
- `APP_ENV=prod` 下缺失该变量将 **fail-closed 拒绝明文落库或启动**，严禁回退 `JWT_SECRET_KEY`。
- 密钥轮换前须先完成多版本密钥环（`CREDENTIAL_ENCRYPTION_KEYRING` / `CREDENTIAL_ENCRYPTION_ACTIVE_KID`）重加密迁移，随机密钥生成可参考 [fix-20261122-rotate-secrets.sh](../../scripts/fix-20261122-rotate-secrets.sh)。

### 2.2 `LLM_ALLOWED_PRIVATE_HOSTS`（内网 LLM 网关 SSRF 白名单）

- 平台所有 LLM 出站客户端（`sfp-intel`、`sfp-notify-worker`、`sfp-market-worker`、`sentiment-data-api`）默认启用 SSRF 防护（D1-10），**默认阻断回环、RFC1918 私网与 RFC6598 CGNAT (`100.64.0.0/10` Tailscale 网段)**，且禁用自动重定向。
- 若生产环境通过 Tailscale/内网自建 OpenAI 兼容网关调用 LLM，必须在根目录 `.env` 中显式配置逗号分隔白名单（支持精确 `IP:Port`、`IP`、`CIDR` 或 `host:port`）：
  ```dotenv
  # 示例（请替换为真实网关内网地址与端口，严禁使用过宽网段）
  LLM_ALLOWED_PRIVATE_HOSTS=<LLM_GATEWAY_TS_IP>:20129
  ```
- 云厂商元数据地址（`169.254.0.0/16`、`100.100.100.200/32`、`fd00:ec2::254/128`）与链本地/组播地址**永远不可被白名单放行**。

### 2.3 `METRICS_TOKEN` 与不可变镜像发布标签

- 设置 `METRICS_TOKEN` 后，全部 9 个 Go 服务 `/metrics` 自动启用 `Authorization: Bearer <token>` 鉴权，同步在 [prometheus.yml](../../monitoring/prometheus/prometheus.yml) 中启用 `credentials_file`。
- CI 在 `main` 分支推送且全部冒烟测试通过后，自动向 GHCR 推送 11 个不可变 `<git-sha7>` 标签镜像；生产发布/回滚时通过 `SFP_IMAGE_TAG=<git-sha7>` 精确锁定版本。
- 容器日志轮转已收敛至 `max-size: 10m` / `max-file: 3`（14 容器理论上限 420MB），有效防止小根盘节点被 Docker json-file 日志打满。

---

## 3. `/etc/sfp-alert.env` 告警配置说明（飞书 + Bark）

[rotate.py](sfp-rotate/rotate.py) 与 [sfp-healthcheck.sh](sfp-healthcheck.sh) 均统一从 `/etc/sfp-alert.env` 加载配置：

```bash
sudo cp deploy/prod/alert.env.example /etc/sfp-alert.env
sudo chmod 600 /etc/sfp-alert.env
sudo vim /etc/sfp-alert.env
```

完整变量说明见 [alert.env.example](alert.env.example)：

| 通道 | 必填变量 | 推送行为 | 未配置时行为 |
| --- | --- | --- | --- |
| **飞书机器人** | `FEISHU_WEBHOOK_URL`（可选 `FEISHU_WEBHOOK_SECRET`） | 推送文本消息到运维群，支持 HMAC-SHA256 签名 | 静默跳过 |
| **Bark 推送** | `BARK_SERVER_URL` 与 `BARK_DEVICE_KEY` 均非空 | 发送 `POST <BARK_SERVER_URL>/push`，`level="timeSensitive"`、`group="SFP-运维告警"` | 任一为空静默跳过 |

> Prometheus Alertmanager 告警投递说明与占位 Webhook 风险提示见 [alertmanager.yml](../../monitoring/alertmanager/alertmanager.yml)。

---

## 4. `sfp-rotate` 安装与运维用法

```bash
sudo mkdir -p /etc/sfp-rotate /var/lib/sfp-rotate
sudo cp deploy/prod/sfp-rotate/config.example.json /etc/sfp-rotate/config.json
sudo chmod 600 /etc/sfp-rotate/config.json
sudo vim /etc/sfp-rotate/config.json   # 填入真实的 <ORACLE_TS_IP>、<V6/V7/V8_TS_IP> 等

# 1. 查看当前 sfp_leader 与三机健康状态
python3 deploy/prod/sfp-rotate/rotate.py --config /etc/sfp-rotate/config.json status

# 2. 预演计划内切换（不改 Nginx 与 sfp_leader）
python3 deploy/prod/sfp-rotate/rotate.py --config /etc/sfp-rotate/config.json switch --target v7 --dry-run

# 3. 正式无损切换至 v7（自动 nginx -t、reload、更新 sfp_leader 并触发 Bark/飞书通知）
sudo python3 deploy/prod/sfp-rotate/rotate.py --config /etc/sfp-rotate/config.json switch --target v7

# 4. 自动健康检查与故障切换（可配 systemd timer / cron 每分钟执行）
sudo python3 deploy/prod/sfp-rotate/rotate.py --config /etc/sfp-rotate/config.json check

# 5. 验证 Bark / 飞书运维告警通路
python3 deploy/prod/sfp-rotate/rotate.py --config /etc/sfp-rotate/config.json test-alert
```

---

## 5. `sfp-healthcheck.sh` 巡检维度与定时部署

[sfp-healthcheck.sh](sfp-healthcheck.sh) 基于 `/var/run/sfp_leader` **无需 SSH** 即可完成 6 大核心维度巡检，并自带 30 分钟冷却去重（`SFP_ALERT_COOLDOWN_SECONDS=1800`）：

1. 主节点内网 `:19099/health` 与 `/readyz` 探活；
2. 公网入口 `SFP_PUBLIC_URL` HTTP 状态校验；
3. 本机及三机（`v6/v7/v8`，通过可选 `node_exporter` 无 SSH HTTP 抓取）根盘 `/` 使用率校验（默认阈值 `85%`）；
4. MySQL 逻辑备份时效与非空校验（超过 `26h` 触发告警）；
5. Redis 死信队列（`sfp:job:dead:{market,quant,llm}`）非空校验（支持 `redis-cli` 或降级读取主节点 worker `/metrics`）；
6. MySQL 未决 `unknown` 委托订单（`trade_order_intent` / `plat_auto_trade_decision` / `quant_daily_list_item`）与 `sfp_cluster_leader` 租约过期/刷新超时/`heartbeat_seq` 停滞检查。

推荐在 `lustone` 配置 cron（每 5 分钟执行一次）：

```cron
*/5 * * * * root /usr/bin/env bash /opt/smart-finance-platform/deploy/prod/sfp-healthcheck.sh >> /var/log/sfp-healthcheck.log 2>&1
```

---

## 6. 生产发布铁律

- 严禁执行 `docker compose down -v`（会销毁 MySQL/Redis 命名卷数据）；
- 严禁修改历史 `sql/*.sql` 文件内容，数据库结构变更只能追加新的幂等增量 SQL；
- 生产发布统一使用 [deploy_and_verify_slim.sh](../../scripts/deploy_and_verify_slim.sh)，保证“镜像构建 → `sql_migrate.py apply`（fail-fast）→ 滚动替换业务容器 → 健康检查与冒烟”顺序执行。
