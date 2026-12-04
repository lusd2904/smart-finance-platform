package store

import (
	"context"
	"database/sql"
	"strings"
)

// GetUserProfileDetail loads user profile map plus comma-joined roleGroup and postGroup strings.
func (db *DB) GetUserProfileDetail(ctx context.Context, userID int64) (map[string]interface{}, string, string, error) {
	bundle, err := db.GetUserBundle(ctx, userID)
	if err != nil || bundle == nil {
		return nil, "", "", err
	}
	userMap := userToMap(bundle.User, bundle.Dept, bundle.Roles, bundle.Posts)
	roleNames := make([]string, 0, len(bundle.Roles))
	for _, r := range bundle.Roles {
		if strings.TrimSpace(r.RoleName) != "" {
			roleNames = append(roleNames, r.RoleName)
		}
	}
	postNames := make([]string, 0, len(bundle.Posts))
	for _, p := range bundle.Posts {
		if strings.TrimSpace(p.PostName) != "" {
			postNames = append(postNames, p.PostName)
		}
	}
	return userMap, strings.Join(roleNames, ","), strings.Join(postNames, ","), nil
}

// UpdateUserProfile updates only safe self-service profile fields for the authenticated user.
func (db *DB) UpdateUserProfile(ctx context.Context, userID int64, nickName, phonenumber, email, sex, operator string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE sys_user
		SET nick_name=?, phonenumber=?, email=?, sex=?, update_by=?, update_time=NOW()
		WHERE user_id=? AND del_flag='0'`,
		nickName, phonenumber, email, sex, operator, userID)
	return err
}

// UpdateUserAvatar persists the user's avatar URL path.
func (db *DB) UpdateUserAvatar(ctx context.Context, userID int64, avatar, operator string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE sys_user
		SET avatar=?, update_by=?, update_time=NOW()
		WHERE user_id=? AND del_flag='0'`,
		avatar, operator, userID)
	return err
}

// GetUserPasswordHash loads the active user's username and bcrypt password hash.
func (db *DB) GetUserPasswordHash(ctx context.Context, userID int64) (string, string, error) {
	var userName, passwordHash string
	err := db.QueryRowContext(ctx, `
		SELECT user_name, password
		FROM sys_user
		WHERE user_id=? AND status='0' AND del_flag='0'`,
		userID).Scan(&userName, &passwordHash)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return userName, passwordHash, nil
}
