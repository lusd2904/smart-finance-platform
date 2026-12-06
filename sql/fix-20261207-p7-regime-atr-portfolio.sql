-- Phase P7: 持仓 ATR 动态出场状态表与多标的组合回测扩展字段（幂等增量迁移）

CREATE TABLE IF NOT EXISTS quant_position_exit_state (
  user_id BIGINT NOT NULL,
  market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  entry_date VARCHAR(10) NOT NULL,
  entry_price DOUBLE NOT NULL DEFAULT 0,
  high_water_mark DOUBLE NOT NULL DEFAULT 0,
  tp_stage TINYINT NOT NULL DEFAULT 0 COMMENT '分批止盈已触发阶段(0/1/2)',
  last_atr DOUBLE NOT NULL DEFAULT 0,
  trailing_stop_price DOUBLE NOT NULL DEFAULT 0,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (user_id, market, symbol),
  KEY ix_qpes_upd (update_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='持仓 ATR 自适应追踪止损与分批止盈状态跟踪';

SET @has_bt_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'plat_backtest_run');

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'plat_backtest_run' AND column_name = 'run_type');
SET @sql := IF(@has_bt_tbl > 0 AND @has_col = 0,
  'ALTER TABLE plat_backtest_run ADD COLUMN run_type VARCHAR(16) NOT NULL DEFAULT ''single'' COMMENT ''回测类型(single/portfolio)''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'plat_backtest_run' AND column_name = 'symbols_json');
SET @sql := IF(@has_bt_tbl > 0 AND @has_col = 0,
  'ALTER TABLE plat_backtest_run ADD COLUMN symbols_json TEXT NULL COMMENT ''组合回测标的列表JSON''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_col := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'plat_backtest_run' AND column_name = 'metrics_json');
SET @sql := IF(@has_bt_tbl > 0 AND @has_col = 0,
  'ALTER TABLE plat_backtest_run ADD COLUMN metrics_json MEDIUMTEXT NULL COMMENT ''组合回测Alpha/Beta/敏感性明细JSON''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
