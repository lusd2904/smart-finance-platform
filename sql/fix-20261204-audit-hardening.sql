-- FIX 2026-12-04: 审计加固幂等增量脚本
-- 1) plat_ai_batch_run 补充 user_id 列及索引，支持跨租户/多用户隔离审计
-- 2) sfp_cluster_leader 补充 heartbeat_seq 列，避免同秒续租时因秒级 DATETIME 相等导致租约状态歧义

SET @has_batch_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'plat_ai_batch_run');
SET @has_batch_uid := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'plat_ai_batch_run' AND column_name = 'user_id');
SET @sql := IF(@has_batch_tbl > 0 AND @has_batch_uid = 0,
  'ALTER TABLE plat_ai_batch_run ADD COLUMN user_id BIGINT NOT NULL DEFAULT 0 COMMENT ''发起用户ID'' AFTER batch_id',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_batch_idx := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'plat_ai_batch_run' AND index_name = 'idx_plat_ai_batch_run_user_id');
SET @sql := IF(@has_batch_tbl > 0 AND @has_batch_idx = 0,
  'ALTER TABLE plat_ai_batch_run ADD INDEX idx_plat_ai_batch_run_user_id (user_id)',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @has_leader_tbl := (SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'sfp_cluster_leader');
SET @has_leader_seq := (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'sfp_cluster_leader' AND column_name = 'heartbeat_seq');
SET @sql := IF(@has_leader_tbl > 0 AND @has_leader_seq = 0,
  'ALTER TABLE sfp_cluster_leader ADD COLUMN heartbeat_seq BIGINT NOT NULL DEFAULT 0 COMMENT ''同秒续租递增心跳序号''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
