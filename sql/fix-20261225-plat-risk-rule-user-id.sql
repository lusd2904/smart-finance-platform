-- 补齐 plat_risk_rule.user_id 列及索引（0=全局默认规则）
-- 修复风控规则查询 Unknown column 'user_id' 及买入风控 Fail-Closed 异常。
-- 可重复执行（幂等增量迁移）。

SET @db := DATABASE();

SET @exists := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='plat_risk_rule' AND COLUMN_NAME='user_id'
);
SET @sql := IF(
  @exists=0,
  'ALTER TABLE plat_risk_rule ADD COLUMN user_id BIGINT NOT NULL DEFAULT 0 COMMENT ''用户ID（0=全局默认规则）'' AFTER rule_id',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @idx_exists := (
  SELECT COUNT(*) FROM information_schema.STATISTICS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='plat_risk_rule' AND INDEX_NAME='ix_risk_rule_user_type'
);
SET @sql := IF(
  @idx_exists=0,
  'ALTER TABLE plat_risk_rule ADD KEY ix_risk_rule_user_type (user_id, rule_type, enabled)',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
