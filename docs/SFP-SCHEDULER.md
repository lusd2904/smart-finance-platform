# sfp-scheduler（Go）与 Python sentiment-jobs

P4 把 slim/full 默认调度从 Python `sentiment-jobs`（`APP_JOB_GROUP=none`）换成 Go `sfp-scheduler`。队列消费仍是三个 Go worker。任务中心启停 / 立即执行 / 心跳契约不变。

## cursor-1 并排切换（Python 关、Go 开）

**不要** `compose down`，不要动 MySQL / Redis / Influx / grok2api。

```bash
cd /workspace/sfp-slim-64   # 或生产部署树
source scripts/docker_host.sh
export SFP_DATA_ROOT=/workspace/sfp-data

# 1. 拉代码后只滚调度 + 确认 compose
sudo docker compose \
  -f docker-compose.sentiment.yml \
  -f docker-compose.sentiment.slim.yml \
  config >/dev/null

sudo docker compose \
  -f docker-compose.sentiment.yml \
  -f docker-compose.sentiment.slim.yml \
  up -d --no-deps --build sfp-scheduler

# 2. 停 Python 调度（profile 已默认不启；若旧容器还在）
sudo docker rm -f sentiment-jobs

# 3. 健康
curl -sf http://127.0.0.1:19098/health && echo
# 期望: "engine":"sfp-scheduler","leader":true,"schedulerRunning":true

# 4. 任务中心心跳（Redis DB 2）
sudo docker exec sentiment-redis redis-cli -n 2 -a "$REDIS_PASSWORD" GET sfp:scheduler:heartbeat
```

锁键仍是 `app:scheduler:lock`。Go 与 Python **不能同时当 Leader**，否则会双入队。

### 回滚到 Python

```bash
sudo docker compose \
  -f docker-compose.sentiment.yml \
  -f docker-compose.sentiment.slim.yml \
  -f docker-compose.sentiment.scheduler-python.yml \
  up -d --no-deps sentiment-jobs
sudo docker rm -f sfp-scheduler
curl -sf http://127.0.0.1:19098/health && echo
```

## 入队核对清单（sys_job → Redis）

在 `SCHEDULER_TZ` 下等下一拍，或任务中心点「立即执行」，然后：

```bash
sudo docker exec sentiment-redis redis-cli -n 2 -a "$REDIS_PASSWORD" LRANGE sfp:job:queue:market 0 20
sudo docker exec sentiment-redis redis-cli -n 2 -a "$REDIS_PASSWORD" LRANGE sfp:job:queue:quant 0 20
sudo docker exec sentiment-redis redis-cli -n 2 -a "$REDIS_PASSWORD" LRANGE sfp:job:queue:llm 0 20
```

| id | 核对 | type | queue | payload |
|---:|------|------|-------|---------|
| 101 | [ ] | `market_sync` | market | `{"years":10}` |
| 103 | [ ] | `finance_briefings` | market | `{}` |
| 104 | [ ] | `symbol_content` | market | `{}` |
| 107 | [ ] | `indicator_refresh` | quant | `{}` |
| 113 | [ ] | `market_heat_collect` | market | `{"market":"CN","tradeDate":null}` |
| 114 | [ ] | `market_heat_collect` | market | `{"market":"HK","tradeDate":null}` |
| 115 | [ ] | `market_heat_collect` | market | `{"market":"US","tradeDate":null}` |
| 117 | [ ] | `feishu_push` | llm | `{}` |
| 121 | [ ] | `eod_kline_sync` | market | `{"market":"CN"}` |
| 122 | [ ] | `eod_kline_sync` | market | `{"market":"HK"}` |
| 123 | [ ] | `eod_kline_sync` | market | `{"market":"US"}` |
| 124 | [ ] | `reconcile_unknown_orders` | quant | `{}` |

JSON 还必须带 `jobId`（32 hex）、`queue`、`enqueuedAt`（`YYYY-MM-DD HH:MM:SS`）。并同步写入 Redis Hash 活跃索引 `sfp:job:active_idx:<queue>`（由 Worker 消费结束时 `HDEL` 清理）。

立即执行：平台 API 往 `sfp:scheduler:command` 发 `{action:run,jobId}`；Go 入队后写 `sys_job_log`。

## `sys_job.invoke_target` 约定（勿改成裸 Go job type）

Go `sfp-scheduler` **不忽略** `invoke_target`：`jobs.Resolve` 用整串 Python 模块路径做 switch（见 `services/sfp-scheduler/internal/jobs/catalog.go`），再映射到 Redis `type`（如 `finance_briefings` / `indicator_refresh` / `feishu_push`）。

| job_id | 库内 `invoke_target`（必留） | Resolve → Redis `type` | queue |
|-------:|------------------------------|------------------------|-------|
| 103 | `module_task.market_task.refresh_finance_briefings_job` | `finance_briefings` | market |
| 107 | `module_task.quant_task.run_indicator_refresh_job` | `indicator_refresh` | quant |
| 117 | `module_task.trade_task.run_feishu_push_job` | `feishu_push` | llm |

因此 **不要** 把 `invoke_target` 改成裸 `finance_briefings` 或自造的 `go.market.*`：当前运行中的 scheduler 镜像会报 `unmapped invoke_target`，且 Python `sentiment-jobs` 回滚也依赖这些 callable 路径。平台侧 `ListExtraAnalysisJobs` 也按 `module_task.%` 过滤。

若将来要「库内写 Go-native key」，必须先给 `Resolve` 增加裸 job-type 别名、重建并滚动 `sfp-scheduler`，再改库；在那之前保持上表路径。

## 时区

- 代码默认 `SCHEDULER_TZ=Asia/Shanghai`。
- **compose 钉 `SCHEDULER_TZ=UTC`**：与 Python Docker（未设 TZ → UTC）以及现网 `sys_job` 小时字段一致。例：`0 25 7 * * ?` 仍是北京 15:25，不是上海墙钟 07:25。
- 若要把 cron 改成北京墙钟，先改 `sys_job.cron_expression` 再设 `SCHEDULER_TZ=Asia/Shanghai`。

## Misfire

| policy | Python APScheduler | Go |
|--------|--------------------|----|
| `3`（库默认，注释写「放弃」） | `misfire_grace_time≈1e12`，迟到仍跑 | 进程内错过的一拍仍入队一次 |
| `2` | `coalesce=True` | 错过窗口 24h 内入队一次 |
| `1` / 其他 | grace `None`（约 1s） | 迟到 >30s 跳过（累计 `sfp_scheduler_misfire_total` 指标） |

冷启动**不会**把过去 7 天的周期任务全部补入队（避免重启踩踏）。只对**本进程运行期间**错过的 `next` 做一次补发。

## 内存

`sfp-scheduler` slim `mem_limit` **64m**（full 128m），替代 Python scheduler ~384m。
