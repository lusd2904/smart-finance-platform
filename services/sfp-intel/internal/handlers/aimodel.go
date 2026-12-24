package handlers

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func isAdminUser(user *auth.User) bool {
	if user == nil {
		return false
	}
	return user.UserID == 1 || user.HasPerm("*:*:*")
}

func (s *Server) canManageAiModel(ctx context.Context, user *auth.User, existing *store.AiModelDetail) (bool, error) {
	if user == nil || existing == nil {
		return false, nil
	}
	if isAdminUser(user) {
		return true, nil
	}
	if existing.UserID.Valid && existing.UserID.Int64 > 0 && existing.UserID.Int64 == user.UserID {
		return true, nil
	}
	if (!existing.UserID.Valid || existing.UserID.Int64 == 0) && existing.CreateBy != "" && strings.EqualFold(strings.TrimSpace(existing.CreateBy), strings.TrimSpace(user.UserName)) {
		return true, nil
	}
	if existing.DeptID.Valid && existing.DeptID.Int64 > 0 && s.Store != nil {
		deptID, err := s.Store.GetUserDeptID(ctx, user.UserID)
		if err != nil {
			return false, err
		}
		if deptID > 0 && deptID == existing.DeptID.Int64 {
			return true, nil
		}
	}
	return false, nil
}

func extractModelIDField(body map[string]interface{}) int64 {
	if body == nil {
		return 0
	}
	switch v := body["modelId"].(type) {
	case float64:
		return int64(v)
	case int:
		return int64(v)
	case int64:
		return v
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	default:
		return 0
	}
}

func (s *Server) AiModelList(w http.ResponseWriter, r *http.Request) {
	q := store.AiModelQuery{
		ModelCode: r.URL.Query().Get("modelCode"),
		ModelName: r.URL.Query().Get("modelName"),
		Provider:  r.URL.Query().Get("provider"),
		Status:    r.URL.Query().Get("status"),
		Scope:     r.URL.Query().Get("scope"),
		PageNum:   queryPageNum(r),
		PageSize:  queryPageSize(r),
	}
	rows, total, err := s.Store.ListAiModels(r.Context(), q, true)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		out = append(out, store.FormatAiModel(row, true))
	}
	response.Page(w, out, q.PageNum, q.PageSize, total)
}

func (s *Server) AiModelAll(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	admin := isAdminUser(user)
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	q := store.AiModelQuery{Status: "0"}
	if scope != "" && !strings.EqualFold(scope, "chat") {
		q.Scope = scope
	}
	rows, _, err := s.Store.ListAiModels(r.Context(), q, false)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	filterChat := strings.EqualFold(scope, "chat")
	out := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		if filterChat && !store.IsChatUsableScope(row.Scope) {
			continue
		}
		item := store.FormatAiModel(row, true)
		if !admin {
			delete(item, "baseUrl")
		}
		out = append(out, item)
	}
	response.Success(w, out)
}

func (s *Server) AiModelDetail(w http.ResponseWriter, r *http.Request) {
	idRaw := strings.TrimPrefix(r.URL.Path, "/ai/model/")
	id, err := strconv.ParseInt(strings.Trim(idRaw, "/"), 10, 64)
	if err != nil {
		response.Error(w, "invalid model id")
		return
	}
	row, err := s.Store.GetAiModel(r.Context(), id)
	if err != nil || row == nil {
		response.Error(w, "AI模型不存在")
		return
	}
	response.Success(w, store.FormatAiModel(*row, true))
}

func (s *Server) AiModelAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	user := auth.UserFrom(r.Context())
	if user == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	var body map[string]interface{}
	if err := decodeJSONBody(r, &body); err != nil {
		response.Error(w, "invalid json")
		return
	}
	deptID, _ := s.Store.GetUserDeptID(r.Context(), user.UserID)
	if err := s.Store.InsertAiModel(r.Context(), body, user.UserName, user.UserID, deptID); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	response.SuccessMsg(w, "新增成功", nil)
}

func (s *Server) AiModelEdit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.NotFound(w, r)
		return
	}
	user := auth.UserFrom(r.Context())
	if user == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	var body map[string]interface{}
	if err := decodeJSONBody(r, &body); err != nil {
		response.Error(w, "invalid json")
		return
	}
	if body == nil {
		body = map[string]interface{}{}
	}
	modelID := extractModelIDField(body)
	if modelID <= 0 {
		response.Error(w, "AI模型不存在")
		return
	}
	existing, err := s.Store.GetAiModel(r.Context(), modelID)
	if err != nil || existing == nil {
		response.Error(w, "AI模型不存在")
		return
	}
	allowed, perr := s.canManageAiModel(r.Context(), user, existing)
	if perr != nil {
		response.Error(w, "权限校验失败")
		return
	}
	if !allowed {
		response.Forbidden(w, "无权修改该AI模型配置")
		return
	}
	if rawBase, ok := body["baseUrl"].(string); ok {
		trimmed := strings.TrimSpace(rawBase)
		if store.IsMaskedInternalBaseURL(trimmed) || (trimmed != "" && strings.EqualFold(trimmed, store.MaskInternalBaseURL(existing.BaseURL))) {
			body["baseUrl"] = existing.BaseURL
		}
	}
	body["updateBy"] = user.UserName
	if err := s.Store.UpdateAiModel(r.Context(), body, user.UserName); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	response.SuccessMsg(w, "修改成功", nil)
}

func (s *Server) AiModelDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.NotFound(w, r)
		return
	}
	user := auth.UserFrom(r.Context())
	if user == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	idRaw := strings.TrimPrefix(r.URL.Path, "/ai/model/")
	parts := strings.Split(strings.Trim(idRaw, "/"), ",")
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			response.Error(w, "invalid model id")
			return
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		response.Error(w, "传入模型id为空")
		return
	}
	if !isAdminUser(user) {
		for _, id := range ids {
			existing, err := s.Store.GetAiModel(r.Context(), id)
			if err != nil || existing == nil {
				response.Error(w, "AI模型不存在")
				return
			}
			allowed, perr := s.canManageAiModel(r.Context(), user, existing)
			if perr != nil {
				response.Error(w, "权限校验失败")
				return
			}
			if !allowed {
				response.Forbidden(w, "无权删除该AI模型配置")
				return
			}
		}
	}
	if err := s.Store.DeleteAiModels(r.Context(), ids); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-intel", err))
		return
	}
	response.SuccessMsg(w, "删除成功", nil)
}

// FIX 2026-11-22 (S13b): 列表接口分页参数上限，防止 pageSize=1000000 拉全表。
const maxListPageSize = 200

func queryPageSize(r *http.Request) int {
	n := queryInt(r, "pageSize", 10)
	if n < 1 {
		return 10
	}
	if n > maxListPageSize {
		return maxListPageSize
	}
	return n
}

func queryPageNum(r *http.Request) int {
	n := queryInt(r, "pageNum", 1)
	if n < 1 {
		return 1
	}
	return n
}
