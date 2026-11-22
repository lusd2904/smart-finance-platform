-- FIX 2026-11-22 (T3): 注册异常/超时委托（unknown / pending）定期对账定时任务（幂等，可重复执行）。
INSERT INTO sys_job (
  job_id, job_name, job_group, invoke_target, cron_expression,
  misfire_policy, concurrent, status, create_by, create_time, remark
)
SELECT 124, '异常/超时委托自动对账', 'DEFAULT',
       'module_task.quant_task.run_reconcile_unknown_orders_job', '0 0/5 * * * ?',
       '2', '1', '0', 'system', NOW(),
       '每 5 分钟核对 unknown 及超过 5 分钟未落地的 pending/submitting 委托并同步券商真实状态'
FROM DUAL
WHERE NOT EXISTS (
  SELECT 1 FROM sys_job
  WHERE job_id = 124 OR invoke_target = 'module_task.quant_task.run_reconcile_unknown_orders_job'
);
