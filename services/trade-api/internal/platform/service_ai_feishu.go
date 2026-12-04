package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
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

func (s *Service) GetFeishuConfig(ctx context.Context, userID int) (*FeishuConfigView, error) {
	row, err := s.Repo.GetFeishuSub(ctx, userID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return &FeishuConfigView{
			PersonalEnabled: false, GroupEnabled: false,
			PersonalWebhook: "", GroupWebhook: "",
			PushTime: "18:30", Timezone: "Asia/Shanghai",
		}, nil
	}
	return serializeFeishu(row), nil
}

func (s *Service) SaveFeishuConfig(ctx context.Context, userID int, body map[string]interface{}) (*FeishuConfigView, error) {
	// FIX 2026-11-22 (R9): 规范化为 HH:MM:SS，"HH:MM" 不再因 pushTime[:8] 越界 panic。
	pushTime, err := normalizePushTime(strOr(body["pushTime"], "18:30"))
	if err != nil {
		return nil, err
	}
	// FIX 2026-11-22 (S4): Webhook 白名单校验，防 SSRF。
	personalWH := strings.TrimSpace(str(body["personalWebhook"]))
	groupWH := strings.TrimSpace(str(body["groupWebhook"]))
	if err := ValidateFeishuWebhook(personalWH); err != nil {
		return nil, err
	}
	if err := ValidateFeishuWebhook(groupWH); err != nil {
		return nil, err
	}
	tz := strOr(body["timezone"], "Asia/Shanghai")
	if _, err := time.LoadLocation(tz); err != nil {
		return nil, fmt.Errorf("时区无效")
	}
	row, err := s.Repo.UpsertFeishuSub(ctx, userID,
		flag(body["personalEnabled"]), flag(body["groupEnabled"]),
		personalWH, groupWH,
		pushTime, tz)
	if err != nil {
		return nil, err
	}
	return serializeFeishu(row), nil
}

func (s *Service) TestFeishu(ctx context.Context, userID int, channel string) (*FeishuTestResult, error) {
	row, err := s.Repo.GetFeishuSub(ctx, userID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, fmt.Errorf("请先保存订阅配置")
	}
	webhook := ""
	if channel == "personal" {
		if row.PersonalWebhook.Valid {
			webhook = row.PersonalWebhook.String
		}
	} else if row.GroupWebhook.Valid {
		webhook = row.GroupWebhook.String
	}
	if webhook == "" {
		return nil, fmt.Errorf("该渠道未配置 Webhook")
	}
	if err := ValidateFeishuWebhook(webhook); err != nil {
		return nil, err
	}
	payload := buildFeishuTestCard()
	ok, msg := postFeishu(ctx, webhook, payload)
	if !ok {
		return nil, fmt.Errorf("%s", msg)
	}
	return &FeishuTestResult{OK: true, Message: "测试卡片已发送"}, nil
}

func nullStrVal(v sql.NullString) string {
	if v.Valid {
		return v.String
	}
	return ""
}

func serializeFeishu(row *FeishuSub) *FeishuConfigView {
	return &FeishuConfigView{
		SubID: row.SubID, UserID: row.UserID,
		PersonalEnabled: row.PersonalEnabled == "1", GroupEnabled: row.GroupEnabled == "1",
		PersonalWebhook: nullStrVal(row.PersonalWebhook), GroupWebhook: nullStrVal(row.GroupWebhook),
		PushTime: row.PushTime, Timezone: row.Timezone,
		LastPersonalKey: nullStrVal(row.LastPersonalKey), LastGroupKey: nullStrVal(row.LastGroupKey),
		LastError: nullStrVal(row.LastError),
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

// postFeishu 使用带超时、禁重定向、拒绝内网的专用客户端（S4/R5c），不回显底层错误与响应体。
func postFeishu(ctx context.Context, webhook string, payload map[string]interface{}) (bool, string) {
	if err := ValidateFeishuWebhook(webhook); err != nil || strings.TrimSpace(webhook) == "" {
		return false, "Webhook 地址不合法"
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(raw))
	if err != nil {
		return false, "Webhook 地址不合法"
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := feishuHTTPClient.Do(req)
	if err != nil {
		return false, "推送失败：无法连接飞书服务"
	}
	defer resp.Body.Close()
	var data map[string]interface{}
	_ = json.Unmarshal(readLimited(resp.Body, 64<<10), &data)
	if resp.StatusCode >= 400 {
		return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	if code, ok := data["code"].(float64); ok && int(code) != 0 {
		return false, str(data["msg"])
	}
	return true, "ok"
}
