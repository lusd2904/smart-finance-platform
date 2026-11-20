-- 核心运行时基础表 DDL（补全早年由旧后端 ORM 隐式创建的表结构，保证全新 MySQL 8.0 从零部署幂等可用）
-- 本文件按字母序排在增量 SQL 首位（00-*），在各 ALTER / INSERT 增量之前执行。
-- 全部采用 CREATE TABLE IF NOT EXISTS，对存量环境安全无侵入。

CREATE TABLE IF NOT EXISTS sentiment_ai_config (
  config_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '配置ID',
  max_news_per_round INT NOT NULL DEFAULT 20 COMMENT '单轮最大分析条数',
  auto_analyze CHAR(1) NOT NULL DEFAULT '1' COMMENT '自动分析开关(0关 1开)',
  enabled_sources VARCHAR(500) NULL COMMENT '启用资讯源(逗号分隔)',
  base_url VARCHAR(255) NULL COMMENT '[已废弃]旧AI Base URL',
  api_key VARCHAR(255) NULL COMMENT '[已废弃]旧AI API Key',
  model_name VARCHAR(100) NULL COMMENT '[已废弃]旧AI模型名',
  temperature FLOAT NULL DEFAULT 0.2 COMMENT '[已废弃]温度',
  update_by VARCHAR(64) NULL COMMENT '更新者',
  update_time DATETIME NULL COMMENT '更新时间',
  PRIMARY KEY (config_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='舆情分析运行配置表';

CREATE TABLE IF NOT EXISTS sentiment_news (
  news_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '资讯ID',
  source VARCHAR(64) NOT NULL COMMENT '来源',
  title VARCHAR(512) NOT NULL COMMENT '标题',
  content MEDIUMTEXT NULL COMMENT '正文',
  url VARCHAR(1024) NULL COMMENT '原文链接',
  pub_time DATETIME NULL COMMENT '发布时间',
  uniq_hash VARCHAR(64) NOT NULL COMMENT '去重哈希',
  analyzed CHAR(1) NOT NULL DEFAULT '0' COMMENT '是否已分析(0否 1是)',
  create_time DATETIME NULL COMMENT '入库时间',
  PRIMARY KEY (news_id),
  UNIQUE KEY uk_uniq_hash (uniq_hash),
  KEY ix_analyzed_ctime (analyzed, create_time),
  KEY ix_pub_time (pub_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='财经舆情资讯表';

CREATE TABLE IF NOT EXISTS sentiment_analysis (
  analysis_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '分析ID',
  news_count INT NOT NULL DEFAULT 0 COMMENT '关联新闻条数',
  news_ids TEXT NULL COMMENT '关联新闻ID集合',
  summary TEXT NULL COMMENT '综合总结',
  us_direction VARCHAR(32) NULL COMMENT '美股方向',
  us_score DOUBLE NULL COMMENT '美股评分',
  us_reason TEXT NULL COMMENT '美股理由',
  hk_direction VARCHAR(32) NULL COMMENT '港股方向',
  hk_score DOUBLE NULL COMMENT '港股评分',
  hk_reason TEXT NULL COMMENT '港股理由',
  a_direction VARCHAR(32) NULL COMMENT 'A股方向',
  a_score DOUBLE NULL COMMENT 'A股评分',
  a_reason TEXT NULL COMMENT 'A股理由',
  risk_events TEXT NULL COMMENT '风险事件JSON/文本',
  model_name VARCHAR(128) NULL COMMENT '模型编码',
  status CHAR(1) NOT NULL DEFAULT '0' COMMENT '状态(0成功 1失败)',
  error_msg VARCHAR(1000) NULL COMMENT '错误信息',
  create_time DATETIME NULL COMMENT '分析时间',
  PRIMARY KEY (analysis_id),
  KEY ix_status_ctime (status, create_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='大盘舆情分析记录表';

CREATE TABLE IF NOT EXISTS market_instrument (
  instrument_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '标的ID',
  symbol VARCHAR(32) NOT NULL COMMENT '标的代码',
  name VARCHAR(100) NULL COMMENT '标的名称',
  market VARCHAR(10) NOT NULL DEFAULT 'US' COMMENT '市场(US/HK/CN)',
  category VARCHAR(20) NOT NULL DEFAULT 'star' COMMENT '分类(star/index/listed)',
  enabled CHAR(1) NOT NULL DEFAULT '1' COMMENT '启用状态(0停 1启)',
  create_time DATETIME NULL COMMENT '创建时间',
  PRIMARY KEY (instrument_id),
  UNIQUE KEY uk_symbol (symbol),
  KEY ix_market_enabled (market, enabled)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='市场标的池';

CREATE TABLE IF NOT EXISTS finance_briefing (
  id BIGINT NOT NULL AUTO_INCREMENT COMMENT '简报ID',
  market VARCHAR(16) NOT NULL COMMENT '市场',
  briefing_type VARCHAR(32) NOT NULL DEFAULT 'market-news' COMMENT '简报类型',
  headline VARCHAR(255) NOT NULL COMMENT '标题',
  summary TEXT NULL COMMENT '摘要',
  source_name VARCHAR(128) NULL COMMENT '来源',
  source_link VARCHAR(1024) NULL COMMENT '链接',
  payload_json MEDIUMTEXT NULL COMMENT '扩展负载',
  generated_at DATETIME NULL COMMENT '生成时间',
  expires_at DATETIME NULL COMMENT '过期时间',
  PRIMARY KEY (id),
  KEY ix_mkt_gen (market, generated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='财经资讯简报表';

CREATE TABLE IF NOT EXISTS market_finance_briefing (
  id BIGINT NOT NULL AUTO_INCREMENT COMMENT '简报ID',
  market VARCHAR(16) NOT NULL COMMENT '市场',
  headline VARCHAR(255) NOT NULL COMMENT '标题',
  summary TEXT NULL COMMENT '摘要',
  source_name VARCHAR(128) NULL COMMENT '来源',
  publish_time DATETIME NULL COMMENT '发布时间',
  PRIMARY KEY (id),
  KEY ix_mfb_mkt_pub (market, publish_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='大盘复盘资讯简报视图兼容表';

CREATE TABLE IF NOT EXISTS market_heat_snapshot (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(10) NOT NULL,
  trade_date VARCHAR(10) NOT NULL,
  snap_time DATETIME NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  name VARCHAR(128) NULL,
  industry VARCHAR(128) NULL,
  last DOUBLE NULL,
  prev_close DOUBLE NULL,
  change_pct DOUBLE NULL,
  turnover DOUBLE NULL,
  volume DOUBLE NULL,
  turnover_rate DOUBLE NULL,
  volume_ratio DOUBLE NULL,
  amplitude DOUBLE NULL,
  market_cap DOUBLE NULL,
  pe DOUBLE NULL,
  pb DOUBLE NULL,
  chg_5d DOUBLE NULL,
  chg_20d DOUBLE NULL,
  from_52w_high DOUBLE NULL,
  up_days INT NOT NULL DEFAULT 0,
  heat_score DOUBLE NOT NULL DEFAULT 0,
  limit_flag INT NOT NULL DEFAULT 0,
  currency VARCHAR(10) NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mhs_mkt_date_sym (market, trade_date, symbol),
  KEY ix_mhs_mkt_date_heat (market, trade_date, heat_score)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='全市场热度快照明细表';

CREATE TABLE IF NOT EXISTS market_heat_snapshot_meta (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(10) NOT NULL,
  trade_date VARCHAR(10) NOT NULL,
  snap_time DATETIME NOT NULL,
  is_final TINYINT NOT NULL DEFAULT 0,
  total INT NOT NULL DEFAULT 0,
  advance INT NOT NULL DEFAULT 0,
  decline INT NOT NULL DEFAULT 0,
  flat INT NOT NULL DEFAULT 0,
  limit_up INT NOT NULL DEFAULT 0,
  limit_down INT NOT NULL DEFAULT 0,
  turnover_total DOUBLE NULL,
  turnover_avg5 DOUBLE NULL,
  heat_score DOUBLE NULL,
  summary_json MEDIUMTEXT NULL,
  analysis_text MEDIUMTEXT NULL,
  analysis_source VARCHAR(32) NULL,
  analysis_time DATETIME NULL,
  update_time DATETIME NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mhsm_mkt_date (market, trade_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='全市场热度快照汇总表';

CREATE TABLE IF NOT EXISTS market_heat_symbol_stats (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  asof_date VARCHAR(10) NULL,
  high_52w DOUBLE NULL,
  low_52w DOUBLE NULL,
  closes_json MEDIUMTEXT NULL,
  update_time DATETIME NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mhss_mkt_sym (market, symbol)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='热度标的52周与近25日统计表';

CREATE TABLE IF NOT EXISTS market_heat_treemap (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(10) NOT NULL,
  trade_date VARCHAR(10) NOT NULL,
  snap_time DATETIME NULL,
  payload MEDIUMTEXT NULL,
  update_time DATETIME NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mht_mkt_date (market, trade_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='全市场板块矩形树图快照表';

CREATE TABLE IF NOT EXISTS market_symbol_industry (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  industry VARCHAR(128) NULL,
  sub_industry VARCHAR(128) NULL,
  name_cn VARCHAR(128) NULL,
  source VARCHAR(32) NULL,
  update_time DATETIME NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_msi_mkt_sym (market, symbol)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='标的行业归类映射表';

CREATE TABLE IF NOT EXISTS quant_longbridge_config (
  id BIGINT NOT NULL AUTO_INCREMENT,
  user_id BIGINT NOT NULL DEFAULT 1 COMMENT '用户ID',
  app_key VARCHAR(255) NULL COMMENT 'App Key',
  app_secret VARCHAR(1024) NULL COMMENT '加密App Secret',
  access_token VARCHAR(2048) NULL COMMENT '加密Access Token',
  region VARCHAR(16) NOT NULL DEFAULT 'cn' COMMENT '区域',
  update_time DATETIME NULL COMMENT '更新时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_quant_longbridge_user (user_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='长桥券商账户配置表';

CREATE TABLE IF NOT EXISTS quant_strategy_run (
  run_id BIGINT NOT NULL AUTO_INCREMENT,
  cycle_id VARCHAR(64) NOT NULL,
  user_id BIGINT NOT NULL DEFAULT 1 COMMENT '触发用户ID',
  strategy_profile VARCHAR(32) NULL,
  symbols_count INT NOT NULL DEFAULT 0,
  signal_count INT NOT NULL DEFAULT 0,
  create_time DATETIME NULL,
  PRIMARY KEY (run_id),
  KEY idx_quant_strategy_run_user (user_id, create_time),
  KEY ix_qsr_cycle (cycle_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='量化策略运行批次表';

CREATE TABLE IF NOT EXISTS quant_strategy_signal (
  signal_id BIGINT NOT NULL AUTO_INCREMENT,
  run_id BIGINT NOT NULL,
  user_id BIGINT NOT NULL DEFAULT 1 COMMENT '所属用户ID',
  symbol VARCHAR(32) NOT NULL,
  `signal` VARCHAR(16) NOT NULL,
  score DOUBLE NOT NULL DEFAULT 0,
  confidence INT NOT NULL DEFAULT 0,
  reason VARCHAR(500) NULL,
  factor_json MEDIUMTEXT NULL,
  create_time DATETIME NULL,
  PRIMARY KEY (signal_id),
  KEY ix_qss_run_user (run_id, user_id),
  KEY idx_quant_strategy_signal_user (user_id, symbol, create_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='量化策略信号明细表';

CREATE TABLE IF NOT EXISTS plat_notification (
  notice_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '通知ID',
  user_id BIGINT NOT NULL DEFAULT 1 COMMENT '用户ID',
  title VARCHAR(200) NOT NULL COMMENT '标题',
  content TEXT NULL COMMENT '正文',
  level VARCHAR(32) NOT NULL DEFAULT 'info' COMMENT '级别',
  category VARCHAR(64) NOT NULL DEFAULT 'system' COMMENT '分类',
  is_read CHAR(1) NOT NULL DEFAULT '0' COMMENT '是否已读',
  create_time DATETIME NULL COMMENT '创建时间',
  PRIMARY KEY (notice_id),
  KEY ix_notification_user_time (user_id, create_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='平台站内通知表';

CREATE TABLE IF NOT EXISTS plat_backtest_run (
  run_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '回测ID',
  user_id BIGINT NOT NULL DEFAULT 1 COMMENT '用户ID',
  symbol VARCHAR(32) NOT NULL COMMENT '标的代码',
  market VARCHAR(16) NOT NULL COMMENT '市场',
  days INT NOT NULL DEFAULT 90 COMMENT '回测天数',
  strategy VARCHAR(64) NOT NULL DEFAULT 'balanced' COMMENT '策略档位',
  trades INT NOT NULL DEFAULT 0 COMMENT '成交笔数',
  return_pct DOUBLE NOT NULL DEFAULT 0 COMMENT '总收益率(%)',
  final_equity DOUBLE NOT NULL DEFAULT 0 COMMENT '期末净值',
  max_drawdown DOUBLE NOT NULL DEFAULT 0 COMMENT '最大回撤(%)',
  win_rate DOUBLE NOT NULL DEFAULT 0 COMMENT '胜率(%)',
  equity_curve_json MEDIUMTEXT NULL COMMENT '净值曲线JSON',
  message VARCHAR(500) NULL COMMENT '备注',
  create_time DATETIME NULL COMMENT '创建时间',
  PRIMARY KEY (run_id),
  KEY ix_backtest_user_time (user_id, create_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='策略回测记录表';

CREATE TABLE IF NOT EXISTS plat_risk_rule (
  rule_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '规则ID',
  rule_name VARCHAR(128) NOT NULL COMMENT '规则名称',
  rule_type VARCHAR(64) NOT NULL COMMENT '规则类型',
  symbol VARCHAR(32) NULL COMMENT '限定标的',
  threshold DOUBLE NOT NULL DEFAULT 0 COMMENT '阈值',
  enabled CHAR(1) NOT NULL DEFAULT '1' COMMENT '启用状态',
  remark VARCHAR(500) NULL COMMENT '说明',
  create_time DATETIME NULL COMMENT '创建时间',
  update_time DATETIME NULL COMMENT '更新时间',
  PRIMARY KEY (rule_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='平台风控规则表';

CREATE TABLE IF NOT EXISTS plat_strategy_profile (
  profile_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '档位ID',
  profile_code VARCHAR(32) NOT NULL COMMENT '策略编码',
  profile_name VARCHAR(64) NOT NULL COMMENT '策略名称',
  config_json TEXT NOT NULL COMMENT '配置JSON',
  update_time DATETIME NULL COMMENT '更新时间',
  PRIMARY KEY (profile_id),
  UNIQUE KEY uk_profile_code (profile_code)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='平台全局策略档位表';

CREATE TABLE IF NOT EXISTS plat_ai_batch_run (
  batch_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '批次ID',
  cycle_id VARCHAR(64) NOT NULL COMMENT '周期ID',
  symbols_count INT NOT NULL DEFAULT 0 COMMENT '标的总数',
  success_count INT NOT NULL DEFAULT 0 COMMENT '成功数',
  status CHAR(1) NOT NULL DEFAULT '0' COMMENT '状态',
  summary VARCHAR(500) NULL COMMENT '摘要',
  create_time DATETIME NULL COMMENT '创建时间',
  PRIMARY KEY (batch_id),
  KEY ix_ai_batch_ctime (create_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='批量AI研判任务表';

CREATE TABLE IF NOT EXISTS plat_ai_batch_item (
  item_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '明细ID',
  batch_id BIGINT NOT NULL COMMENT '批次ID',
  symbol VARCHAR(32) NOT NULL COMMENT '标的代码',
  market VARCHAR(16) NOT NULL COMMENT '市场',
  decision VARCHAR(32) NULL COMMENT '结论',
  confidence INT NULL COMMENT '置信度',
  summary TEXT NULL COMMENT '摘要',
  status CHAR(1) NOT NULL DEFAULT '0' COMMENT '状态',
  create_time DATETIME NULL COMMENT '创建时间',
  PRIMARY KEY (item_id),
  KEY ix_ai_batch_item_batch (batch_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='批量AI研判明细表';
