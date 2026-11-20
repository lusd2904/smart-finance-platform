-- 2026-11-01 新增表（只新增，不改旧表）。所有 algo_* 表由 sfp-algo 定时任务写入，页面只读。
-- 2026-11-19 升级：扩展 backtest_summary/corr 统计指标，补全 algo_model_versions 与 algo_learner_runs DDL。
CREATE TABLE IF NOT EXISTS sentiment_news_dropped (
  news_id BIGINT PRIMARY KEY, source VARCHAR(64), title VARCHAR(512), content MEDIUMTEXT, url VARCHAR(1024),
  pub_time DATETIME, uniq_hash VARCHAR(128), create_time DATETIME,
  drop_reason VARCHAR(32), drop_time DATETIME, KEY ix_drop_time (drop_time)
) DEFAULT CHARSET=utf8mb4 COMMENT='补不上的舆情（超 72h 未分析/失败 3 次）归档';

CREATE TABLE IF NOT EXISTS algo_pick_backtest (
  item_id BIGINT PRIMARY KEY, pick_id BIGINT, trade_date VARCHAR(10), market VARCHAR(10), session_type VARCHAR(16),
  symbol VARCHAR(32), name VARCHAR(128), recommendation VARCHAR(16), pick_score DOUBLE, entry_price DOUBLE,
  ret_1d DOUBLE, ret_5d DOUBLE, ret_20d DOUBLE, bench_1d DOUBLE, bench_5d DOUBLE, bench_20d DOUBLE,
  update_time DATETIME, KEY ix_apb_date (trade_date, market)
) DEFAULT CHARSET=utf8mb4 COMMENT='选股逐只回测（收益单位 %）';

CREATE TABLE IF NOT EXISTS algo_pick_backtest_summary (
  market VARCHAR(10), recommendation VARCHAR(16), horizon INT, version VARCHAR(24),
  n INT, hit_rate DOUBLE, avg_ret DOUBLE, avg_excess DOUBLE,
  median_ret DOUBLE NULL COMMENT '中位数收益(%)',
  profit_loss_ratio DOUBLE NULL COMMENT '盈亏比(平均盈利/平均亏损)',
  ret_std DOUBLE NULL COMMENT '收益样本标准差(%)',
  excess_ir DOUBLE NULL COMMENT '单期超额信息比率(avg_excess/std_excess)',
  update_time DATETIME,
  PRIMARY KEY (market, recommendation, horizon, version)
) DEFAULT CHARSET=utf8mb4 COMMENT='选股回测汇总：version=v1(10-28前ALL) / v2(按市场) / v2-m{ver}(关联自学习模型版本)';
-- 存量库幂等升级参考（若旧表已存在且缺新列，按需手工执行；algo.py 会自动探测列存在性并向后兼容）：
-- ALTER TABLE algo_pick_backtest_summary MODIFY COLUMN version VARCHAR(24);
-- ALTER TABLE algo_pick_backtest_summary
--   ADD COLUMN median_ret DOUBLE NULL COMMENT '中位数收益(%)' AFTER avg_excess,
--   ADD COLUMN profit_loss_ratio DOUBLE NULL COMMENT '盈亏比(平均盈利/平均亏损)' AFTER median_ret,
--   ADD COLUMN ret_std DOUBLE NULL COMMENT '收益样本标准差(%)' AFTER profit_loss_ratio,
--   ADD COLUMN excess_ir DOUBLE NULL COMMENT '单期超额信息比率' AFTER ret_std;

CREATE TABLE IF NOT EXISTS algo_symbol_sentiment (
  symbol VARCHAR(32), market VARCHAR(10), as_of DATE, name VARCHAR(128), score DOUBLE, news_count INT,
  last_title VARCHAR(512), update_time DATETIME, PRIMARY KEY (symbol, as_of), KEY ix_ass_asof (as_of, score)
) DEFAULT CHARSET=utf8mb4 COMMENT='个股舆情分 -100~100，近 72h 时间衰减+贝叶斯收缩，保留 210 天覆盖自学习 120 交易日';

CREATE TABLE IF NOT EXISTS algo_sentiment_price_corr (
  market VARCHAR(10), window_days INT, n INT, corr_same DOUBLE, corr_next DOUBLE, hit_next DOUBLE,
  spearman_same DOUBLE NULL COMMENT '当日 Spearman 秩相关',
  spearman_next DOUBLE NULL COMMENT '次日 Spearman 秩相关',
  t_stat_same DOUBLE NULL COMMENT '当日 Pearson t 统计量',
  t_stat_next DOUBLE NULL COMMENT '次日 Pearson t 统计量',
  update_time DATETIME,
  PRIMARY KEY (market, window_days)
) DEFAULT CHARSET=utf8mb4 COMMENT='大盘舆情分与指数涨跌相关性（按收盘时刻切分，min_n>=10 及 t-stat 显著性过滤）';
-- 存量库幂等升级参考（algo.py 自动兼容未加列的老表）：
-- ALTER TABLE algo_sentiment_price_corr
--   ADD COLUMN spearman_same DOUBLE NULL AFTER hit_next,
--   ADD COLUMN spearman_next DOUBLE NULL AFTER spearman_same,
--   ADD COLUMN t_stat_same DOUBLE NULL AFTER spearman_next,
--   ADD COLUMN t_stat_next DOUBLE NULL AFTER t_stat_same;

CREATE TABLE IF NOT EXISTS algo_news_event (
  symbol VARCHAR(32), day DATE, market VARCHAR(10), name VARCHAR(128), news_count INT, baseline DOUBLE, ratio DOUBLE,
  sample_title VARCHAR(512), update_time DATETIME, PRIMARY KEY (symbol, day)
) DEFAULT CHARSET=utf8mb4 COMMENT='个股资讯量突增事件（标题去重后 当日 ≥ 3×7日均值 且 ≥3 条）';

CREATE TABLE IF NOT EXISTS algo_heat_anomaly (
  market VARCHAR(10), trade_date VARCHAR(10), symbol VARCHAR(32), name VARCHAR(128), change_pct DOUBLE,
  volume_ratio DOUBLE, turnover DOUBLE, turnover_z DOUBLE, score DOUBLE, update_time DATETIME,
  PRIMARY KEY (market, trade_date, symbol), KEY ix_aha_date (trade_date, market, score)
) DEFAULT CHARSET=utf8mb4 COMMENT='热度异动：量比≥2.5 且个股相对自身 20 日对数成交额 Z≥2';

CREATE TABLE IF NOT EXISTS algo_rating_change (
  id BIGINT PRIMARY KEY COMMENT '= research_company_rating_version.id', symbol VARCHAR(32), version_no INT,
  old_rating VARCHAR(32), new_rating VARCHAR(32), old_score DOUBLE, new_score DOUBLE, direction VARCHAR(8),
  trigger_type VARCHAR(32), change_time DATETIME, notified TINYINT DEFAULT 0, update_time DATETIME,
  KEY ix_arc_time (change_time)
) DEFAULT CHARSET=utf8mb4 COMMENT='美股研究评级变动（up/down），notified 供推送使用';

CREATE TABLE IF NOT EXISTS algo_model_versions (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  learner VARCHAR(64) NOT NULL COMMENT '学习器标识，如 pick_weights',
  market VARCHAR(10) NOT NULL COMMENT '市场 US/HK/CN',
  version INT NOT NULL COMMENT '同 learner+market 递增版本号',
  params JSON NOT NULL COMMENT '模型参数 JSON（preset/weights/scoringRule）',
  active TINYINT(1) NOT NULL DEFAULT 0 COMMENT '是否当前生效（每 learner+market 仅一条为 1）',
  prev_id BIGINT NULL COMMENT '上一版本 id，供监控回退使用',
  reason VARCHAR(512) NULL COMMENT '切换/创建原因',
  bt_metrics JSON NULL COMMENT '回测评估指标 JSON（all/h1/h2）',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  activated_at DATETIME NULL,
  demoted_at DATETIME NULL,
  UNIQUE KEY uk_amv_learner_mkt_ver (learner, market, version),
  KEY ix_amv_active (learner, market, active)
) DEFAULT CHARSET=utf8mb4 COMMENT='自学习模型版本表（由 notify-worker learner 维护）';

CREATE TABLE IF NOT EXISTS algo_learner_runs (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  learner VARCHAR(64) NOT NULL COMMENT '学习器标识，如 pick_weights',
  market VARCHAR(10) NOT NULL COMMENT '市场 US/HK/CN',
  mode VARCHAR(16) NOT NULL COMMENT '运行模式：tune / monitor',
  dry_run TINYINT(1) NOT NULL DEFAULT 0 COMMENT '是否试跑',
  active_id BIGINT NULL COMMENT '运行时当前生效版本 id',
  decision VARCHAR(32) NOT NULL COMMENT '决策：keep/switch/would_switch/ok/demote/would_demote',
  chosen_id BIGINT NULL COMMENT '选中/回退目标版本 id',
  reason VARCHAR(512) NULL COMMENT '决策说明',
  window_days INT NULL DEFAULT 0 COMMENT '评估交易日数',
  candidates JSON NULL COMMENT '候选集回测详情 JSON',
  run_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  KEY ix_alr_mkt_id (market, id),
  KEY ix_alr_run_at (run_at)
) DEFAULT CHARSET=utf8mb4 COMMENT='自学习运行日志表（由 notify-worker learner 写入）';
