-- 2026-11-01 新增表（只新增，不改旧表）。所有 algo_* 表由 sfp-algo 定时任务写入，页面只读。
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
  market VARCHAR(10), recommendation VARCHAR(16), horizon INT, version VARCHAR(8),
  n INT, hit_rate DOUBLE, avg_ret DOUBLE, avg_excess DOUBLE, update_time DATETIME,
  PRIMARY KEY (market, recommendation, horizon, version)
) DEFAULT CHARSET=utf8mb4 COMMENT='选股回测汇总：version=v1(10-28前ALL) / v2(按市场)';

CREATE TABLE IF NOT EXISTS algo_symbol_sentiment (
  symbol VARCHAR(32), market VARCHAR(10), as_of DATE, name VARCHAR(128), score DOUBLE, news_count INT,
  last_title VARCHAR(512), update_time DATETIME, PRIMARY KEY (symbol, as_of), KEY ix_ass_asof (as_of, score)
) DEFAULT CHARSET=utf8mb4 COMMENT='个股舆情分 -100~100，近 72h 时间衰减';

CREATE TABLE IF NOT EXISTS algo_sentiment_price_corr (
  market VARCHAR(10), window_days INT, n INT, corr_same DOUBLE, corr_next DOUBLE, hit_next DOUBLE, update_time DATETIME,
  PRIMARY KEY (market, window_days)
) DEFAULT CHARSET=utf8mb4 COMMENT='大盘舆情分与指数涨跌相关性（当日/次日）';

CREATE TABLE IF NOT EXISTS algo_news_event (
  symbol VARCHAR(32), day DATE, market VARCHAR(10), name VARCHAR(128), news_count INT, baseline DOUBLE, ratio DOUBLE,
  sample_title VARCHAR(512), update_time DATETIME, PRIMARY KEY (symbol, day)
) DEFAULT CHARSET=utf8mb4 COMMENT='个股资讯量突增事件（当日 ≥ 3×7日均值 且 ≥3 条）';

CREATE TABLE IF NOT EXISTS algo_heat_anomaly (
  market VARCHAR(10), trade_date VARCHAR(10), symbol VARCHAR(32), name VARCHAR(128), change_pct DOUBLE,
  volume_ratio DOUBLE, turnover DOUBLE, turnover_z DOUBLE, score DOUBLE, update_time DATETIME,
  PRIMARY KEY (market, trade_date, symbol), KEY ix_aha_date (trade_date, market, score)
) DEFAULT CHARSET=utf8mb4 COMMENT='热度异动：量比≥2.5 且成交额 Z≥2';

CREATE TABLE IF NOT EXISTS algo_rating_change (
  id BIGINT PRIMARY KEY COMMENT '= research_company_rating_version.id', symbol VARCHAR(32), version_no INT,
  old_rating VARCHAR(32), new_rating VARCHAR(32), old_score DOUBLE, new_score DOUBLE, direction VARCHAR(8),
  trigger_type VARCHAR(32), change_time DATETIME, notified TINYINT DEFAULT 0, update_time DATETIME,
  KEY ix_arc_time (change_time)
) DEFAULT CHARSET=utf8mb4 COMMENT='美股研究评级变动（up/down），notified 供推送使用';
