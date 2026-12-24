-- 幂等增量迁移：校准量化定时任务 UTC cron 并启用数据采集/计算/监控类定时任务
-- 背景：
--   1. 生产 sfp-scheduler 使用 SCHEDULER_TZ=UTC；job_id 102/105/108 历史种子误按北京时间写入 06:00/06:10/06:40，
--      需校准为美股收盘后 UTC 22:00/22:10/22:40（北京时间 06:00/06:10/06:40）。
--   2. 启用以下 11 个纯数据采集/计算/分析/监控类定时任务（不涉及券商下单或模拟单执行）：
--      102 strategy_run（策略信号生成）
--      105 factor_scan（全市场因子日扫）
--      108 factor_qc（因子质检 IC/IR）
--      110 market_review（亚太收盘市场分析）
--      111 market_review（美股收盘市场分析）
--      116 daily_list_scan（次日策略清单扫描，不下单）
--      164 sector_backfill（板块数据回填）
--      165 microstructure_compute（微观结构指标计算）
--      166 smart_money_sync（聪明资金数据同步）
--      167 macro_calendar_sync（宏观事件日历同步）
--      168 falsification_watch（选股反证监控）
--   3. 以下任务刻意保持暂停（status='1'）：
--      - 1/2/3：RuoYi 演示测试任务
--      - 119：旧版全市场智能选股（已由分市场盘中/收盘任务 146-153 替代）
--      - 106 position_monitor / 112 auto_trade_scan / 118 daily_list_open：涉及持仓风控卖出与模拟单/委托执行，需人工确认后再开启

SET @has_sys_job := (
  SELECT COUNT(*) FROM information_schema.tables
  WHERE table_schema = DATABASE() AND table_name = 'sys_job'
);

-- 1. 幂等校准历史误按北京时间写入的 UTC cron（仅当当前值严格等于历史旧值时更新）
SET @sql := IF(@has_sys_job > 0,
  'UPDATE sys_job SET cron_expression=''0 0 22 * * ?'', update_by=''admin'', update_time=NOW() WHERE job_id=102 AND cron_expression=''0 0 6 * * ?''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @sql := IF(@has_sys_job > 0,
  'UPDATE sys_job SET cron_expression=''0 10 22 * * ?'', update_by=''admin'', update_time=NOW() WHERE job_id=105 AND cron_expression=''0 10 6 * * ?''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

SET @sql := IF(@has_sys_job > 0,
  'UPDATE sys_job SET cron_expression=''0 40 22 * * ?'', update_by=''admin'', update_time=NOW() WHERE job_id=108 AND cron_expression=''0 40 6 * * ?''',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;

-- 2. 幂等启用 11 个纯数据采集/计算/分析/监控定时任务
SET @sql := IF(@has_sys_job > 0,
  'UPDATE sys_job SET status=''0'', update_by=''admin'', update_time=NOW() WHERE status=''1'' AND job_id IN (102,105,108,110,111,116,164,165,166,167,168)',
  'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
