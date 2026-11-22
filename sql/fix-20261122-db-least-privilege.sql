-- FIX 2026-11-22 (S11): 各服务不再使用 MySQL root 连接（运维脚本，需 DBA 以 root 手工执行）。
-- 执行前把 <...> 占位符替换为强随机密码（建议 openssl rand -base64 32），并写入 .env.dockersentiment（不要提交到 git）。
-- 之后按 FIX_CHANGES_20261122.md "S11" 一节修改 docker-compose 中各服务的 DB_USERNAME / DB_PASSWORD 并逐个滚动重启。

-- 1) 业务读写账号：API 与 worker（不授予 DDL / GRANT / FILE / SUPER）
CREATE USER IF NOT EXISTS 'sfp_app'@'%' IDENTIFIED BY '<CHANGE_ME_APP_PASSWORD>';
GRANT SELECT, INSERT, UPDATE, DELETE, EXECUTE ON `sentiment-ai`.* TO 'sfp_app'@'%';

-- 2) 只读账号：market-read 等只读服务、报表、sq.py 等排障脚本
CREATE USER IF NOT EXISTS 'sfp_ro'@'%' IDENTIFIED BY '<CHANGE_ME_RO_PASSWORD>';
GRANT SELECT ON `sentiment-ai`.* TO 'sfp_ro'@'%';

-- 3) 迁移账号：仅在执行 sql/ 下 DDL 脚本时使用（sfp-intel EnsureChatSchema / leader 租约表等运行时建表也需要 CREATE）
CREATE USER IF NOT EXISTS 'sfp_migrate'@'%' IDENTIFIED BY '<CHANGE_ME_MIGRATE_PASSWORD>';
GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, INDEX, DROP, REFERENCES, CREATE VIEW, SHOW VIEW, TRIGGER, EVENT, EXECUTE
  ON `sentiment-ai`.* TO 'sfp_migrate'@'%';

-- 4) 备份账号：sfp-backup（mysqldump --single-transaction --routines --triggers）
CREATE USER IF NOT EXISTS 'sfp_backup'@'%' IDENTIFIED BY '<CHANGE_ME_BACKUP_PASSWORD>';
GRANT SELECT, SHOW VIEW, TRIGGER, EVENT, LOCK TABLES, PROCESS ON *.* TO 'sfp_backup'@'%';

-- 注意：若某些服务在启动时执行 CREATE TABLE IF NOT EXISTS（例如 sfp-intel 聊天表、sfpshared/leader 租约表），
-- 请先用 sfp_migrate 执行对应建表脚本（如 sql/fix-20261122-chat-tables.sql），或临时给 sfp_app 追加 CREATE 权限：
--   GRANT CREATE ON `sentiment-ai`.* TO 'sfp_app'@'%';
FLUSH PRIVILEGES;
