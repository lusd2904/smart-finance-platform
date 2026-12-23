package handlers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
)

type rbacRoleFixture struct {
	roleID    int64
	roleKey   string
	dataScope string
	menuIDs   []int64
	deptIDs   []int64
}

type rbacUserFixture struct {
	userID  int64
	deptID  int64
	roleIDs []int64
}

type rbacTestFixture struct {
	mu          sync.Mutex
	roles       map[int64]rbacRoleFixture
	users       map[int64]rbacUserFixture
	deptParents map[int64][]int64 // deptID -> ancestor deptIDs
	execCount   int
}

func (f *rbacTestFixture) Connect(context.Context) (driver.Conn, error) {
	return &rbacTestConn{f: f}, nil
}
func (f *rbacTestFixture) Driver() driver.Driver { return nil }

type rbacTestConn struct{ f *rbacTestFixture }
type rbacTestTx struct{}

func (rbacTestTx) Commit() error   { return nil }
func (rbacTestTx) Rollback() error { return nil }

func (*rbacTestConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (*rbacTestConn) Close() error                        { return nil }
func (*rbacTestConn) Begin() (driver.Tx, error)           { return rbacTestTx{}, nil }
func (c *rbacTestConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return rbacTestTx{}, nil
}

func (c *rbacTestConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	c.f.mu.Lock()
	c.f.execCount++
	c.f.mu.Unlock()
	return driver.RowsAffected(1), nil
}

func (c *rbacTestConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	q := strings.Join(strings.Fields(query), " ")

	argInt64 := func(i int) int64 {
		if i < 0 || i >= len(args) {
			return 0
		}
		switch v := args[i].Value.(type) {
		case int64:
			return v
		case string:
			n, _ := strconv.ParseInt(v, 10, 64)
			return n
		}
		return 0
	}
	argInt64s := func() []int64 {
		out := make([]int64, 0, len(args))
		for i := range args {
			out = append(out, argInt64(i))
		}
		return out
	}

	switch {
	// RoleIDsContainAdmin
	case strings.Contains(q, "FROM sys_role WHERE del_flag='0' AND (role_id=1 OR LOWER(TRIM(role_key))='admin')"):
		count := int64(0)
		for _, rid := range argInt64s() {
			if r, ok := c.f.roles[rid]; ok && (r.roleID == 1 || strings.EqualFold(strings.TrimSpace(r.roleKey), "admin")) {
				count++
			}
		}
		return newFakeRows([]string{"cnt"}, [][]driver.Value{{count}}), nil

	// RoleIDsHaveAllDataScope
	case strings.Contains(q, "COALESCE(NULLIF(TRIM(data_scope), ''), '5')='1'"):
		count := int64(0)
		for _, rid := range argInt64s() {
			if r, ok := c.f.roles[rid]; ok && strings.TrimSpace(r.dataScope) == "1" {
				count++
			}
		}
		return newFakeRows([]string{"cnt"}, [][]driver.Value{{count}}), nil

	// RoleMenuIDsByRoleIDs
	case strings.Contains(q, "SELECT DISTINCT rm.menu_id FROM sys_role_menu rm WHERE rm.role_id IN"):
		seen := map[int64]bool{}
		for _, rid := range argInt64s() {
			for _, mid := range c.f.roles[rid].menuIDs {
				seen[mid] = true
			}
		}
		var vals [][]driver.Value
		for mid := range seen {
			vals = append(vals, []driver.Value{mid})
		}
		return newFakeRows([]string{"menu_id"}, vals), nil

	// OperatorMenuIDs
	case strings.Contains(q, "SELECT DISTINCT rm.menu_id FROM sys_user_role ur"):
		uid := argInt64(0)
		seen := map[int64]bool{}
		for _, rid := range c.f.users[uid].roleIDs {
			for _, mid := range c.f.roles[rid].menuIDs {
				seen[mid] = true
			}
		}
		var vals [][]driver.Value
		for mid := range seen {
			vals = append(vals, []driver.Value{mid})
		}
		return newFakeRows([]string{"menu_id"}, vals), nil

	// OperatorDataScopes
	case strings.Contains(q, "SELECT DISTINCT COALESCE(NULLIF(TRIM(r.data_scope), ''), '5') FROM sys_user_role ur"):
		uid := argInt64(0)
		seen := map[string]bool{}
		for _, rid := range c.f.users[uid].roleIDs {
			ds := strings.TrimSpace(c.f.roles[rid].dataScope)
			if ds == "" {
				ds = "5"
			}
			seen[ds] = true
		}
		var scopes []string
		for ds := range seen {
			scopes = append(scopes, ds)
		}
		sort.Strings(scopes)
		var vals [][]driver.Value
		for _, ds := range scopes {
			vals = append(vals, []driver.Value{ds})
		}
		return newFakeRows([]string{"data_scope"}, vals), nil

	// UserHasAdminRole
	case strings.Contains(q, "SELECT COUNT(*) FROM sys_user_role ur JOIN sys_role r"):
		uid := argInt64(0)
		count := int64(0)
		for _, rid := range c.f.users[uid].roleIDs {
			r := c.f.roles[rid]
			if r.roleID == 1 || strings.EqualFold(strings.TrimSpace(r.roleKey), "admin") {
				count++
			}
		}
		return newFakeRows([]string{"cnt"}, [][]driver.Value{{count}}), nil

	// getUserRoles (used by UserInDataScope / DeptInDataScope)
	case strings.Contains(q, "SELECT DISTINCT r.role_id, r.role_name, r.role_key"):
		uid := argInt64(0)
		var vals [][]driver.Value
		for _, rid := range c.f.users[uid].roleIDs {
			r, ok := c.f.roles[rid]
			if !ok {
				continue
			}
			ds := strings.TrimSpace(r.dataScope)
			if ds == "" {
				ds = "5"
			}
			vals = append(vals, []driver.Value{
				r.roleID, r.roleKey, r.roleKey, int64(1), ds, int64(1), int64(1), "0", "",
			})
		}
		return newFakeRows([]string{"role_id", "role_name", "role_key", "role_sort", "data_scope", "mcs", "dcs", "status", "remark"}, vals), nil

	// SELECT dept_id FROM sys_user
	case strings.Contains(q, "SELECT dept_id FROM sys_user WHERE user_id=?"):
		uid := argInt64(0)
		u, ok := c.f.users[uid]
		if !ok {
			return newFakeRows([]string{"dept_id"}, nil), nil
		}
		return newFakeRows([]string{"dept_id"}, [][]driver.Value{{u.deptID}}), nil

	// SELECT COUNT(*) FROM sys_role_dept WHERE role_id=? AND dept_id=?
	case strings.Contains(q, "SELECT COUNT(*) FROM sys_role_dept WHERE role_id=? AND dept_id=?"):
		rid := argInt64(0)
		did := argInt64(1)
		count := int64(0)
		for _, d := range c.f.roles[rid].deptIDs {
			if d == did {
				count++
			}
		}
		return newFakeRows([]string{"cnt"}, [][]driver.Value{{count}}), nil

	// SELECT COUNT(*) FROM sys_dept WHERE dept_id=? AND FIND_IN_SET(?, ancestors)
	case strings.Contains(q, "SELECT COUNT(*) FROM sys_dept WHERE dept_id=? AND FIND_IN_SET(?, ancestors)"):
		targetDept := argInt64(0)
		ancestorDept := argInt64(1)
		count := int64(0)
		for _, anc := range c.f.deptParents[targetDept] {
			if anc == ancestorDept {
				count++
			}
		}
		return newFakeRows([]string{"cnt"}, [][]driver.Value{{count}}), nil

	// AssignRoleUsers existence check
	case strings.Contains(q, "SELECT COUNT(*) FROM sys_user_role WHERE role_id=? AND user_id=?"):
		return newFakeRows([]string{"cnt"}, [][]driver.Value{{int64(0)}}), nil

	default:
		return newFakeRows([]string{"v"}, nil), nil
	}
}

type fakeRows struct {
	cols []string
	vals [][]driver.Value
	idx  int
}

func newFakeRows(cols []string, vals [][]driver.Value) *fakeRows {
	return &fakeRows{cols: cols, vals: vals}
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.idx])
	r.idx++
	return nil
}

func newRBACTestServer(t *testing.T, fixture *rbacTestFixture) *Server {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	sqlDB := sql.OpenDB(fixture)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db := &store.DB{DB: sqlDB}
	cfg := &config.Config{
		JWTSecret:      "rbac-test-secret-key-0123456789abcdef",
		JWTAlgorithm:   "HS256",
		JWTExpire:      time.Hour,
		JWTRedisExpire: time.Hour,
	}
	return &Server{
		Auth:   auth.New(cfg, rdb, db),
		DB:     db,
		Config: cfg,
		Redis:  rdb,
	}
}

func defaultRBACFixture() *rbacTestFixture {
	return &rbacTestFixture{
		roles: map[int64]rbacRoleFixture{
			1: {roleID: 1, roleKey: "admin", dataScope: "1", menuIDs: []int64{10, 11, 99}},
			2: {roleID: 2, roleKey: "dept_mgr", dataScope: "3", menuIDs: []int64{10, 11}},
			5: {roleID: 5, roleKey: "live_trader", dataScope: "5", menuIDs: []int64{10, 99}}, // 99=实盘交易权限
			6: {roleID: 6, roleKey: "basic_viewer", dataScope: "5", menuIDs: []int64{10}},
			7: {roleID: 7, roleKey: "self_only_mgr", dataScope: "5", menuIDs: []int64{10, 11}},
			8: {roleID: 8, roleKey: "custom_dept_mgr", dataScope: "2", menuIDs: []int64{10, 11}, deptIDs: []int64{100}},
			9: {roleID: 9, roleKey: "subtree_mgr", dataScope: "4", menuIDs: []int64{10, 11}},
		},
		users: map[int64]rbacUserFixture{
			1:  {userID: 1, deptID: 100, roleIDs: []int64{1}},
			9:  {userID: 9, deptID: 100, roleIDs: []int64{2}},  // 非管理员，本部门(3)，菜单{10,11}
			10: {userID: 10, deptID: 100, roleIDs: []int64{6}}, // 同部门普通用户
			11: {userID: 11, deptID: 200, roleIDs: []int64{6}}, // 跨部门普通用户
			12: {userID: 12, deptID: 100, roleIDs: []int64{7}}, // 仅本人(5)
			13: {userID: 13, deptID: 100, roleIDs: []int64{8}}, // 自定义部门(2): 仅100
			14: {userID: 14, deptID: 100, roleIDs: []int64{9}}, // 本部门及以下(4): 100及子部门101
		},
		deptParents: map[int64][]int64{
			101: {100}, // 101 是 100 的子部门
			200: {},    // 200 与 100 无从属关系
		},
	}
}

func decodeRespCode(t *testing.T, rec *httptest.ResponseRecorder) int {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json response: %v body=%s", err, rec.Body.String())
	}
	return int(body["code"].(float64))
}

// FIX 2026-11-22 (S9a) 回归测试。
func TestValidatePasswordPolicy(t *testing.T) {
	if err := validatePassword("alice", "Abcdef12"); err != nil {
		t.Fatalf("expected strong password accepted, got %v", err)
	}
	for _, pwd := range []string{"Ab1!", "abcdefgh", "ABCDEFGH", "12345678", "abcd1234"} {
		if err := validatePassword("bob", pwd); err == nil {
			t.Fatalf("expected %q rejected", pwd)
		}
	}
	if err := validatePassword("alice", "xAlice123"); err == nil {
		t.Fatal("password containing user name must be rejected")
	}
}

func TestGuardRoleManageBlocksNonAdminPrivilegeEscalation(t *testing.T) {
	fixture := defaultRBACFixture()
	s := newRBACTestServer(t, fixture)
	nonAdmin := &auth.User{UserID: 9, UserName: "analyst", Admin: false}
	ctx := auth.WithUser(context.Background(), nonAdmin)

	req := httptest.NewRequest(http.MethodPost, "/system/role", nil).WithContext(ctx)
	// 1) Non-admin cannot create/update a role with roleKey=admin
	if s.guardRoleManage(httptest.NewRecorder(), req, nil, "admin", "3", nil) {
		t.Fatal("non-admin must not set roleKey=admin")
	}
	// 2) Non-admin cannot set dataScope=1 (all data)
	if s.guardRoleManage(httptest.NewRecorder(), req, nil, "custom_role", "1", nil) {
		t.Fatal("non-admin must not set dataScope=1")
	}
	// 2b) Non-admin cannot set unknown dataScope=9
	if s.guardRoleManage(httptest.NewRecorder(), req, nil, "custom_role", "9", nil) {
		t.Fatal("non-admin must not set unknown dataScope=9")
	}
	// 3) Non-admin cannot mutate adminRoleID=1
	if s.guardRoleManage(httptest.NewRecorder(), req, []int64{1}, "custom_role", "3", nil) {
		t.Fatal("non-admin must not manage roleId=1")
	}
	// 4) Non-admin normal role change within own scope passes
	if !s.guardRoleManage(httptest.NewRecorder(), req, nil, "custom_role", "3", nil) {
		t.Fatal("expected normal non-admin role creation within own dataScope to pass guard")
	}
	// 4b) Fail-closed when DB is unavailable for non-admin
	nilDBServer := &Server{}
	if nilDBServer.guardRoleManage(httptest.NewRecorder(), req, nil, "custom_role", "3", nil) {
		t.Fatal("guardRoleManage must fail closed when DB is nil")
	}

	// 5) Admin can manage any role
	adminUser := &auth.User{UserID: 1, UserName: "admin", Admin: true}
	reqAdmin := httptest.NewRequest(http.MethodPost, "/system/role", nil).WithContext(auth.WithUser(context.Background(), adminUser))
	if !s.guardRoleManage(httptest.NewRecorder(), reqAdmin, []int64{1}, "admin", "1", []int64{100}) {
		t.Fatal("admin should pass role manage guard")
	}
}

func TestGuardRoleGrantBlocksSelfGrantLiveTradeRole(t *testing.T) {
	fixture := defaultRBACFixture()
	s := newRBACTestServer(t, fixture)
	// 非管理员用户 9（仅有菜单 {10,11}），试图通过各角色绑定入口给自己授予实盘角色 roleId=5（或修改自身任何角色）
	nonAdmin := &auth.User{UserID: 9, UserName: "mgr9", Admin: false}
	ctx := auth.WithUser(context.Background(), nonAdmin)

	// 1) UserAuthRolePut 自授实盘角色 -> 403
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/system/user/authRole?userId=9&roleIds=5", nil).WithContext(ctx)
	s.UserAuthRolePut(rec, req)
	if code := decodeRespCode(t, rec); code != http.StatusForbidden {
		t.Fatalf("UserAuthRolePut self-grant live role: got code=%d body=%s", code, rec.Body.String())
	}

	// 2) UserAuthRolePut 即便授予自己已持有菜单的子集角色 roleId=6 或清空自身角色 -> 均应 403 拒绝修改自身角色绑定
	for _, targetURL := range []string{
		"/system/user/authRole?userId=9&roleIds=6",
		"/system/user/authRole?userId=9&roleIds=",
	} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, targetURL, nil).WithContext(ctx)
		s.UserAuthRolePut(rec, req)
		if code := decodeRespCode(t, rec); code != http.StatusForbidden {
			t.Fatalf("UserAuthRolePut self role change (%s): got code=%d body=%s", targetURL, code, rec.Body.String())
		}
	}

	// 3) UserEdit 修改自身角色绑定（携带实盘角色或空角色列表）-> 403
	for _, payload := range []string{
		`{"userId":9,"deptId":100,"nickName":"mgr9","roleIds":[5]}`,
		`{"userId":9,"deptId":100,"nickName":"mgr9","roleIds":[]}`,
	} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/system/user", strings.NewReader(payload)).WithContext(ctx)
		s.UserEdit(rec, req)
		if code := decodeRespCode(t, rec); code != http.StatusForbidden {
			t.Fatalf("UserEdit self role mutation (%s): got code=%d body=%s", payload, code, rec.Body.String())
		}
	}

	// 4) RoleAuthUserSelectAll 把自己加入实盘角色 -> 403
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/system/role/authUser/selectAll?roleId=5&userIds=9", nil).WithContext(ctx)
	s.RoleAuthUserSelectAll(rec, req)
	if code := decodeRespCode(t, rec); code != http.StatusForbidden {
		t.Fatalf("RoleAuthUserSelectAll self-grant live role: got code=%d body=%s", code, rec.Body.String())
	}

	// 5) RoleAuthUserCancel 修改自身角色绑定 -> 403
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/system/role/authUser/cancel", strings.NewReader(`{"roleId":2,"userId":9}`)).WithContext(ctx)
	s.RoleAuthUserCancel(rec, req)
	if code := decodeRespCode(t, rec); code != http.StatusForbidden {
		t.Fatalf("RoleAuthUserCancel self: got code=%d body=%s", code, rec.Body.String())
	}

	if fixture.execCount != 0 {
		t.Fatalf("blocked self-role mutations must not execute any DB writes, got execCount=%d", fixture.execCount)
	}
}

func TestGuardRoleGrantBlocksOutOfMenuSubsetRole(t *testing.T) {
	fixture := defaultRBACFixture()
	s := newRBACTestServer(t, fixture)
	// 非管理员用户 9（部门 100，dataScope=3，菜单 {10,11}）尝试给同部门他人 userId=10 赋予包含菜单 99 的实盘角色 roleId=5
	nonAdmin := &auth.User{UserID: 9, UserName: "mgr9", Admin: false}
	ctx := auth.WithUser(context.Background(), nonAdmin)

	// 1) UserAuthRolePut 越权赋予超出自身菜单权限的角色 -> 403
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/system/user/authRole?userId=10&roleIds=5", nil).WithContext(ctx)
	s.UserAuthRolePut(rec, req)
	if code := decodeRespCode(t, rec); code != http.StatusForbidden {
		t.Fatalf("expected 403 when granting role with menu outside operator menus, got %d body=%s", code, rec.Body.String())
	}

	// 2) RoleAuthUserSelectAll 越权赋予超出自身菜单权限的角色 -> 403
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/system/role/authUser/selectAll?roleId=5&userIds=10", nil).WithContext(ctx)
	s.RoleAuthUserSelectAll(rec, req)
	if code := decodeRespCode(t, rec); code != http.StatusForbidden {
		t.Fatalf("RoleAuthUserSelectAll expected 403 for out-of-menu role, got %d body=%s", code, rec.Body.String())
	}

	// 3) UserAdd 创建用户并赋予超出自身菜单权限的角色 -> 403
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/system/user", strings.NewReader(`{"userName":"newu","deptId":100,"roleIds":[5],"password":"Strong#Password1"}`)).WithContext(ctx)
	s.UserAdd(rec, req)
	if code := decodeRespCode(t, rec); code != http.StatusForbidden {
		t.Fatalf("UserAdd expected 403 for out-of-menu role, got %d body=%s", code, rec.Body.String())
	}

	if fixture.execCount != 0 {
		t.Fatalf("blocked out-of-menu role grants must not execute DB writes, got execCount=%d", fixture.execCount)
	}

	// 4) 合法场景：赋予菜单子集角色 roleId=6（菜单 {10} ⊆ {10,11}）给同部门用户 10 -> 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/system/user/authRole?userId=10&roleIds=6", nil).WithContext(ctx)
	s.UserAuthRolePut(rec, req)
	if code := decodeRespCode(t, rec); code != http.StatusOK {
		t.Fatalf("expected 200 when granting menu-subset role to in-scope user, got %d body=%s", code, rec.Body.String())
	}
	if fixture.execCount == 0 {
		t.Fatal("expected valid role grant to persist to DB")
	}
}

func TestRoleDataScopeBlocksOutOfScopeDeptsAndScopeWidening(t *testing.T) {
	fixture := defaultRBACFixture()
	s := newRBACTestServer(t, fixture)

	callDataScope := func(op *auth.User, payload string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/system/role/dataScope", strings.NewReader(payload)).WithContext(auth.WithUser(context.Background(), op))
		s.RoleDataScope(rec, req)
		return decodeRespCode(t, rec)
	}

	// 用户 9：本部门(3)，dept=100，菜单={10,11}；操作角色 6（菜单={10}）
	mgrDept3 := &auth.User{UserID: 9, UserName: "mgr9", Admin: false}
	// 1) dataScope=2 越界部门 [100, 200] / [200] / [0] -> 403
	for _, payload := range []string{
		`{"roleId":6,"dataScope":"2","deptIds":[100,200]}`,
		`{"roleId":6,"dataScope":"2","deptIds":[200]}`,
		`{"roleId":6,"dataScope":"2","deptIds":[0]}`,
	} {
		if code := callDataScope(mgrDept3, payload); code != http.StatusForbidden {
			t.Fatalf("expected 403 for out-of-scope deptIds %s, got %d", payload, code)
		}
	}
	// 2) 非管理员试图将 dataScope 扩大到高于自身有效范围（3 -> 4 或 3 -> 1）-> 403
	for _, payload := range []string{
		`{"roleId":6,"dataScope":"4"}`,
		`{"roleId":6,"dataScope":"1"}`,
	} {
		if code := callDataScope(mgrDept3, payload); code != http.StatusForbidden {
			t.Fatalf("expected 403 when widening scope from 3 (%s), got %d", payload, code)
		}
	}
	// 3) 仅本人(5)的操作者 12 试图扩大到 2/3/4 -> 均 403
	selfOnly := &auth.User{UserID: 12, UserName: "self12", Admin: false}
	for _, payload := range []string{
		`{"roleId":6,"dataScope":"3"}`,
		`{"roleId":6,"dataScope":"4"}`,
		`{"roleId":6,"dataScope":"2","deptIds":[100]}`,
		`{"roleId":6,"dataScope":"2","deptIds":[]}`,
	} {
		if code := callDataScope(selfOnly, payload); code != http.StatusForbidden {
			t.Fatalf("expected 403 when dataScope=5 operator widens to %s, got %d", payload, code)
		}
	}
	// 4) 自定义部门(2，仅 dept 100)的操作者 13 试图扩大到 3/4 或配置越界部门 101 -> 均 403
	customMgr := &auth.User{UserID: 13, UserName: "custom13", Admin: false}
	for _, payload := range []string{
		`{"roleId":6,"dataScope":"3"}`,
		`{"roleId":6,"dataScope":"4"}`,
		`{"roleId":6,"dataScope":"2","deptIds":[100,101]}`,
	} {
		if code := callDataScope(customMgr, payload); code != http.StatusForbidden {
			t.Fatalf("expected 403 for custom-dept operator widening (%s), got %d", payload, code)
		}
	}
	// 5) 非管理员试图对包含超权菜单的角色 5 修改 dataScope -> 403
	if code := callDataScope(mgrDept3, `{"roleId":5,"dataScope":"5"}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 when modifying dataScope of higher-priv role 5, got %d", code)
	}

	if fixture.execCount != 0 {
		t.Fatalf("blocked RoleDataScope calls must not write DB, got execCount=%d", fixture.execCount)
	}

	// 6) 合法场景：
	// - dept3 操作者设 dataScope=2 deptIds=[100] -> 200
	if code := callDataScope(mgrDept3, `{"roleId":6,"dataScope":"2","deptIds":[100]}`); code != http.StatusOK {
		t.Fatalf("expected 200 for in-scope deptIds=[100], got %d", code)
	}
	// - dept4（含子部门101）操作者 14 设 dataScope=2 deptIds=[100,101] -> 200，但 [100,200] -> 403
	subtreeMgr := &auth.User{UserID: 14, UserName: "sub14", Admin: false}
	if code := callDataScope(subtreeMgr, `{"roleId":6,"dataScope":"2","deptIds":[100,101]}`); code != http.StatusOK {
		t.Fatalf("expected 200 for subtree deptIds=[100,101], got %d", code)
	}
	if code := callDataScope(subtreeMgr, `{"roleId":6,"dataScope":"2","deptIds":[100,200]}`); code != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-subtree dept 200, got %d", code)
	}
	// - 仅本人(5)操作者 12 设 dataScope=5 -> 200
	if code := callDataScope(selfOnly, `{"roleId":6,"dataScope":"5"}`); code != http.StatusOK {
		t.Fatalf("expected 200 when dataScope=5 operator sets 5, got %d", code)
	}
	// - 管理员可设任意范围与部门 -> 200
	adminUser := &auth.User{UserID: 1, UserName: "admin", Admin: true}
	if code := callDataScope(adminUser, `{"roleId":6,"dataScope":"2","deptIds":[200]}`); code != http.StatusOK {
		t.Fatalf("expected 200 for admin RoleDataScope, got %d", code)
	}
}
