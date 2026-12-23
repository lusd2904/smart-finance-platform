package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"
	_ "time/tzdata"

	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

const (
	defaultBarkServerURL = "https://api.day.app"
	barkDeepLinkBase     = "https://sfp.luapi.top/app"
	barkMaxBodyRunes     = 900
	barkMaxErrorRunes    = 480
)

var (
	barkLocationCN, _ = time.LoadLocation("Asia/Shanghai")
	barkLocationUS, _ = time.LoadLocation("America/New_York")
	barkHTTPClient    = httpx.NewSafePublicHTTPClient(10 * time.Second)
	barkDLQKeys       = []string{
		"sfp:job:dead:llm",
		"sfp:job:dead:market",
		"sfp:job:dead:quant",
	}
)

// BarkMessage represents one JSON push payload delivered to POST <server_url>/push.
type BarkMessage struct {
	DeviceKey string `json:"device_key"`
	Title     string `json:"title"`
	Subtitle  string `json:"subtitle,omitempty"`
	Body      string `json:"body"`
	Group     string `json:"group,omitempty"`
	Level     string `json:"level,omitempty"`
	URL       string `json:"url,omitempty"`
	Sound     string `json:"sound,omitempty"`
}

// BarkSender sends a validated Bark push payload to serverURL.
type BarkSender func(ctx context.Context, serverURL string, msg BarkMessage) error

// BarkOptions allows deterministic injection in unit tests without mutating globals.
type BarkOptions struct {
	Now           time.Time
	CredentialKey string
	JWTSecret     string
	HTTPClient    *http.Client
	Sender        BarkSender
}

type barkSubscription struct {
	SubID             int64
	UserID            int64
	Enabled           string
	ServerURL         string
	DeviceKeyEnc      string
	DeviceKey         string
	Markets           map[string]bool
	EnablePremarket   bool
	EnableCloseReview bool
	EnableRiskAlert   bool
	EnableOpsAlert    bool
	QuietUSClose      bool
	Sound             string
	LastError         string
}

type barkSlotSpec struct {
	Market     string
	Slot       string // "premarket" or "close_review"
	TradeDate  string // YYYY-MM-DD in market local time
	WindowFrom time.Time
	WindowTo   time.Time
	Group      string
	Level      string
	DeepLink   string
}

func barkMarketLocation(market string) *time.Location {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "US":
		if barkLocationUS != nil {
			return barkLocationUS
		}
		loc, err := time.LoadLocation("America/New_York")
		if err == nil {
			return loc
		}
		return time.FixedZone("EST", -5*3600)
	default:
		if barkLocationCN != nil {
			return barkLocationCN
		}
		return time.FixedZone("CST", 8*3600)
	}
}

func barkMarketGroup(market string) string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "CN":
		return "SFP-A股"
	case "HK":
		return "SFP-港股"
	case "US":
		return "SFP-美股"
	default:
		return "SFP-智研"
	}
}

func barkMarketLabel(market string) string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "CN":
		return "A股"
	case "HK":
		return "港股"
	case "US":
		return "美股"
	default:
		return market
	}
}

// ValidateBarkServerURL enforces https:// scheme, rejects userinfo, and blocks
// loopback / RFC1918 / CGNAT / link-local / cloud metadata addresses (SSRF guard).
func ValidateBarkServerURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = defaultBarkServerURL
	}
	u, err := httpx.ValidatePublicURL(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid bark server_url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, errors.New("bark server_url must use https")
	}
	if u.Host == "" {
		return nil, errors.New("bark server_url missing host")
	}
	return u, nil
}

func barkPushEndpoint(rawServerURL string) (string, error) {
	u, err := ValidateBarkServerURL(rawServerURL)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(u.String(), "/")
	if strings.HasSuffix(strings.ToLower(base), "/push") {
		return base, nil
	}
	return base + "/push", nil
}

func sanitizeBarkError(raw, deviceKey string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if dk := strings.TrimSpace(deviceKey); dk != "" {
		s = strings.ReplaceAll(s, dk, "[REDACTED]")
	}
	s = strings.ReplaceAll(s, "\x00", "")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.Join(strings.Fields(s), " ")
	return clipBarkRunes(s, barkMaxErrorRunes)
}

func clipBarkRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

func postBarkHTTP(ctx context.Context, client *http.Client, serverURL string, msg BarkMessage) error {
	endpoint, err := barkPushEndpoint(serverURL)
	if err != nil {
		return err
	}
	if strings.TrimSpace(msg.DeviceKey) == "" {
		return errors.New("empty bark device_key")
	}
	if client == nil {
		client = barkHTTPClient
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal bark payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build bark request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New(sanitizeBarkError(err.Error(), msg.DeviceKey))
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("bark HTTP %d: %s", resp.StatusCode, sanitizeBarkError(string(bodyBytes), msg.DeviceKey))
	}
	if len(bodyBytes) > 0 {
		var ack struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(bodyBytes, &ack) == nil && ack.Code != 0 && ack.Code != 200 {
			return fmt.Errorf("bark code %d: %s", ack.Code, sanitizeBarkError(ack.Message, msg.DeviceKey))
		}
	}
	return nil
}

// isMarketTradingDay checks weekend + market_holiday table in the market's local date.
func isMarketTradingDay(ctx context.Context, db *sql.DB, market string, localDate time.Time) bool {
	wd := localDate.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	if db == nil {
		return true
	}
	dateStr := localDate.Format("2006-01-02")
	var one int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM market_holiday WHERE UPPER(market)=? AND holiday_date=? LIMIT 1`, strings.ToUpper(market), dateStr).Scan(&one)
	if err == nil {
		return false
	}
	if !errors.Is(err, sql.ErrNoRows) && !isMissingTableErr(err) && !isUnknownColumnErr(err) {
		slog.Error("bark query market_holiday failed", "market", market, "date", dateStr, "err", err)
	}
	return true
}

// prevMarketTradingDay returns the most recent trading day strictly before localDate.
func prevMarketTradingDay(ctx context.Context, db *sql.DB, market string, localDate time.Time) time.Time {
	loc := localDate.Location()
	d := time.Date(localDate.Year(), localDate.Month(), localDate.Day(), 0, 0, 0, 0, loc)
	for i := 1; i <= 15; i++ {
		cand := d.AddDate(0, 0, -i)
		if isMarketTradingDay(ctx, db, market, cand) {
			return cand
		}
	}
	return d.AddDate(0, 0, -1)
}

// resolveBarkMarketSlot checks whether now falls into a scheduled trading-day push
// window for market and returns the exact sentiment time window (handling weekends,
// market holidays, and US EDT/EST DST transitions).
func resolveBarkMarketSlot(ctx context.Context, db *sql.DB, market string, now time.Time, quietUSClose bool) (barkSlotSpec, bool) {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	loc := barkMarketLocation(mkt)
	localNow := now.In(loc)
	if !isMarketTradingDay(ctx, db, mkt, localNow) {
		return barkSlotSpec{}, false
	}
	tradeDate := localNow.Format("2006-01-02")
	mins := localNow.Hour()*60 + localNow.Minute()

	var (
		slot        string
		winStart    time.Time
		level       = "active"
		deepLink    string
		preStartMin int
		preEndMin   int
		clsStartMin int
		clsEndMin   int
		prevCloseH  int
		todayOpenH  int
		todayOpenM  int
	)
	switch mkt {
	case "CN":
		preStartMin, preEndMin = 9*60, 9*60+30
		clsStartMin, clsEndMin = 15*60+20, 16*60
		prevCloseH = 15
		todayOpenH, todayOpenM = 9, 5
	case "HK":
		preStartMin, preEndMin = 9*60+5, 9*60+35
		clsStartMin, clsEndMin = 16*60+20, 17*60
		prevCloseH = 16
		todayOpenH, todayOpenM = 9, 10
	case "US":
		preStartMin, preEndMin = 9*60, 9*60+30
		clsStartMin, clsEndMin = 16*60+25, 17*60+15
		prevCloseH = 16
		todayOpenH, todayOpenM = 9, 5
	default:
		return barkSlotSpec{}, false
	}

	switch {
	case mins >= preStartMin && mins < preEndMin:
		slot = "premarket"
		prevDay := prevMarketTradingDay(ctx, db, mkt, localNow)
		winStart = time.Date(prevDay.Year(), prevDay.Month(), prevDay.Day(), prevCloseH, 0, 0, 0, loc)
		deepLink = fmt.Sprintf("%s/picks?market=%s", barkDeepLinkBase, mkt)
	case mins >= clsStartMin && mins < clsEndMin:
		slot = "close_review"
		winStart = time.Date(localNow.Year(), localNow.Month(), localNow.Day(), todayOpenH, todayOpenM, 0, 0, loc)
		deepLink = fmt.Sprintf("%s/heat?market=%s", barkDeepLinkBase, mkt)
		if mkt == "US" && quietUSClose {
			level = "passive"
		}
	default:
		return barkSlotSpec{}, false
	}

	return barkSlotSpec{
		Market:     mkt,
		Slot:       slot,
		TradeDate:  tradeDate,
		WindowFrom: winStart,
		WindowTo:   localNow,
		Group:      barkMarketGroup(mkt),
		Level:      level,
		DeepLink:   deepLink,
	}, true
}

// RunBarkPush executes one 5-minute polling cycle of the Bark intelligent push engine:
//   - A1: Merged premarket / close-review market briefings (CN / HK / US, holiday-aware, US DST-aware)
//   - A2: Real-time P0 high-risk & pick falsification alerts strictly isolated per user watchlist/positions
//   - A2: Ops/unknown-order & DLQ alerts for subscribed operators
//   - Atomic idempotent deduplication via INSERT IGNORE INTO plat_bark_push_log
func RunBarkPush(ctx context.Context, db *sql.DB, rdb *redis.Client) (map[string]interface{}, error) {
	return RunBarkPushWithOptions(ctx, db, rdb, BarkOptions{})
}

// RunBarkPushWithOptions runs the Bark push engine with injectable clock/keys/sender for tests.
func RunBarkPushWithOptions(ctx context.Context, db *sql.DB, rdb *redis.Client, opts BarkOptions) (map[string]interface{}, error) {
	summary := map[string]interface{}{
		"subscribers":    0,
		"briefingsSent":  0,
		"riskAlertsSent": 0,
		"opsAlertsSent":  0,
		"failed":         0,
		"skipped":        0,
	}
	if db == nil {
		return summary, nil
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	credKey := opts.CredentialKey
	if credKey == "" {
		credKey = os.Getenv("CREDENTIAL_ENCRYPTION_KEY")
	}
	jwtSecret := opts.JWTSecret
	if jwtSecret == "" {
		jwtSecret = os.Getenv("JWT_SECRET_KEY")
	}
	sender := opts.Sender
	if sender == nil {
		client := opts.HTTPClient
		sender = func(c context.Context, serverURL string, msg BarkMessage) error {
			return postBarkHTTP(c, client, serverURL, msg)
		}
	}

	subs, err := loadActiveBarkSubscriptions(ctx, db, credKey, jwtSecret)
	if err != nil {
		if isMissingTableErr(err) {
			return summary, nil
		}
		slog.Error("bark load subscriptions failed", "err", err)
		return summary, err
	}
	summary["subscribers"] = len(subs)
	if len(subs) == 0 {
		return summary, nil
	}

	briefingsSent := 0
	riskAlertsSent := 0
	opsAlertsSent := 0
	failedCount := 0
	skippedCount := 0

	// Cache per-market briefing content within a single polling run across subscribers.
	type cachedBriefing struct {
		ready    bool
		spec     barkSlotSpec
		title    string
		subtitle string
		body     string
	}
	briefingCache := map[string]cachedBriefing{}

	// 1. Scheduled merged market briefings (A1)
	for _, mkt := range []string{"CN", "HK", "US"} {
		spec, active := resolveBarkMarketSlot(ctx, db, mkt, now, false)
		if !active {
			continue
		}
		title, subtitle, body := buildBarkBriefing(ctx, db, spec)
		briefingCache[mkt] = cachedBriefing{
			ready:    strings.TrimSpace(body) != "",
			spec:     spec,
			title:    title,
			subtitle: subtitle,
			body:     body,
		}
	}

	for _, sub := range subs {
		for _, mkt := range []string{"CN", "HK", "US"} {
			if !sub.Markets[mkt] {
				continue
			}
			cb, ok := briefingCache[mkt]
			if !ok || !cb.ready {
				continue
			}
			if cb.spec.Slot == "premarket" && !sub.EnablePremarket {
				continue
			}
			if cb.spec.Slot == "close_review" && !sub.EnableCloseReview {
				continue
			}
			level := cb.spec.Level
			if mkt == "US" && cb.spec.Slot == "close_review" && sub.QuietUSClose {
				level = "passive"
			}
			dedupKey := fmt.Sprintf("bark:%s:%s:%s:u%d", mkt, cb.spec.Slot, cb.spec.TradeDate, sub.UserID)
			msg := BarkMessage{
				DeviceKey: sub.DeviceKey,
				Title:     cb.title,
				Subtitle:  cb.subtitle,
				Body:      cb.body,
				Group:     cb.spec.Group,
				Level:     level,
				URL:       cb.spec.DeepLink,
				Sound:     sub.Sound,
			}
			status := deliverBarkWithDedup(ctx, db, sub, mkt, cb.spec.Slot, cb.spec.TradeDate, dedupKey, msg, sender)
			switch status {
			case "sent":
				briefingsSent++
			case "failed":
				failedCount++
			default:
				skippedCount++
			}
		}
	}

	// 2. Real-time P0 high-risk & pick falsification alerts (A2, strictly isolated per user_id)
	var riskSubs []barkSubscription
	for _, sub := range subs {
		if sub.EnableRiskAlert {
			riskSubs = append(riskSubs, sub)
		}
	}
	if len(riskSubs) > 0 {
		hrItems := loadBarkHighRiskImpacts(ctx, db)
		falItems := loadBarkTriggeredFalsifications(ctx, db)
		if len(hrItems) > 0 || len(falItems) > 0 {
			tradeDateCST := now.In(barkMarketLocation("CN")).Format("2006-01-02")
			for _, sub := range riskSubs {
				watched, werr := loadUserWatchlist(ctx, db, sub.UserID)
				if werr != nil {
					slog.Error("bark load user watchlist failed; skipping user risk alert fail-closed", "user_id", sub.UserID, "err", werr)
					continue
				}
				positions, perr := loadUserPositionKeys(ctx, db, sub.UserID)
				if perr != nil {
					slog.Error("bark load user positions failed", "user_id", sub.UserID, "err", perr)
					positions = map[string]float64{}
				}
				userMatches := func(market, symbol string) (bool, string) {
					key := strings.ToUpper(strings.TrimSpace(market)) + "|" + canonicalAlertSymbol(symbol, market)
					if _, ok := positions[key]; ok {
						return true, "持仓"
					}
					if watched[key] {
						return true, "自选"
					}
					return false, ""
				}
				for _, it := range hrItems {
					matched, tag := userMatches(it.Market, it.Symbol)
					if !matched {
						continue
					}
					dedupKey := fmt.Sprintf("bark:risk_hr:%d:v%d:u%d", it.ImpactID, max(1, it.AnalysisVersion), sub.UserID)
					title := fmt.Sprintf("P0高危预警 · %s(%s)", it.Symbol, tag)
					subtitle := fmt.Sprintf("%s · %s · 情感%.2f", barkMarketLabel(it.Market), it.EventType, it.Sentiment)
					headline := strings.TrimSpace(it.RepTitle)
					if headline == "" {
						headline = strings.TrimSpace(it.Summary)
					}
					body := clipBarkRunes(fmt.Sprintf("【%s命中】%s/%s 触发高危负面事件\n事件：%s\n摘要：%s", tag, it.Symbol, it.Market, headline, strings.TrimSpace(it.Summary)), barkMaxBodyRunes)
					deepLink := fmt.Sprintf("%s/symbol?symbol=%s&market=%s", barkDeepLinkBase, url.QueryEscape(it.Symbol), url.QueryEscape(strings.ToUpper(it.Market)))
					msg := BarkMessage{
						DeviceKey: sub.DeviceKey,
						Title:     title,
						Subtitle:  subtitle,
						Body:      body,
						Group:     "SFP-高危预警",
						Level:     "timeSensitive",
						URL:       deepLink,
						Sound:     sub.Sound,
					}
					switch deliverBarkWithDedup(ctx, db, sub, strings.ToUpper(it.Market), "risk_alert", tradeDateCST, dedupKey, msg, sender) {
					case "sent":
						riskAlertsSent++
					case "failed":
						failedCount++
					default:
						skippedCount++
					}
				}
				for _, f := range falItems {
					matched, tag := userMatches(f.Market, f.Symbol)
					if !matched {
						continue
					}
					dedupKey := fmt.Sprintf("bark:risk_fal:%d:u%d", f.ID, sub.UserID)
					title := fmt.Sprintf("逻辑证伪预警 · %s(%s)", f.Symbol, tag)
					subtitle := fmt.Sprintf("%s · %s %s", barkMarketLabel(f.Market), f.Metric, f.Operator)
					reason := strings.TrimSpace(f.Reason.String)
					if reason == "" {
						reason = "触发止损/反证条件"
					}
					body := clipBarkRunes(fmt.Sprintf("【%s命中】%s/%s 选股逻辑证伪触发\n条件：%s %s %.4g（实际 %.4g）\n原因：%s", tag, f.Symbol, f.Market, f.Metric, f.Operator, f.Threshold.Float64, f.Actual.Float64, reason), barkMaxBodyRunes)
					deepLink := fmt.Sprintf("%s/symbol?symbol=%s&market=%s", barkDeepLinkBase, url.QueryEscape(f.Symbol), url.QueryEscape(strings.ToUpper(f.Market)))
					msg := BarkMessage{
						DeviceKey: sub.DeviceKey,
						Title:     title,
						Subtitle:  subtitle,
						Body:      body,
						Group:     "SFP-高危预警",
						Level:     "timeSensitive",
						URL:       deepLink,
						Sound:     sub.Sound,
					}
					switch deliverBarkWithDedup(ctx, db, sub, strings.ToUpper(f.Market), "risk_alert", tradeDateCST, dedupKey, msg, sender) {
					case "sent":
						riskAlertsSent++
					case "failed":
						failedCount++
					default:
						skippedCount++
					}
				}
			}
		}
	}

	// 3. Ops & unknown-order / DLQ alerts (A2)
	var opsSubs []barkSubscription
	for _, sub := range subs {
		if sub.EnableOpsAlert {
			opsSubs = append(opsSubs, sub)
		}
	}
	if len(opsSubs) > 0 {
		opsSnap := collectBarkOpsAlerts(ctx, db, rdb)
		if opsSnap.HasAlert() {
			hourBucket := now.UTC().Format("2006-01-02-15")
			tradeDateCST := now.In(barkMarketLocation("CN")).Format("2006-01-02")
			body := opsSnap.FormatBody()
			for _, sub := range opsSubs {
				dedupKey := fmt.Sprintf("bark:ops:%s:u%d:o%d:d%d", hourBucket, sub.UserID, opsSnap.MaxUnknownOrderID, opsSnap.DLQTotal)
				msg := BarkMessage{
					DeviceKey: sub.DeviceKey,
					Title:     "平台运维异常告警",
					Subtitle:  opsSnap.Subtitle(),
					Body:      body,
					Group:     "SFP-运维告警",
					Level:     "timeSensitive",
					URL:       barkDeepLinkBase + "/ops",
					Sound:     sub.Sound,
				}
				switch deliverBarkWithDedup(ctx, db, sub, "OPS", "ops_alert", tradeDateCST, dedupKey, msg, sender) {
				case "sent":
					opsAlertsSent++
				case "failed":
					failedCount++
				default:
					skippedCount++
				}
			}
		}
	}

	summary["briefingsSent"] = briefingsSent
	summary["riskAlertsSent"] = riskAlertsSent
	summary["opsAlertsSent"] = opsAlertsSent
	summary["failed"] = failedCount
	summary["skipped"] = skippedCount
	return summary, nil
}

func loadActiveBarkSubscriptions(ctx context.Context, db *sql.DB, credKey, jwtSecret string) ([]barkSubscription, error) {
	rows, err := db.QueryContext(ctx, `
SELECT sub_id, user_id, enabled, IFNULL(server_url,''), IFNULL(device_key,''), IFNULL(markets,'CN,HK,US'),
       IFNULL(enable_premarket,'1'), IFNULL(enable_close_review,'1'), IFNULL(enable_risk_alert,'1'),
       IFNULL(enable_ops_alert,'0'), IFNULL(quiet_us_close,'1'), IFNULL(sound,''), IFNULL(last_error,'')
FROM plat_bark_subscription
WHERE enabled='1' AND IFNULL(device_key,'') != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var subs []barkSubscription
	for rows.Next() {
		var s barkSubscription
		var marketsRaw, pre, cls, risk, ops, quiet string
		if scanErr := rows.Scan(&s.SubID, &s.UserID, &s.Enabled, &s.ServerURL, &s.DeviceKeyEnc, &marketsRaw, &pre, &cls, &risk, &ops, &quiet, &s.Sound, &s.LastError); scanErr != nil {
			slog.Error("bark scan subscription row failed", "err", scanErr)
			continue
		}
		if strings.TrimSpace(s.ServerURL) == "" {
			s.ServerURL = defaultBarkServerURL
		}
		plainKey := strings.TrimSpace(crypto.DecryptCredential(s.DeviceKeyEnc, credKey, jwtSecret))
		if plainKey == "" {
			slog.Error("bark device_key decrypt failed", "user_id", s.UserID, "sub_id", s.SubID)
			recordBarkSubError(ctx, db, s.SubID, "device_key 解密失败")
			continue
		}
		s.DeviceKey = plainKey
		s.Markets = parseBarkMarkets(marketsRaw)
		s.EnablePremarket = pre == "1"
		s.EnableCloseReview = cls == "1"
		s.EnableRiskAlert = risk == "1"
		s.EnableOpsAlert = ops == "1"
		s.QuietUSClose = quiet == "1"
		subs = append(subs, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return subs, nil
}

func parseBarkMarkets(raw string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		m := strings.ToUpper(strings.TrimSpace(part))
		switch m {
		case "CN", "HK", "US":
			out[m] = true
		}
	}
	if len(out) == 0 {
		out["CN"] = true
		out["HK"] = true
		out["US"] = true
	}
	return out
}

func recordBarkSubError(ctx context.Context, db *sql.DB, subID int64, msg string) {
	if db == nil || subID <= 0 {
		return
	}
	if _, err := db.ExecContext(ctx, `UPDATE plat_bark_subscription SET last_error=?, update_time=NOW() WHERE sub_id=?`, clipBarkRunes(msg, barkMaxErrorRunes), subID); err != nil && !isMissingTableErr(err) {
		slog.Error("bark update subscription last_error failed", "sub_id", subID, "err", err)
	}
}

// deliverBarkWithDedup atomically claims dedup_key in plat_bark_push_log before
// calling sender; on failure it marks status='failed' with a sanitized error
// message and updates plat_bark_subscription.last_error without ever leaking device_key.
func deliverBarkWithDedup(
	ctx context.Context,
	db *sql.DB,
	sub barkSubscription,
	market, slot, tradeDate, dedupKey string,
	msg BarkMessage,
	sender BarkSender,
) string {
	// Validate server_url before claiming push log so invalid SSRF URLs are rejected deterministically.
	if _, verr := ValidateBarkServerURL(sub.ServerURL); verr != nil {
		safeErr := sanitizeBarkError(verr.Error(), sub.DeviceKey)
		slog.Warn("bark blocked unsafe server_url", "user_id", sub.UserID, "err", safeErr)
		recordBarkSubError(ctx, db, sub.SubID, safeErr)
		return "failed"
	}

	claimRes, err := db.ExecContext(ctx, `
INSERT IGNORE INTO plat_bark_push_log
  (user_id, market, slot, trade_date, dedup_key, title, subtitle, body, level, status, error_msg)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'sent', '')`,
		sub.UserID, market, slot, tradeDate, clipBarkRunes(dedupKey, 128),
		clipBarkRunes(msg.Title, 255), clipBarkRunes(msg.Subtitle, 255),
		msg.Body, msg.Level)
	if err != nil {
		slog.Error("bark insert dedup log failed", "user_id", sub.UserID, "dedup_key", dedupKey, "err", err)
		return "failed"
	}
	affected, _ := claimRes.RowsAffected()
	if affected == 0 {
		return "skipped"
	}

	if sendErr := sender(ctx, sub.ServerURL, msg); sendErr != nil {
		safeErr := sanitizeBarkError(sendErr.Error(), sub.DeviceKey)
		slog.Error("bark push delivery failed", "user_id", sub.UserID, "market", market, "slot", slot, "err", safeErr)
		if _, uerr := db.ExecContext(ctx, `UPDATE plat_bark_push_log SET status='failed', error_msg=? WHERE dedup_key=?`, safeErr, dedupKey); uerr != nil {
			slog.Error("bark update push log failed status error", "dedup_key", dedupKey, "err", uerr)
		}
		recordBarkSubError(ctx, db, sub.SubID, safeErr)
		return "failed"
	}
	if sub.LastError != "" {
		recordBarkSubError(ctx, db, sub.SubID, "")
	}
	return "sent"
}

func buildBarkBriefing(ctx context.Context, db *sql.DB, spec barkSlotSpec) (title, subtitle, body string) {
	label := barkMarketLabel(spec.Market)
	if spec.Slot == "premarket" {
		title = fmt.Sprintf("%s盘前战报", label)
		subtitle = fmt.Sprintf("%s 隔夜舆情与开盘推荐", spec.TradeDate)
		var sections []string
		if sentBlock := queryBarkSentimentSection(ctx, db, spec.Market, spec.WindowFrom, spec.WindowTo, "【隔夜→盘前舆情】"); sentBlock != "" {
			sections = append(sections, sentBlock)
		}
		if pickBlock := queryBarkPicksSection(ctx, db, spec.Market, 5, "【开盘推荐】"); pickBlock != "" {
			sections = append(sections, pickBlock)
		}
		if macroBlock := queryBarkMacroSection(ctx, db, spec.Market, spec.TradeDate); macroBlock != "" {
			sections = append(sections, macroBlock)
		}
		body = clipBarkRunes(strings.Join(sections, "\n\n"), barkMaxBodyRunes)
		return title, subtitle, body
	}

	title = fmt.Sprintf("%s收盘复盘", label)
	subtitle = fmt.Sprintf("%s 大盘主线与盘中舆情", spec.TradeDate)
	var sections []string
	if heatBlock := queryBarkHeatAndMainlineSection(ctx, db, spec.Market, spec.TradeDate); heatBlock != "" {
		sections = append(sections, heatBlock)
	}
	if pickBlock := queryBarkPicksSection(ctx, db, spec.Market, 3, "【推荐表现】"); pickBlock != "" {
		sections = append(sections, pickBlock)
	}
	if sentBlock := queryBarkSentimentSection(ctx, db, spec.Market, spec.WindowFrom, spec.WindowTo, "【盘中舆情与情绪轨迹】"); sentBlock != "" {
		sections = append(sections, sentBlock)
	}
	body = clipBarkRunes(strings.Join(sections, "\n\n"), barkMaxBodyRunes)
	return title, subtitle, body
}

func queryBarkSentimentSection(ctx context.Context, db *sql.DB, market string, fromTime, toTime time.Time, heading string) string {
	rows, err := db.QueryContext(ctx, `
SELECT c.event_type, IFNULL(c.rep_title,''), IFNULL(c.sentiment,0), IFNULL(c.news_count,1)
FROM sentiment_event_cluster c
WHERE c.last_seen_at >= ? AND c.last_seen_at <= ?
  AND EXISTS (
    SELECT 1 FROM sentiment_entity_impact i
    WHERE i.cluster_id = c.cluster_id AND UPPER(i.market) = ? AND COALESCE(i.revoked,0) = 0
  )
ORDER BY ABS(c.sentiment) * LOG(1 + GREATEST(c.news_count,1)) DESC, c.last_seen_at DESC
LIMIT 3`, fromTime.UTC(), toTime.UTC(), strings.ToUpper(market))
	if err != nil {
		if !isMissingTableErr(err) && !isUnknownColumnErr(err) {
			slog.Error("bark query sentiment clusters failed", "market", market, "err", err)
		}
		return ""
	}
	defer rows.Close()
	lines := []string{heading}
	for rows.Next() {
		var eventType, title string
		var sentiment float64
		var newsCount int
		if rows.Scan(&eventType, &title, &sentiment, &newsCount) != nil {
			continue
		}
		dir := "中性"
		if sentiment >= 0.15 {
			dir = "利多"
		} else if sentiment <= -0.15 {
			dir = "利空"
		}
		title = clipBarkRunes(strings.TrimSpace(title), 46)
		if title == "" {
			title = eventType
		}
		lines = append(lines, fmt.Sprintf("· [%s %+.2f] %s (%d篇)", dir, sentiment, title, newsCount))
	}
	if len(lines) <= 1 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func queryBarkPicksSection(ctx context.Context, db *sql.DB, market string, limit int, heading string) string {
	var pickID int64
	var pickDate string
	err := db.QueryRowContext(ctx, `
SELECT pick_id, trade_date
FROM market_stock_pick
WHERE UPPER(market)=? AND status IN ('ok','partial') AND picked_count > 0
ORDER BY trade_date DESC, pick_id DESC LIMIT 1`, strings.ToUpper(market)).Scan(&pickID, &pickDate)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) && !isMissingTableErr(err) && !isUnknownColumnErr(err) {
			slog.Error("bark query latest stock pick failed", "market", market, "err", err)
		}
		return ""
	}
	rows, err := db.QueryContext(ctx, `
SELECT symbol, IFNULL(name,''), IFNULL(recommendation, IFNULL(`+"`signal`"+`,'')),
       IFNULL(pick_score, IFNULL(factor_score, 0)), IFNULL(change_pct, 0),
       IFNULL(NULLIF(summary,''), IFNULL(operation_advice,''))
FROM market_stock_pick_item
WHERE pick_id=?
ORDER BY rank_no ASC, pick_score DESC
LIMIT ?`, pickID, limit)
	if err != nil {
		if !isMissingTableErr(err) && !isUnknownColumnErr(err) {
			slog.Error("bark query stock pick items failed", "pick_id", pickID, "err", err)
		}
		return ""
	}
	defer rows.Close()
	lines := []string{heading}
	for rows.Next() {
		var symbol, name, sig, reason string
		var score, chg float64
		if rows.Scan(&symbol, &name, &sig, &score, &chg, &reason) != nil {
			continue
		}
		disp := symbol
		if strings.TrimSpace(name) != "" {
			disp = fmt.Sprintf("%s(%s)", strings.TrimSpace(name), symbol)
		}
		sig = strings.TrimSpace(sig)
		if sig == "" {
			sig = "关注"
		}
		reason = clipBarkRunes(strings.TrimSpace(reason), 28)
		if heading == "【推荐表现】" {
			lines = append(lines, fmt.Sprintf("· %s %s %+.2f%% %.0f分", disp, sig, chg, score))
		} else if reason != "" {
			lines = append(lines, fmt.Sprintf("· %s %s %.0f分 · %s", disp, sig, score, reason))
		} else {
			lines = append(lines, fmt.Sprintf("· %s %s %.0f分", disp, sig, score))
		}
	}
	if len(lines) <= 1 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func queryBarkMacroSection(ctx context.Context, db *sql.DB, market, tradeDate string) string {
	rows, err := db.QueryContext(ctx, `
SELECT DATE_FORMAT(event_date,'%m-%d'), IFNULL(title,''), IFNULL(event_type,'')
FROM market_macro_event
WHERE event_date >= DATE_SUB(?, INTERVAL 1 DAY)
  AND event_date <= DATE_ADD(?, INTERVAL 1 DAY)
  AND LOWER(impact_level) = 'high'
  AND (UPPER(market)=? OR UPPER(market) IN ('ALL','GLOBAL','US'))
ORDER BY event_date ASC LIMIT 3`, tradeDate, tradeDate, strings.ToUpper(market))
	if err != nil {
		if !isMissingTableErr(err) && !isUnknownColumnErr(err) {
			slog.Error("bark query macro events failed", "market", market, "err", err)
		}
		return ""
	}
	defer rows.Close()
	lines := []string{"【宏观/风险提示】"}
	for rows.Next() {
		var d, title, typ string
		if rows.Scan(&d, &title, &typ) != nil {
			continue
		}
		title = clipBarkRunes(strings.TrimSpace(title), 40)
		if title == "" {
			title = typ
		}
		lines = append(lines, fmt.Sprintf("· [%s 高危] %s", d, title))
	}
	if len(lines) <= 1 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func queryBarkHeatAndMainlineSection(ctx context.Context, db *sql.DB, market, tradeDate string) string {
	var lines []string
	var heatDate string
	var heatScore sql.NullFloat64
	var adv, dec, limUp, limDown int
	err := db.QueryRowContext(ctx, `
SELECT trade_date, heat_score, advance, decline, limit_up, limit_down
FROM market_heat_snapshot_meta
WHERE UPPER(market)=? AND trade_date <= ?
ORDER BY trade_date DESC LIMIT 1`, strings.ToUpper(market), tradeDate).Scan(&heatDate, &heatScore, &adv, &dec, &limUp, &limDown)
	if err == nil {
		hs := "N/A"
		if heatScore.Valid {
			hs = fmt.Sprintf("%.1f", heatScore.Float64)
		}
		line := fmt.Sprintf("· 热度 %s · 涨%d/跌%d", hs, adv, dec)
		if limUp > 0 || limDown > 0 {
			line += fmt.Sprintf(" · 涨停%d/跌停%d", limUp, limDown)
		}
		lines = append(lines, line)
	} else if !errors.Is(err, sql.ErrNoRows) && !isMissingTableErr(err) && !isUnknownColumnErr(err) {
		slog.Error("bark query heat snapshot failed", "market", market, "err", err)
	}

	sRows, serr := db.QueryContext(ctx, `
SELECT sector_name, IFNULL(cap_weighted_chg, 0), IFNULL(mainline_score, 0)
FROM market_sector_daily
WHERE UPPER(market)=? AND trade_date = (
  SELECT MAX(trade_date) FROM market_sector_daily WHERE UPPER(market)=? AND trade_date <= ?
)
ORDER BY IFNULL(mainline_score, 0) DESC, IFNULL(cap_weighted_chg, 0) DESC
LIMIT 3`, strings.ToUpper(market), strings.ToUpper(market), tradeDate)
	if serr == nil {
		defer sRows.Close()
		var sectors []string
		for sRows.Next() {
			var name string
			var chg, score float64
			if sRows.Scan(&name, &chg, &score) != nil {
				continue
			}
			sectors = append(sectors, fmt.Sprintf("%s(%+.2f%%)", strings.TrimSpace(name), chg))
		}
		if len(sectors) > 0 {
			lines = append(lines, "· 主线板块："+strings.Join(sectors, "、"))
		}
	} else if !isMissingTableErr(serr) && !isUnknownColumnErr(serr) {
		slog.Error("bark query mainline sectors failed", "market", market, "err", serr)
	}
	if len(lines) == 0 {
		return ""
	}
	return "【大盘与主线】\n" + strings.Join(lines, "\n")
}

func loadBarkHighRiskImpacts(ctx context.Context, db *sql.DB) []HighRiskEventAlertItem {
	rows, err := db.QueryContext(ctx, `
SELECT i.id, i.cluster_id, i.symbol, IFNULL(i.market,''), IFNULL(i.event_type,''),
       IFNULL(i.sentiment,0), IFNULL(i.surprise,0), IFNULL(i.summary,''),
       IFNULL(c.rep_title,''), IFNULL(c.rep_source,''), IFNULL(i.analysis_version,1)
FROM sentiment_entity_impact i
JOIN sentiment_event_cluster c ON c.cluster_id = i.cluster_id
WHERE i.high_risk = 1 AND COALESCE(i.revoked,0) = 0
  AND i.event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)
ORDER BY i.event_time DESC, ABS(i.surprise) DESC
LIMIT 20`)
	if err != nil {
		if !isMissingTableErr(err) && !isUnknownColumnErr(err) {
			slog.Error("bark query high-risk impacts failed", "err", err)
		}
		return nil
	}
	defer rows.Close()
	var out []HighRiskEventAlertItem
	for rows.Next() {
		var it HighRiskEventAlertItem
		if rows.Scan(&it.ImpactID, &it.ClusterID, &it.Symbol, &it.Market, &it.EventType, &it.Sentiment, &it.Surprise, &it.Summary, &it.RepTitle, &it.RepSource, &it.AnalysisVersion) == nil {
			out = append(out, it)
		}
	}
	return out
}

func loadBarkTriggeredFalsifications(ctx context.Context, db *sql.DB) []falsificationAlertItem {
	rows, err := db.QueryContext(ctx, `
SELECT id, market, symbol, DATE_FORMAT(check_date,'%Y-%m-%d'), trigger_metric, trigger_op, trigger_threshold, actual_value, reason
FROM market_stock_pick_falsification
WHERE triggered = 1 AND check_date >= DATE_SUB(CURDATE(), INTERVAL 3 DAY)
ORDER BY check_date DESC, id DESC
LIMIT 30`)
	if err != nil {
		if !isMissingTableErr(err) && !isUnknownColumnErr(err) {
			slog.Error("bark query falsification alerts failed", "err", err)
		}
		return nil
	}
	defer rows.Close()
	var out []falsificationAlertItem
	for rows.Next() {
		var it falsificationAlertItem
		if rows.Scan(&it.ID, &it.Market, &it.Symbol, &it.CheckDate, &it.Metric, &it.Operator, &it.Threshold, &it.Actual, &it.Reason) == nil {
			out = append(out, it)
		}
	}
	return out
}

type barkOpsAlertSnapshot struct {
	UnknownOrderCount int
	MaxUnknownOrderID int64
	UnknownSamples    []string
	DLQTotal          int64
	DLQBreakdown      []string
}

func (s barkOpsAlertSnapshot) HasAlert() bool {
	return s.UnknownOrderCount > 0 || s.DLQTotal > 0
}

func (s barkOpsAlertSnapshot) Subtitle() string {
	var parts []string
	if s.UnknownOrderCount > 0 {
		parts = append(parts, fmt.Sprintf("未知委托%d笔", s.UnknownOrderCount))
	}
	if s.DLQTotal > 0 {
		parts = append(parts, fmt.Sprintf("死信队列%d条", s.DLQTotal))
	}
	return strings.Join(parts, " · ")
}

func (s barkOpsAlertSnapshot) FormatBody() string {
	var lines []string
	if s.UnknownOrderCount > 0 {
		lines = append(lines, fmt.Sprintf("【异常委托】近1小时新增 %d 笔 status=unknown 委托", s.UnknownOrderCount))
		for _, sample := range s.UnknownSamples {
			lines = append(lines, "· "+sample)
		}
	}
	if s.DLQTotal > 0 {
		lines = append(lines, fmt.Sprintf("【死信队列】Redis 死信积压共 %d 条（%s）", s.DLQTotal, strings.Join(s.DLQBreakdown, " / ")))
	}
	return clipBarkRunes(strings.Join(lines, "\n"), barkMaxBodyRunes)
}

func collectBarkOpsAlerts(ctx context.Context, db *sql.DB, rdb *redis.Client) barkOpsAlertSnapshot {
	var snap barkOpsAlertSnapshot
	if db != nil {
		rows, err := db.QueryContext(ctx, `
SELECT id, symbol, market, side, IFNULL(message,'')
FROM trade_order_intent
WHERE status = 'unknown' AND update_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 1 HOUR)
ORDER BY id DESC LIMIT 10`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var id int64
				var sym, mkt, side, msg string
				if rows.Scan(&id, &sym, &mkt, &side, &msg) != nil {
					continue
				}
				snap.UnknownOrderCount++
				if id > snap.MaxUnknownOrderID {
					snap.MaxUnknownOrderID = id
				}
				if len(snap.UnknownSamples) < 3 {
					sample := fmt.Sprintf("#%d %s/%s %s", id, sym, mkt, side)
					if trimmed := clipBarkRunes(strings.TrimSpace(msg), 32); trimmed != "" {
						sample += " · " + trimmed
					}
					snap.UnknownSamples = append(snap.UnknownSamples, sample)
				}
			}
		} else if !isMissingTableErr(err) && !isUnknownColumnErr(err) {
			slog.Error("bark query unknown trade_order_intent failed", "err", err)
		}
	}
	if rdb != nil {
		for _, key := range barkDLQKeys {
			n, err := rdb.LLen(ctx, key).Result()
			if err != nil {
				slog.Error("bark query redis DLQ length failed", "key", key, "err", err)
				continue
			}
			if n > 0 {
				snap.DLQTotal += n
				short := strings.TrimPrefix(key, "sfp:job:dead:")
				snap.DLQBreakdown = append(snap.DLQBreakdown, fmt.Sprintf("%s:%d", short, n))
			}
		}
	}
	return snap
}
