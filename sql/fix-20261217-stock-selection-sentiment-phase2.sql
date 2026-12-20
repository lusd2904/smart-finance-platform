-- 二期统一幂等增量：辩论归因、图谱候选、事件收益校准及特征扩展。

CREATE TABLE IF NOT EXISTS algo_debate_ab_attribution (
  market VARCHAR(10) NOT NULL,
  horizon INT NOT NULL DEFAULT 5,
  as_of VARCHAR(10) NOT NULL,
  window_days INT NOT NULL DEFAULT 60,
  sample_picks INT NOT NULL DEFAULT 0,
  downgrade_count INT NOT NULL DEFAULT 0,
  pre_debate_avg_excess DOUBLE NULL,
  post_debate_avg_excess DOUBLE NULL,
  delta_alpha DOUBLE NULL,
  t_stat DOUBLE NULL,
  p_value DOUBLE NULL,
  debate_degraded TINYINT(1) NOT NULL DEFAULT 0,
  degrade_reason VARCHAR(255) NULL,
  detail_json MEDIUMTEXT NULL,
  update_time DATETIME NOT NULL,
  PRIMARY KEY (market, horizon, as_of),
  KEY ix_adab_mkt_asof (market, as_of)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS symbol_entity_graph_candidate (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  src_symbol VARCHAR(32) NOT NULL,
  src_market VARCHAR(10) NOT NULL,
  dst_symbol VARCHAR(32) NOT NULL,
  dst_market VARCHAR(10) NOT NULL,
  relation_type VARCHAR(24) NOT NULL,
  suggested_weight DOUBLE NOT NULL DEFAULT 0.25,
  cooccurrence_count INT NOT NULL DEFAULT 1,
  return_corr DOUBLE NULL,
  evidence_json MEDIUMTEXT NULL,
  status VARCHAR(16) NOT NULL DEFAULT 'pending',
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE KEY uk_segc_edge (src_market, src_symbol, dst_market, dst_symbol, relation_type),
  KEY ix_segc_status (status, cooccurrence_count)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 清理跨市场复合键重复边，保留最大 id，再幂等升级唯一键。
SET @seg_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='symbol_entity_graph');
SET @seg_new_uk := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='symbol_entity_graph' AND index_name='uk_seg_mkt_edge');
SET @sql := IF(@seg_exists>0 AND @seg_new_uk=0, 'DELETE a FROM symbol_entity_graph a JOIN symbol_entity_graph b ON a.src_market=b.src_market AND a.src_symbol=b.src_symbol AND a.dst_market=b.dst_market AND a.dst_symbol=b.dst_symbol AND a.relation_type=b.relation_type AND a.id<b.id', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @seg_has_source := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='symbol_entity_graph' AND column_name='source');
SET @sql := IF(@seg_exists>0 AND @seg_has_source=0, 'ALTER TABLE symbol_entity_graph ADD COLUMN source VARCHAR(32) NULL DEFAULT ''manual''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @seg_old_uk := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='symbol_entity_graph' AND index_name='uk_seg_edge');
SET @sql := IF(@seg_exists>0 AND @seg_new_uk=0 AND @seg_old_uk>0, 'ALTER TABLE symbol_entity_graph DROP INDEX uk_seg_edge', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@seg_exists>0 AND @seg_new_uk=0, 'ALTER TABLE symbol_entity_graph ADD UNIQUE KEY uk_seg_mkt_edge (src_market, src_symbol, dst_market, dst_symbol, relation_type)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

CREATE TABLE IF NOT EXISTS sentiment_event_calibration (
  market VARCHAR(10) NOT NULL,
  event_type VARCHAR(32) NOT NULL,
  as_of VARCHAR(10) NOT NULL,
  sample_count INT NOT NULL DEFAULT 0,
  avg_excess_1d DOUBLE NULL,
  avg_excess_5d DOUBLE NULL,
  avg_excess_10d DOUBLE NULL,
  t_stat_5d DOUBLE NULL,
  recommended_weight DOUBLE NOT NULL DEFAULT 1.0,
  recommended_half_life_hours DOUBLE NOT NULL DEFAULT 24.0,
  calibrated TINYINT(1) NOT NULL DEFAULT 0,
  detail_json MEDIUMTEXT NULL,
  update_time DATETIME NOT NULL,
  PRIMARY KEY (market, event_type, as_of),
  KEY ix_sec_cal_mkt (market, as_of)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- 以下扩展仅在目标表存在且列缺失时执行。
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='absa_surprise');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN absa_surprise DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='absa_novelty');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN absa_novelty DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='absa_done_count');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN absa_done_count INT NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_symbol_sentiment' AND column_name='high_risk_count');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE algo_symbol_sentiment ADD COLUMN high_risk_count INT NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item' AND column_name='pre_debate_recommendation');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE market_stock_pick_item ADD COLUMN pre_debate_recommendation VARCHAR(16) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item' AND column_name='debate_verdict');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE market_stock_pick_item ADD COLUMN debate_verdict VARCHAR(32) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='market_stock_pick_item' AND column_name='debate_downgraded');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE market_stock_pick_item ADD COLUMN debate_downgraded TINYINT(1) NOT NULL DEFAULT 0', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster');
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='entity_anchors_json');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN entity_anchors_json VARCHAR(1000) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='sentiment_event_cluster' AND column_name='multi_source_summary');
SET @sql := IF(@table_exists>0 AND @has_col=0, 'ALTER TABLE sentiment_event_cluster ADD COLUMN multi_source_summary MEDIUMTEXT NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
