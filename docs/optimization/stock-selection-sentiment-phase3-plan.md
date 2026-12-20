# 选股与舆情分析三期（Phase 3）深度优化开发计划

- 状态：已完成
- 编制日期：2026-12-17
- 前置基线：已完成[一期优化](./stock-selection-sentiment-plan.md)与[二期优化](./stock-selection-sentiment-phase2-plan.md)。
- 范围：覆盖算法回测与舆情衰减/辟谣、ML 折内特征收缩门控与双周期归因、Data API 与图谱审批闭环、下游风控熔断与投研工具加固、组合尾部风险平价/相关收缩/稳健中性化/波动率期限预警、舆情聚类 N+1 消除与全市场动态锚点、多源并发采集与深度去重、选股空批次保护/财报控仓/容量封顶、单股/复盘/摘要结构化高危与 ABSA 注入、多角色辩论严格点时防泄漏、因子 QC 面板点时消歧、推荐后可成交净收益追踪、前端双工作台对接以及离线全链路消融基准脚本（共 18 项并行工作包）。
- 红线约束：不修改历史 `sql/*.sql`、不修改 `.env*`、不执行 `docker compose down -v`、不执行 `git push`；新增表/列在老库上均需 fail-closed 或优雅降级。

---

## 1. 三期总目标（18 项并行覆盖）

| 编号 | 工作包 | 核心目标 | 主要模块 |
| --- | --- | --- | --- |
| P3-1 | WP-1 | `algo_pick_backtest` 补齐 `ret_10d`/`bench_10d`，`backtest()` 支持 10D、停牌/跌停延迟卖出与动态冲击成本；`algo_news_event` 与 `algo_rating_change` 跨市场隔离；`symsent()` 周末衰减折算与 `polarity()` 辟谣阻尼 | `sql/fix-20261217-stock-selection-sentiment-phase3.sql`、`algo/sfp-algo/algo.py` |
| P3-2 | WP-2 | ML 模型升级 `p14-v1`：各 Walk-Forward 折内严格仅用 `train_idx` 计算 RankIC 稳定性收缩死特征与负向噪声特征；`ai_ab` 与 `debate_ab` 扩展支持 `horizon IN (5, 10)` | `algo/sfp-algo/ml_ranker.py`、`ml_stats.py` |
| P3-3 | WP-3 | Data API 暴露 `algo_symbol_sentiment` 扩展列及分市场最新日榜单、事件簇扩展列及 `market`/`symbol` 过滤；新增 `/market/algo/debate-ab`、`/market/algo/event-calibration`、`/market/algo/entity-graph`、`/market/algo/entity-graph/candidates` 及 `POST /review` 审批即生效；`stockPickItems` 透传辩论与尾部指标 | `services/data-api` |
| P3-4 | WP-4 | `quant-worker` 与 `trade-api` 舆情熔断器对齐 `revoked=0`、`market` 隔离与港股 4 位规范代码（老库 fail-closed）；`sfp-intel` 修复跨市场 `MAX(as_of)` 吞数据并透传 ABSA 扩展与未撤销实体影响 | `workers/quant-worker`、`services/trade-api`、`services/sfp-intel` |
| P3-5 | WP-5 | 组合构建将对称波动率升级为下行半方差 + 95% CVaR 尾部风险平价，支持候选级 `MaxWeight`，并对短窗口相关系数施加行业先验 Ledoit-Wolf/贝叶斯收缩 | `services/quantfactor/portfolio.go` |
| P3-6 | WP-6 | 彻底消除 `sentiment_cluster.go` 游标内嵌套查询与 1000 次 N+1 查询，改用游标外最多 2 次批量 `IN` 查询；引入 `llm.EntityAnchorDirectory` 动态加载全市场双语别名并扩充 6 类事件主题标签 | `workers/notify-worker/internal/llm/embedding.go`、`internal/jobs/sentiment_cluster.go` |
| P3-7 | WP-7 | 选股修复 `'empty'` 空批次冲掉上期持仓导致的换仓缓冲失效；接入 `research_earnings_calendar` 对未来 `T-2..T+0` 财报标的施加 `MaxWeight=0.12` 控仓；对低流动性小盘票施加重容封顶并接入 `enrichTopPicksWithDebateAt` | `workers/notify-worker/internal/jobs/stock_pick*.go` |
| P3-8 | WP-8 | 多角色辩论实现严格点时入口 `enrichTopPicksWithDebateAt`，历史补跑时按决策日 `asOf` 严谨截断辩论 A/B 门控、ABSA 事件窗及财报 `filed_date`/法定滞后期 | `workers/notify-worker/internal/jobs/debate.go` |
| P3-9 | WP-9 | 根治 `quant-worker` 因子 QC 面板三大前视泄漏（点时基本面版本、分市场舆情上界与 7 天有效期、同日横截面行业热度），消除历史回测污染 | `workers/quant-worker/internal/store/multisource.go` |
| P3-10 | WP-10 | `data-api` `/market/picks/performance` 复合市场键隔离，补充 T+1 停牌/涨停顺延可成交开盘净收益及分市场双边交易成本扣减 | `services/data-api/internal/store/stock_pick_perf.go` |
| P3-11 | WP-11 | `newscollect` 10 源有界并发采集（信号量并发 + 保序归并）提升采集吞吐，强化 URL 追踪参数归一化与财经转载壳剥离去重 | `workers/notify-worker/internal/newscollect/collector.go`、`internal/jobs/news_dedup.go` |
| P3-12 | WP-12 | 单股 AI 诊断与自选股巡检接入近 72h 未撤销 ABSA、ML 预测注入及近 24h 负向高危事件硬性一票否决（禁止给出买入/关注） | `workers/notify-worker/internal/jobs/symbol_analyze.go`、`watchlist.go` |
| P3-13 | WP-13 | 每日市场复盘与个股投研摘要注入高惊喜度、高流速多源 `sentiment_event_cluster` 摘要（严格过滤 `revoked=0` 与市场匹配） | `workers/notify-worker/internal/jobs/ai_digest.go`、`market_review.go` |
| P3-14 | WP-14 | `quantfactor` 市场状态识别升级：新增 `Vol5/Vol20` 波动率期限加速预警与指数-市场广度顶背离自动减仓 | `services/quantfactor/regime.go` |
| P3-15 | WP-15 | `quantfactor` 横截面中性化升级 2 轮 Huber IRLS 抗极端离群回归，并接入 ABSA `surprise`/`novelty`/高危封顶至情绪家族分 | `services/quantfactor/neutralize.go` |
| P3-16 | WP-16 | 前端 API 与舆情监控大屏接入分市场聚类过滤、多源簇摘要与“产业链图谱候选审核”交互面板（批准即同步图谱/驳回下线） | `ruoyi-fastapi-frontend/src/api/market/index.js`、`views/sentiment/dashboard/index.vue` |
| P3-17 | WP-17 | 前端智能选股工作台展示单边换手率、续持数、CVaR95/下行波动、辩论降级对比及财报临近控仓徽章 | `ruoyi-fastapi-frontend/src/views/market/recommendations/index.vue` |
| P3-18 | WP-18 | 离线选股 5 层消融基准（规则→AI→辩论→高危过滤→5D/10D 可成交净收益）与 `1.0x/1.25x/1.50x` 交易成本压力测试 CLI | `scripts/stock_pick_ablation_benchmark.py` |

---

## 2. 三期增量 SQL 契约

新增唯一增量 SQL 文件：`sql/fix-20261217-stock-selection-sentiment-phase3.sql`（严格幂等、`information_schema` 动态预处理、无 `DELIMITER`）：

1. **`algo_pick_backtest`**：幂等新增 `ret_10d DOUBLE NULL`、`bench_10d DOUBLE NULL`。
2. **`algo_news_event`**：若主键尚未包含 `market`，按代码规则回填缺失 `market` 并去重保留最新 `update_time` 后升级主键为 `PRIMARY KEY (market, symbol, day)`，追加索引 `ix_ane_mkt_day (market, day)`。
3. **`algo_rating_change`**：幂等新增 `market VARCHAR(10) NOT NULL DEFAULT 'US'` 及索引 `ix_arc_mkt_time (market, change_time)`。

---

## 3. 并行工作包与文件独占矩阵（18 个子代理）

| 工作包 | 目标项 | 独占文件（严禁越界） |
| --- | --- | --- |
| WP-1 | P3-1 | `sql/fix-20261217-stock-selection-sentiment-phase3.sql`、`algo/sfp-algo/algo.py`、`algo/sfp-algo/test_algo_phase3.py` |
| WP-2 | P3-2 | `algo/sfp-algo/ml_ranker.py`、`algo/sfp-algo/ml_stats.py`、`algo/sfp-algo/test_ml_ranker.py`、`algo/sfp-algo/test_ml_ranker_phase3.py` |
| WP-3 | P3-3 | `services/data-api/cmd/data-api/main.go`、`services/data-api/internal/handlers/algo.go`、`services/data-api/internal/handlers/algo_phase3.go`、`services/data-api/internal/handlers/algo_phase3_test.go`、`services/data-api/internal/store/stock_pick.go` |
| WP-4 | P3-4 | `workers/quant-worker/internal/jobs/repo.go`、`workers/quant-worker/internal/jobs/jobs_test.go`、`services/trade-api/internal/platform/repo.go`、`services/trade-api/internal/platform/service_test.go`、`services/sfp-intel/internal/store/open_sentiment.go`、`services/sfp-intel/internal/store/context.go`、`services/sfp-intel/internal/store/tools.go`、`services/sfp-intel/internal/store/phase3_sentiment_test.go` |
| WP-5 | P3-5 | `services/quantfactor/portfolio.go`、`services/quantfactor/portfolio_test.go` |
| WP-6 | P3-6 | `workers/notify-worker/internal/llm/embedding.go`、`workers/notify-worker/internal/llm/embedding_test.go`、`workers/notify-worker/internal/jobs/sentiment_cluster.go`、`workers/notify-worker/internal/jobs/sentiment_cluster_test.go`、`workers/notify-worker/internal/jobs/sentiment_cluster_phase3_test.go` |
| WP-7 | P3-7 | `workers/notify-worker/internal/jobs/stock_pick.go`、`workers/notify-worker/internal/jobs/stock_pick_portfolio.go`、`workers/notify-worker/internal/jobs/stock_pick_multisource.go`、`workers/notify-worker/internal/jobs/stock_pick_phase3_test.go` |
| WP-8 | P3-8 | `workers/notify-worker/internal/jobs/debate.go`、`workers/notify-worker/internal/jobs/debate_test.go` |
| WP-9 | P3-9 | `workers/quant-worker/internal/store/multisource.go`、`workers/quant-worker/internal/store/multisource_phase3_test.go` |
| WP-10 | P3-10 | `services/data-api/internal/store/stock_pick_perf.go`、`services/data-api/internal/store/stock_pick_perf_phase3_test.go` |
| WP-11 | P3-11 | `workers/notify-worker/internal/newscollect/collector.go`、`workers/notify-worker/internal/newscollect/collector_test.go`、`workers/notify-worker/internal/jobs/news_dedup.go`、`workers/notify-worker/internal/jobs/news_dedup_test.go` |
| WP-12 | P3-12 | `workers/notify-worker/internal/jobs/symbol_analyze.go`、`workers/notify-worker/internal/jobs/watchlist.go`、`workers/notify-worker/internal/jobs/symbol_watchlist_phase3_test.go` |
| WP-13 | P3-13 | `workers/notify-worker/internal/jobs/ai_digest.go`、`workers/notify-worker/internal/jobs/market_review.go`、`workers/notify-worker/internal/jobs/digest_review_phase3_test.go` |
| WP-14 | P3-14 | `services/quantfactor/regime.go`、`services/quantfactor/regime_test.go` |
| WP-15 | P3-15 | `services/quantfactor/neutralize.go`、`services/quantfactor/neutralize_test.go` |
| WP-16 | P3-16 | `ruoyi-fastapi-frontend/src/api/market/index.js`、`ruoyi-fastapi-frontend/src/views/sentiment/dashboard/index.vue` |
| WP-17 | P3-17 | `ruoyi-fastapi-frontend/src/views/market/recommendations/index.vue` |
| WP-18 | P3-18 | `scripts/stock_pick_ablation_benchmark.py`、`scripts/test_phase3_scripts.py` |

---

## 4. 验收标准

1. **全仓 Go 模块**：全部 13 个 Go 模块执行 `go vet ./... && go test -race -count=1 ./...` 均通过，零编译错误与数据竞态。
2. **Python 单测**：`algo/sfp-algo` 与 `scripts/` 全部单测均通过（含一期、二期与三期全部新增单测）。
3. **前端验证**：若本地依赖就绪，完成前端语法/构建验证；所有新接口及新字段具备可选链与空态兼容。
4. **静态门禁与迁移预检**：`python3 scripts/repo_guard.py` 输出 `repo_guard: ok (full)`，`python3 scripts/sql_migrate.py apply --dry-run` 正常识别三期 SQL 文件，`git diff --check` 无告警，且未改动任何历史 `sql/*.sql` 或 `.env*`。
