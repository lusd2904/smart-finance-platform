-- 云壳 CloudDock 等可信入口免密直达令牌表（仅存 SHA-256 哈希，严禁存明文）
-- 支持按行启用/吊销、可选过期时间与最近使用审计；幂等建表，可安全重跑。
CREATE TABLE IF NOT EXISTS direct_access_tokens (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '主键ID',
  token_hash CHAR(64) NOT NULL COMMENT '直达令牌 SHA-256 十六进制哈希（小写）',
  user_id BIGINT NOT NULL COMMENT '绑定 sys_user.user_id',
  user_name VARCHAR(64) NOT NULL COMMENT '绑定 sys_user.user_name（冗余便于核对）',
  remark VARCHAR(128) NOT NULL DEFAULT '' COMMENT '用途备注（如 CloudDock）',
  enabled TINYINT(1) NOT NULL DEFAULT 1 COMMENT '是否启用：1启用 0吊销',
  expires_at DATETIME NULL DEFAULT NULL COMMENT '可选过期时间，NULL表示长期有效',
  last_used_at DATETIME NULL DEFAULT NULL COMMENT '最近一次换票时间',
  last_used_ip VARCHAR(64) NOT NULL DEFAULT '' COMMENT '最近一次换票客户端IP',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '创建时间',
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP COMMENT '更新时间',
  PRIMARY KEY (id),
  UNIQUE KEY uk_direct_access_token_hash (token_hash),
  KEY idx_direct_access_user_enabled (user_id, enabled)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='免密直达令牌表（仅存SHA-256哈希）';
