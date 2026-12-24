-- 2026-12-25 超级专家联合体检整改：幂等增量 DDL（兼容 MySQL 8，可重复执行）
-- 1. market_watchlist_analysis 覆盖索引：优化 WatchlistOverview 慢查询（消除 TEXT/JSON filesort）
-- 2. algo_sentiment_price_corr 补齐 spearman_same / spearman_next / t_stat_same / t_stat_next 四列
-- 3. plat_feishu_subscription 扩宽 personal_webhook / group_webhook 至 VARCHAR(1024) 容纳加密密文

SET @db := DATABASE();

-- 1) market_watchlist_analysis 覆盖索引 idx_mwa_user_sym_mkt_time
SET @tbl_exists := (
  SELECT COUNT(*) FROM information_schema.TABLES
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='market_watchlist_analysis'
);
SET @idx_exists := (
  SELECT COUNT(*) FROM information_schema.STATISTICS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='market_watchlist_analysis' AND INDEX_NAME='idx_mwa_user_sym_mkt_time'
);
SET @sql := IF(
  @tbl_exists > 0 AND @idx_exists = 0,
  'ALTER TABLE market_watchlist_analysis ADD INDEX idx_mwa_user_sym_mkt_time (user_id, symbol, market, analysis_time, analysis_id), ALGORITHM=INPLACE, LOCK=NONE',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2) algo_sentiment_price_corr 补齐 4 个可空统计列
SET @tbl_exists := (
  SELECT COUNT(*) FROM information_schema.TABLES
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='algo_sentiment_price_corr'
);

SET @col_exists := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='algo_sentiment_price_corr' AND COLUMN_NAME='spearman_same'
);
SET @sql := IF(
  @tbl_exists > 0 AND @col_exists = 0,
  'ALTER TABLE algo_sentiment_price_corr ADD COLUMN spearman_same DOUBLE NULL COMMENT ''当日 Spearman 秩相关''',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @col_exists := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='algo_sentiment_price_corr' AND COLUMN_NAME='spearman_next'
);
SET @sql := IF(
  @tbl_exists > 0 AND @col_exists = 0,
  'ALTER TABLE algo_sentiment_price_corr ADD COLUMN spearman_next DOUBLE NULL COMMENT ''次日 Spearman 秩相关''',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @col_exists := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='algo_sentiment_price_corr' AND COLUMN_NAME='t_stat_same'
);
SET @sql := IF(
  @tbl_exists > 0 AND @col_exists = 0,
  'ALTER TABLE algo_sentiment_price_corr ADD COLUMN t_stat_same DOUBLE NULL COMMENT ''当日 Pearson t 统计量''',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @col_exists := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='algo_sentiment_price_corr' AND COLUMN_NAME='t_stat_next'
);
SET @sql := IF(
  @tbl_exists > 0 AND @col_exists = 0,
  'ALTER TABLE algo_sentiment_price_corr ADD COLUMN t_stat_next DOUBLE NULL COMMENT ''次日 Pearson t 统计量''',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 3) plat_feishu_subscription 扩宽 personal_webhook / group_webhook 至 VARCHAR(1024)
SET @tbl_exists := (
  SELECT COUNT(*) FROM information_schema.TABLES
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='plat_feishu_subscription'
);

SET @col_len := (
  SELECT COALESCE(MAX(CHARACTER_MAXIMUM_LENGTH), 0) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='plat_feishu_subscription' AND COLUMN_NAME='personal_webhook'
);
SET @sql := IF(
  @tbl_exists > 0 AND @col_len > 0 AND @col_len < 1024,
  'ALTER TABLE plat_feishu_subscription MODIFY COLUMN personal_webhook VARCHAR(1024) NULL COMMENT ''个人机器人 Webhook（支持密文存储）''',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @col_len := (
  SELECT COALESCE(MAX(CHARACTER_MAXIMUM_LENGTH), 0) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA=@db AND TABLE_NAME='plat_feishu_subscription' AND COLUMN_NAME='group_webhook'
);
SET @sql := IF(
  @tbl_exists > 0 AND @col_len > 0 AND @col_len < 1024,
  'ALTER TABLE plat_feishu_subscription MODIFY COLUMN group_webhook VARCHAR(1024) NULL COMMENT ''群机器人 Webhook（支持密文存储）''',
  'SELECT 1'
);
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
