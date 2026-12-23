package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

const (
	stopLossCooldownTTL = 4 * time.Hour
	userTradeLockTTL    = 60 * time.Second
)

type EncKeys struct {
	CredentialKey string
	JWTSecret     string
	AppEnv        string
}

type kvStore interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	SetNX(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.BoolCmd
	Set(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd
	Exists(ctx context.Context, keys ...string) *redis.IntCmd
	Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd
}

func wrapRedis(rdb *redis.Client) kvStore {
	if rdb == nil {
		return nil
	}
	return rdb
}

func userTradeLockKey(userID int) string {
	return fmt.Sprintf("sfp:trade:lock:user:%d", userID)
}

func stopLossCooldownKey(userID int, symbol, market string) string {
	lb := tradeexec.ToLongbridgeSymbol(symbol, market)
	if lb == "" {
		lb = strings.ToUpper(strings.TrimSpace(symbol))
	}
	return fmt.Sprintf("sfp:trade:stoploss:cool:%d:%s", userID, lb)
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func jsonBytes(v interface{}) ([]byte, error) {
	return json.Marshal(v)
}

func dbHaltKeyCandidates(redisKey string) (primary, alias string) {
	k := strings.TrimSpace(redisKey)
	if k == sharedhalt.GlobalKey {
		return "global", sharedhalt.GlobalKey
	}
	userPrefix := sharedhalt.GlobalKey + ":user:"
	if strings.HasPrefix(k, userPrefix) {
		return "user:" + strings.TrimPrefix(k, userPrefix), k
	}
	return k, k
}

// NewDBHaltReader builds a sharedhalt.DBReadFunc backed by MySQL trade_halt_state.
// Returns nil when db is nil so callers without DB keep legacy Redis-only behavior.
func NewDBHaltReader(db *sql.DB) sharedhalt.DBReadFunc {
	if db == nil {
		return nil
	}
	return func(ctx context.Context, key string) (sharedhalt.State, bool, error) {
		primary, alias := dbHaltKeyCandidates(key)
		var halted int
		var reason, byUser, updatedAt string
		err := db.QueryRowContext(ctx, `
SELECT halted, IFNULL(reason,''), IFNULL(by_user,''), IFNULL(DATE_FORMAT(updated_at, '%Y-%m-%d %H:%i:%s'), '')
FROM trade_halt_state
WHERE halt_key IN (?, ?)
ORDER BY halted DESC, updated_at DESC
LIMIT 1`, primary, alias).Scan(&halted, &reason, &byUser, &updatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return sharedhalt.State{}, false, nil
		}
		if err != nil {
			return sharedhalt.State{}, false, err
		}
		return sharedhalt.State{
			Halted: halted != 0,
			Reason: strings.TrimSpace(reason),
			By:     strings.TrimSpace(byUser),
			At:     strings.TrimSpace(updatedAt),
		}, true, nil
	}
}

// readHaltFailClosed checks sfp:trade:halt (and, when userIDs are given, the per-user
// sfp:trade:halt:user:<id> keys) using Redis only (for tests without DB).
func readHaltFailClosed(ctx context.Context, kv kvStore, userIDs ...int) (tradeexec.HaltState, error) {
	return readHaltFailClosedWithDB(ctx, kv, nil, userIDs...)
}

// readHaltFailClosedWithRepo checks global and optional per-user halt states with
// Redis cache + MySQL trade_halt_state durable fallback when repo has DB configured.
func readHaltFailClosedWithRepo(ctx context.Context, kv kvStore, repo *Repo, userIDs ...int) (tradeexec.HaltState, error) {
	var dbRead sharedhalt.DBReadFunc
	if repo != nil {
		dbRead = repo.haltDBReader()
	}
	return readHaltFailClosedWithDB(ctx, kv, dbRead, userIDs...)
}

func readHaltFailClosedWithDB(ctx context.Context, kv kvStore, dbRead sharedhalt.DBReadFunc, userIDs ...int) (tradeexec.HaltState, error) {
	var readFn sharedhalt.ReadFunc
	if kv != nil {
		readFn = func(c context.Context, k string) (string, error) {
			return kv.Get(c, k).Result()
		}
	}
	ids := make([]int64, 0, len(userIDs))
	for _, uid := range userIDs {
		if uid > 0 {
			ids = append(ids, int64(uid))
		}
	}
	st, err := sharedhalt.ReadFailClosedWithDB(ctx, readFn, func(err error) bool {
		return errors.Is(err, redis.Nil)
	}, dbRead, ids...)
	return tradeexec.HaltState{Halted: st.Halted, Reason: st.Reason, By: st.By, At: st.At}, err
}

// fetchPositionLastPrices batch-fetches live quotes for all held positions grouped by
// market so TotalPositionMarketValue reflects live exposure rather than stale cost basis.
// Live prices > 0 are also populated back onto positions[i].LastPrice for downstream sizing.
func fetchPositionLastPrices(ctx context.Context, broker tradeexec.Broker, creds tradeexec.Creds, positions []tradeexec.Position) map[string]float64 {
	prices := map[string]float64{}
	if broker == nil || !creds.Configured() || len(positions) == 0 {
		return prices
	}
	type posRef struct {
		idx int
		sym string
		lb  string
	}
	byMkt := map[string][]posRef{}
	needByMkt := map[string][]string{}
	seenByMkt := map[string]map[string]struct{}{}
	for i := range positions {
		p := &positions[i]
		if tradeexec.PositionQuantity(p) <= 0 || strings.TrimSpace(p.Symbol) == "" {
			continue
		}
		code, mkt := tradeexec.ParseSymbolMarket(p.Symbol, "US")
		mkt = tradeexec.NormalizeMarket(mkt)
		if mkt == "" {
			mkt = "US"
		}
		lb := tradeexec.ToLongbridgeSymbol(code, mkt)
		if lb == "" {
			continue
		}
		if p.LastPrice > 0 {
			prices[lb] = p.LastPrice
			prices[p.Symbol] = p.LastPrice
		}
		byMkt[mkt] = append(byMkt[mkt], posRef{idx: i, sym: p.Symbol, lb: lb})
		if seenByMkt[mkt] == nil {
			seenByMkt[mkt] = map[string]struct{}{}
		}
		if _, ok := seenByMkt[mkt][lb]; !ok {
			seenByMkt[mkt][lb] = struct{}{}
			needByMkt[mkt] = append(needByMkt[mkt], lb)
		}
	}
	mkts := make([]string, 0, len(needByMkt))
	for mkt := range needByMkt {
		mkts = append(mkts, mkt)
	}
	sort.Strings(mkts)
	for _, mkt := range mkts {
		need := needByMkt[mkt]
		if len(need) == 0 {
			continue
		}
		quotes, qerr := broker.RealtimeQuotes(ctx, creds, need, mkt)
		if qerr != nil {
			continue
		}
		for _, ref := range byMkt[mkt] {
			if px := tradeexec.QuoteLastForSymbol(quotes, ref.sym, mkt, len(need)); px > 0 {
				prices[ref.lb] = px
				prices[ref.sym] = px
				positions[ref.idx].LastPrice = px
			}
		}
	}
	return prices
}

// loadMergedTodayExposure merges broker TodayOrders with local DB same-day buy records
// (plat_auto_trade_decision / quant_daily_list_item / trade_order_intent) via
// tradeexec.MergeTodayBuyExposure, preserving compatibility with legacy mock tests.
func loadMergedTodayExposure(ctx context.Context, repo *Repo, brokerOrders []tradeexec.Order, userID int, fx tradeexec.FxRates) (tradeexec.TodayBuyExposure, error) {
	if repo == nil {
		return tradeexec.MergeTodayBuyExposure(brokerOrders, nil, fx), nil
	}
	if repo.hasLocalBuyRecordsSource() {
		localRecs, err := repo.TodayLocalBuyRecords(ctx, userID)
		if err != nil {
			return tradeexec.TodayBuyExposure{}, err
		}
		return tradeexec.MergeTodayBuyExposure(brokerOrders, localRecs, fx), nil
	}
	todayOrders, todayNotional, statsErr := repo.TodayStats(ctx, userID, fx)
	if statsErr != nil {
		return tradeexec.TodayBuyExposure{}, statsErr
	}
	todayBought, boughtErr := repo.TodayBought(ctx, userID)
	if boughtErr != nil {
		return tradeexec.TodayBuyExposure{}, boughtErr
	}
	if todayBought == nil {
		todayBought = map[string]struct{}{}
	}
	localExp := tradeexec.TodayBuyExposure{
		OrderCount:     todayOrders,
		BuyCount:       todayOrders,
		BuyNotionalUSD: todayNotional,
		BoughtSymbols:  todayBought,
	}
	brokerExp := tradeexec.MergeTodayBuyExposure(brokerOrders, nil, fx)
	return tradeexec.MergeExposureTotals(localExp, brokerExp), nil
}

func payloadInt(payload map[string]interface{}, key string) int {
	if payload == nil {
		return 0
	}
	switch v := payload[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		var n int
		_, _ = parseInt(v, &n)
		return n
	default:
		return 0
	}
}

func payloadString(payload map[string]interface{}, key string) string {
	if payload == nil || payload[key] == nil {
		return ""
	}
	if s, ok := payload[key].(string); ok {
		return s
	}
	return ""
}

func parseInt(s string, n *int) (int, error) {
	var v int
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		v = v*10 + int(r-'0')
	}
	*n = v
	return v, nil
}

func uniqueInts(sets ...[]int) []int {
	seen := map[int]struct{}{}
	var out []int
	for _, set := range sets {
		for _, id := range set {
			if id <= 0 {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}
