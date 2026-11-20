-- 2026-11 全平台系统优化幂等增量迁移脚本
-- 包含：缺失表补齐（自学习/集群主锁/复权因子/订单幂等）、核心复合索引、冗余索引清理、大表定时清理存储过程。
-- 全部语句采用幂等存储过程/IF NOT EXISTS，可安全重复执行。

-- 1. 补齐选股自学习核心表（此前漏同步进 sql/ 目录）
CREATE TABLE IF NOT EXISTS algo_model_versions (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  learner VARCHAR(32) NOT NULL,
  market VARCHAR(10) NOT NULL,
  version INT NOT NULL,
  params JSON NOT NULL,
  active TINYINT NOT NULL DEFAULT 0,
  prev_id BIGINT NULL,
  reason VARCHAR(512) NULL,
  bt_metrics JSON NULL,
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  activated_at DATETIME NULL,
  demoted_at DATETIME NULL,
  UNIQUE KEY uk_amv_learner_mkt_ver (learner, market, version),
  KEY ix_amv_active (learner, market, active)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='自学习模型权重版本表';

CREATE TABLE IF NOT EXISTS algo_learner_runs (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  learner VARCHAR(32) NOT NULL,
  market VARCHAR(10) NOT NULL,
  mode VARCHAR(16) NOT NULL,
  dry_run TINYINT NOT NULL DEFAULT 0,
  active_id BIGINT NULL,
  decision VARCHAR(24) NOT NULL,
  chosen_id BIGINT NULL,
  reason VARCHAR(512) NULL,
  window_days INT NULL,
  candidates MEDIUMTEXT NULL,
  run_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  KEY ix_alr_mkt_at (market, run_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='自学习回测与监控运行日志';

-- 2. 单主多备数据库主节点租约锁（基于 DB UTC_TIMESTAMP() 与单调 fencing epoch）
CREATE TABLE IF NOT EXISTS sfp_cluster_leader (
  lock_name   VARCHAR(64)  NOT NULL PRIMARY KEY,
  holder_id   VARCHAR(128) NOT NULL,
  epoch       BIGINT       NOT NULL DEFAULT 1,
  lease_until DATETIME     NOT NULL,
  updated_at  DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='单主多备集群主节点租约锁';

-- 3. 独立复权因子表（原始 OHLCV 与拆股/分红复权解耦）
CREATE TABLE IF NOT EXISTS market_adj_factor (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  trade_date VARCHAR(10) NOT NULL,
  split_factor DOUBLE NOT NULL DEFAULT 1.0,
  total_adj_factor DOUBLE NOT NULL DEFAULT 1.0,
  source VARCHAR(32) NULL,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  UNIQUE KEY uk_maf_mkt_sym_date (market, symbol, trade_date),
  KEY ix_maf_date (market, trade_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='三市场拆合股与现金分红复权因子表';

-- 4. 交易订单幂等与未知态对账意图表
CREATE TABLE IF NOT EXISTS trade_order_intent (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  client_order_id VARCHAR(64) NOT NULL,
  user_id BIGINT NOT NULL,
  market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  side VARCHAR(8) NOT NULL,
  order_type VARCHAR(16) NOT NULL,
  quantity DOUBLE NOT NULL,
  price DOUBLE NULL,
  status VARCHAR(16) NOT NULL DEFAULT 'pending' COMMENT 'pending/submitted/confirmed/failed/unknown',
  broker_order_id VARCHAR(64) NULL,
  message VARCHAR(500) NULL,
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  update_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  UNIQUE KEY uk_toi_client_order_id (client_order_id),
  KEY ix_toi_user_status (user_id, status, create_time)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='下单幂等意图与超时对账表';

-- 5. 幂等补齐历史表缺失列、新增高频复合索引并清理冗余索引
DROP PROCEDURE IF EXISTS sp_sfp_apply_opt_202611;
DELIMITER ;;
CREATE PROCEDURE sp_sfp_apply_opt_202611()
BEGIN
  -- 5.1 market_stock_pick 补齐线上列
  IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick' AND COLUMN_NAME='market') THEN
    ALTER TABLE market_stock_pick ADD COLUMN market VARCHAR(10) NOT NULL DEFAULT 'ALL' AFTER trade_date;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick' AND COLUMN_NAME='session_type') THEN
    ALTER TABLE market_stock_pick ADD COLUMN session_type VARCHAR(16) NOT NULL DEFAULT 'close' AFTER market;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick' AND COLUMN_NAME='slot') THEN
    ALTER TABLE market_stock_pick ADD COLUMN slot VARCHAR(16) NOT NULL DEFAULT '' AFTER session_type;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick' AND COLUMN_NAME='ai_calls') THEN
    ALTER TABLE market_stock_pick ADD COLUMN ai_calls INT NULL DEFAULT 0 AFTER ai_count;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick' AND COLUMN_NAME='duration_ms') THEN
    ALTER TABLE market_stock_pick ADD COLUMN duration_ms BIGINT NULL AFTER ai_calls;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick' AND COLUMN_NAME='run_time') THEN
    ALTER TABLE market_stock_pick ADD COLUMN run_time DATETIME NULL AFTER message;
  END IF;

  -- 5.2 market_price_history_daily 复合索引与冗余索引清理
  IF NOT EXISTS (SELECT 1 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_price_history_daily' AND INDEX_NAME='ix_mphd_market_sym_date') THEN
    ALTER TABLE market_price_history_daily ADD KEY ix_mphd_market_sym_date (market, symbol, trade_date);
  END IF;
  IF NOT EXISTS (SELECT 1 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_price_history_daily' AND INDEX_NAME='ix_mphd_market_date_sym') THEN
    ALTER TABLE market_price_history_daily ADD KEY ix_mphd_market_date_sym (market, trade_date, symbol);
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_price_history_daily' AND INDEX_NAME='ix_symbol') THEN
    ALTER TABLE market_price_history_daily DROP INDEX ix_symbol;
  END IF;

  -- 5.3 market_stock_pick 复合索引
  IF NOT EXISTS (SELECT 1 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick' AND INDEX_NAME='ix_msp_mkt_status_date_run') THEN
    ALTER TABLE market_stock_pick ADD KEY ix_msp_mkt_status_date_run (market, status, trade_date, run_time);
  END IF;

  -- 5.4 清理冗余索引（与唯一键完全重叠或左前缀覆盖）
  IF EXISTS (SELECT 1 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_heat_daily' AND INDEX_NAME='ix_market_heat_market_date') THEN
    ALTER TABLE market_heat_daily DROP INDEX ix_market_heat_market_date;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_top50_snapshot' AND INDEX_NAME='ix_market_top50_market_date') THEN
    ALTER TABLE market_top50_snapshot DROP INDEX ix_market_top50_market_date;
  END IF;
  IF EXISTS (SELECT 1 FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_stock_pick_item' AND INDEX_NAME='ix_pick_item_pick') THEN
    ALTER TABLE market_stock_pick_item DROP INDEX ix_pick_item_pick;
  END IF;
END ;;
DELIMITER ;
CALL sp_sfp_apply_opt_202611();
DROP PROCEDURE IF EXISTS sp_sfp_apply_opt_202611;

-- 6. 大表定时裁剪存储过程（可由运维 cron 或 MySQL Event 每日调用）
DROP PROCEDURE IF EXISTS sp_sfp_prune_old_data;
DELIMITER ;;
CREATE PROCEDURE sp_sfp_prune_old_data()
BEGIN
  -- 保留近 35 自然日（约 25 个交易日）分钟 K，分批删除避免长锁
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='market_price_history_minute') THEN
    DELETE FROM market_price_history_minute
    WHERE trade_date < DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 35 DAY), '%Y-%m-%d')
    LIMIT 50000;
  END IF;
  -- 保留近 30 天调度运行日志
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='sys_job_log') THEN
    DELETE FROM sys_job_log
    WHERE create_time < DATE_SUB(NOW(), INTERVAL 30 DAY)
    LIMIT 20000;
  END IF;
  -- 保留近 60 天 AI 交易运行日志
  IF EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='plat_ai_trade_run_log') THEN
    DELETE FROM plat_ai_trade_run_log
    WHERE create_time < DATE_SUB(NOW(), INTERVAL 60 DAY)
    LIMIT 20000;
  END IF;
END ;;
DELIMITER ;
