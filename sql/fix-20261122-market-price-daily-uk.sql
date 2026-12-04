-- FIX 2026-11-22 (P3): market_price_history_daily 唯一键加入 market（与分钟表 uniq_symbol_market_bar_time 一致），
-- 并清理与新唯一键重复的普通索引。执行前请先确认写入代码的 ON DUPLICATE KEY 语义（同一 symbol 不同 market 将成为两行）。
-- 大表请在低峰期执行；可重复执行。

-- 0) 目标表存在性保护（避免全新空库冷启动按字母序执行失败）
SET @has_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'market_price_history_daily');

-- 1) 新唯一键 (market, symbol, trade_date)
SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'market_price_history_daily' AND index_name = 'uniq_mkt_symbol_trade_date');
SET @sql := IF(@has_tbl > 0 AND @has = 0,
  'ALTER TABLE market_price_history_daily ADD UNIQUE KEY uniq_mkt_symbol_trade_date (market, symbol, trade_date), ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2) 保留以 symbol 开头的普通索引（按代码查询、不带 market 的旧查询仍可走索引）
SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'market_price_history_daily' AND index_name = 'ix_mphd_symbol_date');
SET @sql := IF(@has_tbl > 0 AND @has = 0,
  'ALTER TABLE market_price_history_daily ADD KEY ix_mphd_symbol_date (symbol, trade_date), ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 3) 删除旧唯一键（不含 market）
SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'market_price_history_daily' AND index_name = 'uniq_symbol_trade_date');
SET @sql := IF(@has_tbl > 0 AND @has > 0,
  'ALTER TABLE market_price_history_daily DROP INDEX uniq_symbol_trade_date, ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 4) 删除与新唯一键列序完全相同的冗余索引
SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'market_price_history_daily' AND index_name = 'ix_mphd_market_sym_date');
SET @sql := IF(@has_tbl > 0 AND @has > 0,
  'ALTER TABLE market_price_history_daily DROP INDEX ix_mphd_market_sym_date, ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
