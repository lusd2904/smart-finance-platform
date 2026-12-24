package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	sharedcrypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func (s *Service) ListAiTradeRuns(ctx context.Context, userID, limit int) ([]map[string]interface{}, error) {
	rows, err := s.Repo.ListAiTradeRuns(ctx, userID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, l := range rows {
		out = append(out, map[string]interface{}{
			"runId": l.RunID, "cycleId": l.CycleID, "userId": l.UserID, "source": l.Source,
			"strategyProfile": l.StrategyProfile, "targetCount": l.TargetCount,
			"evaluatedCount": l.EvaluatedCount, "opportunityCount": l.OpportunityCount,
			"submittedOrdersCount": l.SubmittedOrdersCount, "status": l.Status,
			"guardrailSnapshot":     parseJSON(l.GuardrailSnapshot),
			"candidatesSnapshot":    parseJSON(l.CandidatesSnapshot),
			"opportunitiesSnapshot": parseJSON(l.OpportunitiesSnapshot),
			"skippedReasons":        parseJSON(l.SkippedReasons),
			"message":               l.Message,
			"startedAt":             formatSQLTime(l.StartedAt), "finishedAt": formatSQLTime(l.FinishedAt),
		})
	}
	return out, nil
}

func (s *Service) ListAutoDecisions(ctx context.Context, userID, limit int, cycleID string) ([]map[string]interface{}, error) {
	rows, err := s.Repo.ListAutoDecisions(ctx, userID, limit, cycleID)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, d := range rows {
		out = append(out, map[string]interface{}{
			"decisionId": d.DecisionID, "cycleId": d.CycleID, "symbol": d.Symbol, "market": d.Market,
			"side": d.Side, "quantity": d.Quantity, "price": nullableFloat64(d.Price),
			"confidence": nullableInt64(d.Confidence), "status": d.Status, "reason": nullableString(d.Reason),
			"source": d.Source, "orderId": nullableString(d.OrderID), "error": nullableString(d.Error),
			"createTime": d.CreateTime,
		})
	}
	return out, nil
}

func (s *Service) ListAiBatches(ctx context.Context, userID int, isAdmin bool, limit int) ([]map[string]interface{}, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := s.Repo.ListAiBatches(ctx, userID, isAdmin, limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, b := range rows {
		out = append(out, map[string]interface{}{
			"batchId": b.ID, "userId": b.UserID, "cycleId": b.CycleID, "symbolsCount": b.SymbolsCount,
			"successCount": b.SuccessCount, "status": b.Status, "summary": b.Summary, "createTime": b.CreateTime,
		})
	}
	return out, nil
}

func (s *Service) ListAiBatchItems(ctx context.Context, batchID, userID int, isAdmin bool) ([]map[string]interface{}, error) {
	rows, err := s.Repo.ListAiBatchItems(ctx, batchID, userID, isAdmin)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, it := range rows {
		out = append(out, map[string]interface{}{
			"itemId": it.ID, "symbol": it.Symbol, "market": it.Market,
			"decision": nullableString(it.Decision), "confidence": nullableInt64(it.Confidence),
			"summary": nullableString(it.Summary), "status": it.Status, "createTime": it.CreateTime,
		})
	}
	return out, nil
}

const maxAiBatchSymbols = 50

func (s *Service) SubmitAiBatch(ctx context.Context, userID int, symbols []string, market string, days int) (map[string]interface{}, error) {
	if s.Queue == nil {
		return nil, fmt.Errorf("队列不可用")
	}
	if len(symbols) > maxAiBatchSymbols {
		return nil, httpx.NewPublicError(fmt.Sprintf("单次批量研判最多支持 %d 个标的", maxAiBatchSymbols))
	}
	if days <= 0 {
		days = 90
	}
	if days < 30 {
		days = 30
	} else if days > 365 {
		days = 365
	}
	cycle := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	if len(symbols) == 0 {
		instruments, _ := s.Repo.ListCoverageInstruments(ctx)
		for _, inst := range instruments {
			if inst.Market == market && !strings.HasPrefix(inst.Symbol, "^") {
				symbols = append(symbols, inst.Symbol)
				if len(symbols) >= 8 {
					break
				}
			}
		}
	}
	batchID, err := s.Repo.AddAiBatchRun(ctx, userID, cycle, len(symbols), "任务执行中")
	if err != nil {
		return nil, err
	}
	ticket, err := s.Queue.Submit(ctx, "ai_batch", map[string]any{
		"batchId": batchID, "userId": userID, "cycleId": cycle, "symbols": symbols, "market": market, "days": days,
	})
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"batchId": batchID, "cycleId": cycle, "jobId": ticket.JobID,
		"accepted": ticket.Accepted, "queue": ticket.Queue, "status": ticket.Status,
	}, nil
}

// MaskFeishuWebhook masks a plaintext Feishu webhook URL as "https://<host>/.../****<last4>".
func MaskFeishuWebhook(plain string) string {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err == nil && u.Scheme != "" && u.Host != "" {
		token := strings.TrimRight(u.Path, "/")
		if idx := strings.LastIndex(token, "/"); idx >= 0 {
			token = token[idx+1:]
		}
		rs := []rune(token)
		if len(rs) > 4 {
			return fmt.Sprintf("%s://%s/.../****%s", strings.ToLower(u.Scheme), strings.ToLower(u.Host), string(rs[len(rs)-4:]))
		}
		return fmt.Sprintf("%s://%s/.../****", strings.ToLower(u.Scheme), strings.ToLower(u.Host))
	}
	rs := []rune(trimmed)
	if len(rs) <= 4 {
		return "****"
	}
	return "****" + string(rs[len(rs)-4:])
}

func sanitizeFeishuError(raw string, webhooks ...string) string {
	msg := strings.TrimSpace(raw)
	for _, wh := range webhooks {
		w := strings.TrimSpace(wh)
		if w == "" {
			continue
		}
		msg = strings.ReplaceAll(msg, w, "[REDACTED]")
		if u, err := url.Parse(w); err == nil {
			tok := strings.TrimRight(u.Path, "/")
			if idx := strings.LastIndex(tok, "/"); idx >= 0 {
				tok = tok[idx+1:]
			}
			if len(tok) >= 6 {
				msg = strings.ReplaceAll(msg, tok, "[REDACTED]")
			}
		}
	}
	return truncateRunesPlatform(msg, 480)
}

func (s *Service) feishuClient() *http.Client {
	if s != nil && s.FeishuHTTPClient != nil {
		return s.FeishuHTTPClient
	}
	return feishuHTTPClient
}

func (s *Service) decryptFeishuWebhook(stored string) string {
	trimmed := strings.TrimSpace(stored)
	if trimmed == "" {
		return ""
	}
	return strings.TrimSpace(sharedcrypto.DecryptCredential(trimmed, s.CredentialKey, s.JWTSecret))
}

func (s *Service) GetFeishuConfig(ctx context.Context, userID int) (*FeishuConfigView, error) {
	if userID <= 0 {
		return nil, httpx.NewPublicError("无法识别当前用户")
	}
	row, err := s.Repo.GetFeishuSub(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.serializeFeishu(row), nil
}

func (s *Service) resolveFeishuWebhookForSave(body map[string]interface{}, key string, existingVal sql.NullString) (string, error) {
	rawVal, provided := body[key]
	if !provided {
		return strings.TrimSpace(nullStrVal(existingVal)), nil
	}
	trimmed := strings.TrimSpace(str(rawVal))
	if trimmed == "" {
		return "", nil
	}
	if strings.Contains(trimmed, "****") {
		return strings.TrimSpace(nullStrVal(existingVal)), nil
	}
	if err := ValidateFeishuWebhook(trimmed); err != nil {
		return "", httpx.NewPublicError(err.Error())
	}
	enc, err := sharedcrypto.EncryptCredentialStrictForEnv(trimmed, s.CredentialKey, s.JWTSecret, s.AppEnv)
	if err != nil {
		return "", fmt.Errorf("加密飞书 Webhook 失败: %w", err)
	}
	return enc, nil
}

func (s *Service) SaveFeishuConfig(ctx context.Context, userID int, body map[string]interface{}) (*FeishuConfigView, error) {
	if userID <= 0 {
		return nil, httpx.NewPublicError("无法识别当前用户")
	}
	existing, err := s.Repo.GetFeishuSub(ctx, userID)
	if err != nil {
		return nil, err
	}

	defPushTime := "18:30"
	defTZ := "Asia/Shanghai"
	defPersonalEnabled := "0"
	defGroupEnabled := "0"
	var existingPersonalWH, existingGroupWH sql.NullString
	if existing != nil {
		if strings.TrimSpace(existing.PushTime) != "" {
			defPushTime = existing.PushTime
		}
		if strings.TrimSpace(existing.Timezone) != "" {
			defTZ = existing.Timezone
		}
		defPersonalEnabled = existing.PersonalEnabled
		defGroupEnabled = existing.GroupEnabled
		existingPersonalWH = existing.PersonalWebhook
		existingGroupWH = existing.GroupWebhook
	}

	// FIX 2026-11-22 (R9): 规范化为 HH:MM:SS，"HH:MM" 不再因 pushTime[:8] 越界 panic。
	pushTime, err := normalizePushTime(strOr(body["pushTime"], defPushTime))
	if err != nil {
		return nil, httpx.NewPublicError(err.Error())
	}
	// FIX 2026-11-22 (S4) & P1-B1: Webhook 白名单校验 + 掩码保留 + 加密落库。
	personalWH, err := s.resolveFeishuWebhookForSave(body, "personalWebhook", existingPersonalWH)
	if err != nil {
		return nil, err
	}
	groupWH, err := s.resolveFeishuWebhookForSave(body, "groupWebhook", existingGroupWH)
	if err != nil {
		return nil, err
	}
	tz := strOr(body["timezone"], defTZ)
	if _, err := time.LoadLocation(tz); err != nil {
		return nil, httpx.NewPublicError("时区无效")
	}
	row, err := s.Repo.UpsertFeishuSub(ctx, userID,
		boolFlagWithFallback(body, "personalEnabled", defPersonalEnabled),
		boolFlagWithFallback(body, "groupEnabled", defGroupEnabled),
		personalWH, groupWH,
		pushTime, tz)
	if err != nil {
		return nil, err
	}
	return s.serializeFeishu(row), nil
}

func (s *Service) TestFeishu(ctx context.Context, userID int, channel string) (*FeishuTestResult, error) {
	if userID <= 0 {
		return nil, httpx.NewPublicError("无法识别当前用户")
	}
	row, err := s.Repo.GetFeishuSub(ctx, userID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, httpx.NewPublicError("请先保存订阅配置")
	}
	stored := ""
	if channel == "personal" {
		stored = nullStrVal(row.PersonalWebhook)
	} else {
		stored = nullStrVal(row.GroupWebhook)
	}
	webhook := s.decryptFeishuWebhook(stored)
	if webhook == "" {
		return nil, httpx.NewPublicError("该渠道未配置 Webhook")
	}
	if err := ValidateFeishuWebhook(webhook); err != nil {
		return nil, httpx.NewPublicError(err.Error())
	}
	payload := buildFeishuTestCard()
	ok, msg := s.postFeishu(ctx, webhook, payload)
	if !ok {
		return nil, httpx.NewPublicError(sanitizeFeishuError(msg, webhook))
	}
	return &FeishuTestResult{OK: true, Message: "测试卡片已发送"}, nil
}

func nullStrVal(v sql.NullString) string {
	if v.Valid {
		return v.String
	}
	return ""
}

func (s *Service) serializeFeishu(row *FeishuSub) *FeishuConfigView {
	if row == nil {
		return &FeishuConfigView{
			PersonalEnabled: false, GroupEnabled: false,
			PersonalWebhook: "", GroupWebhook: "",
			PersonalWebhookConfigured: false, GroupWebhookConfigured: false,
			PushTime: "18:30", Timezone: "Asia/Shanghai",
		}
	}
	plainPersonal := s.decryptFeishuWebhook(nullStrVal(row.PersonalWebhook))
	plainGroup := s.decryptFeishuWebhook(nullStrVal(row.GroupWebhook))
	return &FeishuConfigView{
		SubID: row.SubID, UserID: row.UserID,
		PersonalEnabled: row.PersonalEnabled == "1", GroupEnabled: row.GroupEnabled == "1",
		PersonalWebhook: MaskFeishuWebhook(plainPersonal), GroupWebhook: MaskFeishuWebhook(plainGroup),
		PersonalWebhookConfigured: plainPersonal != "", GroupWebhookConfigured: plainGroup != "",
		PushTime: row.PushTime, Timezone: row.Timezone,
		LastPersonalKey: nullStrVal(row.LastPersonalKey), LastGroupKey: nullStrVal(row.LastGroupKey),
		LastError: sanitizeFeishuError(nullStrVal(row.LastError), plainPersonal, plainGroup),
	}
}

func buildFeishuTestCard() map[string]interface{} {
	return map[string]interface{}{
		"msg_type": "interactive",
		"card": map[string]interface{}{
			"header": map[string]interface{}{
				"title":    map[string]interface{}{"tag": "plain_text", "content": "次日策略摘要"},
				"template": "blue",
			},
			"elements": []interface{}{
				map[string]interface{}{
					"tag": "div",
					"text": map[string]interface{}{
						"tag": "lark_md", "content": "这是一条测试卡片，正式推送会带上当日策略标的。",
					},
				},
			},
		},
	}
}

// postFeishu 使用带超时、禁重定向、拒绝内网的专用客户端（S4/R5c），不回显完整 Webhook 与敏感响应体。
func (s *Service) postFeishu(ctx context.Context, webhook string, payload map[string]interface{}) (bool, string) {
	if err := ValidateFeishuWebhook(webhook); err != nil || strings.TrimSpace(webhook) == "" {
		return false, "Webhook 地址不合法"
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(raw))
	if err != nil {
		return false, "Webhook 地址不合法"
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.feishuClient().Do(req)
	if err != nil {
		return false, "推送失败：无法连接飞书服务"
	}
	defer func() { _ = resp.Body.Close() }()
	var data map[string]interface{}
	_ = json.Unmarshal(readLimited(resp.Body, 64<<10), &data)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return false, fmt.Sprintf("推送失败：飞书服务返回重定向(HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return false, fmt.Sprintf("飞书返回错误(HTTP %d)", resp.StatusCode)
	}
	if code, ok := data["code"].(float64); ok && int(code) != 0 {
		m := strings.TrimSpace(str(data["msg"]))
		if m == "" {
			m = fmt.Sprintf("code=%d", int(code))
		}
		return false, sanitizeFeishuError("飞书推送被拒绝: "+m, webhook)
	}
	return true, "ok"
}
