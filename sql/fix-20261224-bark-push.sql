-- Bark 智能消息推送：按用户隔离订阅 + 幂等去重日志 + 5 分钟轮询任务（job_id=169）
-- 支持：
--   1. A股/港股/美股盘前战报（隔夜/跨周末舆情总结 + 开盘推荐）与收盘复盘（收盘总结 + 盘中舆情）
--   2. 自选/持仓 P0 高危黑天鹅与逻辑证伪实时推送（timeSensitive）
--   3. 平台运维异常告警开关与美股凌晨收盘静默模式（level=passive）
-- 可重复执行（幂等），严禁修改历史 SQL。

CREATE TABLE IF NOT EXISTS plat_bark_subscription (
  sub_id BIGINT NOT NULL AUTO_INCREMENT COMMENT '订阅ID',
  user_id BIGINT NOT NULL COMMENT '用户ID',
  enabled CHAR(1) NOT NULL DEFAULT '0' COMMENT '是否启用(1启用 0停用)',
  server_url VARCHAR(255) NOT NULL DEFAULT 'https://api.day.app' COMMENT 'Bark 服务地址',
  device_key VARCHAR(512) NULL COMMENT 'Bark Device Key（v1:密文存储）',
  markets VARCHAR(32) NOT NULL DEFAULT 'CN,HK,US' COMMENT '订阅市场(逗号分隔)',
  enable_premarket CHAR(1) NOT NULL DEFAULT '1' COMMENT '盘前战报(推荐+隔夜舆情)',
  enable_close_review CHAR(1) NOT NULL DEFAULT '1' COMMENT '收盘复盘(总结+盘中舆情)',
  enable_risk_alert CHAR(1) NOT NULL DEFAULT '1' COMMENT '自选/持仓P0高危与证伪实时推',
  enable_ops_alert CHAR(1) NOT NULL DEFAULT '0' COMMENT '平台运维/异常委托实时告警',
  quiet_us_close CHAR(1) NOT NULL DEFAULT '1' COMMENT '美股凌晨收盘使用passive静默推送',
  sound VARCHAR(64) NOT NULL DEFAULT '' COMMENT '可选提示音',
  last_error VARCHAR(500) NULL COMMENT '最近一次推送错误(脱敏)',
  create_time DATETIME NULL DEFAULT CURRENT_TIMESTAMP,
  update_time DATETIME NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (sub_id),
  UNIQUE KEY uk_bark_sub_user (user_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='Bark 消息推送用户订阅';

CREATE TABLE IF NOT EXISTS plat_bark_push_log (
  id BIGINT NOT NULL AUTO_INCREMENT COMMENT '日志ID',
  user_id BIGINT NOT NULL COMMENT '用户ID',
  market VARCHAR(16) NOT NULL DEFAULT '' COMMENT '市场(CN/HK/US/OPS/TEST)',
  slot VARCHAR(32) NOT NULL DEFAULT '' COMMENT '时段类型(premarket/close_review/risk_alert/ops_alert/test)',
  trade_date VARCHAR(16) NOT NULL DEFAULT '' COMMENT '交易日YYYY-MM-DD',
  dedup_key VARCHAR(128) NOT NULL COMMENT '幂等去重键',
  title VARCHAR(255) NOT NULL DEFAULT '' COMMENT '推送标题',
  subtitle VARCHAR(255) NOT NULL DEFAULT '' COMMENT '推送副标题',
  body TEXT NULL COMMENT '推送正文',
  level VARCHAR(32) NOT NULL DEFAULT 'active' COMMENT 'Bark中断级别(passive/active/timeSensitive)',
  status VARCHAR(16) NOT NULL DEFAULT 'sent' COMMENT '状态(sent/failed/skipped)',
  error_msg VARCHAR(500) NULL COMMENT '失败原因(脱敏)',
  create_time DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY uk_bark_log_dedup (dedup_key),
  KEY ix_bpl_user_time (user_id, create_time),
  KEY ix_bpl_mkt_date (market, trade_date)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='Bark 推送去重与历史日志';

INSERT INTO sys_job (
  job_id, job_name, job_group, job_executor, invoke_target, job_args, job_kwargs,
  cron_expression, misfire_policy, concurrent, status, create_by, create_time, update_by, update_time, remark
)
SELECT
  169, 'Bark智能推送', 'default', 'default', 'bark_push', NULL, NULL,
  '0 0/5 * * * ?', '3', '1', '0', 'admin', UTC_TIMESTAMP(), '', NULL,
  '按三地交易日历推送盘前战报(推荐+隔夜舆情)、收盘复盘(总结+盘中舆情)及P0高危/运维告警到Bark；非交易日静默'
FROM DUAL
WHERE NOT EXISTS (SELECT 1 FROM sys_job WHERE job_id = 169 OR invoke_target = 'bark_push');
