-- Phase P6: 轻量 ML 排序模型（Ridge + LightGBM Ranker）、Purged-Embargo 评估、概率校准、特征 PSI 与 AI A/B 归因表（幂等增量迁移）

CREATE TABLE IF NOT EXISTS algo_ml_prediction (
  market VARCHAR(10) NOT NULL,
  trade_date VARCHAR(10) NOT NULL,
  horizon INT NOT NULL DEFAULT 5,
  symbol VARCHAR(32) NOT NULL,
  name VARCHAR(128) NULL,
  industry VARCHAR(64) NULL,
  model_version VARCHAR(32) NOT NULL DEFAULT 'p6-v1',
  ridge_score DOUBLE NULL,
  lgbm_score DOUBLE NULL,
  ensemble_score DOUBLE NOT NULL DEFAULT 0,
  pred_excess_pct DOUBLE NULL,
  raw_prob DOUBLE NULL,
  calibrated_prob DOUBLE NULL,
  calibration_method VARCHAR(16) NULL,
  shap_base DOUBLE NULL,
  shap_json MEDIUMTEXT NULL,
  psi_status VARCHAR(16) NOT NULL DEFAULT 'ok',
  update_time DATETIME NOT NULL,
  PRIMARY KEY (market, trade_date, horizon, symbol),
  KEY ix_amp_mkt_h_date (market, horizon, trade_date),
  KEY ix_amp_sym_h_date (symbol, horizon, trade_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='ML 排序预测、校准概率与逐特征 SHAP 归因（按市场/日期/周期/标的）';

CREATE TABLE IF NOT EXISTS algo_ml_model_eval (
  market VARCHAR(10) NOT NULL,
  horizon INT NOT NULL DEFAULT 5,
  model_name VARCHAR(32) NOT NULL,
  as_of VARCHAR(10) NOT NULL,
  sample_days INT NOT NULL DEFAULT 0,
  sample_rows INT NOT NULL DEFAULT 0,
  n_folds INT NOT NULL DEFAULT 0,
  purge_days INT NOT NULL DEFAULT 5,
  embargo_days INT NOT NULL DEFAULT 2,
  rank_ic_mean DOUBLE NULL,
  rank_ic_ir DOUBLE NULL,
  sharpe DOUBLE NULL,
  dsr DOUBLE NULL,
  bh_fdr_p DOUBLE NULL,
  raw_brier DOUBLE NULL,
  calibrated_brier DOUBLE NULL,
  calibration_method VARCHAR(16) NULL,
  psi_max DOUBLE NULL,
  psi_status VARCHAR(16) NOT NULL DEFAULT 'ok',
  psi_json MEDIUMTEXT NULL,
  fold_metrics_json MEDIUMTEXT NULL,
  gate_passed TINYINT(1) NOT NULL DEFAULT 0,
  gate_reason VARCHAR(255) NULL,
  update_time DATETIME NOT NULL,
  PRIMARY KEY (market, horizon, model_name, as_of),
  KEY ix_amme_mkt_asof (market, as_of)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='ML 模型 Purged+Embargo CV、DSR、BH-FDR、Brier 校准与特征 PSI 监控';

CREATE TABLE IF NOT EXISTS algo_ai_ab_attribution (
  market VARCHAR(10) NOT NULL,
  horizon INT NOT NULL DEFAULT 5,
  as_of VARCHAR(10) NOT NULL,
  window_days INT NOT NULL DEFAULT 60,
  sample_picks INT NOT NULL DEFAULT 0,
  override_count INT NOT NULL DEFAULT 0,
  ai_avg_excess DOUBLE NULL,
  rule_avg_excess DOUBLE NULL,
  delta_alpha DOUBLE NULL,
  ai_hit_rate DOUBLE NULL,
  rule_hit_rate DOUBLE NULL,
  t_stat DOUBLE NULL,
  p_value DOUBLE NULL,
  ai_degraded TINYINT(1) NOT NULL DEFAULT 0,
  degrade_reason VARCHAR(255) NULL,
  detail_json MEDIUMTEXT NULL,
  update_time DATETIME NOT NULL,
  PRIMARY KEY (market, horizon, as_of),
  KEY ix_aaab_mkt_asof (market, as_of)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='AI 覆写 vs 纯规则 Top-N 增量 Alpha A/B 归因与自动降级状态';

SET @has_pick_item_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick_item');

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick_item' AND column_name = 'rule_recommendation');
SET @sql := IF(@has_pick_item_tbl > 0 AND @has_col = 0,
  'ALTER TABLE market_stock_pick_item ADD COLUMN rule_recommendation VARCHAR(16) NULL COMMENT ''AI覆写前的纯规则推荐等级''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick_item' AND column_name = 'rule_stance');
SET @sql := IF(@has_pick_item_tbl > 0 AND @has_col = 0,
  'ALTER TABLE market_stock_pick_item ADD COLUMN rule_stance VARCHAR(16) NULL COMMENT ''AI覆写前的纯规则立场''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick_item' AND column_name = 'ai_degraded');
SET @sql := IF(@has_pick_item_tbl > 0 AND @has_col = 0,
  'ALTER TABLE market_stock_pick_item ADD COLUMN ai_degraded TINYINT(1) NOT NULL DEFAULT 0 COMMENT ''是否因A/B负增益自动降级AI为仅解释模式''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
