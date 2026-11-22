-- FIX 2026-11-22 (P2): plat_auto_trade_decision 热查询（TodayStats / TodayBought / ListAutoDecisions）复合索引。
-- 查询形态：WHERE user_id=? AND create_time>=? AND side='BUY' AND status IN (...)
--           WHERE user_id=? [AND cycle_id=?] ORDER BY decision_id DESC LIMIT ?
-- 可重复执行。大表请在低峰期执行（ALGORITHM=INPLACE, LOCK=NONE 为在线 DDL）。

SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'plat_auto_trade_decision' AND index_name = 'idx_atd_user_time_side_status');
SET @sql := IF(@has = 0,
  'ALTER TABLE plat_auto_trade_decision ADD INDEX idx_atd_user_time_side_status (user_id, create_time, side, status), ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'plat_auto_trade_decision' AND index_name = 'idx_atd_user_cycle');
SET @sql := IF(@has = 0,
  'ALTER TABLE plat_auto_trade_decision ADD INDEX idx_atd_user_cycle (user_id, cycle_id), ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 说明：side 列历史上大小写混用，代码中仍保留 UPPER(side)（quant-worker 单测依赖该写法）。
-- 统一数据后可去掉 UPPER() 以便索引完整生效：
--   UPDATE plat_auto_trade_decision SET side = UPPER(side) WHERE side <> UPPER(side);
-- status 新增取值：pending（下单前预写）、unknown（结果未知待对账）。
