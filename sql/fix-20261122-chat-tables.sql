-- FIX 2026-11-22 (A6b/S3): sfp_chat_session / sfp_chat_message 此前只由 sfp-intel 代码在运行时建表，
-- sql/ 下没有建表语句。此脚本与 services/sfp-intel/internal/store/chat.go EnsureChatSchema 保持一致，可重复执行。
CREATE TABLE IF NOT EXISTS sfp_chat_session (
  session_id VARCHAR(64) NOT NULL,
  user_id BIGINT NOT NULL,
  title VARCHAR(200) NULL,
  agent_data JSON NULL,
  session_data JSON NULL,
  created_at DATETIME NULL,
  updated_at DATETIME NULL,
  PRIMARY KEY (session_id),
  KEY ix_sfp_chat_session_user (user_id, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS sfp_chat_message (
  message_id VARCHAR(64) NOT NULL,
  session_id VARCHAR(64) NOT NULL,
  role VARCHAR(32) NOT NULL,
  content MEDIUMTEXT NULL,
  reasoning_content MEDIUMTEXT NULL,
  images JSON NULL,
  metrics JSON NULL,
  from_history TINYINT NOT NULL DEFAULT 0,
  created_at DATETIME NULL,
  PRIMARY KEY (message_id),
  KEY ix_sfp_chat_message_session (session_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
