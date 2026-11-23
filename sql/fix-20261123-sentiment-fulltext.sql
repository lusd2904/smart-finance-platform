-- FIX 2026-11-23 (P4b): 为 sentiment_news.title 添加 MySQL ngram FULLTEXT 索引，
-- 支持中文/英文关键词的索引化全文检索（避免 %keyword% 全表扫描）。可重复执行。

SET @has := (SELECT COUNT(*) FROM information_schema.statistics
  WHERE table_schema = DATABASE() AND table_name = 'sentiment_news' AND index_name = 'idx_sentiment_news_ft_title');
SET @sql := IF(@has = 0,
  'ALTER TABLE sentiment_news ADD FULLTEXT INDEX idx_sentiment_news_ft_title (title) WITH PARSER ngram',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
