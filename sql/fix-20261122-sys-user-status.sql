-- FIX 2026-11-22 (S9b): 注册用户 status 曾被写入 NULL，与登录查询 status='0' 冲突导致无法登录。
-- 代码侧已显式写入 '0'；本脚本修复存量数据并禁止 NULL。执行前请先备份 sys_user。
-- 只需执行一次；可重复执行（幂等）。

-- 1) 预检查：受影响的账号
SELECT user_id, user_name, create_time FROM sys_user WHERE status IS NULL AND del_flag = '0';

-- 2) 修复存量 NULL（如需保持这些账号停用，请改为 '1'）
UPDATE sys_user SET status = '0' WHERE status IS NULL AND del_flag = '0';
UPDATE sys_user SET status = '1' WHERE status IS NULL;

-- 3) 列约束：NOT NULL + 默认 '0'（与 RuoYi 原始定义保持一致的注释）
ALTER TABLE sys_user MODIFY COLUMN status CHAR(1) NOT NULL DEFAULT '0' COMMENT '帐号状态（0正常 1停用）';
