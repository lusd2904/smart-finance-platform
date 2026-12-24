package analysis

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/scheduler"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/timeutil"
)

type Service struct {
	db      *store.DB
	sched   *scheduler.Runtime
	command *scheduler.Commander
	appRole string
}

func New(db *store.DB, sched *scheduler.Runtime, cmd *scheduler.Commander, appRole string) *Service {
	return &Service{db: db, sched: sched, command: cmd, appRole: appRole}
}

func (s *Service) Overview(ctx context.Context) (map[string]interface{}, error) {
	heartbeat, _ := s.sched.ReadHeartbeat(ctx)
	alive := scheduler.IsAlive(heartbeat)
	hbTZ := heartbeatTimezone(heartbeat)
	nextRun := map[string]interface{}{}
	if heartbeat != nil {
		if jobs, ok := heartbeat["jobs"].([]interface{}); ok {
			for _, item := range jobs {
				if m, ok := item.(map[string]interface{}); ok {
					id := fmt.Sprint(m["jobId"])
					nextRun[id] = formatSchedulerTimeBeijing(m["nextRunTime"], hbTZ)
				}
			}
		}
	}
	ids := make([]int, 0, len(Catalog))
	known := map[int]bool{}
	for _, spec := range Catalog {
		ids = append(ids, spec.JobID)
		known[spec.JobID] = true
	}
	dbJobs, err := s.db.GetJobsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	extraJobs, err := s.db.ListExtraAnalysisJobs(ctx, known)
	if err != nil {
		return nil, err
	}
	logNames := collectOverviewLogNames(Catalog, dbJobs, extraJobs)
	latestLogs, err := s.db.LatestJobLogsByNames(ctx, logNames)
	if err != nil {
		return nil, err
	}
	todaySuccess, todayFailed, err := s.db.CountTodayJobLogs(ctx, logNames)
	if err != nil {
		return nil, err
	}

	jobs := make([]map[string]interface{}, 0, len(Catalog)+len(extraJobs))
	enabledCount, pausedCount, missingCount := 0, 0, 0
	for _, spec := range Catalog {
		dbJob := dbJobs[int64(spec.JobID)]
		status := "missing"
		if dbJob.JobID > 0 && dbJob.Status != "" {
			status = dbJob.Status
		}
		switch status {
		case "0":
			enabledCount++
		case "1":
			pausedCount++
		default:
			missingCount++
		}
		log := resolveCatalogJobLog(spec, dbJob, latestLogs)
		cron := spec.DefaultCron
		if dbJob.CronExpression != "" {
			cron = dbJob.CronExpression
		}
		jobs = append(jobs, buildJobRow(spec, dbJob, status, cron, log, nextRun))
	}
	for _, job := range extraJobs {
		status := job.Status
		if status == "0" {
			enabledCount++
		} else {
			pausedCount++
		}
		log := latestLogs[strings.TrimSpace(job.JobName)]
		lastRun := normalizeBeijingLogTime(log.CreateTime)
		jobs = append(jobs, map[string]interface{}{
			"jobId": int(job.JobID), "code": fmt.Sprintf("custom_%d", job.JobID),
			"category":      store.CategoryFromTarget(job.InvokeTarget),
			"categoryLabel": CategoryLabel(store.CategoryFromTarget(job.InvokeTarget)),
			"title":         job.JobName, "description": nullableRemark(job.Remark, "平台自动分析任务"),
			"invokeTarget": job.InvokeTarget, "cronExpression": job.CronExpression,
			"scheduleLabel": HumanizeCron(job.CronExpression), "status": status, "registered": true,
			"heavy": true, "queueType": nil, "remark": nullableRemark(job.Remark, ""),
			"lastRunTime": nullableString(lastRun), "lastRunStatus": nullableStatus(log.Status),
			"lastRunMessage": nullableMessage(log), "nextRunTime": nextRun[fmt.Sprint(job.JobID)],
		})
	}
	running := []interface{}{}
	queueDepth := 0
	if alive {
		if raw, ok := heartbeat["running"].([]interface{}); ok {
			running = raw
		}
		if v, ok := heartbeat["queueDepth"]; ok {
			switch x := v.(type) {
			case float64:
				queueDepth = int(x)
			case int:
				queueDepth = x
			}
		}
	} else {
		queueDepth = s.sched.QueueDepth(ctx)
	}
	return map[string]interface{}{
		"schedulerAlive": alive, "appRole": s.appRole,
		"workerId":    heartbeatValue(heartbeat, "workerId"),
		"hostname":    heartbeatValue(heartbeat, "hostname"),
		"pid":         heartbeatValue(heartbeat, "pid"),
		"heartbeatAt": formatSchedulerTimeBeijing(heartbeatValue(heartbeat, "ts"), hbTZ),
		"queueDepth":  queueDepth, "running": running,
		"enabledCount": enabledCount, "pausedCount": pausedCount, "missingCount": missingCount,
		"todaySuccess": todaySuccess, "todayFailed": todayFailed, "jobs": jobs,
	}, nil
}

func invokeTargetMatchesSpec(spec JobSpec, dbTarget string) bool {
	target := strings.TrimSpace(dbTarget)
	if target == "" {
		return true
	}
	if strings.EqualFold(target, strings.TrimSpace(spec.InvokeTarget)) {
		return true
	}
	if spec.QueueType != "" && strings.EqualFold(target, strings.TrimSpace(spec.QueueType)) {
		return true
	}
	return false
}

func collectOverviewLogNames(catalog []JobSpec, dbJobs map[int64]store.SysJobRow, extraJobs []store.SysJobRow) []string {
	out := make([]string, 0, len(catalog)*2+len(extraJobs))
	seen := make(map[string]bool, len(catalog)*2+len(extraJobs))
	add := func(name string) {
		n := strings.TrimSpace(name)
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, spec := range catalog {
		dbJob := dbJobs[int64(spec.JobID)]
		if dbJob.JobID > 0 {
			add(dbJob.JobName)
		}
		if dbJob.JobID == 0 || invokeTargetMatchesSpec(spec, dbJob.InvokeTarget) {
			add(spec.Title)
		}
	}
	for _, job := range extraJobs {
		add(job.JobName)
	}
	return out
}

func resolveCatalogJobLog(spec JobSpec, dbJob store.SysJobRow, latestLogs map[string]store.JobLogRow) store.JobLogRow {
	dbName := strings.TrimSpace(dbJob.JobName)
	specName := strings.TrimSpace(spec.Title)
	if dbJob.JobID > 0 && !invokeTargetMatchesSpec(spec, dbJob.InvokeTarget) {
		if dbName != "" {
			return latestLogs[dbName]
		}
		return store.JobLogRow{}
	}
	var dbLog, specLog store.JobLogRow
	if dbName != "" {
		dbLog = latestLogs[dbName]
	}
	if specName != "" {
		specLog = latestLogs[specName]
	}
	return pickNewerJobLog(dbLog, specLog)
}

func pickNewerJobLog(a, b store.JobLogRow) store.JobLogRow {
	ta := normalizeBeijingLogTime(a.CreateTime)
	tb := normalizeBeijingLogTime(b.CreateTime)
	if ta == "" {
		return b
	}
	if tb == "" {
		return a
	}
	if tb > ta {
		return b
	}
	return a
}

func buildJobRow(spec JobSpec, dbJob store.SysJobRow, status, cron string, log store.JobLogRow, nextRun map[string]interface{}) map[string]interface{} {
	displayStatus := status
	if status == "missing" {
		displayStatus = "1"
	}
	targetMismatch := dbJob.JobID > 0 && !invokeTargetMatchesSpec(spec, dbJob.InvokeTarget)
	code := spec.Code
	category := spec.Category
	title := spec.Title
	description := spec.Description
	invokeTarget := spec.InvokeTarget
	var queueType interface{} = spec.QueueType
	remark := nullableRemark(dbJob.Remark, spec.Description)

	if targetMismatch {
		invokeTarget = strings.TrimSpace(dbJob.InvokeTarget)
		if name := strings.TrimSpace(dbJob.JobName); name != "" {
			title = name
		}
		description = nullableRemark(dbJob.Remark, title)
		remark = nullableRemark(dbJob.Remark, "")
		category = store.CategoryFromTarget(invokeTarget)
		code = invokeTarget
		if store.IsAnalysisTarget(invokeTarget) {
			queueType = invokeTarget
		} else {
			queueType = nil
		}
	}

	lastRun := normalizeBeijingLogTime(log.CreateTime)
	return map[string]interface{}{
		"jobId": spec.JobID, "code": code, "category": category,
		"categoryLabel": CategoryLabel(category), "title": title, "description": description,
		"invokeTarget": invokeTarget, "cronExpression": cron,
		"scheduleLabel": HumanizeCron(cron), "status": displayStatus,
		"registered": dbJob.JobID > 0, "heavy": spec.Heavy, "queueType": queueType,
		"remark":      remark,
		"lastRunTime": nullableString(lastRun), "lastRunStatus": nullableStatus(log.Status),
		"lastRunMessage": nullableMessage(log), "nextRunTime": nextRun[fmt.Sprint(spec.JobID)],
	}
}

func (s *Service) ChangeStatus(ctx context.Context, jobID int64, status string) error {
	if status != "0" && status != "1" {
		return fmt.Errorf("状态仅支持 0 启用 / 1 暂停")
	}
	if _, err := s.requireJob(ctx, jobID); err != nil {
		return err
	}
	return s.db.UpdateJobStatus(ctx, jobID, status)
}

func (s *Service) RunOnce(ctx context.Context, jobID int64) (string, error) {
	if _, err := s.requireJob(ctx, jobID); err != nil {
		return "", err
	}
	heartbeat, _ := s.sched.ReadHeartbeat(ctx)
	if !scheduler.IsAlive(heartbeat) {
		return "", fmt.Errorf("jobs 调度进程未在线。任务已从平台 API 进程拆出，请先启动 sfp-scheduler")
	}
	if err := s.command.PublishRun(ctx, jobID); err != nil {
		return "", fmt.Errorf("无法通知分析调度服务，请检查 Redis 连接")
	}
	return "已提交到分析调度微服务", nil
}

func (s *Service) Logs(ctx context.Context, jobID int64, pageNum, pageSize int) (map[string]interface{}, error) {
	job, err := s.requireJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	spec := ByID[int(jobID)]
	names := jobLogCandidateNames(spec, job)
	rows, total, err := s.db.ListJobLogsByNames(ctx, names, pageNum, pageSize)
	if err != nil {
		return nil, err
	}
	hasNext := pageNum*pageSize < total
	return map[string]interface{}{
		"rows": rows, "total": total, "pageNum": pageNum, "pageSize": pageSize, "hasNext": hasNext,
	}, nil
}

func jobLogCandidateNames(spec JobSpec, job *store.SysJobRow) []string {
	var names []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			names = append(names, s)
		}
	}
	if job != nil {
		add(job.JobName)
		if spec.JobID > 0 && invokeTargetMatchesSpec(spec, job.InvokeTarget) {
			add(spec.Title)
		}
	} else if spec.JobID > 0 {
		add(spec.Title)
	}
	return names
}

func (s *Service) requireJob(ctx context.Context, jobID int64) (*store.SysJobRow, error) {
	spec := ByID[int(jobID)]
	job, err := s.db.GetJobByID(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if job != nil && store.IsAnalysisTarget(job.InvokeTarget) {
		return job, nil
	}
	if spec.JobID > 0 {
		if job == nil {
			return nil, fmt.Errorf("任务未注册到 sys_job：%s，请先执行 sql/analysis-scheduler.sql", spec.Title)
		}
		return job, nil
	}
	return nil, fmt.Errorf("不是平台自动分析任务")
}

func heartbeatValue(heartbeat map[string]interface{}, key string) interface{} {
	if heartbeat == nil {
		return nil
	}
	return heartbeat[key]
}

func heartbeatTimezone(heartbeat map[string]interface{}) string {
	v := heartbeatValue(heartbeat, "timezone")
	if v == nil {
		return "UTC"
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "" || s == "<nil>" {
		return "UTC"
	}
	return s
}

func formatSchedulerTimeBeijing(raw interface{}, heartbeatTZ string) interface{} {
	if raw == nil {
		return nil
	}
	s := strings.TrimSpace(fmt.Sprint(raw))
	if s == "" || s == "<nil>" {
		return nil
	}
	return timeutil.FormatTimestampBeijing(s, heartbeatTZ)
}

func normalizeBeijingLogTime(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// sys_job_log 经 store.FormatBeijing 已输出北京时间，此处兼容带时区偏移（如 Z/+00:00）的字符串。
	return timeutil.FormatTimestampBeijing(s, "Asia/Shanghai")
}

func nullableRemark(v sql.NullString, fallback string) string {
	if v.Valid && v.String != "" {
		return v.String
	}
	return fallback
}

func nullableString(v string) interface{} {
	if v == "" {
		return nil
	}
	return v
}

func nullableStatus(v string) interface{} {
	if v == "" {
		return nil
	}
	return v
}

func nullableMessage(log store.JobLogRow) interface{} {
	if log.JobMessage != "" {
		return log.JobMessage
	}
	if log.ExceptionInfo != "" {
		return log.ExceptionInfo
	}
	return nil
}
