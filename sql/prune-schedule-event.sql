-- 自动调度大表裁剪存储过程 sp_sfp_prune_old_data()（每日凌晨 03:00 执行一次）
-- 文件名按字母序排在 platform-optimization-202611.sql 之后，保证全新环境与存量环境均可幂等注册事件。
-- 需确保 MySQL 启动参数含 --event-scheduler=ON（已在 docker-compose.sentiment*.yml 配置）。

CREATE EVENT IF NOT EXISTS ev_sfp_prune_old_data
  ON SCHEDULE EVERY 1 DAY
  STARTS (TIMESTAMP(CURRENT_DATE) + INTERVAL 1 DAY + INTERVAL 3 HOUR)
  ON COMPLETION PRESERVE
  ENABLE
  COMMENT '每日 03:00 调用 sp_sfp_prune_old_data 裁剪 35 天前分钟K与过期运行日志'
  DO CALL sp_sfp_prune_old_data();
