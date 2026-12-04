package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/timeutil"
)

type UserListQuery struct {
	PageNum       int
	PageSize      int
	UserName      string
	Phonenumber   string
	Status        string
	DeptID        int64
	OperatorID    int64
	OperatorAdmin bool
}

func (db *DB) ListUsers(ctx context.Context, q UserListQuery) ([]map[string]interface{}, int, error) {
	where := []string{"u.del_flag='0'"}
	args := []interface{}{}
	if q.UserName != "" {
		where = append(where, "u.user_name LIKE ?")
		args = append(args, "%"+q.UserName+"%")
	}
	if q.Phonenumber != "" {
		where = append(where, "u.phonenumber LIKE ?")
		args = append(args, "%"+q.Phonenumber+"%")
	}
	if q.Status != "" {
		where = append(where, "u.status=?")
		args = append(args, q.Status)
	}
	if q.DeptID > 0 {
		where = append(where, "(u.dept_id=? OR u.dept_id IN (SELECT dept_id FROM sys_dept WHERE FIND_IN_SET(?, ancestors)))")
		args = append(args, q.DeptID, fmt.Sprintf("%d", q.DeptID))
	}
	if !q.OperatorAdmin && q.OperatorID > 0 {
		scopeSQL, scopeArgs, err := db.userListDataScopeClause(ctx, q.OperatorID)
		if err != nil {
			return nil, 0, err
		}
		if scopeSQL != "" {
			where = append(where, scopeSQL)
			args = append(args, scopeArgs...)
		}
	}
	w := strings.Join(where, " AND ")

	var total int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sys_user u WHERE "+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	pageNum, pageSize := q.PageNum, q.PageSize
	if pageNum <= 0 {
		pageNum = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	if pageSize > maxListPageSize {
		pageSize = maxListPageSize
	}
	offset := (pageNum - 1) * pageSize
	queryArgs := append(args, pageSize, offset)
	rows, err := db.QueryContext(ctx, `
		SELECT u.user_id, u.dept_id, u.user_name, u.nick_name, u.email, u.phonenumber, u.sex,
		       u.avatar, u.status, u.create_time,
		       d.dept_id, d.dept_name
		FROM sys_user u
		LEFT JOIN sys_dept d ON u.dept_id=d.dept_id
		WHERE `+w+` ORDER BY u.user_id LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var out []map[string]interface{}
	for rows.Next() {
		var userID int64
		var deptID sql.NullInt64
		var userName, nickName, email, phone, sex, avatar, status string
		var createTime sql.NullTime
		var dDeptID sql.NullInt64
		var deptName sql.NullString
		if err := rows.Scan(&userID, &deptID, &userName, &nickName, &email, &phone, &sex,
			&avatar, &status, &createTime, &dDeptID, &deptName); err != nil {
			return nil, 0, err
		}
		row := map[string]interface{}{
			"userId": userID, "userName": userName, "nickName": nickName,
			"email": email, "phonenumber": phone, "sex": sex, "avatar": avatar, "status": status,
			"createTime": timeutil.FormatBeijing(createTime.Time),
		}
		if dDeptID.Valid {
			row["dept"] = map[string]interface{}{"deptId": dDeptID.Int64, "deptName": deptName.String}
		}
		out = append(out, row)
	}
	return out, total, rows.Err()
}

func (db *DB) GetUserDetail(ctx context.Context, userID int64) (map[string]interface{}, []int64, []map[string]interface{}, []int64, []map[string]interface{}, error) {
	bundle, err := db.GetUserBundle(ctx, userID)
	if err != nil || bundle == nil {
		return nil, nil, nil, nil, nil, err
	}
	userMap := userToMap(bundle.User, bundle.Dept, bundle.Roles, bundle.Posts)
	roleIDs := make([]int64, len(bundle.Roles))
	roles := make([]map[string]interface{}, len(bundle.Roles))
	for i, r := range bundle.Roles {
		roleIDs[i] = r.RoleID
		roles[i] = roleToMap(r)
	}
	postIDs := make([]int64, len(bundle.Posts))
	posts := make([]map[string]interface{}, len(bundle.Posts))
	for i, p := range bundle.Posts {
		postIDs[i] = p.PostID
		posts[i] = map[string]interface{}{"postId": p.PostID, "postName": p.PostName, "postCode": p.PostCode}
	}
	return userMap, postIDs, posts, roleIDs, roles, nil
}

func (db *DB) InsertUser(ctx context.Context, u map[string]interface{}, roleIDs, postIDs []int64, passwordHash, operator string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// FIX 2026-11-22 (S9b): 显式插入 NULL 不会触发列默认值，登录查询要求 status='0'。
	status := u["status"]
	if sv, ok := status.(string); !ok || strings.TrimSpace(sv) == "" {
		status = "0"
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO sys_user (dept_id, user_name, nick_name, email, phonenumber, sex, password, status,
		                      create_by, create_time, update_by, update_time, remark, del_flag, pwd_update_date)
		VALUES (?,?,?,?,?,?,?,?,?,NOW(),?,NOW(),?,'0',NOW())`,
		u["deptId"], u["userName"], u["nickName"], u["email"], u["phonenumber"], u["sex"],
		passwordHash, status, operator, operator, u["remark"])
	if err != nil {
		return 0, err
	}
	userID, _ := res.LastInsertId()
	for _, rid := range roleIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sys_user_role (user_id, role_id) VALUES (?,?)`, userID, rid); err != nil {
			return 0, err
		}
	}
	for _, pid := range postIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sys_user_post (user_id, post_id) VALUES (?,?)`, userID, pid); err != nil {
			return 0, err
		}
	}
	return userID, tx.Commit()
}

func (db *DB) UpdateUser(ctx context.Context, userID int64, u map[string]interface{}, roleIDs, postIDs []int64, operator string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		UPDATE sys_user SET dept_id=?, nick_name=?, email=?, phonenumber=?, sex=?, status=?,
		                    remark=?, update_by=?, update_time=NOW()
		WHERE user_id=? AND del_flag='0'`,
		u["deptId"], u["nickName"], u["email"], u["phonenumber"], u["sex"], u["status"],
		u["remark"], operator, userID)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM sys_user_role WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, rid := range roleIDs {
		if _, err = tx.ExecContext(ctx, `INSERT INTO sys_user_role (user_id, role_id) VALUES (?,?)`, userID, rid); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM sys_user_post WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, pid := range postIDs {
		if _, err = tx.ExecContext(ctx, `INSERT INTO sys_user_post (user_id, post_id) VALUES (?,?)`, userID, pid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) DeleteUsers(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := strings.Repeat("?,", len(ids))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	_, err := db.ExecContext(ctx, `UPDATE sys_user SET del_flag='2' WHERE user_id IN (`+placeholders+`)`, args...)
	return err
}

func (db *DB) ResetUserPassword(ctx context.Context, userID int64, hash, operator string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE sys_user SET password=?, pwd_update_date=NOW(), update_by=?, update_time=NOW()
		WHERE user_id=?`, hash, operator, userID)
	return err
}

func (db *DB) ChangeUserStatus(ctx context.Context, userID int64, status, operator string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE sys_user SET status=?, update_by=?, update_time=NOW() WHERE user_id=?`, status, operator, userID)
	return err
}

func (db *DB) UpdateUserRoles(ctx context.Context, userID int64, roleIDs []int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `DELETE FROM sys_user_role WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, rid := range roleIDs {
		if _, err = tx.ExecContext(ctx, `INSERT INTO sys_user_role (user_id, role_id) VALUES (?,?)`, userID, rid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) ListAllRoles(ctx context.Context) ([]map[string]interface{}, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT role_id, role_name, role_key, role_sort, status, remark
		FROM sys_role WHERE del_flag='0' ORDER BY role_sort`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]interface{}
	for rows.Next() {
		var r SysRole
		if err := rows.Scan(&r.RoleID, &r.RoleName, &r.RoleKey, &r.RoleSort, &r.Status, &r.Remark); err != nil {
			return nil, err
		}
		out = append(out, roleToMap(r))
	}
	return out, rows.Err()
}

func userToMap(u SysUser, dept *SysDept, roles []SysRole, posts []SysPost) map[string]interface{} {
	m := map[string]interface{}{
		"userId": u.UserID, "userName": u.UserName, "nickName": u.NickName,
		"email": u.Email, "phonenumber": u.Phonenumber, "sex": u.Sex, "avatar": u.Avatar,
		"status": u.Status, "remark": u.Remark,
		"createTime": timeutil.FormatBeijing(u.CreateTime.Time),
	}
	if u.DeptID.Valid {
		m["deptId"] = u.DeptID.Int64
	}
	if dept != nil {
		m["dept"] = map[string]interface{}{"deptId": dept.DeptID, "deptName": dept.DeptName}
	}
	roleList := make([]map[string]interface{}, len(roles))
	for i, r := range roles {
		roleList[i] = roleToMap(r)
	}
	m["role"] = roleList
	return m
}

func roleToMap(r SysRole) map[string]interface{} {
	return map[string]interface{}{
		"roleId": r.RoleID, "roleName": r.RoleName, "roleKey": r.RoleKey,
		"roleSort": r.RoleSort, "status": r.Status, "remark": r.Remark,
	}
}

// FIX 2026-11-22 (S13b): 列表分页上限。
const maxListPageSize = 200

// UserHasAdminRole 判断用户是否持有管理员角色（role_id=1 或 role_key='admin'）。
func (db *DB) UserHasAdminRole(ctx context.Context, userID int64) (bool, error) {
	var n int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sys_user_role ur
		JOIN sys_role r ON ur.role_id = r.role_id
		WHERE ur.user_id=? AND r.del_flag='0' AND (r.role_id=1 OR LOWER(TRIM(r.role_key))='admin')`, userID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// userListDataScopeClause 为 ListUsers 生成与 UserInDataScope 等价的 SQL 过滤条件。
func (db *DB) userListDataScopeClause(ctx context.Context, operatorID int64) (string, []interface{}, error) {
	roles, err := db.getUserRoles(ctx, operatorID)
	if err != nil {
		return "", nil, err
	}
	var opDept sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT dept_id FROM sys_user WHERE user_id=?`, operatorID).Scan(&opDept); err != nil && err != sql.ErrNoRows {
		return "", nil, err
	}
	clauses := []string{"u.user_id=?"}
	args := []interface{}{operatorID}
	for _, role := range roles {
		if role.RoleID == 1 || strings.EqualFold(strings.TrimSpace(role.RoleKey), "admin") {
			return "", nil, nil
		}
		switch strings.TrimSpace(role.DataScope) {
		case "1":
			return "", nil, nil
		case "2":
			clauses = append(clauses, "u.dept_id IN (SELECT dept_id FROM sys_role_dept WHERE role_id=?)")
			args = append(args, role.RoleID)
		case "3":
			if opDept.Valid {
				clauses = append(clauses, "u.dept_id=?")
				args = append(args, opDept.Int64)
			}
		case "4":
			if opDept.Valid {
				clauses = append(clauses, "(u.dept_id=? OR u.dept_id IN (SELECT dept_id FROM sys_dept WHERE FIND_IN_SET(?, ancestors)))")
				args = append(args, opDept.Int64, fmt.Sprintf("%d", opDept.Int64))
			}
		}
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args, nil
}

// UserInDataScope 按 RuoYi sys_role.data_scope 语义判断目标用户是否在操作者的数据范围内（S1）。
// 1=全部 2=自定义(sys_role_dept) 3=本部门 4=本部门及以下 5=仅本人；空值或未知值均故障封闭为仅本人。
func (db *DB) UserInDataScope(ctx context.Context, operatorID, targetID int64) (bool, error) {
	if operatorID == targetID {
		return true, nil
	}
	roles, err := db.getUserRoles(ctx, operatorID)
	if err != nil {
		return false, err
	}
	var targetDept sql.NullInt64
	err = db.QueryRowContext(ctx, `SELECT dept_id FROM sys_user WHERE user_id=? AND del_flag='0'`, targetID).Scan(&targetDept)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var opDept sql.NullInt64
	err = db.QueryRowContext(ctx, `SELECT dept_id FROM sys_user WHERE user_id=?`, operatorID).Scan(&opDept)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	for _, role := range roles {
		if role.RoleID == 1 || strings.EqualFold(strings.TrimSpace(role.RoleKey), "admin") {
			return true, nil
		}
		switch strings.TrimSpace(role.DataScope) {
		case "1":
			return true, nil
		case "2":
			if !targetDept.Valid {
				continue
			}
			var n int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys_role_dept WHERE role_id=? AND dept_id=?`, role.RoleID, targetDept.Int64).Scan(&n); err != nil {
				return false, err
			}
			if n > 0 {
				return true, nil
			}
		case "3":
			if opDept.Valid && targetDept.Valid && opDept.Int64 == targetDept.Int64 {
				return true, nil
			}
		case "4":
			if !opDept.Valid || !targetDept.Valid {
				continue
			}
			if opDept.Int64 == targetDept.Int64 {
				return true, nil
			}
			var n int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys_dept WHERE dept_id=? AND FIND_IN_SET(?, ancestors)`,
				targetDept.Int64, fmt.Sprintf("%d", opDept.Int64)).Scan(&n); err != nil {
				return false, err
			}
			if n > 0 {
				return true, nil
			}
		}
	}
	return false, nil
}

// DeptInDataScope 判断操作者是否有权在 targetDeptID 部门内创建/调整用户。
func (db *DB) DeptInDataScope(ctx context.Context, operatorID, targetDeptID int64) (bool, error) {
	roles, err := db.getUserRoles(ctx, operatorID)
	if err != nil {
		return false, err
	}
	var opDept sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT dept_id FROM sys_user WHERE user_id=?`, operatorID).Scan(&opDept); err != nil && err != sql.ErrNoRows {
		return false, err
	}
	for _, role := range roles {
		if role.RoleID == 1 || strings.EqualFold(strings.TrimSpace(role.RoleKey), "admin") || strings.TrimSpace(role.DataScope) == "1" {
			return true, nil
		}
		if targetDeptID <= 0 {
			continue
		}
		switch strings.TrimSpace(role.DataScope) {
		case "2":
			var n int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys_role_dept WHERE role_id=? AND dept_id=?`, role.RoleID, targetDeptID).Scan(&n); err != nil {
				return false, err
			}
			if n > 0 {
				return true, nil
			}
		case "3":
			if opDept.Valid && opDept.Int64 == targetDeptID {
				return true, nil
			}
		case "4":
			if opDept.Valid && opDept.Int64 == targetDeptID {
				return true, nil
			}
			if opDept.Valid {
				var n int
				if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys_dept WHERE dept_id=? AND FIND_IN_SET(?, ancestors)`,
					targetDeptID, fmt.Sprintf("%d", opDept.Int64)).Scan(&n); err != nil {
					return false, err
				}
				if n > 0 {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func (db *DB) UserNameExists(ctx context.Context, userName string, excludeID int64) (bool, error) {
	var id int64
	err := db.QueryRowContext(ctx, `SELECT user_id FROM sys_user WHERE del_flag='0' AND user_name=? LIMIT 1`, userName).Scan(&id)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return id != excludeID, nil
}
