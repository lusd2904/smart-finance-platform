package jobs

import (
	"context"
	"fmt"
	"strings"

	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

type unresolvedDecision struct {
	DecisionID int64
	UserID     int
	Symbol     string
	Market     string
	Side       string
	OrderID    string
	Error      string
	AgeMinutes int
}

type unresolvedDailyItem struct {
	ItemID     int64
	ListID     int64
	UserID     int
	Symbol     string
	Market     string
	OrderID    string
	Error      string
	AgeMinutes int
}

type unresolvedOrderIntent struct {
	ClientOrderID string
	UserID        int
	Symbol        string
	Market        string
	Side          string
	BrokerOrderID string
	Message       string
	AgeMinutes    int
}

type reconcileStore interface {
	LoadCreds(ctx context.Context, userID int, credKey, jwtSecret, appEnv string) (tradeexec.Creds, error)
	ListUnresolvedDecisions(ctx context.Context) ([]unresolvedDecision, error)
	ResolveDecision(ctx context.Context, decisionID int64, status, orderID, errText string) error
	ListUnresolvedDailyItems(ctx context.Context) ([]unresolvedDailyItem, error)
	ResolveDailyItem(ctx context.Context, itemID int64, status, orderID, errText string) error
	ListUnresolvedOrderIntents(ctx context.Context) ([]unresolvedOrderIntent, error)
	ResolveOrderIntent(ctx context.Context, clientOrderID string, userID int, status, brokerOrderID, msg string) error
}

type sqlReconcileStore struct {
	repo *Repo
}

func (s *sqlReconcileStore) LoadCreds(ctx context.Context, userID int, credKey, jwtSecret, appEnv string) (tradeexec.Creds, error) {
	return s.repo.LoadCreds(ctx, userID, credKey, jwtSecret, appEnv)
}

func (s *sqlReconcileStore) ListUnresolvedDecisions(ctx context.Context) ([]unresolvedDecision, error) {
	if s.repo == nil || s.repo.DB == nil {
		return nil, nil
	}
	rows, err := s.repo.DB.QueryContext(ctx, `
SELECT decision_id, user_id, IFNULL(symbol,''), IFNULL(market,'US'), IFNULL(side,''),
       IFNULL(order_id,''), IFNULL(error,''),
       GREATEST(0, IFNULL(TIMESTAMPDIFF(MINUTE, create_time, UTC_TIMESTAMP()), 0)) AS age_min
FROM plat_auto_trade_decision
WHERE status = 'unknown'
   OR (status = 'pending' AND create_time IS NOT NULL AND TIMESTAMPDIFF(MINUTE, create_time, UTC_TIMESTAMP()) >= 5)
ORDER BY decision_id ASC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []unresolvedDecision
	for rows.Next() {
		var row unresolvedDecision
		if err := rows.Scan(&row.DecisionID, &row.UserID, &row.Symbol, &row.Market, &row.Side, &row.OrderID, &row.Error, &row.AgeMinutes); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *sqlReconcileStore) ResolveDecision(ctx context.Context, decisionID int64, status, orderID, errText string) error {
	if s.repo == nil || s.repo.DB == nil {
		return nil
	}
	_, err := s.repo.DB.ExecContext(ctx, `
UPDATE plat_auto_trade_decision
SET status = ?, order_id = COALESCE(NULLIF(?, ''), order_id), error = ?
WHERE decision_id = ?`, status, orderID, nullStr(truncate(errText, 500)), decisionID)
	return err
}

func (s *sqlReconcileStore) ListUnresolvedDailyItems(ctx context.Context) ([]unresolvedDailyItem, error) {
	if s.repo == nil || s.repo.DB == nil {
		return nil, nil
	}
	rows, err := s.repo.DB.QueryContext(ctx, `
SELECT item_id, list_id, user_id, IFNULL(symbol,''), IFNULL(market,'US'),
       IFNULL(order_id,''), IFNULL(error,''),
       GREATEST(0, IFNULL(TIMESTAMPDIFF(MINUTE, COALESCE(update_time, create_time), UTC_TIMESTAMP()), 0)) AS age_min
FROM quant_daily_list_item
WHERE status = 'unknown'
   OR (status = 'submitting' AND COALESCE(update_time, create_time) IS NOT NULL AND TIMESTAMPDIFF(MINUTE, COALESCE(update_time, create_time), UTC_TIMESTAMP()) >= 5)
ORDER BY item_id ASC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []unresolvedDailyItem
	for rows.Next() {
		var row unresolvedDailyItem
		if err := rows.Scan(&row.ItemID, &row.ListID, &row.UserID, &row.Symbol, &row.Market, &row.OrderID, &row.Error, &row.AgeMinutes); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *sqlReconcileStore) ResolveDailyItem(ctx context.Context, itemID int64, status, orderID, errText string) error {
	if s.repo == nil || s.repo.DB == nil {
		return nil
	}
	_, err := s.repo.DB.ExecContext(ctx, `
UPDATE quant_daily_list_item
SET status = ?, order_id = COALESCE(NULLIF(?, ''), order_id), error = ?, update_time = UTC_TIMESTAMP()
WHERE item_id = ?`, status, orderID, nullStr(truncate(errText, 500)), itemID)
	return err
}

func (s *sqlReconcileStore) ListUnresolvedOrderIntents(ctx context.Context) ([]unresolvedOrderIntent, error) {
	if s.repo == nil || s.repo.DB == nil {
		return nil, nil
	}
	rows, err := s.repo.DB.QueryContext(ctx, `
SELECT client_order_id, user_id, IFNULL(symbol,''), IFNULL(market,'US'), IFNULL(side,''),
       IFNULL(broker_order_id,''), IFNULL(message,''),
       GREATEST(0, IFNULL(TIMESTAMPDIFF(MINUTE, COALESCE(update_time, create_time), UTC_TIMESTAMP()), 0)) AS age_min
FROM trade_order_intent
WHERE status = 'unknown'
   OR (status = 'pending' AND COALESCE(update_time, create_time) IS NOT NULL AND TIMESTAMPDIFF(MINUTE, COALESCE(update_time, create_time), UTC_TIMESTAMP()) >= 5)
ORDER BY update_time ASC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []unresolvedOrderIntent
	for rows.Next() {
		var row unresolvedOrderIntent
		if err := rows.Scan(&row.ClientOrderID, &row.UserID, &row.Symbol, &row.Market, &row.Side, &row.BrokerOrderID, &row.Message, &row.AgeMinutes); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *sqlReconcileStore) ResolveOrderIntent(ctx context.Context, clientOrderID string, userID int, status, brokerOrderID, msg string) error {
	if s.repo == nil || s.repo.DB == nil {
		return nil
	}
	_, err := s.repo.DB.ExecContext(ctx, `
UPDATE trade_order_intent
SET status = ?, broker_order_id = COALESCE(NULLIF(?, ''), broker_order_id), message = ?, update_time = UTC_TIMESTAMP()
WHERE client_order_id = ? AND user_id = ?`, status, brokerOrderID, truncate(msg, 255), clientOrderID, userID)
	return err
}

// RunReconcileUnknownOrders 对账超时 unknown / 长期 pending 的委托记录（T3），
// 通过券商 TodayOrders / HistoryOrders 中携带的 Remark (clientOrderID) 恢复真实状态，
// 并对超过 30 分钟仍未在券商出现的悬空记录标记 rejected 以释放日内统计占用。
func RunReconcileUnknownOrders(ctx context.Context, repo *Repo, broker tradeexec.Broker, rdb *redis.Client, keys EncKeys) (map[string]interface{}, error) {
	_ = rdb
	return runReconcileUnknownOrdersWithStore(ctx, &sqlReconcileStore{repo: repo}, broker, keys)
}

func runReconcileUnknownOrdersWithStore(ctx context.Context, st reconcileStore, broker tradeexec.Broker, keys EncKeys) (map[string]interface{}, error) {
	if st == nil || broker == nil {
		return map[string]interface{}{"ok": true, "reconciled": 0, "staleExpired": 0, "skipped": true}, nil
	}

	decisions, derr := st.ListUnresolvedDecisions(ctx)
	if derr != nil {
		return nil, derr
	}
	dailyItems, ierr := st.ListUnresolvedDailyItems(ctx)
	if ierr != nil {
		return nil, ierr
	}
	intents, oerr := st.ListUnresolvedOrderIntents(ctx)
	if oerr != nil {
		return nil, oerr
	}
	if len(decisions) == 0 && len(dailyItems) == 0 && len(intents) == 0 {
		return map[string]interface{}{"ok": true, "reconciled": 0, "staleExpired": 0, "unresolved": 0}, nil
	}

	userSet := map[int]struct{}{}
	for _, d := range decisions {
		userSet[d.UserID] = struct{}{}
	}
	for _, it := range dailyItems {
		userSet[it.UserID] = struct{}{}
	}
	for _, in := range intents {
		userSet[in.UserID] = struct{}{}
	}

	type historyOrdersDaysBroker interface {
		HistoryOrdersDays(ctx context.Context, creds tradeexec.Creds, days, maxCount int) ([]tradeexec.Order, error)
	}
	type userBrokerView struct {
		byRemark map[string]tradeexec.Order
		complete bool
	}
	views := map[int]userBrokerView{}
	for uid := range userSet {
		creds, cerr := st.LoadCreds(ctx, uid, keys.CredentialKey, keys.JWTSecret, keys.AppEnv)
		if cerr != nil || !creds.Configured() {
			continue
		}
		today, err1 := broker.TodayOrders(ctx, creds)
		var hist []tradeexec.Order
		var err2 error
		if hb, ok := broker.(historyOrdersDaysBroker); ok {
			hist, err2 = hb.HistoryOrdersDays(ctx, creds, 7, tradeexec.DefaultHistoryOrdersLimit)
		} else {
			hist, err2 = broker.HistoryOrders(ctx, creds, tradeexec.DefaultHistoryOrdersLimit)
		}
		if err1 != nil || err2 != nil {
			// 查询券商失败时不将任何记录判定为“未见”或错改状态
			continue
		}
		byRemark := map[string]tradeexec.Order{}
		for _, ord := range append(hist, today...) {
			rem := strings.TrimSpace(ord.Remark)
			if rem != "" {
				byRemark[rem] = ord
			}
		}
		views[uid] = userBrokerView{byRemark: byRemark, complete: true}
	}

	const staleExpireMinutes = 30
	reconciled := 0
	staleExpired := 0

	for _, d := range decisions {
		view, ok := views[d.UserID]
		if !ok || !view.complete {
			continue
		}
		cid := extractCIDFromText(d.Error)
		if cid == "" {
			if d.AgeMinutes >= staleExpireMinutes {
				if st.ResolveDecision(ctx, d.DecisionID, "rejected", "", "对账超时：缺少 clientOrderID 无法匹配券商订单") == nil {
					staleExpired++
				}
			}
			continue
		}
		if ord, found := view.byRemark[cid]; found {
			mapped := mapBrokerOrderStatus(ord.Status)
			if st.ResolveDecision(ctx, d.DecisionID, mapped, ord.OrderID, "") == nil {
				reconciled++
			}
			continue
		}
		if d.AgeMinutes >= staleExpireMinutes {
			msg := fmt.Sprintf("对账确认：券商侧未见该委托 (cid=%s)", cid)
			if st.ResolveDecision(ctx, d.DecisionID, "rejected", "", msg) == nil {
				staleExpired++
			}
		}
	}

	for _, it := range dailyItems {
		view, ok := views[it.UserID]
		if !ok || !view.complete {
			continue
		}
		cid := extractCIDFromText(it.Error)
		var ord tradeexec.Order
		var found bool
		if cid != "" {
			ord, found = view.byRemark[cid]
		} else if it.ListID > 0 {
			fallbackCID := fmt.Sprintf("dl_%d_%d", it.ListID, it.ItemID)
			ord, found = view.byRemark[fallbackCID]
			if found {
				cid = fallbackCID
			}
		}
		if found {
			mapped := mapBrokerOrderStatus(ord.Status)
			if st.ResolveDailyItem(ctx, it.ItemID, mapped, ord.OrderID, "") == nil {
				reconciled++
			}
			continue
		}
		if it.AgeMinutes >= staleExpireMinutes {
			msg := "对账确认：券商侧未见该委托"
			if cid != "" {
				msg += " (cid=" + cid + ")"
			}
			if st.ResolveDailyItem(ctx, it.ItemID, "rejected", "", msg) == nil {
				staleExpired++
			}
		}
	}

	for _, in := range intents {
		view, ok := views[in.UserID]
		if !ok || !view.complete {
			continue
		}
		if ord, found := view.byRemark[strings.TrimSpace(in.ClientOrderID)]; found {
			mapped := mapBrokerOrderStatus(ord.Status)
			if st.ResolveOrderIntent(ctx, in.ClientOrderID, in.UserID, mapped, ord.OrderID, "对账同步:"+ord.Status) == nil {
				reconciled++
			}
			continue
		}
		if in.AgeMinutes >= staleExpireMinutes {
			msg := fmt.Sprintf("对账确认：券商侧未见该委托 (cid=%s)", in.ClientOrderID)
			if st.ResolveOrderIntent(ctx, in.ClientOrderID, in.UserID, "rejected", "", msg) == nil {
				staleExpired++
			}
		}
	}

	return map[string]interface{}{
		"ok":           true,
		"reconciled":   reconciled,
		"staleExpired": staleExpired,
		"checked":      len(decisions) + len(dailyItems) + len(intents),
	}, nil
}

func extractCIDFromText(text string) string {
	extractToken := func(rest string) string {
		for i, r := range rest {
			if r == ' ' || r == '\t' || r == '\n' || r == ';' || r == '；' || r == ',' || r == ')' || r == '）' {
				return strings.TrimSpace(rest[:i])
			}
		}
		return strings.TrimSpace(rest)
	}
	for _, prefix := range []string{"cid=", "clientOrderId="} {
		if idx := strings.Index(text, prefix); idx >= 0 {
			if tok := extractToken(text[idx+len(prefix):]); tok != "" {
				return tok
			}
		}
	}
	for _, barePrefix := range []string{"as_", "dl_", "sl_"} {
		if idx := strings.Index(text, barePrefix); idx >= 0 {
			if tok := extractToken(text[idx:]); tok != "" {
				return tok
			}
		}
	}
	return ""
}

func mapBrokerOrderStatus(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "filled") && !strings.Contains(s, "partial"):
		return "filled"
	case strings.Contains(s, "reject") || strings.Contains(s, "cancel") || strings.Contains(s, "expir") || strings.Contains(s, "fail"):
		return "rejected"
	default:
		return "submitted"
	}
}
