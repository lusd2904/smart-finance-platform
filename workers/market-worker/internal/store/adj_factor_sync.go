package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
)

const (
	tencentCNAdjEndpoint = "https://web.ifzq.gtimg.cn/appstock/app/fqkline/get"
	tencentHKAdjEndpoint = "https://web.ifzq.gtimg.cn/appstock/app/hkfqkline/get"
	defaultAdjSyncMax    = 500
	defaultAdjSyncYears  = 5
)

var digitsOnlyRe = regexp.MustCompile(`^\d+$`)

func tencentCodeForAdj(symbol, market string) string {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	sym := strings.TrimSpace(symbol)
	if sym == "" || strings.HasPrefix(sym, "^") {
		return ""
	}
	if mkt == "HK" {
		code := strings.ToUpper(strings.TrimSuffix(strings.TrimSuffix(sym, ".HK"), ".hk"))
		if digitsOnlyRe.MatchString(code) {
			return "hk" + fmt.Sprintf("%05s", code)
		}
		return "hk" + code
	}
	if mkt == "CN" {
		code := strings.ToLower(sym)
		for _, suf := range []string{".sh", ".sz", ".bj"} {
			code = strings.TrimSuffix(code, suf)
		}
		if strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") || strings.HasPrefix(code, "92") {
			return "bj" + code
		}
		if strings.HasPrefix(code, "5") || strings.HasPrefix(code, "11") || strings.HasPrefix(code, "6") || strings.HasPrefix(code, "9") {
			return "sh" + code
		}
		if strings.HasPrefix(code, "12") || strings.HasPrefix(code, "15") || strings.HasPrefix(code, "16") {
			return "sz" + code
		}
		return "sz" + code
	}
	return ""
}

func isLikelySplitStep(step float64) bool {
	if step <= 0 || math.IsNaN(step) || math.IsInf(step, 0) {
		return false
	}
	// Normal cash dividend yield on a single ex-div day is typically < 10%;
	// reserve split_factor updates for >= 10% jump (bonus issue, stock split, reverse split).
	if step > 0.90 && step < 1.11 {
		return false
	}
	return cleanRatio(step) || step >= 1.15 || step <= 1.0/1.15
}

func buildSparseAdjRows(market, sym string, rawClose, qfqClose map[string]float64) []adjFactorRow {
	if len(rawClose) == 0 || len(qfqClose) == 0 {
		return nil
	}
	dates := make([]string, 0, len(rawClose))
	for d, rc := range rawClose {
		if rc > 0 && qfqClose[d] > 0 {
			dates = append(dates, d)
		}
	}
	if len(dates) == 0 {
		return nil
	}
	sort.Strings(dates)

	latestRaw := rawClose[dates[len(dates)-1]]
	latestQFQ := qfqClose[dates[len(dates)-1]]
	latestRatio := latestQFQ / latestRaw
	if latestRatio <= 0 || math.IsNaN(latestRatio) || math.IsInf(latestRatio, 0) {
		return nil
	}

	n := len(dates)
	totalFactors := make([]float64, n)
	for i, d := range dates {
		r := (qfqClose[d] / rawClose[d]) / latestRatio
		if r <= 0 || math.IsNaN(r) || math.IsInf(r, 0) {
			r = 1.0
		}
		totalFactors[i] = math.Round(r*1e6) / 1e6
	}

	splitFactors := make([]float64, n)
	splitFactors[n-1] = 1.0
	for i := n - 2; i >= 0; i-- {
		splitFactors[i] = splitFactors[i+1]
		if totalFactors[i] > 0 && totalFactors[i+1] > 0 {
			// step = ratio(later) / ratio(earlier); >1 on forward split/bonus (e.g. 2:1 -> old factor 0.5, step=2).
			step := totalFactors[i+1] / totalFactors[i]
			noise := math.Max(1e-4, 2*0.01/rawClose[dates[i+1]])
			if isLikelySplitStep(step) && math.Abs(step-1) > noise {
				splitFactors[i] = math.Round((splitFactors[i+1]/step)*1e6) / 1e6
			}
		}
	}

	out := make([]adjFactorRow, 0, 16)
	prevT, prevS := -1.0, -1.0
	for i, d := range dates {
		tf := totalFactors[i]
		sf := splitFactors[i]
		threshold := 1e-4
		if raw := rawClose[d]; raw > 0 {
			threshold = math.Max(threshold, 2*0.01/raw)
		}
		if i == 0 || i == n-1 || math.Abs(tf-prevT) > threshold || math.Abs(sf-prevS) > threshold {
			out = append(out, adjFactorRow{
				Market:         market,
				Symbol:         sym,
				TradeDate:      d,
				SplitFactor:    sf,
				TotalAdjFactor: tf,
			})
			prevT, prevS = tf, sf
		}
	}
	return out
}

func parseTencentClosesFromSeries(series []any) map[string]float64 {
	out := make(map[string]float64, len(series))
	for _, item := range series {
		parts, ok := item.([]any)
		if !ok || len(parts) < 3 {
			continue
		}
		d := strings.TrimSpace(fmt.Sprint(parts[0]))
		if len(d) < 10 {
			continue
		}
		d = d[:10]
		cl, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(parts[2])), 64)
		if err != nil || cl <= 0 || math.IsNaN(cl) || math.IsInf(cl, 0) {
			continue
		}
		out[d] = cl
	}
	return out
}

func parseTencentAdjPayload(body []byte, preferKey, fallbackKey string) map[string]float64 {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	data, _ := payload["data"].(map[string]any)
	for _, v := range data {
		block, _ := v.(map[string]any)
		if block == nil {
			continue
		}
		if arr, ok := block[preferKey].([]any); ok && len(arr) > 0 {
			return parseTencentClosesFromSeries(arr)
		}
		if fallbackKey != "" {
			if arr, ok := block[fallbackKey].([]any); ok && len(arr) > 0 {
				return parseTencentClosesFromSeries(arr)
			}
		}
	}
	return nil
}

func fetchURLWithClient(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; SFP-MarketWorker/1.0)")
	req.Header.Set("Accept", "*/*")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return body, nil
}

func fetchTencentAdjPair(ctx context.Context, client *http.Client, rewrite func(string) string, symbol, market string, years int) (map[string]float64, map[string]float64, error) {
	if client == nil {
		client = splitHTTP
	}
	code := tencentCodeForAdj(symbol, market)
	if code == "" {
		return nil, nil, fmt.Errorf("unsupported adj symbol %s/%s", market, symbol)
	}
	endpoint := tencentCNAdjEndpoint
	if strings.EqualFold(market, "HK") {
		endpoint = tencentHKAdjEndpoint
	}
	if rewrite != nil {
		endpoint = rewrite(endpoint)
	}
	if years <= 0 {
		years = defaultAdjSyncYears
	}
	bars := years * 260

	qRaw := url.Values{}
	qRaw.Set("param", fmt.Sprintf("%s,day,,,%d", code, bars))
	rawBody, err := fetchURLWithClient(ctx, client, endpoint+"?"+qRaw.Encode())
	if err != nil {
		return nil, nil, err
	}
	rawClose := parseTencentAdjPayload(rawBody, "day", "")

	qQFQ := url.Values{}
	qQFQ.Set("param", fmt.Sprintf("%s,day,,,%d,qfq", code, bars))
	qfqBody, err := fetchURLWithClient(ctx, client, endpoint+"?"+qQFQ.Encode())
	if err != nil {
		return nil, nil, err
	}
	qfqClose := parseTencentAdjPayload(qfqBody, "qfqday", "day")
	return rawClose, qfqClose, nil
}

func (s *Service) upsertAdjFactorRows(ctx context.Context, source string, adjRows []adjFactorRow) (int, error) {
	if s == nil || s.db == nil || len(adjRows) == 0 {
		return 0, nil
	}
	const chunk = 200
	written := 0
	for start := 0; start < len(adjRows); start += chunk {
		end := start + chunk
		if end > len(adjRows) {
			end = len(adjRows)
		}
		ph := make([]string, 0, end-start)
		args := make([]any, 0, (end-start)*6)
		for _, r := range adjRows[start:end] {
			ph = append(ph, "(?,?,?,?,?,?)")
			args = append(args, r.Market, r.Symbol, r.TradeDate, r.SplitFactor, r.TotalAdjFactor, source)
		}
		sqlStr := `INSERT INTO market_adj_factor (market, symbol, trade_date, split_factor, total_adj_factor, source) VALUES ` +
			strings.Join(ph, ",") +
			` ON DUPLICATE KEY UPDATE split_factor=VALUES(split_factor), total_adj_factor=VALUES(total_adj_factor), source=VALUES(source), update_time=NOW()`
		if _, err := s.db.ExecContext(ctx, sqlStr, args...); err != nil {
			return written, err
		}
		written += end - start
	}
	return written, nil
}

func (s *Service) listAdjTargetSymbols(ctx context.Context, market string, maxSymbols int) ([]string, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if maxSymbols <= 0 {
		maxSymbols = defaultAdjSyncMax
	}
	seen := map[string]bool{}
	out := make([]string, 0, maxSymbols)
	addSym := func(sym string) {
		sym = strings.TrimSpace(sym)
		if sym == "" || strings.HasPrefix(sym, "^") || seen[sym] {
			return
		}
		seen[sym] = true
		out = append(out, sym)
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT symbol
FROM market_price_history_daily
WHERE market=? AND trade_date >= DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 45 DAY), '%Y-%m-%d')
  AND symbol NOT LIKE '^%'
GROUP BY symbol
ORDER BY EXISTS(SELECT 1 FROM market_split_event e WHERE e.market=? AND e.symbol=market_price_history_daily.symbol AND e.status IN ('pending','applied')) DESC,
         SUM(IF(IFNULL(turnover,0)>0, turnover, IFNULL(close_price,0)*IFNULL(volume,0))) DESC
LIMIT ?`, market, market, maxSymbols)
	if err == nil {
		for rows.Next() {
			var sym string
			if rows.Scan(&sym) == nil {
				addSym(sym)
			}
		}
		_ = rows.Close()
	}

	if len(out) < maxSymbols {
		instRows, err := s.db.QueryContext(ctx, `
SELECT symbol FROM market_instrument WHERE market=? AND enabled='1' LIMIT ?`, market, maxSymbols-len(out))
		if err == nil {
			for instRows.Next() {
				var sym string
				if instRows.Scan(&sym) == nil {
					addSym(sym)
				}
			}
			_ = instRows.Close()
		}
	}
	return out, nil
}

// SyncMarketAdjFactors syncs forward-adjustment factors (splits & dividends)
// for non-destructive read-time QFQ on HK/CN without mutating raw OHLCV storage.
func (s *Service) SyncMarketAdjFactors(ctx context.Context, market string, symbols []string) (map[string]any, error) {
	return s.syncMarketAdjFactorsWithOpts(ctx, market, symbols, defaultAdjSyncMax, defaultAdjSyncYears, false, splitHTTP, nil)
}

func (s *Service) syncMarketAdjFactorsWithOpts(
	ctx context.Context,
	market string,
	symbols []string,
	maxSymbols, years int,
	dryRun bool,
	client *http.Client,
	rewrite func(string) string,
) (map[string]any, error) {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt != "HK" && mkt != "CN" {
		return map[string]any{"market": mkt, "skipped": true, "reason": "adj_factor_sync only applies to HK/CN"}, nil
	}
	started := time.Now()
	if len(symbols) == 0 {
		loaded, err := s.listAdjTargetSymbols(ctx, mkt, maxSymbols)
		if err != nil {
			return nil, err
		}
		symbols = loaded
	}
	if maxSymbols > 0 && len(symbols) > maxSymbols {
		symbols = symbols[:maxSymbols]
	}

	syncedSymbols, rowsWritten, errorsCount := 0, 0, 0
	var loopErr error
	for i, sym := range symbols {
		if err := ctx.Err(); err != nil {
			loopErr = err
			break
		}
		if i > 0 {
			if err := ctxutil.Sleep(ctx, 180*time.Millisecond); err != nil {
				loopErr = err
				break
			}
		}
		rawClose, qfqClose, err := fetchTencentAdjPair(ctx, client, rewrite, sym, mkt, years)
		if err != nil {
			errorsCount++
			slog.Warn("adj_factor fetch failed", "market", mkt, "symbol", sym, "err", err)
			continue
		}
		adjRows := buildSparseAdjRows(mkt, sym, rawClose, qfqClose)
		if len(adjRows) == 0 {
			continue
		}
		if dryRun {
			syncedSymbols++
			rowsWritten += len(adjRows)
			continue
		}
		if len(adjRows) > 0 {
			var prevSplit, prevTotal sql.NullFloat64
			err := s.db.QueryRowContext(ctx, `SELECT split_factor,total_adj_factor FROM market_adj_factor WHERE market=? AND symbol=? AND trade_date<? ORDER BY trade_date DESC LIMIT 1`, mkt, sym, adjRows[0].TradeDate).Scan(&prevSplit, &prevTotal)
			if err == nil && prevSplit.Valid && prevTotal.Valid && adjRows[0].SplitFactor > 0 && adjRows[0].TotalAdjFactor > 0 {
				splitScale, totalScale := prevSplit.Float64/adjRows[0].SplitFactor, prevTotal.Float64/adjRows[0].TotalAdjFactor
				for i := range adjRows {
					adjRows[i].SplitFactor *= splitScale
					adjRows[i].TotalAdjFactor *= totalScale
				}
			}
		}
		n, err := s.upsertAdjFactorRows(ctx, "tencent_qfq", adjRows)
		if err != nil {
			errorsCount++
			slog.Warn("adj_factor upsert failed", "market", mkt, "symbol", sym, "err", err)
			continue
		}
		syncedSymbols++
		rowsWritten += n
	}
	return map[string]any{
		"market":        mkt,
		"dryRun":        dryRun,
		"candidates":    len(symbols),
		"syncedSymbols": syncedSymbols,
		"adjFactorRows": rowsWritten,
		"errors":        errorsCount,
		"elapsedSec":    int(time.Since(started).Seconds()),
	}, loopErr
}

func (s *Service) runSplitAdjustForMarket(ctx context.Context, market string, payload map[string]any) (map[string]any, error) {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	dry := false
	if v, ok := payload["dryRun"].(bool); ok {
		dry = v
	}
	maxSyms := defaultAdjSyncMax
	if v, ok := payload["maxSymbols"].(float64); ok && v > 0 {
		maxSyms = int(v)
	}
	years := defaultAdjSyncYears
	if v, ok := payload["years"].(float64); ok && v > 0 {
		years = int(v)
	}
	if mkt == "HK" || mkt == "CN" {
		return s.syncMarketAdjFactorsWithOpts(ctx, mkt, listFromAny(payload["symbols"]), maxSyms, years, dry, splitHTTP, nil)
	}
	if mkt == "ALL" {
		usRes, err := s.splitAdjustUS(ctx, payload)
		if err != nil {
			return nil, err
		}
		hkRes, hkErr := s.syncMarketAdjFactorsWithOpts(ctx, "HK", listFromAny(payload["symbols"]), maxSyms, years, dry, splitHTTP, nil)
		cnRes, cnErr := s.syncMarketAdjFactorsWithOpts(ctx, "CN", listFromAny(payload["symbols"]), maxSyms, years, dry, splitHTTP, nil)
		out := map[string]any{"market": "ALL", "dryRun": dry, "us": usRes}
		if hkErr != nil {
			out["hkError"] = hkErr.Error()
		} else {
			out["hk"] = hkRes
		}
		if cnErr != nil {
			out["cnError"] = cnErr.Error()
		} else {
			out["cn"] = cnRes
		}
		return out, nil
	}
	return s.splitAdjustUS(ctx, payload)
}

var _ = sql.ErrNoRows
