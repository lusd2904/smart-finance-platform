package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/timeutil"
)

const reqBuiltinExcludedMaxUserID = 2

var (
	reMainlandMobile = regexp.MustCompile(`^1[3-9]\d{9}$`)
	reqStatusLabels  = map[string]string{
		"pending": "待开发", "developing": "开发中", "testing": "测试中",
		"done": "已完成", "cancelled": "已取消",
	}
	validReqStatus = map[string]bool{
		"pending": true, "developing": true, "testing": true, "done": true, "cancelled": true,
	}
)

// MaskPhoneIfNeeded masks 11-digit mainland China mobile phone numbers (e.g. 176****0316).
func MaskPhoneIfNeeded(s string) string {
	trimmed := strings.TrimSpace(s)
	if reMainlandMobile.MatchString(trimmed) {
		return trimmed[:3] + "****" + trimmed[7:]
	}
	return trimmed
}

func excludedReqUsersFromEnv() map[string]bool {
	raw := strings.TrimSpace(os.Getenv("AI_REQ_EXCLUDED_USERS"))
	if raw == "" {
		return nil
	}
	out := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		if name := strings.ToLower(strings.TrimSpace(part)); name != "" {
			out[name] = true
		}
	}
	return out
}

func isExcludedReqAccount(userID int64, userName string) bool {
	if userID > 0 && userID <= reqBuiltinExcludedMaxUserID {
		return true
	}
	if excluded := excludedReqUsersFromEnv(); len(excluded) > 0 {
		if excluded[strings.ToLower(strings.TrimSpace(userName))] {
			return true
		}
	}
	return false
}

type ReqMessage struct {
	MsgID      int64
	UserID     int64
	UserName   string
	NickName   string
	Role       string
	Content    string
	CreateTime *time.Time
}

type ReqItem struct {
	ItemID        int64
	Title         string
	Detail        string
	Priority      string
	Status        string
	CreatedByName string
	Remark        string
	CreateTime    *time.Time
	UpdateTime    *time.Time
}

type ReqBot struct {
	BotID        int64
	ModelID      int64
	DisplayName  string
	UserName     string
	NickName     string
	SystemPrompt string
	IsDecider    string
	Enabled      string
	SortOrder    int
}

func (s *Store) IsReqMember(userName string) bool {
	return !isExcludedReqAccount(0, userName)
}

func (s *Store) IsReqMemberUser(userID int64, userName string) bool {
	return !isExcludedReqAccount(userID, userName)
}

func (s *Store) ListReqMembers(ctx context.Context) ([]map[string]interface{}, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT user_id, user_name, nick_name FROM sys_user
WHERE del_flag='0' AND status='0' ORDER BY user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]map[string]interface{}, 0)
	for rows.Next() {
		var userID int64
		var userName, nickName sql.NullString
		if err := rows.Scan(&userID, &userName, &nickName); err != nil {
			return nil, err
		}
		rawName := strings.TrimSpace(userName.String)
		if isExcludedReqAccount(userID, rawName) {
			continue
		}
		maskedUserName := MaskPhoneIfNeeded(rawName)
		maskedNickName := MaskPhoneIfNeeded(nickName.String)
		if maskedNickName == "" {
			maskedNickName = maskedUserName
		}
		out = append(out, map[string]interface{}{
			"userId": userID, "userName": maskedUserName, "nickName": maskedNickName, "role": "user",
		})
	}
	return out, rows.Err()
}

func (s *Store) ListReqBots(ctx context.Context) ([]ReqBot, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT bot_id, model_id, display_name, is_decider, enabled, sort_order
FROM ai_req_bot ORDER BY sort_order, bot_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ReqBot, 0)
	for rows.Next() {
		var b ReqBot
		var display sql.NullString
		if err := rows.Scan(&b.BotID, &b.ModelID, &display, &b.IsDecider, &b.Enabled, &b.SortOrder); err != nil {
			return nil, err
		}
		b.DisplayName = strings.TrimSpace(display.String)
		if b.DisplayName == "" {
			b.DisplayName = fmt.Sprintf("AI-%d", b.ModelID)
		}
		b.UserName = b.DisplayName
		b.NickName = b.DisplayName
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) ReplaceReqBots(ctx context.Context, bots []ReqBot) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM ai_req_bot"); err != nil {
		return err
	}
	for _, b := range bots {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO ai_req_bot (model_id, display_name, is_decider, enabled, sort_order, create_time, update_time)
VALUES (?, ?, ?, ?, ?, NOW(), NOW())`,
			b.ModelID, reqBotDisplayName(b), b.IsDecider, b.Enabled, b.SortOrder); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListReqMessages(ctx context.Context, afterID, limit int) ([]ReqMessage, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 400 {
		limit = 400
	}
	var rows *sql.Rows
	var err error
	if afterID > 0 {
		rows, err = s.db.QueryContext(ctx, `
SELECT msg_id, user_id, user_name, nick_name, role, content, create_time
FROM ai_req_message WHERE room_id=1 AND msg_id > ? ORDER BY msg_id ASC LIMIT ?`, afterID, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT msg_id, user_id, user_name, nick_name, role, content, create_time
FROM ai_req_message WHERE room_id=1 ORDER BY msg_id DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ReqMessage, 0)
	for rows.Next() {
		var m ReqMessage
		var nick sql.NullString
		var created sql.NullTime
		if err := rows.Scan(&m.MsgID, &m.UserID, &m.UserName, &nick, &m.Role, &m.Content, &created); err != nil {
			return nil, err
		}
		m.NickName = nick.String
		if m.NickName == "" {
			m.NickName = m.UserName
		}
		if created.Valid {
			t := created.Time
			m.CreateTime = &t
		}
		out = append(out, m)
	}
	if afterID == 0 {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out, rows.Err()
}

func (s *Store) AddReqMessage(ctx context.Context, userID int64, userName, nickName, role, content string) (*ReqMessage, error) {
	now := timeutil.NowBeijing()
	res, err := s.db.ExecContext(ctx, `
INSERT INTO ai_req_message (room_id, user_id, user_name, nick_name, role, content, create_time)
VALUES (1, ?, ?, ?, ?, ?, ?)`, userID, userName, nickName, role, content, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	t := now
	return &ReqMessage{
		MsgID: id, UserID: userID, UserName: userName, NickName: nickName,
		Role: role, Content: content, CreateTime: &t,
	}, nil
}

func (s *Store) CountReqMessages(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ai_req_message WHERE room_id=1").Scan(&n)
	return n, err
}

func (s *Store) ListReqItems(ctx context.Context, status string) ([]ReqItem, error) {
	query := `
SELECT item_id, title, detail, priority, status, created_by_name, remark, create_time, update_time
FROM ai_req_item`
	args := []interface{}{}
	if status != "" {
		query += " WHERE status = ?"
		args = append(args, status)
	}
	query += " ORDER BY item_id DESC LIMIT 500"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ReqItem, 0)
	for rows.Next() {
		var item ReqItem
		var detail, priority, createdBy, remark sql.NullString
		var created, updated sql.NullTime
		if err := rows.Scan(&item.ItemID, &item.Title, &detail, &priority, &item.Status,
			&createdBy, &remark, &created, &updated); err != nil {
			return nil, err
		}
		item.Detail = detail.String
		item.Priority = priority.String
		if item.Priority == "" {
			item.Priority = "P2"
		}
		item.CreatedByName = createdBy.String
		item.Remark = remark.String
		if created.Valid {
			t := created.Time
			item.CreateTime = &t
		}
		if updated.Valid {
			t := updated.Time
			item.UpdateTime = &t
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) UpdateReqItemStatus(ctx context.Context, itemID int64, status, remark string) error {
	if !validReqStatus[status] {
		return fmt.Errorf("无效状态")
	}
	now := timeutil.NowBeijing()
	res, err := s.db.ExecContext(ctx, `
UPDATE ai_req_item SET status=?, remark=?, update_time=? WHERE item_id=?`,
		status, nullStr(remark), now, itemID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("需求不存在")
	}
	return nil
}

func FormatReqMessage(m ReqMessage) map[string]interface{} {
	userName := MaskPhoneIfNeeded(m.UserName)
	nickName := MaskPhoneIfNeeded(m.NickName)
	if nickName == "" {
		nickName = userName
	}
	out := map[string]interface{}{
		"msgId": m.MsgID, "userId": m.UserID, "userName": userName,
		"nickName": nickName, "role": m.Role, "content": m.Content,
	}
	if m.CreateTime != nil {
		out["createTime"] = timeutil.FormatBeijing(*m.CreateTime)
	}
	return out
}

func FormatReqItem(item ReqItem) map[string]interface{} {
	out := map[string]interface{}{
		"id": item.ItemID, "title": item.Title, "detail": item.Detail,
		"priority": item.Priority, "status": item.Status,
		"statusLabel": reqStatusLabels[item.Status],
		"createdBy":   MaskPhoneIfNeeded(item.CreatedByName), "remark": item.Remark,
	}
	if item.CreateTime != nil {
		out["createTime"] = timeutil.FormatBeijing(*item.CreateTime)
	}
	if item.UpdateTime != nil {
		out["updateTime"] = timeutil.FormatBeijing(*item.UpdateTime)
	}
	return out
}

func FormatReqBots(bots []ReqBot) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(bots))
	for _, b := range bots {
		name := reqBotDisplayName(b)
		item := map[string]interface{}{
			"botId":       b.BotID,
			"modelId":     b.ModelID,
			"displayName": name,
			"userName":    name,
			"nickName":    name,
			"isDecider":   b.IsDecider == "1",
			"enabled":     b.Enabled == "1",
			"sortOrder":   b.SortOrder,
		}
		if sp := strings.TrimSpace(b.SystemPrompt); sp != "" {
			item["systemPrompt"] = sp
		}
		out = append(out, item)
	}
	return out
}

// FormatSafeReqBotModels projects enabled ai_models into safe display fields only
// (never exposing apiKey or baseUrl / internal IP addresses).
func FormatSafeReqBotModels(models []AiModelDetail) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(models))
	for _, m := range models {
		out = append(out, map[string]interface{}{
			"modelId":          m.ModelID,
			"modelCode":        m.ModelCode,
			"modelName":        m.ModelName,
			"provider":         m.Provider,
			"scope":            m.Scope,
			"modelType":        m.ModelType,
			"supportReasoning": m.SupportReasoning,
			"supportImages":    m.SupportImages,
			"status":           m.Status,
		})
	}
	return out
}

func FormatReqRoom(members []map[string]interface{}, bots []ReqBot) map[string]interface{} {
	all := append([]map[string]interface{}{}, members...)
	for _, b := range bots {
		if b.Enabled != "1" {
			continue
		}
		name := reqBotDisplayName(b)
		all = append(all, map[string]interface{}{
			"userId": 0, "displayName": name, "userName": name, "nickName": name,
			"role": "ai", "isDecider": b.IsDecider == "1",
		})
	}
	return map[string]interface{}{
		"roomId": 1, "name": "需求沟通群", "members": all,
	}
}

func reqBotDisplayName(b ReqBot) string {
	if n := strings.TrimSpace(b.DisplayName); n != "" {
		return n
	}
	if n := strings.TrimSpace(b.NickName); n != "" {
		return n
	}
	if n := strings.TrimSpace(b.UserName); n != "" {
		return n
	}
	return fmt.Sprintf("AI-%d", b.ModelID)
}
