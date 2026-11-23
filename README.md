# Smart Finance Platform · 智慧金融分析平台（金融台）

面向美股 / 港股 / A 股的私有化研究与交易辅助平台：行情、舆情、智能选股、量化、交易、AI 研判一体化。
Web 管理端基于 RuoYi-Vue3，后端与任务全部为 Go 服务（Python 运行时已移除，见 [docs/PYTHON-REMOVED.md](./docs/PYTHON-REMOVED.md)），算法信号由独立的 `sfp-algo` 容器产出。

> 本仓库为私有仓库。仓库内不包含任何密钥、密码、Token、Webhook、主机地址；所有运行配置通过环境变量注入，变量名见各 `.env.example`。

## 功能模块

| 模块 | 内容 |
| --- | --- |
| **行情中心** | 三市场行情台、全部股票、K 线（KLineChart 画线）、自选三栏、资金与日历 |
| ├ 市场热度 | 三市场热度榜与 Top50、板块热度 |
| ├ 智能选股 | 指标 + 个股舆情分 + 指数/热度仓位控制的综合评分；按市场独立因子权重；“自学习权重”卡片展示当前权重版本与最近调整结论 |
| └ 美股研究 | 美股个股研究、研报与 AI 研判 |
| **舆情中心** | 中英文资讯 / X 采集、个股舆情分、大盘影响研判、舆情大盘（页面内指数条）、分析历史 |
| **量化** | 因子、IC/IR/分层收益、策略信号、扫描台账；策略档（保守/均衡/进取）按账户绑定 |
| **交易** | 长桥账户 / 持仓 / 委托、盘口、自动交易、风控与紧急停机、通知中心（交易逻辑与选股学习隔离） |
| **AI 管理** | 模型管理、批量研判、LLM 队列（不阻塞 API） |
| **移动端 `/app`** | 同一前端内的手机 H5（舆情 / 信号 / 选股 / 个股 / 研报），路由见 `ruoyi-fastapi-frontend/src/app` |

桌面端顶栏已不再显示全局指数行（为横向导航让位），需要看指数的页面使用页面内自己的指数条。

## 服务架构

```
浏览器 / 手机 /app
      │  HTTPS（Cloudflare Tunnel）
      ▼
 nginx + ruoyi-fastapi-frontend ──► sfp-backend（系统/RBAC/门户 API）
                                 ├► sfp-intel（舆情采集与研判）
                                 ├► data-api（选股/算法/数据查询）
                                 ├► market-read / klineread（行情只读、K 线）
                                 └► trade-api / trade-exec（长桥交易）
 sfp-scheduler（定时入队） ──► Redis 队列 ──► market-worker / quant-worker / notify-worker
 sfp-algo（Python 算法信号） ──► MySQL
 MySQL（主库）· Redis
```

## 目录

| 目录 | 说明 |
| --- | --- |
| `ruoyi-fastapi-frontend/` | 生产 Web 前端（桌面 + 新版移动端 `/app`） |
| `services/sfpshared` | 共享基础库（任务目录 `jobspec`、严格 Fernet / `KeyRing` 加密、MySQL 集群主锁 `leader`、全局/用户停机 `halt`、共享鉴权回退 `rbac`、结构化日志 `logx`、Prometheus `/metrics` & `/readyz`） |
| `services/quantfactor` | 统一量化因子与 $O(N)$ 技术指标库（归一化权重、8 大标准化家族、Alpha101/158） |
| `services/sfp-backend` | 系统、权限、门户 API |
| `services/sfp-intel` | 舆情采集与 AI 研判 |
| `services/data-api` | 选股、算法结果、数据查询 |
| `services/market-read`、`services/klineread` | 行情只读、K 线 |
| `services/trade-api`、`services/trade-exec` | 交易接口与执行 |
| `services/sfp-scheduler` | 定时任务目录与入队 |
| `workers/market-worker` | 行情抓取、日线入库、前复权 |
| `workers/quant-worker` | 因子与量化扫描 |
| `workers/notify-worker` | 选股、LLM、通知、自学习权重（`internal/jobs/learner.go`） |
| `algo/sfp-algo` | 算法信号容器（Python） |
| `sql/` | 增量 SQL（`scripts/sql_migrate.py apply`） |
| `docker-compose*.yml` | 部署编排（基础 + slim overlay；历史主机叠加位于 `deploy/legacy-compose/`） |
| `deploy/` | 部署说明与主从切换方案 |
| `docs/`、`monitoring/`、`scripts/` | 文档、Prometheus/Grafana、运维脚本 |

## 定时任务与自学习

- **美股前复权**：日线按拆股/合股前复权，每天自动检查一次新的拆合股并补复权（港股、A 股暂未复权）。
- **自学习权重**：选股权重存于数据库并带版本号，每次选股记录所用版本。每周六 09:00（北京时间）自动回测最近约 120 个交易日（扣交易成本、无未来数据）；候选需在全期、前半段、后半段都跑赢当前版本才切换，单因子单次最多调一步；新版本上线满 20 天若实盘明显不如预期自动降级回上一版。所有运行记录可回滚。
- **sfp-algo 信号**：独立容器定时生成算法信号写入 MySQL，供选股与研究页使用。
- 盘中行情、选股、舆情分析由 `sfp-scheduler` 入队、各 worker 消费。

## 部署概览

1. 复制环境变量模板并填写真实值（不要提交）：
   ```bash
   cp .env.example .env
   cp .env.dockersentiment.example .env.dockersentiment
   cp ruoyi-fastapi-frontend/.env.docker.example ruoyi-fastapi-frontend/.env.docker
   ```
2. 启动（全栈或 slim overlay，适合 8–16 GiB 主机）：
   ```bash
   docker compose -f docker-compose.sentiment.yml up -d --build
   # 或 slim 内存裁剪版：
   docker compose -f docker-compose.sentiment.yml -f docker-compose.sentiment.slim.yml up -d --build
   ```
3. 增量 SQL：`python3 scripts/sql_migrate.py apply`。不要 `compose down` 重建 MySQL / Redis 数据卷（InfluxDB 已全面下线）。

详见 [docs/DEPLOY.md](./docs/DEPLOY.md)、[docs/SFP-TWO-HOST-DEPLOY.md](./docs/SFP-TWO-HOST-DEPLOY.md)、[docs/SFP-SCHEDULER.md](./docs/SFP-SCHEDULER.md)。

## 主从切换（实施中）

云主机运行约 8 小时会被强制冷却，因此改为单主多备：

- 同一时间只有一台主机运行全部服务（Web、API、定时任务、worker、Redis），其余主机部署好镜像待命。
- 外部轻量监测脚本每分钟检测；主机运行满约 7 小时 20 分钟或连续 3 次检测失败，按顺序唤醒下一台，健康检查通过后切流量与定时任务，旧主机停止。
- 防重复：待命主机醒来不启动定时任务 / worker / AI 分析；这些服务启动前需抢到数据库中的“主节点锁”；每条舆情与选股任务处理前先在数据库中领取。
- 切换告警发送到飞书（Webhook 通过环境变量配置）。

## 近期更新（2026 年 10–11 月）

- **2026-11-23** 完成全仓库一/二/三阶段深度优化：前端 `KlineChart` 按需打包（ECharts chunk 降为 `917.55 kB`）；三大 Worker 区分永久错误（`jobspec.Permanent`）不再刷死信；`sfp-scheduler` 增设长暂停租约栅栏；新增 `sfpshared/httpx` 全栈错误脱敏与回测/批量 AI/任务投递限流；全量 Go 基础镜像与 CI 升级 Go `1.26` + Node `22` + Action SHA 锁定，清零 46 项存量 `golangci-lint` 与全部 `govulncheck` 告警；拆分 8 个 >800 行大文件并补齐 12 个包单元测试；归档历史 compose overlay 至 `deploy/legacy-compose/`、清理 `sq.py`、收窄 `algo.py` 异常并取消 Redis CLI 密码参数；升级 QC 批量 upsert、三市场交易所自然日窗口（`T6`）、数据库节假日表 `market_holiday`（`T13`）及 `sentiment_news` `ngram` 全文索引（`P4a/P4b`）。

- **2026-11-22** 完成全栈安全/交易/量化/运维深度加固与跨服务大重构（详见 [CHANGELOG.md](./CHANGELOG.md) 与 [FIX_CHANGES_20261122.md](./FIX_CHANGES_20261122.md)）：`sfpshared` 统一沉淀 `rbac`（Redis 失配/过期自动回退 MySQL DB 权限表）、`halt`、`logx`、`crypto.KeyRing`（`v2:<kid>`）与集群主锁两阶段原子抢占；`trade-exec` 新增 `TradeContext` 连接池、`lot_size` 港股整手缓存与 `shopspring/decimal` 精确计算；接入 Redis Active/Slow Hash 索引（`active_idx:*`/`slow_idx:llm`）、`reconcile_unknown_orders` 异常委托对账（`job_id=124`）、历史成分股时点快照 `quant_universe_snapshot`、`trade-api` 强类型平台 DTO 与回测防歪曲选项；升级 `gorilla/websocket@v1.5.3` 清零第三方 Go CVE、前端 ESLint 告警清零（`--max-warnings 0`）并补齐 CI 13 模块静态分析与密钥扫描。
- **2026-11-20（终版收口）** 加固 `data-api` Longbridge `AppKey` 脱敏与生产无密钥拒写保护；`market-worker` 彻底移除 InfluxDB Flux 读路径并全仓清理 `mysql_to_influx` 死任务；扩展 `sp_sfp_prune_old_data()` 至 10 张高增长表并接入 5 条 Prometheus 告警规则；全仓 Go 升级 `1.24` 且 CI 全量启用 `-race`；整合 `x_monitor` 舆情来源并将前端 ESLint 存量错误清零（`BUDGET=0`）。
- **2026-11-20（续）** 补齐美股研究全套基础表与 `v_research_latest` 视图、启用 MySQL 定时裁剪事件 `ev_sfp_prune_old_data`、整合开放舆情增强（`/open/sentiment/{market,news,analysis,symbols}` 与 `skip_analysis=0` 早报过滤）及验证码防重放加固。
- **2026-11-20** 全栈深度优化与架构收敛：删除独立门户 `apps/frontend/web-portal/`、移动端仅保留新版 `/app/*`、彻底移除 InfluxDB 依赖；抽取 Go 共享基座 `sfpshared` / `quantfactor` 并增强 `klineread` / `trade-exec`；重修 8 因子/Alpha101、自学习防前视偏差与显著性门控、T+1 无未来函数回测、Fail-Closed 交易护栏、MySQL 集群主锁、数据库幂等 DDL 补全与全栈容器上线验证。
- **2026-11-02** 选股自学习第一期：权重入库与版本化、每周自动回测调权重、20 天实盘自动降级、智能选股页“自学习权重”卡片。
- **2026-11-02** 港股 / A 股改用个股舆情分，热度与指数改为控制仓位；按市场调整因子权重（港股加强趋势回调、A 股加强低波动），美股保持原规则。
- **2026-11-02** 美股日线前复权（修正 1689 次拆合股）并加每日自动检查。
- **2026-11-02** 桌面端移除顶栏全局指数行，适配横向导航。
- **2026-11-01** sfp-algo 算法信号容器上线；智能选股、信号、个股、研报页面优化（含移动端 `/app`）。
- **2026-10** 行情 / 热度数据修复、舆情热度评论修复、MySQL 日线读路径、两主机部署与 slim 内存优化。
- 更早的记录见 [CHANGELOG.md](./CHANGELOG.md)。

## 贡献

功能分支 + Pull Request，禁止直接推 `main`。详见 [CONTRIBUTING.md](./CONTRIBUTING.md)。许可证见 [LICENSE](./LICENSE)。
