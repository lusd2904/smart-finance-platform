package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func (s *Server) UserList(w http.ResponseWriter, r *http.Request) {
	pageNum, pageSize := queryPage(r)
	q := store.UserListQuery{
		PageNum:     pageNum,
		PageSize:    pageSize,
		UserName:    r.URL.Query().Get("userName"),
		Phonenumber: r.URL.Query().Get("phonenumber"),
		Status:      r.URL.Query().Get("status"),
		DeptID:      queryInt64(r, "deptId"),
	}
	if op := auth.UserFrom(r.Context()); op != nil {
		q.OperatorID = op.UserID
		q.OperatorAdmin = operatorIsAdmin(op)
	}
	rows, total, err := s.DB.ListUsers(r.Context(), q)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	hasNext := q.PageNum*q.PageSize < total
	response.Page(w, rows, q.PageNum, q.PageSize, total, hasNext)
}

func parseStrictPositiveID(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func parseStrictPositiveIDList(raw string) ([]int64, bool) {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return nil, false
	}
	parts := strings.Split(trimmed, ",")
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		id, ok := parseStrictPositiveID(p)
		if !ok {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, len(ids) > 0
}

func (s *Server) UserGet(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	var rawID string
	if path != "/system/user" && path != "/system/user/" && strings.HasPrefix(path, "/system/user/") {
		rawID = strings.Trim(strings.TrimPrefix(path, "/system/user/"), "/")
	}
	if rawID == "" {
		// RuoYi 新增用户弹窗会请求 GET /system/user/（无路径 ID）拉取可选角色/岗位。
		if s.DB != nil {
			if roles, err := s.DB.ListAllRoles(r.Context()); err == nil {
				response.SuccessModel(w, "操作成功", map[string]interface{}{
					"roles": roles, "posts": []interface{}{},
				})
				return
			}
		}
		response.Success(w, map[string]interface{}{})
		return
	}
	id, ok := parseStrictPositiveID(rawID)
	if !ok {
		response.BadRequest(w, "无效的用户ID")
		return
	}
	if !s.guardTargetUsers(w, r, []int64{id}, nil) {
		return
	}
	user, postIDs, posts, roleIDs, roles, err := s.DB.GetUserDetail(r.Context(), id)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	response.SuccessModel(w, "操作成功", map[string]interface{}{
		"data": user, "postIds": postIDs, "posts": posts, "roleIds": roleIDs, "roles": roles,
	})
}

func (s *Server) UserAdd(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	userName := strField(body, "userName")
	roleIDs := intSliceFromJSON(body["roleIds"])
	postIDs := intSliceFromJSON(body["postIds"])
	if !s.guardRoleGrant(w, r, nil, roleIDs) {
		return
	}
	if !s.guardDeptScope(w, r, intField(body, "deptId")) {
		return
	}
	if exists, _ := s.DB.UserNameExists(r.Context(), userName, 0); exists {
		response.Warn(w, "新增用户"+userName+"失败，登录账号已存在")
		return
	}
	password := strField(body, "password")
	delete(body, "password") // S9c: 明文密码不再随通用 map 传入存储层
	if err := validatePassword(userName, password); err != nil {
		response.Warn(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		response.Error(w, "密码加密失败")
		return
	}
	op := operatorName(r)
	if _, err := s.DB.InsertUser(r.Context(), body, roleIDs, postIDs, hash, op); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	// R6: 新增用户不影响其他用户的权限缓存，不再全局 epoch+1（避免所有在线用户在下游服务被 401）。
	response.SuccessMsg(w, "新增成功")
}

func (s *Server) UserEdit(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	userID := intField(body, "userId")
	if userID == 1 {
		response.Warn(w, "不允许操作超级管理员用户")
		return
	}
	op := operatorName(r)
	roleIDs := intSliceFromJSON(body["roleIds"])
	postIDs := intSliceFromJSON(body["postIds"])
	if !s.guardTargetUsersForRoleChange(w, r, []int64{userID}, roleIDs) {
		return
	}
	if opUser := auth.UserFrom(r.Context()); !operatorIsAdmin(opUser) {
		newDeptID := intField(body, "deptId")
		existing, _, _, _, _, err := s.DB.GetUserDetail(r.Context(), userID)
		if err != nil {
			response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
			return
		}
		curDeptID := intField(existing, "deptId")
		if newDeptID != curDeptID && !s.guardDeptScope(w, r, newDeptID) {
			return
		}
	}
	if err := s.DB.UpdateUser(r.Context(), userID, body, roleIDs, postIDs, op); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	if strField(body, "status") == "1" {
		s.Auth.RevokeUserSessions(r.Context(), userID) // S10: 停用后立即踢掉已有会话
	}
	s.Auth.InvalidateUser(r.Context(), userID) // R6: 仅失效被修改用户的缓存
	response.SuccessMsg(w, "更新成功")
}

func (s *Server) UserDelete(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimPrefix(r.URL.Path, "/system/user/")
	ids, ok := parseStrictPositiveIDList(raw)
	if !ok {
		response.BadRequest(w, "无效的用户ID")
		return
	}
	for _, id := range ids {
		if id == 1 {
			response.Warn(w, "不允许操作超级管理员用户")
			return
		}
	}
	if !s.guardTargetUsers(w, r, ids, nil) {
		return
	}
	if err := s.DB.DeleteUsers(r.Context(), ids); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	for _, id := range ids {
		s.Auth.RevokeUserSessions(r.Context(), id) // S10（同时清理该用户权限缓存，R6 不再全局失效）
	}
	response.SuccessMsg(w, "删除成功")
}

func (s *Server) UserResetPwd(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	userID := intField(body, "userId")
	if !s.guardTargetUsers(w, r, []int64{userID}, nil) {
		return
	}
	password := strField(body, "password")
	if err := validatePassword("", password); err != nil {
		response.Warn(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		response.Error(w, "密码加密失败")
		return
	}
	if err := s.DB.ResetUserPassword(r.Context(), userID, hash, operatorName(r)); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	// S10: 重置密码后吊销该用户全部已登录会话，并清理权限缓存。
	s.Auth.RevokeUserSessions(r.Context(), userID)
	response.SuccessMsg(w, "重置成功")
}

func (s *Server) UserChangeStatus(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	userID := intField(body, "userId")
	if !s.guardTargetUsers(w, r, []int64{userID}, nil) {
		return
	}
	status := strField(body, "status")
	if err := s.DB.ChangeUserStatus(r.Context(), userID, status, operatorName(r)); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	if status == "1" {
		s.Auth.RevokeUserSessions(r.Context(), userID) // S10: 停用即下线
	} else {
		s.Auth.InvalidateUser(r.Context(), userID)
	}
	response.SuccessMsg(w, "操作成功")
}

func (s *Server) UserDeptTree(w http.ResponseWriter, r *http.Request) {
	tree, err := s.DB.ListDeptTree(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	response.Success(w, tree)
}

func (s *Server) UserAuthRoleGet(w http.ResponseWriter, r *http.Request) {
	raw := strings.Trim(strings.TrimPrefix(r.URL.Path, "/system/user/authRole/"), "/")
	userID, ok := parseStrictPositiveID(raw)
	if !ok {
		response.BadRequest(w, "无效的用户ID")
		return
	}
	if !s.guardTargetUsers(w, r, []int64{userID}, nil) {
		return
	}
	user, _, _, roleIDs, _, err := s.DB.GetUserDetail(r.Context(), userID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	roles, err := s.DB.ListAllRoles(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	response.SuccessModel(w, "操作成功", map[string]interface{}{
		"user": user, "roles": roles, "roleIds": roleIDs,
	})
}

func (s *Server) UserAuthRolePut(w http.ResponseWriter, r *http.Request) {
	userID := queryInt64(r, "userId")
	roleIDs := parseIDList(r.URL.Query().Get("roleIds"))
	if !s.guardTargetUsersForRoleChange(w, r, []int64{userID}, roleIDs) {
		return
	}
	if err := s.DB.UpdateUserRoles(r.Context(), userID, roleIDs); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateUser(r.Context(), userID) // R6: 仅失效被授权用户的缓存
	response.SuccessMsg(w, "授权成功")
}

func operatorName(r *http.Request) string {
	if u := auth.UserFrom(r.Context()); u != nil {
		return u.UserName
	}
	return "system"
}
