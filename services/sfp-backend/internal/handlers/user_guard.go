package handlers

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
)

// FIX 2026-11-22 (S1): 用户管理写接口统一的"目标用户可操作性"守卫。
const (
	superAdminUserID int64 = 1
	adminRoleID      int64 = 1
)

func operatorIsAdmin(op *auth.User) bool {
	return op != nil && (op.Admin || op.UserID == superAdminUserID)
}

// guardRoleGrant 拒绝非管理员：
// 1) 修改自身角色绑定（target == op.UserID 直接拒绝，防止自授实盘等高敏角色）；
// 2) 授予管理员角色（role_id=1 或 role_key='admin'）或全部数据权限角色（data_scope='1'）；
// 3) 授予包含自身未持有菜单权限的角色（目标角色 menu_id 集合必须为 OperatorMenuIDs 的子集）。
func (s *Server) guardRoleGrant(w http.ResponseWriter, r *http.Request, targetUserIDs []int64, roleIDs []int64) bool {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return false
	}
	if operatorIsAdmin(op) {
		return true
	}
	for _, target := range targetUserIDs {
		if target == op.UserID {
			response.Forbidden(w, "非管理员不可修改自身角色绑定")
			return false
		}
	}
	for _, rid := range roleIDs {
		if rid <= 0 {
			response.Forbidden(w, "角色参数不合法")
			return false
		}
		if rid == adminRoleID {
			response.Forbidden(w, "非管理员不可授予管理员角色")
			return false
		}
	}
	if len(roleIDs) > 0 {
		if s == nil || s.DB == nil {
			response.Error(w, "角色权限校验失败")
			return false
		}
		hasAdmin, err := s.DB.RoleIDsContainAdmin(r.Context(), roleIDs)
		if err != nil {
			response.Error(w, "角色权限校验失败")
			return false
		}
		if hasAdmin {
			response.Forbidden(w, "非管理员不可授予管理员角色")
			return false
		}
		hasAllScope, err := s.DB.RoleIDsHaveAllDataScope(r.Context(), roleIDs)
		if err != nil {
			response.Error(w, "角色权限校验失败")
			return false
		}
		if hasAllScope {
			response.Forbidden(w, "非管理员不可授予全部数据权限角色")
			return false
		}
		roleMenuIDs, err := s.DB.RoleMenuIDsByRoleIDs(r.Context(), roleIDs)
		if err != nil {
			response.Error(w, "角色菜单权限校验失败")
			return false
		}
		if len(roleMenuIDs) > 0 {
			allowed, err := s.DB.OperatorMenuIDs(r.Context(), op.UserID)
			if err != nil {
				response.Error(w, "菜单权限校验失败")
				return false
			}
			for _, mid := range roleMenuIDs {
				if !allowed[mid] {
					response.Forbidden(w, "不允许授予超出自身菜单权限范围的角色")
					return false
				}
			}
		}
	}
	return true
}

// canGrantDataScope 判断非管理员操作者是否可将角色 dataScope 设置为 targetScope（禁止扩大到高于自身有效范围）。
// RuoYi data_scope 语义：1=全部 2=自定义部门 3=本部门 4=本部门及以下 5=仅本人。
func canGrantDataScope(opScopes []string, targetScope string) bool {
	has := make(map[string]bool, len(opScopes))
	for _, s := range opScopes {
		has[strings.TrimSpace(s)] = true
	}
	switch strings.TrimSpace(targetScope) {
	case "5":
		return true
	case "3":
		return has["1"] || has["4"] || has["3"]
	case "4":
		return has["1"] || has["4"]
	case "2":
		return has["1"] || has["2"] || has["3"] || has["4"]
	default:
		return false
	}
}

// guardOperatorDataScope 禁止非管理员将角色 dataScope 扩大到高于自身当前有效范围。
func (s *Server) guardOperatorDataScope(w http.ResponseWriter, r *http.Request, targetScope string) bool {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return false
	}
	if operatorIsAdmin(op) {
		return true
	}
	ds := strings.TrimSpace(targetScope)
	if ds == "" || ds == "5" {
		return true
	}
	if ds != "2" && ds != "3" && ds != "4" {
		response.Forbidden(w, "非管理员仅允许设置受限的数据权限范围")
		return false
	}
	if s == nil || s.DB == nil {
		response.Error(w, "数据权限校验失败")
		return false
	}
	opScopes, err := s.DB.OperatorDataScopes(r.Context(), op.UserID)
	if err != nil {
		response.Error(w, "数据权限校验失败")
		return false
	}
	if !canGrantDataScope(opScopes, ds) {
		response.Forbidden(w, "不允许将角色数据权限扩大到超出自身有效范围")
		return false
	}
	return true
}

// guardRoleDataScopeDepts 校验非管理员配置自定义数据权限（dataScope="2"）时，deptIDs 全部落于自身部门范围之内。
func (s *Server) guardRoleDataScopeDepts(w http.ResponseWriter, r *http.Request, dataScope string, deptIDs []int64) bool {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return false
	}
	if operatorIsAdmin(op) || strings.TrimSpace(dataScope) != "2" {
		return true
	}
	if s == nil || s.DB == nil {
		response.Error(w, "部门数据权限校验失败")
		return false
	}
	for _, deptID := range deptIDs {
		if deptID <= 0 {
			response.Forbidden(w, "部门数据权限参数不合法")
			return false
		}
		ok, err := s.DB.DeptInDataScope(r.Context(), op.UserID, deptID)
		if err != nil {
			response.Error(w, "部门数据权限校验失败")
			return false
		}
		if !ok {
			response.Forbidden(w, "不允许配置超出自身部门范围的数据权限")
			return false
		}
	}
	return true
}

// guardRoleManage 校验非管理员对角色的新增/修改/删除权限边界：
// 1) 禁止操作管理员角色（role_id=1 或 role_key='admin'）或把 roleKey 设为 admin；
// 2) 禁止将 dataScope 设为全部数据权限("1")、非法值或高于自身有效范围的值，且禁止修改已有 data_scope='1' 的角色；
// 3) 禁止操作/授予操作者自身未持有的菜单权限（防水平/垂直越权提权）。
func (s *Server) guardRoleManage(w http.ResponseWriter, r *http.Request, targetRoleIDs []int64, roleKey, dataScope string, menuIDs []int64) bool {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return false
	}
	if operatorIsAdmin(op) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(roleKey), "admin") {
		response.Forbidden(w, "非管理员不可创建或修改管理员角色")
		return false
	}
	ds := strings.TrimSpace(dataScope)
	if ds != "" && ds != "2" && ds != "3" && ds != "4" && ds != "5" {
		response.Forbidden(w, "非管理员仅允许设置受限的数据权限范围")
		return false
	}
	if ds != "" && !s.guardOperatorDataScope(w, r, ds) {
		return false
	}
	if len(targetRoleIDs) > 0 {
		for _, rid := range targetRoleIDs {
			if rid <= 0 {
				response.Forbidden(w, "角色参数不合法")
				return false
			}
			if rid == adminRoleID {
				response.Forbidden(w, "非管理员不可操作管理员角色")
				return false
			}
		}
		if s == nil || s.DB == nil {
			response.Error(w, "角色权限校验失败")
			return false
		}
		hasAdmin, err := s.DB.RoleIDsContainAdmin(r.Context(), targetRoleIDs)
		if err != nil {
			response.Error(w, "角色权限校验失败")
			return false
		}
		if hasAdmin {
			response.Forbidden(w, "非管理员不可操作管理员角色")
			return false
		}
		hasAllScope, err := s.DB.RoleIDsHaveAllDataScope(r.Context(), targetRoleIDs)
		if err != nil {
			response.Error(w, "角色权限校验失败")
			return false
		}
		if hasAllScope {
			response.Forbidden(w, "非管理员不可操作全部数据权限角色")
			return false
		}
		existingMenus, err := s.DB.RoleMenuIDsByRoleIDs(r.Context(), targetRoleIDs)
		if err != nil {
			response.Error(w, "角色菜单权限校验失败")
			return false
		}
		if len(existingMenus) > 0 {
			allowed, err := s.DB.OperatorMenuIDs(r.Context(), op.UserID)
			if err != nil {
				response.Error(w, "菜单权限校验失败")
				return false
			}
			for _, mid := range existingMenus {
				if !allowed[mid] {
					response.Forbidden(w, "不允许操作包含超出自身菜单权限范围的角色")
					return false
				}
			}
		}
	}
	if len(menuIDs) > 0 {
		if s == nil || s.DB == nil {
			response.Error(w, "菜单权限校验失败")
			return false
		}
		allowed, err := s.DB.OperatorMenuIDs(r.Context(), op.UserID)
		if err != nil {
			response.Error(w, "菜单权限校验失败")
			return false
		}
		for _, mid := range menuIDs {
			if !allowed[mid] {
				response.Forbidden(w, "不允许授予超出自身权限范围的菜单权限")
				return false
			}
		}
	}
	return true
}

// guardTargetUsersForRoleChange 校验涉及用户角色绑定变更的写接口（即使 roleIDs 为空也拒绝非管理员修改自身角色绑定）。
func (s *Server) guardTargetUsersForRoleChange(w http.ResponseWriter, r *http.Request, targets []int64, roleIDs []int64) bool {
	if !s.guardRoleGrant(w, r, targets, roleIDs) {
		return false
	}
	return s.guardTargetUsers(w, r, targets, nil)
}

// guardTargetUsers 校验：非超管不能操作 userId=1；非管理员不能操作持有管理员角色的用户，
// 不能授予管理员/越权角色或修改自身角色绑定，且目标用户必须在操作者 sys_role.data_scope 的数据范围内。
func (s *Server) guardTargetUsers(w http.ResponseWriter, r *http.Request, targets []int64, roleIDs []int64) bool {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return false
	}
	if len(roleIDs) > 0 && !s.guardRoleGrant(w, r, targets, roleIDs) {
		return false
	}
	isAdmin := operatorIsAdmin(op)
	if !isAdmin && (s == nil || s.DB == nil) {
		response.Error(w, "数据权限校验失败")
		return false
	}
	for _, target := range targets {
		if target <= 0 {
			response.Warn(w, "用户不存在")
			return false
		}
		if target == superAdminUserID && op.UserID != superAdminUserID {
			response.Warn(w, "不允许操作超级管理员用户")
			return false
		}
		if isAdmin {
			continue
		}
		targetAdmin, err := s.DB.UserHasAdminRole(r.Context(), target)
		if err != nil {
			response.Error(w, "数据权限校验失败")
			return false
		}
		if targetAdmin {
			response.Forbidden(w, "非管理员不可操作管理员用户")
			return false
		}
		ok, err := s.DB.UserInDataScope(r.Context(), op.UserID, target)
		if err != nil {
			response.Error(w, "数据权限校验失败")
			return false
		}
		if !ok {
			response.Forbidden(w, "没有权限访问该用户数据")
			return false
		}
	}
	return true
}

// guardDeptScope 校验非管理员在指定部门下新增或转移用户的数据权限边界。
func (s *Server) guardDeptScope(w http.ResponseWriter, r *http.Request, deptID int64) bool {
	op := auth.UserFrom(r.Context())
	if op == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return false
	}
	if operatorIsAdmin(op) {
		return true
	}
	if s == nil || s.DB == nil {
		response.Error(w, "部门数据权限校验失败")
		return false
	}
	ok, err := s.DB.DeptInDataScope(r.Context(), op.UserID, deptID)
	if err != nil {
		response.Error(w, "部门数据权限校验失败")
		return false
	}
	if !ok {
		response.Forbidden(w, "没有权限在该部门下操作用户")
		return false
	}
	return true
}

// FIX 2026-11-22 (S9a): 统一密码强度策略（注册 / 新增用户 / 重置密码）。
var (
	rePwdLower  = regexp.MustCompile(`[a-z]`)
	rePwdUpper  = regexp.MustCompile(`[A-Z]`)
	rePwdDigit  = regexp.MustCompile(`[0-9]`)
	rePwdSymbol = regexp.MustCompile(`[^A-Za-z0-9]`)
)

func validatePassword(userName, pwd string) error {
	// bcrypt 只取前 72 字节，超出部分会被静默截断，因此按字节限制上限。
	if utf8.RuneCountInString(pwd) < 8 || len(pwd) > 72 {
		return errors.New("密码长度需为 8-72 位")
	}
	classes := 0
	for _, re := range []*regexp.Regexp{rePwdLower, rePwdUpper, rePwdDigit, rePwdSymbol} {
		if re.MatchString(pwd) {
			classes++
		}
	}
	if classes < 3 {
		return errors.New("密码需包含大写字母、小写字母、数字、符号中的至少三类")
	}
	if u := strings.ToLower(strings.TrimSpace(userName)); u != "" && strings.Contains(strings.ToLower(pwd), u) {
		return errors.New("密码不能包含用户名")
	}
	return nil
}
