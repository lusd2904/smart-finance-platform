package handlers

import (
	"net/http"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func (s *Server) MenuList(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	rows, err := s.DB.ListMenus(r.Context(), r.URL.Query().Get("menuName"), r.URL.Query().Get("status"), user.Admin, user.UserID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	response.Success(w, rows)
}

func (s *Server) MenuGet(w http.ResponseWriter, r *http.Request) {
	id := pathInt64(r.URL.Path, "/system/menu/", "")
	m, err := s.DB.GetMenuByID(r.Context(), id)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	response.Success(w, m)
}

func (s *Server) MenuTreeSelect(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	rows, err := s.DB.ListMenus(r.Context(), "", "", user.Admin, user.UserID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	response.Success(w, storeBuildMenuTree(rows, 0))
}

func (s *Server) MenuRoleTreeSelect(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	roleID := pathInt64(r.URL.Path, "/system/menu/roleMenuTreeselect/", "")
	rows, err := s.DB.ListMenus(r.Context(), "", "", user.Admin, user.UserID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	checked, _ := s.DB.GetRoleMenuIDs(r.Context(), roleID)
	response.SuccessModel(w, "操作成功", map[string]interface{}{
		"menus": storeBuildMenuTree(rows, 0), "checkedKeys": checked,
	})
}

func (s *Server) MenuAdd(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	if !s.guardMenuManage(w, r, 0, strField(body, "perms")) {
		return
	}
	if err := s.DB.InsertMenu(r.Context(), body, operatorName(r)); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "新增成功")
}

func (s *Server) MenuEdit(w http.ResponseWriter, r *http.Request) {
	var body map[string]interface{}
	if err := parseJSON(r, &body); err != nil {
		response.Error(w, "参数错误")
		return
	}
	menuID := intField(body, "menuId")
	if !s.guardMenuManage(w, r, menuID, strField(body, "perms")) {
		return
	}
	if err := s.DB.UpdateMenu(r.Context(), menuID, body, operatorName(r)); err != nil {
		response.Error(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "更新成功")
}

func (s *Server) guardMenuManage(w http.ResponseWriter, r *http.Request, menuID int64, perms string) bool {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return false
	}
	if operatorIsAdmin(op) {
		return true
	}
	if p := strings.TrimSpace(perms); p != "" && !op.HasPerm(p) {
		response.Forbidden(w, "不允许配置超出自身权限范围的菜单权限标识")
		return false
	}
	if menuID > 0 && s.DB != nil {
		existing, err := s.DB.GetMenuByID(r.Context(), menuID)
		if err != nil {
			response.Error(w, "菜单权限校验失败")
			return false
		}
		if existing != nil {
			if oldPerm := strings.TrimSpace(strField(existing, "perms")); oldPerm != "" && !op.HasPerm(oldPerm) {
				response.Forbidden(w, "不允许修改包含超出自身权限范围的菜单")
				return false
			}
		}
	}
	return true
}

func (s *Server) MenuDelete(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimPrefix(r.URL.Path, "/system/menu/")
	ids := parseIDList(raw)
	for _, id := range ids {
		if !s.guardMenuManage(w, r, id, "") {
			return
		}
	}
	if err := s.DB.DeleteMenus(r.Context(), ids); err != nil {
		response.Warn(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	s.Auth.InvalidateAllUsers(r.Context())
	response.SuccessMsg(w, "删除成功")
}

const maxMenuBuildDepth = 32

func storeBuildMenuTree(flat []map[string]interface{}, parentID int64) []map[string]interface{} {
	return storeBuildMenuTreeSafe(flat, parentID, map[int64]bool{}, 0)
}

func storeBuildMenuTreeSafe(flat []map[string]interface{}, parentID int64, visited map[int64]bool, depth int) []map[string]interface{} {
	if depth >= maxMenuBuildDepth {
		return nil
	}
	var tree []map[string]interface{}
	for _, m := range flat {
		pid := intField(m, "parentId")
		if pid != parentID {
			continue
		}
		id := intField(m, "menuId")
		if id > 0 {
			if visited[id] {
				continue
			}
			visited[id] = true
		}
		children := storeBuildMenuTreeSafe(flat, id, visited, depth+1)
		if len(children) > 0 {
			m["children"] = children
		}
		tree = append(tree, m)
	}
	return tree
}
