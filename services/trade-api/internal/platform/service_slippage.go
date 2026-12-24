package platform

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/timeutil"
)

// ExecutionSlippageRow describes one executed order's price vs intent & daily VWAP proxy.
type ExecutionSlippageRow struct {
	DecisionID    int     `json:"decisionId"`
	Symbol        string  `json:"symbol"`
	Market        string  `json:"market"`
	Side          string  `json:"side"`
	Quantity      int     `json:"quantity"`
	OrderPrice    float64 `json:"orderPrice"`
	IntentPrice   float64 `json:"intentPrice,omitempty"`
	RefAvgPrice   float64 `json:"refAvgPrice,omitempty"`
	RefClosePrice float64 `json:"refClosePrice,omitempty"`
	SlippageBps   float64 `json:"slippageBps"`
	Status        string  `json:"status"`
	OrderID       string  `json:"orderId,omitempty"`
	TradeDate     string  `json:"tradeDate"`
	CreateTime    string  `json:"createTime"`
}

// MarketSlippageSummary aggregates implementation shortfall by market.
type MarketSlippageSummary struct {
	Market    string  `json:"market"`
	Count     int     `json:"count"`
	AvgBps    float64 `json:"avgBps"`
	MedianBps float64 `json:"medianBps"`
	P95Bps    float64 `json:"p95Bps"`
}

// SymbolSlippageSummary aggregates implementation shortfall by symbol.
type SymbolSlippageSummary struct {
	Symbol string  `json:"symbol"`
	Market string  `json:"market"`
	Count  int     `json:"count"`
	AvgBps float64 `json:"avgBps"`
	MaxBps float64 `json:"maxBps"`
}

// ExecutionSlippageReportView is the HTTP response for GET /trade/execution/slippage.
type ExecutionSlippageReportView struct {
	OK         bool                    `json:"ok"`
	Days       int                     `json:"days"`
	TotalCount int                     `json:"totalCount"`
	AvgBps     float64                 `json:"avgBps"`
	MedianBps  float64                 `json:"medianBps"`
	P95Bps     float64                 `json:"p95Bps"`
	ByMarket   []MarketSlippageSummary `json:"byMarket"`
	BySymbol   []SymbolSlippageSummary `json:"bySymbol"`
	Items      []ExecutionSlippageRow  `json:"items"`
	Message    string                  `json:"message"`
}

func extractCIDFromError(errText string) string {
	idx := strings.Index(errText, "cid=")
	if idx < 0 {
		return ""
	}
	sub := errText[idx+4:]
	for i, ch := range sub {
		if ch == ')' || ch == ' ' || ch == ',' || ch == ';' {
			return strings.TrimSpace(sub[:i])
		}
	}
	return strings.TrimSpace(sub)
}

func slippageSummaryStats(bps []float64) (avg, med, p95 float64) {
	n := len(bps)
	if n == 0 {
		return 0, 0, 0
	}
	sorted := append([]float64(nil), bps...)
	sort.Float64s(sorted)
	sum := 0.0
	for _, v := range sorted {
		sum += v
	}
	avg = math.Round((sum/float64(n))*100) / 100
	if n%2 == 1 {
		med = sorted[n/2]
	} else {
		med = (sorted[n/2-1] + sorted[n/2]) / 2.0
	}
	med = math.Round(med*100) / 100
	pIdx := int(math.Ceil(0.95*float64(n))) - 1
	if pIdx < 0 {
		pIdx = 0
	}
	if pIdx >= n {
		pIdx = n - 1
	}
	p95 = math.Round(sorted[pIdx]*100) / 100
	return avg, med, p95
}

// ExecutionSlippageReport computes execution slippage attribution over the past N days for userID.
func (s *Service) ExecutionSlippageReport(ctx context.Context, userID, days int) (*ExecutionSlippageReportView, error) {
	if days <= 0 {
		days = 30
	} else if days > 180 {
		days = 180
	}
	rep := &ExecutionSlippageReportView{
		OK:       true,
		Days:     days,
		ByMarket: []MarketSlippageSummary{},
		BySymbol: []SymbolSlippageSummary{},
		Items:    []ExecutionSlippageRow{},
		Message:  fmt.Sprintf("近 %d 天暂无已提交实盘/模拟成交记录", days),
	}
	if userID <= 0 || s == nil || s.Repo == nil || s.Repo.DB == nil {
		return rep, nil
	}

	rows, err := s.Repo.DB.QueryContext(ctx, `
SELECT decision_id, symbol, IFNULL(market,'US'), side, IFNULL(quantity,0), IFNULL(price,0),
       status, IFNULL(order_id,''), IFNULL(error,''), create_time
FROM plat_auto_trade_decision
WHERE user_id = ?
  AND status IN ('submitted','filled')
  AND create_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL ? DAY)
ORDER BY decision_id DESC
LIMIT 300`, userID, days)
	if err != nil {
		return nil, err
	}
	type rawDec struct {
		id     int
		sym    string
		mkt    string
		side   string
		qty    int
		px     float64
		status string
		oid    string
		cid    string
		dt     string
		ct     string
	}
	var decs []rawDec
	symKeySet := map[string][2]string{}
	for rows.Next() {
		var r rawDec
		var errTxt string
		var ct sql.NullTime
		if scanErr := rows.Scan(&r.id, &r.sym, &r.mkt, &r.side, &r.qty, &r.px, &r.status, &r.oid, &errTxt, &ct); scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		r.mkt = strings.ToUpper(strings.TrimSpace(r.mkt))
		if r.mkt == "" {
			r.mkt = "US"
		}
		r.cid = extractCIDFromError(errTxt)
		if ct.Valid {
			r.dt = ct.Time.UTC().Format("2006-01-02")
			r.ct = timeutil.FormatBeijing(ct.Time)
		}
		decs = append(decs, r)
		symKeySet[r.mkt+":"+r.sym] = [2]string{r.mkt, r.sym}
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		return nil, rErr
	}
	_ = rows.Close()

	if len(decs) == 0 {
		return rep, nil
	}

	// 查询 trade_order_intent 关联原始委托意图价（按 broker_order_id 或 client_order_id 精确属于当前 userID）
	intentByOID := map[string]float64{}
	intentByCID := map[string]float64{}
	if iRows, ierr := s.Repo.DB.QueryContext(ctx, `
SELECT IFNULL(broker_order_id,''), IFNULL(client_order_id,''), IFNULL(price,0)
FROM trade_order_intent
WHERE user_id = ? AND create_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL ? DAY)
ORDER BY id DESC LIMIT 500`, userID, days); ierr == nil {
		for iRows.Next() {
			var oid, cid string
			var ipx float64
			if iRows.Scan(&oid, &cid, &ipx) == nil && ipx > 0 {
				if oid != "" {
					intentByOID[oid] = ipx
				}
				if cid != "" {
					intentByCID[cid] = ipx
				}
			}
		}
		_ = iRows.Close()
	}

	// 按标的查询日 K 计算当日均价基准 (O+H+L+C)/4
	barBySymDate := map[string]map[string][2]float64{} // key -> date -> [avgPx, closePx]
	if s.Influx != nil {
		lim := days + 15
		if lim > 250 {
			lim = 250
		}
		stop := time.Now().UTC().Format("2006-01-02")
		start := time.Now().UTC().AddDate(0, 0, -(days + 30)).Format("2006-01-02")
		for key, pair := range symKeySet {
			kb, kerr := s.Influx.QueryKlines(ctx, pair[0], pair[1], start, stop, &lim)
			if kerr != nil || len(kb) == 0 {
				continue
			}
			dm := make(map[string][2]float64, len(kb))
			for _, bar := range toBacktestKlines(kb) {
				avg := (bar.Open + bar.High + bar.Low + bar.Close) / 4.0
				dm[bar.Date] = [2]float64{avg, bar.Close}
			}
			barBySymDate[key] = dm
		}
	}

	allBps := make([]float64, 0, len(decs))
	mktBps := map[string][]float64{}
	symBps := map[string][]float64{}
	symMkt := map[string]string{}
	items := make([]ExecutionSlippageRow, 0, len(decs))

	for _, d := range decs {
		intentPx := intentByOID[d.oid]
		if intentPx <= 0 && d.cid != "" {
			intentPx = intentByCID[d.cid]
		}
		var refAvg, refClose float64
		if dm, ok := barBySymDate[d.mkt+":"+d.sym]; ok {
			if pair, ok2 := dm[d.dt]; ok2 {
				refAvg = math.Round(pair[0]*10000) / 10000
				refClose = math.Round(pair[1]*10000) / 10000
			}
		}

		refPx := refAvg
		if refPx <= 0 {
			refPx = intentPx
		}
		slipBps := 0.0
		if d.px > 0 && refPx > 0 {
			if strings.EqualFold(d.side, "SELL") {
				slipBps = (refPx - d.px) / refPx * 10000.0
			} else {
				slipBps = (d.px - refPx) / refPx * 10000.0
			}
			slipBps = math.Round(slipBps*100) / 100
		}

		allBps = append(allBps, slipBps)
		mktBps[d.mkt] = append(mktBps[d.mkt], slipBps)
		symKey := d.mkt + ":" + d.sym
		symBps[symKey] = append(symBps[symKey], slipBps)
		symMkt[symKey] = d.mkt

		items = append(items, ExecutionSlippageRow{
			DecisionID:    d.id,
			Symbol:        d.sym,
			Market:        d.mkt,
			Side:          strings.ToUpper(d.side),
			Quantity:      d.qty,
			OrderPrice:    d.px,
			IntentPrice:   intentPx,
			RefAvgPrice:   refAvg,
			RefClosePrice: refClose,
			SlippageBps:   slipBps,
			Status:        d.status,
			OrderID:       d.oid,
			TradeDate:     d.dt,
			CreateTime:    d.ct,
		})
	}

	avg, med, p95 := slippageSummaryStats(allBps)
	byMkt := make([]MarketSlippageSummary, 0, len(mktBps))
	for mkt, vals := range mktBps {
		a, m, p := slippageSummaryStats(vals)
		byMkt = append(byMkt, MarketSlippageSummary{Market: mkt, Count: len(vals), AvgBps: a, MedianBps: m, P95Bps: p})
	}
	sort.Slice(byMkt, func(i, j int) bool { return byMkt[i].Market < byMkt[j].Market })

	bySym := make([]SymbolSlippageSummary, 0, len(symBps))
	for k, vals := range symBps {
		a, _, _ := slippageSummaryStats(vals)
		mx := vals[0]
		for _, v := range vals {
			if math.Abs(v) > math.Abs(mx) {
				mx = v
			}
		}
		parts := strings.SplitN(k, ":", 2)
		bySym = append(bySym, SymbolSlippageSummary{
			Symbol: parts[1], Market: symMkt[k], Count: len(vals), AvgBps: a, MaxBps: mx,
		})
	}
	sort.Slice(bySym, func(i, j int) bool {
		if bySym[i].Count != bySym[j].Count {
			return bySym[i].Count > bySym[j].Count
		}
		return bySym[i].Symbol < bySym[j].Symbol
	})

	rep.TotalCount = len(items)
	rep.AvgBps = avg
	rep.MedianBps = med
	rep.P95Bps = p95
	rep.ByMarket = byMkt
	rep.BySymbol = bySym
	rep.Items = items
	rep.Message = fmt.Sprintf("统计近 %d 天 %d 笔订单：平均滑点 %.2f bps，中位 %.2f bps，P95 %.2f bps",
		days, rep.TotalCount, rep.AvgBps, rep.MedianBps, rep.P95Bps)
	return rep, nil
}
