-- Phase 5 signal enrichment and supporting daily tables. Safe to re-run.
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_news_event');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND column_name='burst_z');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_news_event ADD COLUMN burst_z DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND column_name='direction');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_news_event ADD COLUMN direction VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND column_name='disagreement');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_news_event ADD COLUMN disagreement DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

CREATE TABLE IF NOT EXISTS market_smart_money_daily (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(8) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  trade_date DATE NOT NULL,
  insider_buy_count_30d INT NOT NULL DEFAULT 0,
  insider_buy_usd_30d DOUBLE NULL,
  insider_sell_count_30d INT NOT NULL DEFAULT 0,
  southbound_hold_pct DOUBLE NULL,
  southbound_chg_5d DOUBLE NULL,
  southbound_chg_20d DOUBLE NULL,
  short_sell_ratio DOUBLE NULL,
  lhb_inst_net_buy DOUBLE NULL,
  margin_balance_chg_5d DOUBLE NULL,
  smart_money_score DOUBLE NULL,
  detail_json LONGTEXT NULL,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_msmd_mkt_sym_date (market, symbol, trade_date),
  KEY ix_msmd_mkt_date_score (market, trade_date, smart_money_score)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS market_microstructure_daily (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(8) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  trade_date DATE NOT NULL,
  open30_ret DOUBLE NULL,
  close30_ret DOUBLE NULL,
  open_close_div DOUBLE NULL,
  vwap_dev_pct DOUBLE NULL,
  vwap_support_ratio DOUBLE NULL,
  realized_jump_vol DOUBLE NULL,
  vol_concentration_hhi DOUBLE NULL,
  micro_score DOUBLE NULL,
  bar_count INT NOT NULL DEFAULT 0,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mmd_mkt_sym_date (market, symbol, trade_date),
  KEY ix_mmd_mkt_date_score (market, trade_date, micro_score)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS market_macro_event (
  id BIGINT NOT NULL AUTO_INCREMENT,
  event_key VARCHAR(64) NOT NULL,
  market VARCHAR(8) NOT NULL,
  event_date DATE NOT NULL,
  event_time_utc DATETIME NULL,
  event_type VARCHAR(32) NOT NULL,
  title VARCHAR(160) NOT NULL,
  impact_level VARCHAR(16) NOT NULL DEFAULT 'medium',
  expected_val VARCHAR(64) NULL,
  actual_val VARCHAR(64) NULL,
  source VARCHAR(32) NULL,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mme_key (event_key),
  KEY ix_mme_mkt_date (market, event_date, impact_level)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS market_stock_pick_falsification (
  id BIGINT NOT NULL AUTO_INCREMENT,
  pick_id BIGINT NOT NULL,
  item_id BIGINT NULL,
  market VARCHAR(8) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  pick_date DATE NOT NULL,
  check_date DATE NOT NULL,
  trigger_metric VARCHAR(64) NOT NULL,
  trigger_op VARCHAR(16) NOT NULL,
  trigger_threshold DOUBLE NULL,
  actual_value DOUBLE NULL,
  triggered TINYINT(1) NOT NULL DEFAULT 0,
  status VARCHAR(24) NOT NULL DEFAULT 'watching',
  reason VARCHAR(255) NULL,
  alerted TINYINT(1) NOT NULL DEFAULT 0,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_mspf_pick_sym_metric (pick_id, symbol, trigger_metric),
  KEY ix_mspf_trig_alert (triggered, alerted, check_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS research_filing_diff (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(8) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  period_end DATE NOT NULL,
  prev_period_end DATE NULL,
  form_type VARCHAR(24) NULL,
  filed_date DATE NULL,
  cosine_similarity DOUBLE NULL,
  text_change_score DOUBLE NULL,
  risk_tone_delta DOUBLE NULL,
  summary VARCHAR(255) NULL,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_rfd_mkt_sym_period (market, symbol, period_end),
  KEY ix_rfd_mkt_filed (market, filed_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''板块数据回填'',''market'',''default'',''sector_backfill'',NULL,NULL,''0 10 2 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 5 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''sector_backfill'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''微观结构指标计算'',''market'',''default'',''microstructure_compute'',NULL,NULL,''0 20 2 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 5 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''microstructure_compute'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''聪明资金数据同步'',''market'',''default'',''smart_money_sync'',NULL,NULL,''0 30 2 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 5 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''smart_money_sync'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''宏观事件日历同步'',''market'',''default'',''macro_calendar_sync'',NULL,NULL,''0 40 2 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 5 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''macro_calendar_sync'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''选股反证监控'',''market'',''default'',''falsification_watch'',NULL,NULL,''0 0/30 9-16 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 5 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''falsification_watch'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
