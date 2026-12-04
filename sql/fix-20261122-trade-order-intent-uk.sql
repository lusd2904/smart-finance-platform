-- FIX 2026-11-22 (T2e/T2b): trade_order_intent 唯一键改为 (user_id, client_order_id)，
-- 防止 ON DUPLICATE KEY UPDATE 跨用户覆盖意向记录，并作为下单幂等的 DB 兜底。
-- 代码侧（trade-api repo.RecordOrderIntent）已在迁移前对跨用户冲突做了保护。可重复执行。

-- 0) 目标表存在性保护（避免全新空库按字母序重放时先于建表脚本执行而失败）
SET @has_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'trade_order_intent');

-- 1) 预检查：同一 client_order_id 是否被多个用户使用（新唯一键下允许，但值得人工确认）
SET @sql := IF(@has_tbl > 0,
  'SELECT client_order_id, COUNT(DISTINCT user_id) AS users, COUNT(*) AS cnt FROM trade_order_intent GROUP BY client_order_id HAVING users > 1 LIMIT 100',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2) 新增复合唯一键（若已存在则跳过）
SET @has_new := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'trade_order_intent' AND index_name = 'uk_toi_user_cid');
SET @sql := IF(@has_tbl > 0 AND @has_new = 0,
  'ALTER TABLE trade_order_intent ADD UNIQUE KEY uk_toi_user_cid (user_id, client_order_id), ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 3) 删除旧的单列唯一键
SET @has_old := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'trade_order_intent' AND index_name = 'uk_toi_client_order_id');
SET @sql := IF(@has_tbl > 0 AND @has_old > 0,
  'ALTER TABLE trade_order_intent DROP INDEX uk_toi_client_order_id, ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 4) 状态列注释补充 rejected（代码现在会写入 pending/submitted/unknown/rejected）
SET @sql := IF(@has_tbl > 0,
  'ALTER TABLE trade_order_intent MODIFY COLUMN status VARCHAR(16) NOT NULL DEFAULT ''pending'' COMMENT ''pending/submitted/confirmed/failed/unknown/rejected''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
