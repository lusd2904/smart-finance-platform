package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

// FlexBool accepts JSON booleans (true/false), numeric 0/1, and string flags ("0"/"1", "true"/"false").
type FlexBool bool

func (f *FlexBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = false
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		*f = FlexBool(b)
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "1", "true", "yes", "on", "y":
			*f = true
			return nil
		case "0", "false", "no", "off", "n", "":
			*f = false
			return nil
		default:
			return fmt.Errorf("invalid boolean string %q", s)
		}
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		switch n {
		case 1:
			*f = true
			return nil
		case 0:
			*f = false
			return nil
		default:
			return fmt.Errorf("invalid boolean number %d", n)
		}
	}
	return fmt.Errorf("invalid boolean value")
}

func (f FlexBool) Bit() string {
	if f {
		return "1"
	}
	return "0"
}

type reqBotInputDTO struct {
	BotID        int64    `json:"botId"`
	ModelID      int64    `json:"modelId"`
	DisplayName  string   `json:"displayName"`
	NickName     string   `json:"nickName"`
	UserName     string   `json:"userName"`
	SystemPrompt string   `json:"systemPrompt"`
	Enabled      FlexBool `json:"enabled"`
	IsDecider    FlexBool `json:"isDecider"`
	SortOrder    int      `json:"sortOrder"`
}

func (d reqBotInputDTO) toStoreBot(fallbackOrder int) store.ReqBot {
	name := strings.TrimSpace(d.DisplayName)
	if name == "" {
		name = strings.TrimSpace(d.NickName)
	}
	if name == "" {
		name = strings.TrimSpace(d.UserName)
	}
	order := d.SortOrder
	if order == 0 && fallbackOrder > 0 {
		order = fallbackOrder
	}
	return store.ReqBot{
		BotID:        d.BotID,
		ModelID:      d.ModelID,
		DisplayName:  name,
		UserName:     name,
		NickName:     name,
		SystemPrompt: strings.TrimSpace(d.SystemPrompt),
		Enabled:      d.Enabled.Bit(),
		IsDecider:    d.IsDecider.Bit(),
		SortOrder:    order,
	}
}

func (s *Server) ReqBotsGet(w http.ResponseWriter, r *http.Request) {
	bots, err := s.Store.ListReqBots(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	models, _, err := s.Store.ListAiModels(r.Context(), store.AiModelQuery{Status: "0"}, false)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	response.Success(w, map[string]interface{}{
		"bots":   store.FormatReqBots(bots),
		"models": store.FormatSafeReqBotModels(models),
	})
}

func (s *Server) ReqBotsPut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Bots []reqBotInputDTO `json:"bots"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		response.Error(w, "invalid json")
		return
	}
	toSave := make([]store.ReqBot, 0, len(body.Bots))
	seenModel := make(map[int64]bool, len(body.Bots))
	for i, dto := range body.Bots {
		if dto.ModelID <= 0 {
			response.Error(w, "请选择有效的 AI 模型")
			return
		}
		if seenModel[dto.ModelID] {
			response.Error(w, "不能重复配置同一个 AI 模型")
			return
		}
		seenModel[dto.ModelID] = true
		toSave = append(toSave, dto.toStoreBot(i))
	}
	if err := s.Store.ReplaceReqBots(r.Context(), toSave); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	bots, _ := s.Store.ListReqBots(r.Context())
	models, _, _ := s.Store.ListAiModels(r.Context(), store.AiModelQuery{Status: "0"}, false)
	response.SuccessMsg(w, "机器人配置已保存，下一轮讨论生效", map[string]interface{}{
		"bots":   store.FormatReqBots(bots),
		"models": store.FormatSafeReqBotModels(models),
	})
}

func (s *Server) ReqRoom(w http.ResponseWriter, r *http.Request) {
	members, err := s.Store.ListReqMembers(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	bots, err := s.Store.ListReqBots(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	response.Success(w, store.FormatReqRoom(members, bots))
}

func (s *Server) ReqMessagesGet(w http.ResponseWriter, r *http.Request) {
	afterID := queryInt(r, "afterId", 0)
	limit := queryInt(r, "limit", 200)
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.Store.ListReqMessages(r.Context(), afterID, limit)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		out = append(out, store.FormatReqMessage(row))
	}
	response.Success(w, map[string]interface{}{"items": out})
}

func (s *Server) ReqMessagesPost(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	user := auth.UserFrom(r.Context())
	if user == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		response.Error(w, "invalid json")
		return
	}
	content := strings.TrimSpace(body.Content)
	if content == "" {
		response.Error(w, "消息不能为空")
		return
	}
	if !s.Store.IsReqMemberUser(user.UserID, user.UserName) {
		response.Error(w, "当前账号不在需求沟通群中")
		return
	}
	if err := checkQueueSubmitRateLimit(r.Context(), s.openKVStore(), "req_send", user.UserID, loginClientIP(r)); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	msg, err := s.Store.AddReqMessage(r.Context(), user.UserID, user.UserName, user.UserName, "user", content)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	ticket, err := s.Queue.Submit(r.Context(), "req_send", map[string]any{
		"userId": user.UserID, "userName": user.UserName, "nickName": user.UserName,
		"userMsgId": msg.MsgID,
	})
	if err != nil {
		response.Error(w, "后台任务队列暂不可用，请稍后重试")
		return
	}
	data := map[string]interface{}{
		"accepted": ticket.Accepted, "jobId": ticket.JobID, "type": ticket.Type,
		"queue": ticket.Queue, "status": ticket.Status, "enqueuedAt": ticket.EnqueuedAt,
		"userMessage": store.FormatReqMessage(*msg),
	}
	response.SuccessMsg(w, "已发送，AI 正在后台回复", data)
}

func (s *Server) ReqSummarize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	user := auth.UserFrom(r.Context())
	if user == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	if !s.Store.IsReqMemberUser(user.UserID, user.UserName) {
		response.Error(w, "当前账号不在需求沟通群中")
		return
	}
	if err := checkQueueSubmitRateLimit(r.Context(), s.openKVStore(), "req_summarize", user.UserID, loginClientIP(r)); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	count, err := s.Store.CountReqMessages(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	if count < 2 {
		response.Error(w, "对话太少，请先讨论需求再总结")
		return
	}
	msg, err := s.Store.AddReqMessage(r.Context(), user.UserID, user.UserName, user.UserName, "user", "请总结已确定的需求并写入需求清单。")
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	ticket, err := s.Queue.Submit(r.Context(), "req_summarize", map[string]any{
		"userId": user.UserID, "userName": user.UserName, "nickName": user.UserName,
		"userMsgId": msg.MsgID,
	})
	if err != nil {
		response.Error(w, "后台任务队列暂不可用，请稍后重试")
		return
	}
	data := map[string]interface{}{
		"accepted": ticket.Accepted, "jobId": ticket.JobID, "type": ticket.Type,
		"queue": ticket.Queue, "status": ticket.Status, "enqueuedAt": ticket.EnqueuedAt,
		"userMessage": store.FormatReqMessage(*msg),
		"message":     "已加入后台队列，确定者总结完成后会写入清单",
	}
	response.SuccessMsg(w, data["message"].(string), data)
}

func (s *Server) ReqJobStatus(w http.ResponseWriter, r *http.Request) {
	jobID := strings.TrimPrefix(r.URL.Path, "/ai/req/jobs/")
	jobID = strings.Trim(jobID, "/")
	ticket, err := s.Queue.GetTicket(r.Context(), jobID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	response.Success(w, ticket)
}

func (s *Server) ReqItemsGet(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	items, err := s.Store.ListReqItems(r.Context(), status)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	out := make([]map[string]interface{}, 0, len(items))
	for _, item := range items {
		out = append(out, store.FormatReqItem(item))
	}
	response.Success(w, map[string]interface{}{"items": out})
}

func (s *Server) ReqItemStatusPut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.NotFound(w, r)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/ai/req/items/")
	path = strings.TrimSuffix(path, "/status")
	id, err := strconv.ParseInt(strings.Trim(path, "/"), 10, 64)
	if err != nil {
		response.Error(w, "invalid item id")
		return
	}
	var body struct {
		Status string `json:"status"`
		Remark string `json:"remark"`
	}
	if err := decodeJSONBody(r, &body); err != nil {
		response.Error(w, "invalid json")
		return
	}
	if err := s.Store.UpdateReqItemStatus(r.Context(), id, body.Status, body.Remark); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	response.SuccessMsg(w, "状态已更新", nil)
}

func (s *Server) ReqItemsExport(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	data, err := store.ExportReqItems(r.Context(), s.Store, status)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	response.Success(w, data)
}
