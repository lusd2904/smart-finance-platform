package heatsnap

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
)

const (
	industryRefreshTimeout = 90 * time.Second
	industryReqTimeout     = 10 * time.Second
	industryMaxErrStreak   = 5
)

type industryInfo struct {
	Industry string
	Sub      string // 子行业：CN 申万二级 / HK 恒生行业(=Industry) / US GICS 子行业
	NameCN   string
}

// loadIndustry returns symbol -> industry for a market, refreshing the
// mapping table from public Sina nodes (CN 申万一级 / HK 恒生行业) at most weekly.
// US uses the research sector table. Failures are non-fatal.
func loadIndustry(ctx context.Context, db *sql.DB, market string) map[string]industryInfo {
	var last sql.NullTime
	var n, nsub int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(sub_industry), MAX(update_time) FROM market_symbol_industry WHERE market=?`, market).Scan(&n, &nsub, &last)
	stale := n == 0 || nsub == 0 || !last.Valid || time.Since(last.Time) > 7*24*time.Hour
	if market == "US" && (stale || time.Since(last.Time) > 24*time.Hour) {
		_, _ = db.ExecContext(ctx, `INSERT INTO market_symbol_industry (market, symbol, industry, sub_industry, name_cn, source, update_time)
SELECT 'US', symbol, MAX(sector), MAX(sub_industry), MAX(name_cn), 'research', NOW() FROM v_research_latest
WHERE symbol IS NOT NULL AND sector IS NOT NULL AND sector<>'' GROUP BY symbol
ON DUPLICATE KEY UPDATE industry=VALUES(industry), sub_industry=VALUES(sub_industry), name_cn=VALUES(name_cn), source=VALUES(source), update_time=NOW()`)
	} else if stale && (market == "CN" || market == "HK") {
		indCtx, indCancel := context.WithTimeout(ctx, industryRefreshTimeout)
		rows := fetchSinaIndustry(indCtx, market)
		indCancel()
		if len(rows) > 200 && ctx.Err() == nil {
			saveIndustry(ctx, db, market, rows)
		} else if indCtx.Err() != nil && ctx.Err() == nil {
			log.Printf("heatsnap %s: sina industry refresh timed out after %s (got %d rows), keeping existing mapping", market, industryRefreshTimeout, len(rows))
		}
	}
	out := map[string]industryInfo{}
	rs, err := db.QueryContext(ctx, `SELECT symbol, industry, IFNULL(sub_industry,''), IFNULL(name_cn,'') FROM market_symbol_industry WHERE market=?`, market)
	if err != nil {
		return out
	}
	defer rs.Close()
	for rs.Next() {
		var sym, ind, sub, nm string
		if rs.Scan(&sym, &ind, &sub, &nm) == nil {
			if market == "US" {
				ind = usSectorCN(ind)
				sub = usSubCN(sub)
			}
			out[sym] = industryInfo{Industry: ind, Sub: sub, NameCN: nm}
		}
	}
	return out
}

func saveIndustry(ctx context.Context, db *sql.DB, market string, rows map[string]industryInfo) {
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	for i := 0; i < len(keys); i += 400 {
		if ctx.Err() != nil {
			return
		}
		j := i + 400
		if j > len(keys) {
			j = len(keys)
		}
		var sb strings.Builder
		args := []any{}
		sb.WriteString(`INSERT INTO market_symbol_industry (market, symbol, industry, sub_industry, name_cn, source, update_time) VALUES `)
		for k, sym := range keys[i:j] {
			if k > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("(?,?,?,?,?,'sina',NOW())")
			args = append(args, market, sym, rows[sym].Industry, nullStr(rows[sym].Sub), nullStr(rows[sym].NameCN))
		}
		sb.WriteString(` ON DUPLICATE KEY UPDATE industry=VALUES(industry), sub_industry=VALUES(sub_industry), name_cn=VALUES(name_cn), source=VALUES(source), update_time=NOW()`)
		_, _ = db.ExecContext(ctx, sb.String(), args...)
	}
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func sinaGet(ctx context.Context, raw string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, industryReqTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Referer", "https://finance.sina.com.cn")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("sina status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

type sinaNode struct{ Name, Code string }

func sinaNodes(ctx context.Context, prefix string) []sinaNode {
	b, err := sinaGet(ctx, "https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/Market_Center.getHQNodes")
	if err != nil {
		return nil
	}
	if i := strings.Index(string(b), "["); i > 0 {
		b = b[i:]
	}
	var tree any
	if json.Unmarshal(b, &tree) != nil {
		return nil
	}
	out := []sinaNode{}
	seen := map[string]bool{}
	var walk func(any)
	walk = func(n any) {
		arr, ok := n.([]any)
		if !ok {
			return
		}
		if len(arr) >= 3 {
			name, ok1 := arr[0].(string)
			code, ok2 := arr[2].(string)
			if ok1 && ok2 && strings.HasPrefix(code, prefix) && !seen[code] {
				seen[code] = true
				out = append(out, sinaNode{Name: name, Code: code})
			}
		}
		for _, x := range arr {
			walk(x)
		}
	}
	walk(tree)
	return out
}

// fetchSinaIndustry maps symbols to industries from Sina's node tree:
// CN 申万一级 (sw1_) plus 申万二级 (sw2_) as sub-industry; HK 恒生行业
// (hk_hshy) whose sector is derived from the node code (hkSectorOf).
func fetchSinaIndustry(ctx context.Context, market string) map[string]industryInfo {
	out := map[string]industryInfo{}
	errStreak := 0
	if market == "HK" {
		for _, node := range sinaNodes(ctx, "hk_hshy") {
			if ctx.Err() != nil || errStreak >= industryMaxErrStreak {
				break
			}
			rows, hadErr := sinaNodeRows(ctx, "Market_Center.getHKStockData", node.Code, 60)
			if hadErr && len(rows) == 0 {
				errStreak++
				continue
			}
			errStreak = 0
			for _, r := range rows {
				sym := hkSymbol(fmt.Sprint(r["symbol"]))
				if sym == "" || sym == "<nil>" {
					continue
				}
				name, _ := r["name"].(string)
				out[sym] = industryInfo{Industry: node.Name, Sub: node.Name, NameCN: name}
			}
		}
		return out
	}
	for _, node := range sinaNodes(ctx, "sw1_") {
		if ctx.Err() != nil || errStreak >= industryMaxErrStreak {
			break
		}
		rows, hadErr := sinaNodeRows(ctx, "Market_Center.getHQNodeData", node.Code, 80)
		if hadErr && len(rows) == 0 {
			errStreak++
			continue
		}
		errStreak = 0
		for _, r := range rows {
			sym := fmt.Sprint(r["code"])
			if sym == "" || sym == "<nil>" {
				continue
			}
			name, _ := r["name"].(string)
			out[sym] = industryInfo{Industry: node.Name, NameCN: name}
		}
	}
	for _, node := range sinaNodes(ctx, "sw2_") {
		if ctx.Err() != nil || errStreak >= industryMaxErrStreak {
			break
		}
		sub := strings.TrimSuffix(strings.TrimSpace(node.Name), "Ⅱ")
		rows, hadErr := sinaNodeRows(ctx, "Market_Center.getHQNodeData", node.Code, 80)
		if hadErr && len(rows) == 0 {
			errStreak++
			continue
		}
		errStreak = 0
		for _, r := range rows {
			sym := fmt.Sprint(r["code"])
			if inf, ok := out[sym]; ok {
				inf.Sub = sub
				out[sym] = inf
			}
		}
	}
	return out
}

// sinaNodeRows pages through one node; Sina caps HK pages at 60 rows, so
// paging stops on a short/empty page or when a page repeats.
func sinaNodeRows(ctx context.Context, api, node string, num int) ([]map[string]any, bool) {
	all := []map[string]any{}
	first := ""
	hadErr := false
	for page := 1; page <= 60; page++ {
		if ctx.Err() != nil {
			break
		}
		qs := url.Values{"page": {strconv.Itoa(page)}, "num": {strconv.Itoa(num)}, "sort": {"symbol"}, "asc": {"1"}, "node": {node}}
		b, err := sinaGet(ctx, "https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/"+api+"?"+qs.Encode())
		if err != nil {
			hadErr = true
			break
		}
		var rows []map[string]any
		if json.Unmarshal(b, &rows) != nil || len(rows) == 0 {
			break
		}
		f := fmt.Sprint(rows[0]["symbol"])
		if f == first {
			break
		}
		first = f
		all = append(all, rows...)
		if len(rows) < num {
			break
		}
		if ctxutil.Sleep(ctx, 150*time.Millisecond) != nil {
			break
		}
	}
	return all, hadErr
}

// hkSymbol maps vendor "00700" to the instrument form "0700.HK".
func hkSymbol(code string) string {
	code = strings.TrimLeft(strings.TrimSpace(code), "0")
	if code == "" {
		return ""
	}
	for len(code) < 4 {
		code = "0" + code
	}
	return code + ".HK"
}
