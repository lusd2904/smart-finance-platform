-- Phase P5: 因子质检淘汰状态字段与多期滚动 RankIC 历史表（幂等增量迁移）

SET @has_qc_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'quant_factor_qc');

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'quant_factor_qc' AND column_name = 'qc_status');
SET @sql := IF(@has_qc_tbl > 0 AND @has_col = 0,
  'ALTER TABLE quant_factor_qc ADD COLUMN qc_status VARCHAR(16) NOT NULL DEFAULT ''active'' COMMENT ''因子质检状态(active/decayed/pruned/insufficient)''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'quant_factor_qc' AND column_name = 'weight_mult');
SET @sql := IF(@has_qc_tbl > 0 AND @has_col = 0,
  'ALTER TABLE quant_factor_qc ADD COLUMN weight_mult DOUBLE NOT NULL DEFAULT 1.0 COMMENT ''QC动态权重乘子(0..1.25)''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'quant_factor_qc' AND column_name = 'rolling_ic_mean');
SET @sql := IF(@has_qc_tbl > 0 AND @has_col = 0,
  'ALTER TABLE quant_factor_qc ADD COLUMN rolling_ic_mean DOUBLE NULL COMMENT ''多期滚动RankIC均值''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'quant_factor_qc' AND column_name = 'fail_streak');
SET @sql := IF(@has_qc_tbl > 0 AND @has_col = 0,
  'ALTER TABLE quant_factor_qc ADD COLUMN fail_streak INT NOT NULL DEFAULT 0 COMMENT ''连续失效期数''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'quant_factor_qc' AND column_name = 'status_reason');
SET @sql := IF(@has_qc_tbl > 0 AND @has_col = 0,
  'ALTER TABLE quant_factor_qc ADD COLUMN status_reason VARCHAR(255) NULL COMMENT ''淘汰或衰减判定原因''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

CREATE TABLE IF NOT EXISTS quant_factor_qc_history (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  factor_key VARCHAR(32) NOT NULL,
  factor_label VARCHAR(64) NULL,
  family VARCHAR(32) NOT NULL DEFAULT '',
  market VARCHAR(10) NOT NULL DEFAULT 'US',
  horizon INT NOT NULL DEFAULT 5,
  as_of VARCHAR(16) NOT NULL,
  ic_mean DOUBLE NULL,
  ir DOUBLE NULL,
  t_stat DOUBLE NULL,
  spread DOUBLE NULL,
  turnover DOUBLE NULL,
  sample_dates INT NOT NULL DEFAULT 0,
  qc_status VARCHAR(16) NOT NULL DEFAULT 'active',
  weight_mult DOUBLE NOT NULL DEFAULT 1.0,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE KEY uk_qfqh_key_mkt_h_asof (factor_key, market, horizon, as_of),
  KEY ix_qfqh_mkt_asof (market, as_of),
  KEY ix_qfqh_key_mkt (factor_key, market, horizon, as_of)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='多期因子质检滚动 RankIC 与自动淘汰状态历史';
