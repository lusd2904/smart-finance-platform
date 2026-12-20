-- 三期选股回测与多市场情绪兼容增量。
SET @table_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_pick_backtest');
SET @has_ret_10d := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_pick_backtest' AND column_name='ret_10d');
SET @sql := IF(@table_exists>0 AND @has_ret_10d=0, 'ALTER TABLE algo_pick_backtest ADD COLUMN ret_10d DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @has_bench_10d := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_pick_backtest' AND column_name='bench_10d');
SET @sql := IF(@table_exists>0 AND @has_bench_10d=0, 'ALTER TABLE algo_pick_backtest ADD COLUMN bench_10d DOUBLE NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @ane_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_news_event');
SET @ane_market := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND column_name='market');
SET @sql := IF(@ane_exists>0 AND @ane_market=0, 'ALTER TABLE algo_news_event ADD COLUMN market VARCHAR(10) NULL AFTER day', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @ane_has_market := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND column_name='market');
SET @ane_pk_market := (SELECT COUNT(*) FROM information_schema.key_column_usage WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND constraint_name='PRIMARY' AND column_name='market');
SET @sql := IF(@ane_exists>0 AND @ane_has_market>0 AND @ane_pk_market=0,
 'UPDATE algo_news_event SET market=CASE WHEN symbol LIKE ''%.HK'' THEN ''HK'' WHEN symbol REGEXP ''^[0-9]{6}[.](SH|SZ|BJ)$'' THEN ''CN'' ELSE ''US'' END WHERE market IS NULL OR market=''''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
-- 临时 UUID 区分完全相同时间的行；重复执行会继续使用已有 UUID。
SET @ane_dedup_id := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND column_name='_phase3_dedup_id');
SET @sql := IF(@ane_exists>0 AND @ane_pk_market=0 AND @ane_dedup_id=0, 'ALTER TABLE algo_news_event ADD COLUMN _phase3_dedup_id CHAR(36) NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@ane_exists>0 AND @ane_pk_market=0, 'UPDATE algo_news_event SET _phase3_dedup_id=UUID() WHERE _phase3_dedup_id IS NULL', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@ane_exists>0 AND @ane_pk_market=0,
 'DELETE a FROM algo_news_event a JOIN algo_news_event b ON a.symbol=b.symbol AND a.day=b.day AND a.market=b.market AND (COALESCE(a.update_time,''1000-01-01'')<COALESCE(b.update_time,''1000-01-01'') OR (COALESCE(a.update_time,''1000-01-01'')=COALESCE(b.update_time,''1000-01-01'') AND a._phase3_dedup_id<b._phase3_dedup_id))', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @ane_pk_count := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND index_name='PRIMARY');
SET @sql := IF(@ane_exists>0 AND @ane_pk_market=0 AND @ane_pk_count>0, 'ALTER TABLE algo_news_event MODIFY COLUMN market VARCHAR(10) NOT NULL, DROP PRIMARY KEY, ADD PRIMARY KEY (market,symbol,day)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @sql := IF(@ane_exists>0 AND @ane_has_market>0 AND @ane_pk_market=0 AND @ane_pk_count=0, 'ALTER TABLE algo_news_event MODIFY COLUMN market VARCHAR(10) NOT NULL, ADD PRIMARY KEY (market,symbol,day)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @ane_dedup_id := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND column_name='_phase3_dedup_id');
SET @sql := IF(@ane_exists>0 AND @ane_dedup_id>0, 'ALTER TABLE algo_news_event DROP COLUMN _phase3_dedup_id', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @ane_ix := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_news_event' AND index_name='ix_ane_mkt_day');
SET @sql := IF(@ane_exists>0 AND @ane_ix=0, 'ALTER TABLE algo_news_event ADD KEY ix_ane_mkt_day (market,day)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @arc_exists := (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='algo_rating_change');
SET @arc_market := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_rating_change' AND column_name='market');
SET @sql := IF(@arc_exists>0 AND @arc_market=0, 'ALTER TABLE algo_rating_change ADD COLUMN market VARCHAR(10) NOT NULL DEFAULT ''US''', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
SET @arc_ix := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='algo_rating_change' AND index_name='ix_arc_mkt_time');
SET @arc_market := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='algo_rating_change' AND column_name='market');
SET @sql := IF(@arc_exists>0 AND @arc_market>0 AND @arc_ix=0, 'ALTER TABLE algo_rating_change ADD KEY ix_arc_mkt_time (market,change_time)', 'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
