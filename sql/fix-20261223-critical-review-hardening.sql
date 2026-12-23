-- 2026-12-23 批判性评审 Wave 1 (WP-1D) 幂等增量加固脚本
-- 包含：
--   1. trade_halt_state 全局与用户级停机权威真源表
--   2. Phase 4/5 热点查询缺失复合索引补齐
--   3. 核实重复/严格左前缀冗余索引幂等清理（D4-17）
--   4. Phase 1–5 及存量非 utf8mb4_general_ci 表字符集校对统一
--   5. 幂等重定义 sp_sfp_prune_old_data()，纳入 Phase 1–5 日频增长快照表
--   6. 2026–2027 US/HK/CN 权威法定休市日历幂等补齐
--   7. 误按北京时间写入的 sys_job（110/111/164-168）cron 校准为 UTC
-- 全部 DDL/DML 均带表/列/索引/旧值守卫，在 MySQL 8.0 上可安全重复执行。

-- ============================================================================
-- 1. 全局与用户级停机权威真源表
-- ============================================================================
CREATE TABLE IF NOT EXISTS trade_halt_state (
  halt_key VARCHAR(64) NOT NULL COMMENT '停机键(global 或 user:<user_id>)',
  halted TINYINT(1) NOT NULL DEFAULT 0 COMMENT '是否停机(0正常 1停机)',
  reason VARCHAR(255) NOT NULL DEFAULT '' COMMENT '停机原因',
  by_user VARCHAR(64) NOT NULL DEFAULT '' COMMENT '操作人',
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP COMMENT '更新时间',
  PRIMARY KEY (halt_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='全局与用户级交易停机权威真源表';

-- ============================================================================
-- 2. Phase 4/5 热点查询缺失复合索引幂等补齐
-- ============================================================================

-- 2.1 market_price_history_minute: 支撑 microstructure.go / algo.py 按 (market, trade_date, symbol, bar_time) 扫描
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_price_history_minute');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_price_history_minute' AND column_name IN ('market','trade_date','symbol','bar_time'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_price_history_minute' AND index_name='ix_mphm_mkt_date_sym_time');
SET @sql := IF(@t_ok>0 AND @c_ok=4 AND @i_ok=0, 'ALTER TABLE market_price_history_minute ADD KEY ix_mphm_mkt_date_sym_time (market, trade_date, symbol, bar_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2.2 market_microstructure_daily: 支撑跨市场 trade_date DESC 查询与按 trade_date 裁剪
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_microstructure_daily');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_microstructure_daily' AND column_name IN ('trade_date','market','symbol'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_microstructure_daily' AND index_name='ix_mmd_date_mkt_sym');
SET @sql := IF(@t_ok>0 AND @c_ok=3 AND @i_ok=0, 'ALTER TABLE market_microstructure_daily ADD KEY ix_mmd_date_mkt_sym (trade_date, market, symbol)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2.3 market_smart_money_daily: 支撑跨市场 trade_date DESC 查询与按 trade_date 裁剪
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_smart_money_daily');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_smart_money_daily' AND column_name IN ('trade_date','market','symbol'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_smart_money_daily' AND index_name='ix_msmd_date_mkt_sym');
SET @sql := IF(@t_ok>0 AND @c_ok=3 AND @i_ok=0, 'ALTER TABLE market_smart_money_daily ADD KEY ix_msmd_date_mkt_sym (trade_date, market, symbol)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2.4 market_macro_event: 支撑跨市场 event_date 区间 + impact_level='high' + (market=? OR market='ALL') 宏观防御查询
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_macro_event');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_macro_event' AND column_name IN ('event_date','impact_level','market'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_macro_event' AND index_name='ix_mme_date_impact_mkt');
SET @sql := IF(@t_ok>0 AND @c_ok=3 AND @i_ok=0, 'ALTER TABLE market_macro_event ADD KEY ix_mme_date_impact_mkt (event_date, impact_level, market)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2.5 market_sector_daily: 支撑连续净流入回溯 (market, sector_type, sector_name, trade_date)、行业历史加载 (market, sector_type, trade_date) 与按板块查最新 (market, sector_name, trade_date)
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_sector_daily');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_sector_daily' AND column_name IN ('market','sector_type','sector_name','trade_date'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_sector_daily' AND index_name='ix_msd_mkt_type_name_date');
SET @sql := IF(@t_ok>0 AND @c_ok=4 AND @i_ok=0, 'ALTER TABLE market_sector_daily ADD KEY ix_msd_mkt_type_name_date (market, sector_type, sector_name, trade_date)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_sector_daily' AND index_name='ix_msd_mkt_type_date');
SET @sql := IF(@t_ok>0 AND @c_ok=4 AND @i_ok=0, 'ALTER TABLE market_sector_daily ADD KEY ix_msd_mkt_type_date (market, sector_type, trade_date)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_sector_daily' AND index_name='ix_msd_mkt_name_date');
SET @sql := IF(@t_ok>0 AND @c_ok=4 AND @i_ok=0, 'ALTER TABLE market_sector_daily ADD KEY ix_msd_mkt_name_date (market, sector_name, trade_date)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2.6 algo_symbol_sentiment: 支撑按市场+日期窗口+标的集合批量读取 (market, as_of, symbol)
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name IN ('market','as_of','symbol'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND index_name='ix_ass_mkt_asof_sym');
SET @sql := IF(@t_ok>0 AND @c_ok=3 AND @i_ok=0, 'ALTER TABLE algo_symbol_sentiment ADD KEY ix_ass_mkt_asof_sym (market, as_of, symbol)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2.7 sentiment_entity_impact: 支撑辩论/反证/个股研判 (market, symbol, revoked, event_time) 与飞书高危推送 (high_risk, alerted, revoked, event_time)
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND column_name IN ('market','symbol','revoked','event_time'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND index_name='ix_sei_mkt_sym_rev_time');
SET @sql := IF(@t_ok>0 AND @c_ok=4 AND @i_ok=0, 'ALTER TABLE sentiment_entity_impact ADD KEY ix_sei_mkt_sym_rev_time (market, symbol, revoked, event_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND column_name IN ('high_risk','alerted','revoked','event_time'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='sentiment_entity_impact' AND index_name='ix_sei_hr_alert_rev_time');
SET @sql := IF(@t_ok>0 AND @c_ok=4 AND @i_ok=0, 'ALTER TABLE sentiment_entity_impact ADD KEY ix_sei_hr_alert_rev_time (high_risk, alerted, revoked, event_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2.8 market_stock_pick: 支撑按 status 过滤并按 trade_date 倒序汇总可用选股日
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_stock_pick');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_stock_pick' AND column_name IN ('status','trade_date','market'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_stock_pick' AND index_name='ix_msp_status_date_mkt');
SET @sql := IF(@t_ok>0 AND @c_ok=3 AND @i_ok=0, 'ALTER TABLE market_stock_pick ADD KEY ix_msp_status_date_mkt (status, trade_date, market)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2.9 market_stock_pick_falsification & research_filing_diff: 支撑 Phase 5 按市场/标的最近查询
SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_stock_pick_falsification');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_stock_pick_falsification' AND column_name IN ('market','symbol','check_date'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='market_stock_pick_falsification' AND index_name='ix_mspf_mkt_sym_check');
SET @sql := IF(@t_ok>0 AND @c_ok=3 AND @i_ok=0, 'ALTER TABLE market_stock_pick_falsification ADD KEY ix_mspf_mkt_sym_check (market, symbol, check_date)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @t_ok := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='research_filing_diff');
SET @c_ok := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='research_filing_diff' AND column_name IN ('market','symbol','filed_date'));
SET @i_ok := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='research_filing_diff' AND index_name='ix_rfd_mkt_sym_filed');
SET @sql := IF(@t_ok>0 AND @c_ok=3 AND @i_ok=0, 'ALTER TABLE research_filing_diff ADD KEY ix_rfd_mkt_sym_filed (market, symbol, filed_date)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- ============================================================================
-- 3. 幂等删除经核实完全重复/严格左前缀冗余的非唯一索引（D4-17）
--    每处均严格核验：表存在 + 目标索引存在且 NON_UNIQUE=1 + 覆盖父索引确实存在
-- ============================================================================

-- 3.1 quant_factor_qc_history.ix_qfqh_key_mkt 与 uk_qfqh_key_mkt_h_asof (factor_key, market, horizon, as_of) 完全重复
SET @has_dup := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='quant_factor_qc_history' AND index_name='ix_qfqh_key_mkt' AND non_unique=1);
SET @has_cov := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='quant_factor_qc_history' AND index_name='uk_qfqh_key_mkt_h_asof');
SET @sql := IF(@has_dup>0 AND @has_cov>0, 'ALTER TABLE quant_factor_qc_history DROP INDEX ix_qfqh_key_mkt', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 3.2 research_company_financials.ix_rcf_sym_mkt (symbol, market, period_end) 是 uk_rcf_sym_mkt_period (symbol, market, period_end, period_type) 的严格左前缀
SET @has_dup := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='research_company_financials' AND index_name='ix_rcf_sym_mkt' AND non_unique=1);
SET @has_cov := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='research_company_financials' AND index_name='uk_rcf_sym_mkt_period');
SET @sql := IF(@has_dup>0 AND @has_cov>0, 'ALTER TABLE research_company_financials DROP INDEX ix_rcf_sym_mkt', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 3.3 algo_ml_prediction.ix_amp_mkt_h_date (market, horizon, trade_date) 是 ix_amp_mkt_h_date_score (market, horizon, trade_date, ensemble_score) 的严格左前缀
SET @has_dup := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND index_name='ix_amp_mkt_h_date' AND non_unique=1);
SET @has_cov := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_ml_prediction' AND index_name='ix_amp_mkt_h_date_score');
SET @sql := IF(@has_dup>0 AND @has_cov>0, 'ALTER TABLE algo_ml_prediction DROP INDEX ix_amp_mkt_h_date', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 3.4 algo_symbol_sentiment.ix_ass_mkt_asof (market, as_of) 是 ix_ass_mkt_asof_cnt (market, as_of, news_count) 的严格左前缀
SET @has_dup := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND index_name='ix_ass_mkt_asof' AND non_unique=1);
SET @has_cov := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND index_name='ix_ass_mkt_asof_cnt');
SET @sql := IF(@has_dup>0 AND @has_cov>0, 'ALTER TABLE algo_symbol_sentiment DROP INDEX ix_ass_mkt_asof', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- ============================================================================
-- 4. 幂等统一字符集校对为 utf8mb4_general_ci（避免跨表 JOIN 报 Error 1267）
--    仅在表存在且表或列校对非 utf8mb4_general_ci 时转换，重跑零开销
-- ============================================================================

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='quant_universe_snapshot' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `quant_universe_snapshot` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='algo_ml_universe_snapshot' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `algo_ml_universe_snapshot` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='algo_feature_rollout_config' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `algo_feature_rollout_config` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='sentiment_entity_impact_history' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `sentiment_entity_impact_history` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='sentiment_entity_rejected' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `sentiment_entity_rejected` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='sentiment_eval_run' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `sentiment_eval_run` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='algo_debate_ab_attribution' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `algo_debate_ab_attribution` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='symbol_entity_graph_candidate' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `symbol_entity_graph_candidate` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='sentiment_event_calibration' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `sentiment_event_calibration` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='market_sector_daily' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `market_sector_daily` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='market_smart_money_daily' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `market_smart_money_daily` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='market_microstructure_daily' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `market_microstructure_daily` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='market_macro_event' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `market_macro_event` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='market_stock_pick_falsification' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `market_stock_pick_falsification` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='research_filing_diff' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `research_filing_diff` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='market_price_history_minute' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `market_price_history_minute` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='plat_risk_event' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `plat_risk_event` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='sfp_chat_session' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `sfp_chat_session` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @need_conv := (SELECT COUNT(*) FROM information_schema.tables t WHERE t.table_schema=DATABASE() AND t.table_name='sfp_chat_message' AND (t.table_collation<>'utf8mb4_general_ci' OR EXISTS (SELECT 1 FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name=t.table_name AND c.collation_name IS NOT NULL AND c.collation_name<>'utf8mb4_general_ci')));
SET @sql := IF(@need_conv>0, 'ALTER TABLE `sfp_chat_message` CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- ============================================================================
-- 5. 幂等重定义 sp_sfp_prune_old_data()，保留原 9 类大表并纳入 Phase 1–5 日频快照表
--    使用 MySQL 客户端原生 \d 语句结束符切换（同时兼容 mysql CLI 与 sql_migrate.py）
--    每张表均通过 information_schema.COLUMNS 检查表与日期列存在，缺表不报错
-- ============================================================================
DROP PROCEDURE IF EXISTS sp_sfp_prune_old_data;
\d ;;
CREATE PROCEDURE sp_sfp_prune_old_data()
BEGIN
  DECLARE v_rows INT DEFAULT 0;
  DECLARE v_iter INT DEFAULT 0;

  -- 1. 分钟 K 线（保留近 35 自然日，单次最多 10 批 × 50000 行）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_price_history_minute' AND COLUMN_NAME='trade_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_price_history_minute
      WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 35 DAY), '%Y-%m-%d')
      LIMIT 50000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 2. 调度运行日志（保留近 30 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sys_job_log' AND COLUMN_NAME='create_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sys_job_log
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 30 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 3. AI 交易运行日志（保留近 60 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='plat_ai_trade_run_log' AND COLUMN_NAME='create_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM plat_ai_trade_run_log
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 60 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 4. 补分析归档废稿表（保留近 90 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_news_dropped' AND COLUMN_NAME='drop_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_news_dropped
      WHERE drop_time < DATE_SUB(NOW(), INTERVAL 90 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 5. 原始舆情资讯（保留近 270 天，覆盖 sfp-algo 210 天滚动窗口）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_news' AND COLUMN_NAME='create_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_news
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 270 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 6. 大盘舆情分析记录（保留近 365 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_analysis' AND COLUMN_NAME='create_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_analysis
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 7. 个股舆情算法得分（保留近 270 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='algo_symbol_sentiment' AND COLUMN_NAME='as_of') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM algo_symbol_sentiment
      WHERE as_of < DATE_SUB(CURDATE(), INTERVAL 270 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 8. 市场热度与 Top50 历史快照（保留近 365 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_heat_daily' AND COLUMN_NAME='trade_date') THEN
    DELETE FROM market_heat_daily
    WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 365 DAY), '%Y-%m-%d')
    LIMIT 20000;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_top50_snapshot' AND COLUMN_NAME='trade_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_top50_snapshot
      WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 365 DAY), '%Y-%m-%d')
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 9. 读模型聚合历史快照（保留近 30 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='quant_readmodel_snapshot' AND COLUMN_NAME='create_time') THEN
    DELETE FROM quant_readmodel_snapshot
    WHERE create_time < DATE_SUB(NOW(), INTERVAL 30 DAY)
    LIMIT 20000;
  END IF;

  -- 10. Phase 1: 点时股票池快照（保留近 730 天，满足 ML 滚动训练）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='algo_ml_universe_snapshot' AND COLUMN_NAME='trade_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM algo_ml_universe_snapshot
      WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 730 DAY), '%Y-%m-%d')
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 11. 量化历史成分股快照（保留近 730 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='quant_universe_snapshot' AND COLUMN_NAME='as_of_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM quant_universe_snapshot
      WHERE as_of_date < DATE_SUB(CURDATE(), INTERVAL 730 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 12. Phase 1/4: ML 预测快照（保留近 365 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='algo_ml_prediction' AND COLUMN_NAME='trade_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM algo_ml_prediction
      WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 365 DAY), '%Y-%m-%d')
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 13. Phase 1: 实体影响修订审计历史（保留近 180 天）与拒绝实体记录（保留近 90 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_entity_impact_history' AND COLUMN_NAME='create_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_entity_impact_history
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 180 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_entity_rejected' AND COLUMN_NAME='create_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_entity_rejected
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 90 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 14. Phase 1/4: ABSA 实体影响与事件簇（保留近 365 天，覆盖 365 天校准回望窗）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_entity_impact' AND COLUMN_NAME='event_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_entity_impact
      WHERE event_time < DATE_SUB(NOW(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_cluster_news' AND COLUMN_NAME='create_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_cluster_news
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sentiment_event_cluster' AND COLUMN_NAME='last_seen_at') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM sentiment_event_cluster
      WHERE last_seen_at < DATE_SUB(NOW(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 15. Phase 4: 板块日聚合快照（保留近 730 天）与热度异动（保留近 365 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_sector_daily' AND COLUMN_NAME='trade_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_sector_daily
      WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 730 DAY), '%Y-%m-%d')
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='algo_heat_anomaly' AND COLUMN_NAME='trade_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM algo_heat_anomaly
      WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 365 DAY), '%Y-%m-%d')
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 16. Phase 5: 聪明资金/微观结构/宏观事件/选股反证日频增长表
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_smart_money_daily' AND COLUMN_NAME='trade_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_smart_money_daily
      WHERE trade_date < DATE_SUB(CURDATE(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_microstructure_daily' AND COLUMN_NAME='trade_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_microstructure_daily
      WHERE trade_date < DATE_SUB(CURDATE(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_macro_event' AND COLUMN_NAME='event_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_macro_event
      WHERE event_date < DATE_SUB(CURDATE(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick_falsification' AND COLUMN_NAME='check_date') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM market_stock_pick_falsification
      WHERE check_date < DATE_SUB(CURDATE(), INTERVAL 180 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;

  -- 17. 多期因子质检历史（保留近 365 天）
  IF EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='quant_factor_qc_history' AND COLUMN_NAME='create_time') THEN
    SET v_iter = 0;
    REPEAT
      DELETE FROM quant_factor_qc_history
      WHERE create_time < DATE_SUB(NOW(), INTERVAL 365 DAY)
      LIMIT 20000;
      SET v_rows = ROW_COUNT();
      SET v_iter = v_iter + 1;
    UNTIL v_rows = 0 OR v_iter >= 10 END REPEAT;
  END IF;
END;;
\d ;

-- ============================================================================
-- 6. 幂等补齐 2026–2027 US/HK/CN 权威法定节假日（参照 market_holiday 结构）
-- ============================================================================
CREATE TABLE IF NOT EXISTS market_holiday (
  id BIGINT NOT NULL AUTO_INCREMENT COMMENT '主键ID',
  market VARCHAR(10) NOT NULL COMMENT '市场: CN/US/HK',
  holiday_date DATE NOT NULL COMMENT '休市日期(交易所当地时间)',
  name VARCHAR(64) NULL COMMENT '节假日名称',
  source VARCHAR(32) NOT NULL DEFAULT 'seed' COMMENT '来源: seed/manual/sync',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '创建时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_market_holiday (market, holiday_date),
  KEY ix_market_holiday_date (holiday_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='交易所休市日历表';

INSERT IGNORE INTO market_holiday (market, holiday_date, name, source) VALUES
-- CN (SSE/SZSE 2026 补全元旦末日与中秋节，及完整 2026-2027 权威休市日历)
('CN', '2026-01-01', '元旦', 'seed'),
('CN', '2026-01-02', '元旦', 'seed'),
('CN', '2026-01-03', '元旦', 'seed'),
('CN', '2026-02-15', '春节', 'seed'),
('CN', '2026-02-16', '春节', 'seed'),
('CN', '2026-02-17', '春节', 'seed'),
('CN', '2026-02-18', '春节', 'seed'),
('CN', '2026-02-19', '春节', 'seed'),
('CN', '2026-02-20', '春节', 'seed'),
('CN', '2026-02-21', '春节', 'seed'),
('CN', '2026-02-22', '春节', 'seed'),
('CN', '2026-02-23', '春节', 'seed'),
('CN', '2026-04-04', '清明节', 'seed'),
('CN', '2026-04-05', '清明节', 'seed'),
('CN', '2026-04-06', '清明节', 'seed'),
('CN', '2026-05-01', '劳动节', 'seed'),
('CN', '2026-05-02', '劳动节', 'seed'),
('CN', '2026-05-03', '劳动节', 'seed'),
('CN', '2026-05-04', '劳动节', 'seed'),
('CN', '2026-05-05', '劳动节', 'seed'),
('CN', '2026-06-19', '端午节', 'seed'),
('CN', '2026-06-20', '端午节', 'seed'),
('CN', '2026-06-21', '端午节', 'seed'),
('CN', '2026-09-25', '中秋节', 'seed'),
('CN', '2026-09-26', '中秋节', 'seed'),
('CN', '2026-09-27', '中秋节', 'seed'),
('CN', '2026-10-01', '国庆节', 'seed'),
('CN', '2026-10-02', '国庆节', 'seed'),
('CN', '2026-10-03', '国庆节', 'seed'),
('CN', '2026-10-04', '国庆节', 'seed'),
('CN', '2026-10-05', '国庆节', 'seed'),
('CN', '2026-10-06', '国庆节', 'seed'),
('CN', '2026-10-07', '国庆节', 'seed'),
('CN', '2027-01-01', '元旦', 'seed'),
('CN', '2027-01-02', '元旦', 'seed'),
('CN', '2027-01-03', '元旦', 'seed'),
('CN', '2027-02-05', '春节(除夕)', 'seed'),
('CN', '2027-02-06', '春节', 'seed'),
('CN', '2027-02-07', '春节', 'seed'),
('CN', '2027-02-08', '春节', 'seed'),
('CN', '2027-02-09', '春节', 'seed'),
('CN', '2027-02-10', '春节', 'seed'),
('CN', '2027-02-11', '春节', 'seed'),
('CN', '2027-02-12', '春节', 'seed'),
('CN', '2027-02-13', '春节', 'seed'),
('CN', '2027-04-03', '清明节', 'seed'),
('CN', '2027-04-04', '清明节', 'seed'),
('CN', '2027-04-05', '清明节', 'seed'),
('CN', '2027-05-01', '劳动节', 'seed'),
('CN', '2027-05-02', '劳动节', 'seed'),
('CN', '2027-05-03', '劳动节', 'seed'),
('CN', '2027-05-04', '劳动节', 'seed'),
('CN', '2027-05-05', '劳动节', 'seed'),
('CN', '2027-06-09', '端午节', 'seed'),
('CN', '2027-09-15', '中秋节', 'seed'),
('CN', '2027-10-01', '国庆节', 'seed'),
('CN', '2027-10-02', '国庆节', 'seed'),
('CN', '2027-10-03', '国庆节', 'seed'),
('CN', '2027-10-04', '国庆节', 'seed'),
('CN', '2027-10-05', '国庆节', 'seed'),
('CN', '2027-10-06', '国庆节', 'seed'),
('CN', '2027-10-07', '国庆节', 'seed'),
-- US (NYSE/NASDAQ 2026-2027 权威全天休市日历)
('US', '2026-01-01', 'New Year Day', 'seed'),
('US', '2026-01-19', 'MLK Jr. Day', 'seed'),
('US', '2026-02-16', 'Presidents Day', 'seed'),
('US', '2026-04-03', 'Good Friday', 'seed'),
('US', '2026-05-25', 'Memorial Day', 'seed'),
('US', '2026-06-19', 'Juneteenth', 'seed'),
('US', '2026-07-03', 'Independence Day Observed', 'seed'),
('US', '2026-09-07', 'Labor Day', 'seed'),
('US', '2026-11-26', 'Thanksgiving', 'seed'),
('US', '2026-12-25', 'Christmas', 'seed'),
('US', '2027-01-01', 'New Year Day', 'seed'),
('US', '2027-01-18', 'MLK Jr. Day', 'seed'),
('US', '2027-02-15', 'Presidents Day', 'seed'),
('US', '2027-03-26', 'Good Friday', 'seed'),
('US', '2027-05-31', 'Memorial Day', 'seed'),
('US', '2027-06-18', 'Juneteenth Observed', 'seed'),
('US', '2027-07-05', 'Independence Day Observed', 'seed'),
('US', '2027-09-06', 'Labor Day', 'seed'),
('US', '2027-11-25', 'Thanksgiving', 'seed'),
('US', '2027-12-24', 'Christmas Observed', 'seed'),
-- HK (HKEX 2026-2027 香港特区政府宪报法定公众假期，补全 2027 佛诞/端午/中秋翌日/重阳等)
('HK', '2026-01-01', '元旦', 'seed'),
('HK', '2026-02-17', '农历年初一', 'seed'),
('HK', '2026-02-18', '农历年初二', 'seed'),
('HK', '2026-02-19', '农历年初三', 'seed'),
('HK', '2026-04-03', '耶稣受难节', 'seed'),
('HK', '2026-04-04', '耶稣受难节翌日', 'seed'),
('HK', '2026-04-06', '清明节翌日', 'seed'),
('HK', '2026-04-07', '复活节星期一翌日', 'seed'),
('HK', '2026-05-01', '劳动节', 'seed'),
('HK', '2026-05-25', '佛诞翌日', 'seed'),
('HK', '2026-06-19', '端午节', 'seed'),
('HK', '2026-07-01', '香港特区成立纪念日', 'seed'),
('HK', '2026-09-26', '中秋节翌日', 'seed'),
('HK', '2026-10-01', '国庆日', 'seed'),
('HK', '2026-10-19', '重阳节翌日', 'seed'),
('HK', '2026-12-25', '圣诞节', 'seed'),
('HK', '2026-12-26', '圣诞节后第一个周日', 'seed'),
('HK', '2027-01-01', '元旦', 'seed'),
('HK', '2027-02-06', '农历年初一', 'seed'),
('HK', '2027-02-08', '农历年初三', 'seed'),
('HK', '2027-02-09', '农历年初四', 'seed'),
('HK', '2027-03-26', '耶稣受难节', 'seed'),
('HK', '2027-03-27', '耶稣受难节翌日', 'seed'),
('HK', '2027-03-29', '复活节星期一', 'seed'),
('HK', '2027-04-05', '清明节', 'seed'),
('HK', '2027-05-01', '劳动节', 'seed'),
('HK', '2027-05-13', '佛诞', 'seed'),
('HK', '2027-06-09', '端午节', 'seed'),
('HK', '2027-07-01', '香港特区成立纪念日', 'seed'),
('HK', '2027-09-16', '中秋节翌日', 'seed'),
('HK', '2027-10-01', '国庆日', 'seed'),
('HK', '2027-10-08', '重阳节', 'seed'),
('HK', '2027-12-25', '圣诞节', 'seed'),
('HK', '2027-12-27', '圣诞节翌日', 'seed');

-- ============================================================================
-- 7. 幂等校准误按北京时间写入的 sys_job cron 表达式（生产 SCHEDULER_TZ=UTC）
--    仅在当前 cron_expression 严格等于历史北京时间值时更新，保持幂等且不覆盖人工定制。
-- ============================================================================
SET @has_sys_job := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sys_job');

-- job_id=110: 亚太收盘市场分析（北京 16:35 -> UTC 08:35）
SET @sql := IF(@has_sys_job>0, 'UPDATE sys_job SET cron_expression=''0 35 8 * * ?'', update_by=''admin'', update_time=NOW() WHERE job_id=110 AND cron_expression=''0 35 16 * * ?''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- job_id=111: 美股收盘市场分析（北京 05:15 -> UTC 21:15）
SET @sql := IF(@has_sys_job>0, 'UPDATE sys_job SET cron_expression=''0 15 21 * * ?'', update_by=''admin'', update_time=NOW() WHERE job_id=111 AND cron_expression=''0 15 5 * * ?''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- job_id=164 / sector_backfill: 板块数据回填（北京 02:10 -> UTC 18:10）
SET @sql := IF(@has_sys_job>0, 'UPDATE sys_job SET cron_expression=''0 10 18 * * ?'', update_by=''admin'', update_time=NOW() WHERE (job_id=164 OR invoke_target=''sector_backfill'') AND cron_expression=''0 10 2 * * ?''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- job_id=165 / microstructure_compute: 微观结构指标计算（北京 02:20 -> UTC 18:20）
SET @sql := IF(@has_sys_job>0, 'UPDATE sys_job SET cron_expression=''0 20 18 * * ?'', update_by=''admin'', update_time=NOW() WHERE (job_id=165 OR invoke_target=''microstructure_compute'') AND cron_expression=''0 20 2 * * ?''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- job_id=166 / smart_money_sync: 聪明资金数据同步（北京 02:30 -> UTC 18:30）
SET @sql := IF(@has_sys_job>0, 'UPDATE sys_job SET cron_expression=''0 30 18 * * ?'', update_by=''admin'', update_time=NOW() WHERE (job_id=166 OR invoke_target=''smart_money_sync'') AND cron_expression=''0 30 2 * * ?''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- job_id=167 / macro_calendar_sync: 宏观事件日历同步（北京 02:40 -> UTC 18:40）
SET @sql := IF(@has_sys_job>0, 'UPDATE sys_job SET cron_expression=''0 40 18 * * ?'', update_by=''admin'', update_time=NOW() WHERE (job_id=167 OR invoke_target=''macro_calendar_sync'') AND cron_expression=''0 40 2 * * ?''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- job_id=168 / falsification_watch: 选股反证监控（北京 09:00-16:30 每 30 分钟 -> UTC 01:00-08:30 每 30 分钟）
SET @sql := IF(@has_sys_job>0, 'UPDATE sys_job SET cron_expression=''0 0/30 1-8 * * ?'', update_by=''admin'', update_time=NOW() WHERE (job_id=168 OR invoke_target=''falsification_watch'') AND cron_expression=''0 0/30 9-16 * * ?''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
