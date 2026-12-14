-- FIX 2026-12-10: market_stock_pick 以 (trade_date, market, session_type, slot) 为 run 业务唯一键。
-- 背景：notify-worker upsertStockPickRun 原为先 SELECT 再 INSERT，并发会插入重复 run；
--       现改为单条 INSERT ... ON DUPLICATE KEY UPDATE，依赖本唯一键。
-- 步骤：1) 去重：每组保留「有条目(item)的最大 pick_id」，组内都无条目则保留最大 pick_id；
--       2) 删除孤立的 market_stock_pick_item；
--       3) 加唯一键 uk_msp_date_mkt_sess_slot；
--       4) 删除仅含 trade_date 的旧唯一键 uk_market_stock_pick_date（否则 ON DUPLICATE KEY 会命中它，
--          把同日其它市场/版本的 run 覆盖掉）。
-- 可重复执行；表或列不存在时整体跳过。

-- 0) 存在性保护（全新空库按字母序会先于建表/补列脚本执行）
SET @has_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick');
SET @has_item_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick_item');
SET @has_cols := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick'
    AND column_name IN ('trade_date', 'market', 'session_type', 'slot'));
SET @ready := (@has_tbl > 0 AND @has_item_tbl > 0 AND @has_cols = 4);

-- 1) 删除重复组里的多余 run
SET @sql := IF(@ready,
  'DELETE p FROM market_stock_pick p
   JOIN (
     SELECT m.trade_date, m.market, m.session_type, m.slot,
            COALESCE(MAX(CASE WHEN i.pick_id IS NOT NULL THEN m.pick_id END), MAX(m.pick_id)) AS keep_id
     FROM market_stock_pick m
     LEFT JOIN (SELECT DISTINCT pick_id FROM market_stock_pick_item) i ON i.pick_id = m.pick_id
     GROUP BY m.trade_date, m.market, m.session_type, m.slot
     HAVING COUNT(*) > 1
   ) k ON k.trade_date = p.trade_date AND k.market = p.market
      AND k.session_type = p.session_type AND k.slot = p.slot
   WHERE p.pick_id <> k.keep_id',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2) 删除孤立条目
SET @sql := IF(@ready,
  'DELETE i FROM market_stock_pick_item i
   LEFT JOIN market_stock_pick p ON p.pick_id = i.pick_id
   WHERE p.pick_id IS NULL',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 3) 新唯一键
SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick' AND index_name = 'uk_msp_date_mkt_sess_slot');
SET @sql := IF(@ready AND @has = 0,
  'ALTER TABLE market_stock_pick ADD UNIQUE KEY uk_msp_date_mkt_sess_slot (trade_date, market, session_type, slot), ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 4) 删除旧的仅 trade_date 唯一键
SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'market_stock_pick' AND index_name = 'uk_market_stock_pick_date');
SET @sql := IF(@ready AND @has > 0,
  'ALTER TABLE market_stock_pick DROP INDEX uk_market_stock_pick_date, ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
