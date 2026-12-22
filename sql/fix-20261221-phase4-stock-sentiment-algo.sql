-- Phase 4 SQL 扩展：索引、兼容列、板块日聚合表与暂停态任务种子。

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND index_name='ix_sei_revoked_time');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE sentiment_entity_impact ADD KEY ix_sei_revoked_time (revoked,event_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND index_name='ix_sei_mkt_hr_rev_time');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE sentiment_entity_impact ADD KEY ix_sei_mkt_hr_rev_time (market,high_risk,revoked,event_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_news');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_news' AND index_name='ix_sn_skip_ctime');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE sentiment_news ADD KEY ix_sn_skip_ctime (skip_analysis,create_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_news');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_news' AND index_name='ix_sn_skip_src_pub');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE sentiment_news ADD KEY ix_sn_skip_src_pub (skip_analysis,source,pub_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='quant_factor_qc');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='quant_factor_qc' AND index_name='ix_qfq_mkt_asof_ctime');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE quant_factor_qc ADD KEY ix_qfq_mkt_asof_ctime (market,as_of,create_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='quant_factor_qc_history');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='quant_factor_qc_history' AND index_name='ix_qfqh_mkt_h_asof_key');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE quant_factor_qc_history ADD KEY ix_qfqh_mkt_h_asof_key (market,horizon,as_of,factor_key)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item' AND index_name='ix_mspi_pick_mkt_rank');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE market_stock_pick_item ADD KEY ix_mspi_pick_mkt_rank (pick_id,market,rank_no)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_heat_snapshot');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_heat_snapshot' AND index_name='ix_mhs_mkt_sym_date');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE market_heat_snapshot ADD KEY ix_mhs_mkt_sym_date (market,symbol,trade_date)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_heat_snapshot');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_heat_snapshot' AND index_name='ix_mhs_mkt_date_ind');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE market_heat_snapshot ADD KEY ix_mhs_mkt_date_ind (market,trade_date,industry)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly' AND index_name='ix_aha_mkt_sym_date');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE algo_heat_anomaly ADD KEY ix_aha_mkt_sym_date (market,symbol,trade_date)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='research_company_financials');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='research_company_financials' AND index_name='ix_rcf_mkt_filed_period');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE research_company_financials ADD KEY ix_rcf_mkt_filed_period (market,filed_date,period_end,symbol)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND index_name='ix_sec_status_claimed');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE sentiment_event_cluster ADD KEY ix_sec_status_claimed (absa_status,absa_claimed_at)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND index_name='ix_sec_status_ctime');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE sentiment_event_cluster ADD KEY ix_sec_status_ctime (absa_status,create_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND index_name='ix_amp_mkt_h_date_score');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE algo_ml_prediction ADD KEY ix_amp_mkt_h_date_score (market,horizon,trade_date,ensemble_score)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND index_name='ix_ass_sym_asof');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE algo_symbol_sentiment ADD KEY ix_ass_sym_asof (symbol,as_of)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment');
SET @has_index := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND index_name='ix_ass_mkt_asof_cnt');
SET @sql := IF(@table_exists>0 AND @has_index=0, 'ALTER TABLE algo_symbol_sentiment ADD KEY ix_ass_mkt_asof_cnt (market,as_of,news_count)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='verification_state');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN verification_state VARCHAR(32) NOT NULL DEFAULT ''unverified''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='lifecycle_stage');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN lifecycle_stage VARCHAR(32) NOT NULL DEFAULT ''emerging''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='burst_zscore');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN burst_zscore DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND column_name='salience');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_entity_impact ADD COLUMN salience VARCHAR(16) NOT NULL DEFAULT ''primary''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND column_name='confidence');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_entity_impact ADD COLUMN confidence DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='sent_mom');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN sent_mom DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='sent_acc');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN sent_acc DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='disagreement');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN disagreement DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='total_mentions');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN total_mentions INT NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly' AND column_name='anomaly_type');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_heat_anomaly ADD COLUMN anomaly_type VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly' AND column_name='clv');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_heat_anomaly ADD COLUMN clv DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly' AND column_name='atr_ratio');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_heat_anomaly ADD COLUMN atr_ratio DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly' AND column_name='chip_conc');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_heat_anomaly ADD COLUMN chip_conc DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly' AND column_name='chip_z');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_heat_anomaly ADD COLUMN chip_z DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_heat_anomaly' AND column_name='news_resonance');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_heat_anomaly ADD COLUMN news_resonance TINYINT(1) NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND column_name='pred_uncertainty');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_prediction ADD COLUMN pred_uncertainty DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND column_name='pred_ci_low');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_prediction ADD COLUMN pred_ci_low DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND column_name='pred_ci_high');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_prediction ADD COLUMN pred_ci_high DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='mono_spearman');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN mono_spearman DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='top_bottom_spread');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN top_bottom_spread DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='concept_drift');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN concept_drift TINYINT(1) NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_ml_model_eval' AND column_name='weighted_psi');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_ml_model_eval ADD COLUMN weighted_psi DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item' AND column_name='pre_debate_recommendation');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE market_stock_pick_item ADD COLUMN pre_debate_recommendation VARCHAR(16) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item' AND column_name='debate_downgraded');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE market_stock_pick_item ADD COLUMN debate_downgraded TINYINT(1) NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item' AND column_name='debate_json');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE market_stock_pick_item ADD COLUMN debate_json LONGTEXT NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='research_company_rating');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='research_company_rating' AND column_name='market');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE research_company_rating ADD COLUMN market VARCHAR(16) NOT NULL DEFAULT ''US''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='research_company_rating_version');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='research_company_rating_version' AND column_name='market');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE research_company_rating_version ADD COLUMN market VARCHAR(16) NOT NULL DEFAULT ''US''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

CREATE TABLE IF NOT EXISTS market_sector_daily (
  id BIGINT NOT NULL AUTO_INCREMENT,
  market VARCHAR(10) NOT NULL,
  trade_date VARCHAR(10) NOT NULL,
  sector_type VARCHAR(32) NOT NULL,
  sector_name VARCHAR(128) NOT NULL,
  stock_count INT NOT NULL DEFAULT 0,
  up_count INT NOT NULL DEFAULT 0,
  limit_up_count INT NOT NULL DEFAULT 0,
  cap_weighted_chg DOUBLE NULL,
  turn_weighted_chg DOUBLE NULL,
  median_chg DOUBLE NULL,
  turnover DOUBLE NULL,
  turnover_share DOUBLE NULL,
  main_net_inflow DOUBLE NULL,
  rps_5 DOUBLE NULL,
  rps_20 DOUBLE NULL,
  rps_60 DOUBLE NULL,
  mom_accel DOUBLE NULL,
  breadth_diffusion DOUBLE NULL,
  hhi_conc DOUBLE NULL,
  consec_inflow_days INT NOT NULL DEFAULT 0,
  mainline_score DOUBLE NULL,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_msd_mkt_date_type_name (market, trade_date, sector_type, sector_name),
  KEY ix_msd_mkt_date_score (market, trade_date, mainline_score)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''自学习模型运行'',''quant'',''default'',''learner_run'',NULL,NULL,''0 0 3 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 4 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''learner_run'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''研究评级重分析'',''sentiment'',''default'',''research_reanalyze'',NULL,NULL,''0 30 3 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 4 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''research_reanalyze'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''个股 AI 摘要'',''sentiment'',''default'',''symbol_ai_digest'',NULL,NULL,''0 0 4 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 4 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''symbol_ai_digest'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''财报日历同步'',''market'',''default'',''earnings_calendar_sync'',NULL,NULL,''0 15 2 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 4 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''earnings_calendar_sync'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''拆合股复权同步'',''market'',''default'',''split_adjust'',NULL,NULL,''0 30 2 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 4 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''split_adjust'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''市场热度快照'',''market'',''default'',''market_heat_snapshot'',NULL,NULL,''0 0 9 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 4 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''market_heat_snapshot'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''板块预热'',''market'',''default'',''board_warmup'',NULL,NULL,''0 15 9 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 4 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''board_warmup'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');
SET @sql := IF(@has_sys_job>0, 'INSERT INTO sys_job (job_name,job_group,job_executor,invoke_target,job_args,job_kwargs,cron_expression,misfire_policy,concurrent,status,create_by,create_time,update_by,update_time,remark) SELECT ''个股详情快照'',''market'',''default'',''symbol_detail_snapshot'',NULL,NULL,''0 30 9 * * ?'',''3'',''1'',''1'',''admin'',NOW(),''admin'',NOW(),''Phase 4 job seed; paused by default'' FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE invoke_target=''symbol_detail_snapshot'')', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

