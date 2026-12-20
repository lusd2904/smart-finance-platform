-- 选股与舆情优化：点时股票池、版本化评估、ABSA 队列与人工评测表。
CREATE TABLE IF NOT EXISTS algo_ml_universe_snapshot (
  market VARCHAR(10) NOT NULL,
  trade_date VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  universe_version VARCHAR(32) NOT NULL DEFAULT 'pit-v1',
  eligible TINYINT(1) NOT NULL DEFAULT 1,
  exclude_reason VARCHAR(64) NOT NULL DEFAULT '',
  rolling_dv_60 DOUBLE NULL,
  valid_days INT NOT NULL DEFAULT 0,
  symbol_name VARCHAR(128) NULL,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (market, trade_date, symbol, universe_version),
  KEY ix_amus_mkt_ver_date (market, universe_version, trade_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS algo_feature_rollout_config (
  market VARCHAR(10) NOT NULL, module VARCHAR(32) NOT NULL,
  mode VARCHAR(16) NOT NULL DEFAULT 'active', active_version VARCHAR(64) NULL,
  shadow_version VARCHAR(64) NULL, config_json MEDIUMTEXT NULL, updated_by VARCHAR(64) NULL,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (market, module)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS sentiment_entity_impact_history (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, cluster_id BIGINT NOT NULL,
  analysis_version INT NOT NULL DEFAULT 1, action VARCHAR(16) NOT NULL, symbol VARCHAR(32) NOT NULL,
  market VARCHAR(10) NOT NULL DEFAULT '', role VARCHAR(24) NOT NULL DEFAULT 'direct',
  event_type VARCHAR(32) NOT NULL DEFAULT 'general', sentiment DOUBLE NOT NULL DEFAULT 0.0,
  surprise DOUBLE NOT NULL DEFAULT 0.0, novelty DOUBLE NOT NULL DEFAULT 1.0,
  horizon_hours DOUBLE NOT NULL DEFAULT 24.0, high_risk TINYINT(1) NOT NULL DEFAULT 0,
  summary VARCHAR(500) NULL, event_time DATETIME NOT NULL, absa_model VARCHAR(128) NULL,
  prompt_version VARCHAR(32) NULL, input_hash VARCHAR(64) NULL,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  KEY ix_seih_cluster_ver (cluster_id, analysis_version),
  KEY ix_seih_mkt_sym (market, symbol, event_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS sentiment_entity_rejected (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, cluster_id BIGINT NOT NULL,
  analysis_version INT NOT NULL DEFAULT 1, raw_symbol VARCHAR(64) NOT NULL,
  raw_market VARCHAR(16) NOT NULL DEFAULT '', role VARCHAR(24) NOT NULL DEFAULT 'direct',
  reject_reason VARCHAR(64) NOT NULL, summary VARCHAR(500) NULL,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  KEY ix_ser_cluster (cluster_id), KEY ix_ser_reason_time (reject_reason, create_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS sentiment_eval_run (
  run_id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, dataset_version VARCHAR(64) NOT NULL,
  model_name VARCHAR(128) NOT NULL, prompt_version VARCHAR(32) NOT NULL DEFAULT '',
  market VARCHAR(10) NOT NULL DEFAULT 'ALL', sample_count INT NOT NULL DEFAULT 0,
  entity_precision DOUBLE NULL, entity_recall DOUBLE NULL, event_macro_f1 DOUBLE NULL,
  sentiment_macro_f1 DOUBLE NULL, high_risk_precision DOUBLE NULL, high_risk_recall DOUBLE NULL,
  gate_passed TINYINT(1) NOT NULL DEFAULT 0, metrics_json MEDIUMTEXT NULL,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  KEY ix_serun_ver_mkt (dataset_version, market)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 扩展列：仅在目标表和列均满足条件时执行。
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='model_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN model_version VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='universe_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN universe_version VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='cost_model_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN cost_model_version VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='coverage_ratio');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN coverage_ratio DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='pit_verified');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN pit_verified TINYINT(1) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='net_top5_excess');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN net_top5_excess DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='net_top10_excess');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN net_top10_excess DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='win_rate');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN win_rate DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='max_drawdown');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN max_drawdown DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='turnover_rate');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN turnover_rate DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='fill_rate');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN fill_rate DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='capacity_est');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN capacity_est DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='sensitivity_json');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN sensitivity_json MEDIUMTEXT NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='regime_metrics_json');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN regime_metrics_json MEDIUMTEXT NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND column_name='universe_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_prediction ADD COLUMN universe_version VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND column_name='cost_model_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_prediction ADD COLUMN cost_model_version VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND column_name='shadow_mode');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_prediction ADD COLUMN shadow_mode TINYINT(1) NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_news');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_news' AND column_name='effective_time');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_news ADD COLUMN effective_time DATETIME NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_news' AND column_name='time_source');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_news ADD COLUMN time_source VARCHAR(16) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_news' AND column_name='quarantine_reason');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_news ADD COLUMN quarantine_reason VARCHAR(64) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_attempts');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_attempts INT NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_next_retry_at');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_next_retry_at DATETIME NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_last_error');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_last_error VARCHAR(500) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_input_hash');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_input_hash VARCHAR(64) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_claimed_by');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_claimed_by VARCHAR(64) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_claimed_at');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_claimed_at DATETIME NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_processed_at');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_processed_at DATETIME NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_version INT NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='absa_prompt_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN absa_prompt_version VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='reanalyze_count_24h');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN reanalyze_count_24h INT NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='last_reanalyze_at');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN last_reanalyze_at DATETIME NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND column_name='analysis_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_entity_impact ADD COLUMN analysis_version INT NOT NULL DEFAULT 1', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND column_name='revoked');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_entity_impact ADD COLUMN revoked TINYINT(1) NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND column_name='revoked_at');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_entity_impact ADD COLUMN revoked_at DATETIME NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND column_name='alert_version');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_entity_impact ADD COLUMN alert_version INT NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 新闻处理索引仅适用于存在 skip_analysis 的部署。
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_news' AND column_name='skip_analysis');
SET @has_idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_news' AND index_name='ix_sn_analyzed_pub_ctime');
SET @sql := IF(@has_col>0 AND @has_idx=0, 'ALTER TABLE sentiment_news ADD KEY ix_sn_analyzed_pub_ctime (skip_analysis, analyzed, pub_time, create_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster');
SET @has_idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND index_name='ix_sec_absa_queue');
SET @sql := IF(@table_exists>0 AND @has_idx=0, 'ALTER TABLE sentiment_event_cluster ADD KEY ix_sec_absa_queue (absa_status, absa_next_retry_at, last_seen_at)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact');
SET @has_idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND index_name='ix_sei_mkt_sym_time');
SET @sql := IF(@table_exists>0 AND @has_idx=0, 'ALTER TABLE sentiment_entity_impact ADD KEY ix_sei_mkt_sym_time (market, symbol, event_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 清理旧唯一键下跨市场重复实体，保留最大 id，再升级唯一键。
SET @has_new_uk := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND index_name='uk_sei_cluster_mkt_sym_role');
SET @has_old_uk := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND index_name='uk_sei_cluster_sym_role');
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact');
SET @sql := IF(@table_exists>0 AND @has_new_uk=0, 'DELETE a FROM sentiment_entity_impact a JOIN sentiment_entity_impact b ON a.cluster_id=b.cluster_id AND a.market=b.market AND a.symbol=b.symbol AND a.role=b.role AND a.id<b.id', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@table_exists>0 AND @has_new_uk=0 AND @has_old_uk>0, 'ALTER TABLE sentiment_entity_impact DROP INDEX uk_sei_cluster_sym_role', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@table_exists>0 AND @has_new_uk=0, 'ALTER TABLE sentiment_entity_impact ADD UNIQUE KEY uk_sei_cluster_mkt_sym_role (cluster_id, market, symbol, role)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 舆情聚合表的主键纳入市场，先补齐旧行并按最新更新时间归并重复记录。
SET @ass_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment');
SET @pk_has_market := (SELECT COUNT(*) FROM information_schema.key_column_usage WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND constraint_name='PRIMARY' AND column_name='market');
SET @has_market_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='market');
SET @sql := IF(@ass_exists>0 AND @has_market_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN market VARCHAR(10) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@ass_exists>0 AND @pk_has_market=0, 'UPDATE algo_symbol_sentiment SET market=CASE WHEN symbol LIKE ''%.HK'' THEN ''HK'' WHEN symbol REGEXP ''^[0-9]{6}\\.(SH|SZ|BJ)$'' THEN ''CN'' ELSE ''US'' END WHERE market IS NULL OR market=''''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@ass_exists>0 AND @pk_has_market=0, 'DELETE a FROM algo_symbol_sentiment a JOIN algo_symbol_sentiment b ON a.market=b.market AND a.symbol=b.symbol AND a.as_of=b.as_of AND (COALESCE(a.update_time,''1000-01-01'')<COALESCE(b.update_time,''1000-01-01'') OR (a.update_time=b.update_time AND a.symbol<b.symbol))', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@ass_exists>0 AND @pk_has_market=0, 'ALTER TABLE algo_symbol_sentiment MODIFY COLUMN market VARCHAR(10) NOT NULL, DROP PRIMARY KEY, ADD PRIMARY KEY (market, symbol, as_of)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND index_name='ix_ass_mkt_asof');
SET @sql := IF(@ass_exists>0 AND @has_idx=0, 'ALTER TABLE algo_symbol_sentiment ADD KEY ix_ass_mkt_asof (market, as_of)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
