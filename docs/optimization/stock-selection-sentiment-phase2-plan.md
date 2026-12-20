# 选股与舆情分析二期优化开发计划（P0 + P1 + P2）

- 状态：已完成
- 编制日期：2026-12-17
- 前置基线：已完成一期（点时股票池、净收益与成交成本、历史门控上界、空时间修复、ABSA 持久队列、证券目录核验、跨市场主键与事件版本化撤销），详见 [stock-selection-sentiment-plan.md](./stock-selection-sentiment-plan.md)。
- 范围：选股多通道召回、高危事件直通否决、换仓缓冲与换手控制、ML 富特征与自适应融合、自学习器多源化与点时对齐、多角色辩论证据增强与独立 A/B 归因、补分析打通 ABSA 队列、官方公告源深度解析、跨语种实体锚点聚类与多源摘要、动态混权、产业链图谱半自动挖掘与事件收益校准。
- 红线约束：不修改历史 `sql/*.sql`、不修改 `.env*`、不执行 `docker compose down -v`、不执行 `git push`；新表/新列在老库上均需 fail-closed 或优雅降级。

---

## 1. 二期总目标（10 项全覆盖）

| 优先级 | 编号 | 核心目标 | 主要模块 |
| --- | --- | --- | --- |
| P0 | P0-1 | 补分析通道打通事件聚类与 ABSA 持久队列，晚到/限流/补跑公告不再漏出高危预警与实体情绪 | `workers/notify-worker/internal/jobs/sentiment_backfill.go` |
| P0 | P0-2 | 线上选股接入近 24h `sentiment_entity_impact` 高危事件直通否决（过滤 `revoked=0`、兼容旧库），杜绝刚爆雷标的入选榜单 | `workers/notify-worker/internal/jobs/stock_pick.go`、`stock_pick_multisource.go` |
| P0 | P0-3 | 组合构建加入换仓缓冲带（Rebalance Buffer）与换手惩罚，显著压降边界抖动导致的无效换手与成本损耗 | `services/quantfactor/portfolio.go`、`workers/notify-worker/internal/jobs/stock_pick_portfolio.go` |
| P1 | P1-4 | ML 排序特征扩展至 ABSA 富信号（`surprise`/`novelty`/`propagated_score`/`divergence`/`high_risk_count`）+ 市场/行业相对强弱 + PEAD（财报后漂移）+ 波动率压缩；Ridge/LGBM 与 5D/10D 融合权重按市场/Regime 折内自适应 | `algo/sfp-algo/ml_ranker.py`、`ml_stats.py`、`workers/notify-worker/internal/jobs/stock_pick_ml.go` |
| P1 | P1-5 | 选股候选池升级为多通道召回（成交额热度 + 重点池 + ML 通道 + 基本面/财报预期差通道 + ABSA 正向催化通道），打破纯热度拥挤陷阱 | `workers/notify-worker/internal/jobs/stock_pick.go`、`stock_pick_multisource.go` |
| P1 | P1-6 | 已有高质量 `done` 级 ABSA 实体情感时动态降低词典分混权（如 0.90 ABSA + 0.10 词典，强惊喜/高危事件 1.00 ABSA），无 ABSA 时仍由词典保底，降低双实体与否定句噪音 | `algo/sfp-algo/algo.py` |
| P2 | P2-7 | 选股自学习器 `learner.go` 移除按月预筛前视，接入点时股票池与分市场滑点/冲击净收益模型，并扩展为同时优化多源因子（fundamental / sentiment / sectorFlow）权重配比 | `workers/notify-worker/internal/jobs/learner.go`、`learner_eval.go` |
| P2 | P2-8 | 官方公告源深度结构化解析（SEC 8-K Item 分类与正文关键摘要、CIK->Ticker 精确映射、Form 4 区分 10b5-1 例行计划与公开市场高管集群增减持、HKEX/巨潮弱标题分类与正文摘要增强）+ 跨语种实体锚点聚类与多源簇摘要合成 | `workers/notify-worker/internal/newscollect/filings.go`、`workers/notify-worker/internal/llm/embedding.go`、`workers/notify-worker/internal/jobs/sentiment_cluster.go` |
| P2 | P2-9 | 多角色辩论（`debate.go`）直接注入结构化 ABSA 事件与 XBRL/财报同比证据；落库辩论前/后建议，并建立独立的 `algo_debate_ab_attribution` 净 Alpha 归因与自动降级门控 | `workers/notify-worker/internal/jobs/debate.go`、`stock_pick.go`、`algo/sfp-algo/ml_ranker.py` |
| P2 | P2-10 | 产业链图谱半自动扩容（基于 ABSA 共现 `upstream`/`downstream`/`competitor` + 收益残差相关性写入 `symbol_entity_graph_candidate` 审核池并支持已批准边自动生效）+ 基于真实 1/5/10 日行业中性超额收益校准事件半衰期与权重 | `algo/sfp-algo/algo.py`、`scripts/sentiment_return_calibration.py` |

---

## 2. 统一幂等增量 SQL 契约

新增唯一迁移文件：`sql/fix-20261217-stock-selection-sentiment-phase2.sql`（严格遵守 `repo_guard.py` 规范：无 `DELIMITER`、`IF NOT EXISTS` + `InnoDB` + `utf8mb4`、所有 `ALTER TABLE` 通过 `information_schema` 动态预处理实现幂等）：

1. **`algo_debate_ab_attribution`**（表）：按 `(market, horizon, as_of)` 记录辩论前 vs 辩论后增量净 Alpha、配对 t 统计量、p 值、`debate_degraded` 与降级原因。
2. **`symbol_entity_graph_candidate`**（表）：按 `(src_market, src_symbol, dst_market, dst_symbol, relation_type)` 记录半自动挖掘的产业链/竞品候选边、共现次数、收益残差相关性、建议权重、证据 JSON 与审核状态（`pending`/`approved`/`rejected`）。
3. **`symbol_entity_graph` 升级**：幂等升级唯一键为跨市场复合键 `uk_seg_mkt_edge (src_market, src_symbol, dst_market, dst_symbol, relation_type)`，新增 `source VARCHAR(32) NULL DEFAULT 'manual'`。
4. **`sentiment_event_calibration`**（表）：按 `(market, event_type, as_of)` 记录基于真实 1/5/10 日超额收益回归校准的样本数、收益均值、t 统计量、推荐权重与推荐半衰期。
5. **`algo_symbol_sentiment` 扩展列**：`absa_surprise DOUBLE NULL`、`absa_novelty DOUBLE NULL`、`absa_done_count INT NULL`、`high_risk_count INT NULL`。
6. **`market_stock_pick_item` 扩展列**：`pre_debate_recommendation VARCHAR(16) NULL`、`debate_verdict VARCHAR(32) NULL`、`debate_downgraded TINYINT(1) NOT NULL DEFAULT 0`。
7. **`sentiment_event_cluster` 扩展列**：`entity_anchors_json VARCHAR(1000) NULL`、`multi_source_summary MEDIUMTEXT NULL`。

---

## 3. 并行工作包与严格文件隔离矩阵（10 个子代理）

| 工作包 | 目标项 | 独占文件（严禁越界） |
| --- | --- | --- |
| WP-1 SQL 与收益校准脚本 | SQL 契约 + P2-10 CLI | `sql/fix-20261217-stock-selection-sentiment-phase2.sql`、`scripts/sentiment_return_calibration.py`、`scripts/test_phase2_scripts.py` |
| WP-2 组合换仓缓冲带 | P0-3（组合算法层） | `services/quantfactor/portfolio.go`、`services/quantfactor/portfolio_test.go` |
| WP-3 选股高危否决、多通道召回与缓冲接入 | P0-2 + P0-3 + P1-5 + P1-4（Go） | `workers/notify-worker/internal/jobs/stock_pick.go`、`stock_pick_portfolio.go`、`stock_pick_ml.go`、`stock_pick_multisource.go`、`stock_pick_phase2_test.go` |
| WP-4 ML 富特征、自适应融合与辩论 A/B 归因 | P1-4（Python）+ P2-9（Python） | `algo/sfp-algo/ml_ranker.py`、`algo/sfp-algo/ml_stats.py`、`algo/sfp-algo/test_ml_ranker_phase2.py` |
| WP-5 自学习器点时/净收益/多源化 | P2-7 | `workers/notify-worker/internal/jobs/learner.go`、`learner_eval.go`、`learner_phase2_test.go` |
| WP-6 多角色辩论结构化证据与独立降级门控 | P2-9（Go） | `workers/notify-worker/internal/jobs/debate.go`、`debate_test.go` |
| WP-7 补分析打通 ABSA 队列 | P0-1 | `workers/notify-worker/internal/jobs/sentiment_backfill.go`、`sentiment_backfill_cluster_test.go` |
| WP-8 官方公告深度解析 | P2-8（采集侧） | `workers/notify-worker/internal/newscollect/filings.go`、`filings_test.go` |
| WP-9 跨语种实体锚点聚类与多源摘要 | P2-8（聚类侧） | `workers/notify-worker/internal/llm/embedding.go`、`embedding_test.go`、`workers/notify-worker/internal/jobs/sentiment_cluster.go`、`sentiment_cluster_phase2_test.go` |
| WP-10 动态混权、图谱挖掘与校准权重读取 | P1-6 + P2-10（Python） | `algo/sfp-algo/algo.py`、`algo/sfp-algo/test_algo_phase2.py` |

---

## 4. 关键接口与向后兼容契约

1. `quantfactor.PortfolioOptions` 新增零值安全字段：`PriorHoldings map[string]float64`、`RebalanceBuffer float64`、`TurnoverPenalty float64`；`PortfolioAllocation` 新增 `Retained bool`；`PortfolioResult` 新增 `TurnoverRate float64`、`RetainedCount int`。零值时与既有行为完全等价。
2. `Service.enrichTopPicksWithDebate(ctx, mkt, picked)` 签名保持不变：内部读取 `algo_debate_ab_attribution`（按市场 fail-open/自动降级：若 `debate_degraded=1` 则仅保留解释与风险提示，不改写建议等级），内部加载近 48h `sentiment_entity_impact`（`revoked=0`）及最新 `research_company_financials` 注入证据池，并在 `row`/`metrics` 记录 `preDebateRecommendation`、`debateVerdict`、`debateDowngraded`。
3. `sentiment_backfill.go` 在批分析落库后，将本次批次内有效新闻转为 `[]unanalyzedNews` 并调用既有 `s.ClusterAndAnalyzeEvents(ctx, clusterRows, candidates)`（独立超时保护，聚类失败不回滚已入库的补分析记录）。
4. 所有新增 SQL 列和表在读写时均检测缺失表/列（1146 / 1054 或 `_table_columns`），确保未执行二期迁移的存量环境零中断运行。

---

## 5. 测试与全仓验收标准

1. **P0 验收**：补分析成功批次触发聚类与 ABSA 入队；选股直接过滤近 24h 未撤销高危实体（不等待 `algo.py` 定时重算）；组合构建在旧持仓与新候选分差低于缓冲带时优先保留旧持仓并准确统计换手率。
2. **P1 验收**：ML 特征矩阵包含 ABSA 富特征、相对强弱、PEAD、波动率压缩且全部通过点时防泄漏测试；折内自适应 Ridge/LGBM 权重不偷看外层 OOS 折；选股多通道召回产出各通道来源统计且遵守流动性/高危/ST 过滤；已有 `done` ABSA 时动态降低词典混权，无 ABSA 时词典保底不变。
3. **P2 验收**：`learner.go` 无整月前视、接入动态冲击成本并支持多源因子候选；SEC 8-K/Form 4 精确区分 Item 与 10b5-1 减持并支持 CIK->Ticker 映射；中英文同实体锚点事件正确聚簇并合成多源摘要；辩论证据含 ABSA 与财报项、`debate_degraded=1` 时禁止覆写建议且 Python 独立计算辩论增量 Alpha；图谱半自动挖掘与收益校准脚本有完整 SQLite 端到端单测。
4. **全仓验证**：全部 Go modules `go vet ./... && go test -race ./...`、`algo/sfp-algo` 与 `scripts/` 全部 Python 单测、`python3 scripts/repo_guard.py`、`python3 scripts/sql_migrate.py apply --dry-run` 全部通过。
