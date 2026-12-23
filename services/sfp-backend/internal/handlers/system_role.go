package handlers

import (
	"net/http"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func (s *Server) RoleList(w http.ResponseWriter, r *http.Request) {
	pageNum, pageSize := queryPage(r)
	q := store.RoleListQuery{
		PageNum:  pageNum,
		PageSize: pageSize,
		RoleName: r.URL.Query().Get("roleName"),
		RoleKey:  r.URL.Query().Get("roleKey"),
		Status:   r.URL.Query().Get("status"),
	}
	rows, total, err := s.DB.ListRoles(r.Context(), q)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	hasNext := q.PageNum*q.PageSize < total
	response.Page(w, rows, q.PageNum, q.PageSize, total, hasNext)
}

func (s *Server) RoleGet(w http.ResponseWriter, r *http.Request) {
	id := pathInt64(r.URL.Path, "/system/role/", "")
	m, err := s.DB.GetRoleByID(r.Context(), id)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	response.Success(w, m)
}

func (s *Server) RoleAdd(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	dataScope := strings.TrimSpace(strField(body, "dataScope"))
	if op := auth.UserFrom(r.Context()); !operatorIsAdmin(op) && dataScope == "" {
		// 非管理员新增角色若未传 dataScope，默认限制为“仅本人(5)”，避免落为全数据权限。
		dataScope = "5"
		body["dataScope"] = dataScope
	}
	menuIDs := intSliceFromJSON(body["menuIds"])
	if !s.guardRoleManage(w, r, nil, strField(body, "roleKey"), dataScope, menuIDs) {
		return
	}
	if err := s.DB.InsertRole(r.Context(), body, menuIDs, operatorName(r)); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "新增成功")
}

func (s *Server) RoleEdit(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	roleID := intField(body, "roleId")
	menuIDs := intSliceFromJSON(body["menuIds"])
	if !s.guardRoleManage(w, r, []int64{roleID}, strField(body, "roleKey"), strField(body, "dataScope"), menuIDs) {
		return
	}
	if err := s.DB.UpdateRole(r.Context(), roleID, body, menuIDs, operatorName(r), false); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "更新成功")
}

func (s *Server) RoleChangeStatus(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	roleID := intField(body, "roleId")
	if !s.guardRoleManage(w, r, []int64{roleID}, "", "", nil) {
		return
	}
	if err := s.DB.UpdateRole(r.Context(), roleID, body, nil, operatorName(r), true); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "操作成功")
}

func (s *Server) RoleDataScope(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	roleID := intField(body, "roleId")
	dataScope := strings.TrimSpace(strField(body, "dataScope"))
	if op := auth.UserFrom(r.Context()); !operatorIsAdmin(op) && dataScope == "" {
		response.Forbidden(w, "非管理员必须指定受限的数据权限范围")
		return
	}
	if !s.guardRoleManage(w, r, []int64{roleID}, "", dataScope, nil) {
		return
	}
	deptIDs := intSliceFromJSON(body["deptIds"])
	if dataScope == "2" {
		if !s.guardRoleDataScopeDepts(w, r, dataScope, deptIDs) {
			return
		}
	} else {
		deptIDs = nil
	}
	if err := s.DB.UpdateRoleDataScope(r.Context(), roleID, dataScope, deptIDs, operatorName(r)); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "操作成功")
}

func (s *Server) RoleDelete(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimPrefix(r.URL.Path, "/system/role/")
	ids := parseIDList(raw)
	if !s.guardRoleManage(w, r, ids, "", "", nil) {
		return
	}
	if err := s.DB.DeleteRoles(r.Context(), ids); err != nil {
		response.Warn(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "删除成功")
}

func (s *Server) RoleDeptTree(w http.ResponseWriter, r *http.Request) {
	roleID := pathInt64(r.URL.Path, "/system/role/deptTree/", "")
	tree, err := s.DB.ListDeptTree(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	checked, _ := s.DB.GetRoleDeptIDs(r.Context(), roleID)
	response.SuccessModel(w, "操作成功", map[string]interface{}{
		"depts": tree, "checkedKeys": checked,
	})
}

func (s *Server) RoleAuthUserAllocated(w http.ResponseWriter, r *http.Request) {
	s.roleAuthUserList(w, r, true)
}

func (s *Server) RoleAuthUserUnallocated(w http.ResponseWriter, r *http.Request) {
	s.roleAuthUserList(w, r, false)
}

func (s *Server) roleAuthUserList(w http.ResponseWriter, r *http.Request, allocated bool) {
	roleID := queryInt64(r, "roleId")
	pageNum, pageSize := queryPage(r)
	var opID int64
	var opAdmin bool
	if op := auth.UserFrom(r.Context()); op != nil {
		opID = op.UserID
		opAdmin = operatorIsAdmin(op)
	}
	rows, total, err := s.DB.ListRoleUsers(r.Context(), roleID, allocated, pageNum, pageSize,
		r.URL.Query().Get("userName"), r.URL.Query().Get("phonenumber"), opID, opAdmin)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	hasNext := pageNum*pageSize < total
	response.Page(w, rows, pageNum, pageSize, total, hasNext)
}

func (s *Server) RoleAuthUserCancel(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	roleID := intField(body, "roleId")
	userID := intField(body, "userId")
	if !s.guardTargetUsersForRoleChange(w, r, []int64{userID}, []int64{roleID}) { // S1 / D1-04
		return
	}
	if err := s.DB.CancelRoleUsers(r.Context(), roleID, []int64{userID}); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateUser(r.Context(), userID)
	response.SuccessMsg(w, "操作成功")
}

func (s *Server) RoleAuthUserCancelAll(w http.ResponseWriter, r *http.Request) {
	roleID := queryInt64(r, "roleId")
	userIDs := parseIDList(r.URL.Query().Get("userIds"))
	if !s.guardTargetUsersForRoleChange(w, r, userIDs, []int64{roleID}) { // S1 / D1-04
		return
	}
	if err := s.DB.CancelRoleUsers(r.Context(), roleID, userIDs); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	for _, uid := range userIDs {
		s.Auth.InvalidateUser(r.Context(), uid)
	}
	response.SuccessMsg(w, "操作成功")
}

func (s *Server) RoleAuthUserSelectAll(w http.ResponseWriter, r *http.Request) {
	roleID := queryInt64(r, "roleId")
	userIDs := parseIDList(r.URL.Query().Get("userIds"))
	if !s.guardTargetUsersForRoleChange(w, r, userIDs, []int64{roleID}) { // S1 / D1-04: 禁止非管理员把用户（含自己）加入管理员或越权角色
		return
	}
	if err := s.DB.AssignRoleUsers(r.Context(), roleID, userIDs); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	for _, uid := range userIDs {
		s.Auth.InvalidateUser(r.Context(), uid)
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "操作成功")
}
