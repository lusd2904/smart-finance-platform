-- 补齐舆情表在开放接口(/open/sentiment/*)、早报过滤(skip_analysis=0)与分析写入中用到的增量列及索引
-- 无 DELIMITER 存储过程，全部采用 information_schema + PREPARE 幂等保护，兼容 docker mysql 与 pymysql。

-- 1. sentiment_news.skip_analysis（0=单条需AI分析，1=早报跳过AI分析且不计入仪表盘/复盘）
SET @col_skip := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'sentiment_news' AND COLUMN_NAME = 'skip_analysis'
);
SET @ddl := IF(
  @col_skip = 0,
  'ALTER TABLE `sentiment_news` ADD COLUMN `skip_analysis` TINYINT NOT NULL DEFAULT 0 COMMENT ''是否跳过AI分析(0单条 1早报)'' AFTER `analyzed`',
  'SELECT 1'
);
PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @ix_skip_an := (
  SELECT COUNT(*) FROM information_schema.STATISTICS
  WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'sentiment_news' AND INDEX_NAME = 'ix_sn_skip_analyzed_ctime'
);
SET @ddl := IF(
  @ix_skip_an = 0,
  'ALTER TABLE `sentiment_news` ADD KEY `ix_sn_skip_analyzed_ctime` (`skip_analysis`, `analyzed`, `create_time`)',
  'SELECT 1'
);
PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @ix_skip_pub := (
  SELECT COUNT(*) FROM information_schema.STATISTICS
  WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'sentiment_news' AND INDEX_NAME = 'ix_sn_skip_pub_time'
);
SET @ddl := IF(
  @ix_skip_pub = 0,
  'ALTER TABLE `sentiment_news` ADD KEY `ix_sn_skip_pub_time` (`skip_analysis`, `pub_time`)',
  'SELECT 1'
);
PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2. sentiment_analysis.title / stance / raw_response（补齐开放接口、仪表盘与补分析批次字段）
SET @col_title := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'sentiment_analysis' AND COLUMN_NAME = 'title'
);
SET @ddl := IF(
  @col_title = 0,
  'ALTER TABLE `sentiment_analysis` ADD COLUMN `title` VARCHAR(255) NULL COMMENT ''批次标题(实时轮/补分析)'' AFTER `news_ids`',
  'SELECT 1'
);
PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @col_stance := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'sentiment_analysis' AND COLUMN_NAME = 'stance'
);
SET @ddl := IF(
  @col_stance = 0,
  'ALTER TABLE `sentiment_analysis` ADD COLUMN `stance` VARCHAR(64) NULL COMMENT ''综合立场'' AFTER `summary`',
  'SELECT 1'
);
PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @col_raw := (
  SELECT COUNT(*) FROM information_schema.COLUMNS
  WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'sentiment_analysis' AND COLUMN_NAME = 'raw_response'
);
SET @ddl := IF(
  @col_raw = 0,
  'ALTER TABLE `sentiment_analysis` ADD COLUMN `raw_response` MEDIUMTEXT NULL COMMENT ''模型原始返回'' AFTER `error_msg`',
  'SELECT 1'
);
PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;
