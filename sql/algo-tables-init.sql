-- 同步 algo/sfp-algo/schema.sql 的全部衍生算法结果表（幂等 CREATE TABLE IF NOT EXISTS）
-- 保证全新环境通过 scripts/sql_migrate.py apply 即可完整初始化 sfp-algo 依赖表，消除表不存在报错。

CREATE TABLE IF NOT EXISTS sentiment_news_dropped (
  news_id BIGINT PRIMARY KEY,
  source VARCHAR(64),
  title VARCHAR(512),
  content MEDIUMTEXT,
  url VARCHAR(1024),
  pub_time DATETIME,
  uniq_hash VARCHAR(128),
  create_time DATETIME,
  drop_reason VARCHAR(32),
  drop_time DATETIME,
  KEY ix_drop_time (drop_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='补不上的舆情归档表';

CREATE TABLE IF NOT EXISTS algo_pick_backtest (
  item_id BIGINT PRIMARY KEY,
  pick_id BIGINT,
  trade_date VARCHAR(10),
  market VARCHAR(10),
  session_type VARCHAR(16),
  symbol VARCHAR(32),
  name VARCHAR(128),
  recommendation VARCHAR(16),
  pick_score DOUBLE,
  entry_price DOUBLE,
  ret_1d DOUBLE,
  ret_5d DOUBLE,
  ret_20d DOUBLE,
  bench_1d DOUBLE,
  bench_5d DOUBLE,
  bench_20d DOUBLE,
  update_time DATETIME,
  KEY ix_apb_date (trade_date, market)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='选股逐只回测（收益单位 %）';

CREATE TABLE IF NOT EXISTS algo_pick_backtest_summary (
  market VARCHAR(10),
  recommendation VARCHAR(16),
  horizon INT,
  version VARCHAR(24),
  n INT,
  hit_rate DOUBLE,
  avg_ret DOUBLE,
  avg_excess DOUBLE,
  median_ret DOUBLE NULL COMMENT '中位数收益(%)',
  profit_loss_ratio DOUBLE NULL COMMENT '盈亏比',
  ret_std DOUBLE NULL COMMENT '收益样本标准差(%)',
  excess_ir DOUBLE NULL COMMENT '单期超额信息比率',
  update_time DATETIME,
  PRIMARY KEY (market, recommendation, horizon, version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='选股回测汇总表';

CREATE TABLE IF NOT EXISTS algo_symbol_sentiment (
  symbol VARCHAR(32),
  market VARCHAR(10),
  as_of DATE,
  name VARCHAR(128),
  score DOUBLE,
  news_count INT,
  last_title VARCHAR(512),
  update_time DATETIME,
  PRIMARY KEY (symbol, as_of),
  KEY ix_ass_asof (as_of, score)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='个股舆情分 -100~100';

CREATE TABLE IF NOT EXISTS algo_sentiment_price_corr (
  market VARCHAR(10),
  window_days INT,
  n INT,
  corr_same DOUBLE,
  corr_next DOUBLE,
  hit_next DOUBLE,
  spearman_same DOUBLE NULL COMMENT '当日 Spearman 秩相关',
  spearman_next DOUBLE NULL COMMENT '次日 Spearman 秩相关',
  t_stat_same DOUBLE NULL COMMENT '当日 Pearson t 统计量',
  t_stat_next DOUBLE NULL COMMENT '次日 Pearson t 统计量',
  update_time DATETIME,
  PRIMARY KEY (market, window_days)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='大盘舆情与指数涨跌相关性';

CREATE TABLE IF NOT EXISTS algo_news_event (
  symbol VARCHAR(32),
  day DATE,
  market VARCHAR(10),
  name VARCHAR(128),
  news_count INT,
  baseline DOUBLE,
  ratio DOUBLE,
  sample_title VARCHAR(512),
  update_time DATETIME,
  PRIMARY KEY (symbol, day)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='个股资讯量突增事件表';

CREATE TABLE IF NOT EXISTS algo_heat_anomaly (
  market VARCHAR(10),
  trade_date VARCHAR(10),
  symbol VARCHAR(32),
  name VARCHAR(128),
  change_pct DOUBLE,
  volume_ratio DOUBLE,
  turnover DOUBLE,
  turnover_z DOUBLE,
  score DOUBLE,
  update_time DATETIME,
  PRIMARY KEY (market, trade_date, symbol),
  KEY ix_aha_date (trade_date, market, score)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='热度异动表';

CREATE TABLE IF NOT EXISTS algo_rating_change (
  id BIGINT PRIMARY KEY,
  symbol VARCHAR(32),
  version_no INT,
  old_rating VARCHAR(32),
  new_rating VARCHAR(32),
  old_score DOUBLE,
  new_score DOUBLE,
  direction VARCHAR(8),
  trigger_type VARCHAR(32),
  change_time DATETIME,
  notified TINYINT DEFAULT 0,
  update_time DATETIME,
  KEY ix_arc_time (change_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='研究评级变动表';

CREATE TABLE IF NOT EXISTS research_company_rating_version (
  id BIGINT NOT NULL AUTO_INCREMENT,
  symbol VARCHAR(32) NOT NULL,
  version_no INT NOT NULL,
  batch_id BIGINT NULL,
  rating_id BIGINT NULL,
  trigger_type VARCHAR(32) NULL,
  source_accession VARCHAR(64) NULL,
  source_url VARCHAR(512) NULL,
  task_id BIGINT NULL,
  rating VARCHAR(32) NULL,
  total_score DOUBLE NULL,
  score_valuation DOUBLE NULL,
  score_growth DOUBLE NULL,
  score_financial DOUBLE NULL,
  score_return DOUBLE NULL,
  score_moat DOUBLE NULL,
  score_catalyst DOUBLE NULL,
  hard_flaw TEXT NULL,
  account_rule VARCHAR(128) NULL,
  conclusion TEXT NULL,
  action_plan TEXT NULL,
  target_price DOUBLE NULL,
  price DOUBLE NULL,
  result_json MEDIUMTEXT NULL,
  content_md MEDIUMTEXT NULL,
  model VARCHAR(128) NULL,
  prompt_key VARCHAR(64) NULL,
  prompt_version VARCHAR(32) NULL,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_rcrv_sym_ver (symbol, version_no)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='美股研究评级版本历史表';
