package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

var (
	secDataBaseURL = "https://data.sec.gov"
	secXBRLGetFn   = rrSecGet
)

// XBRLFinancialPeriod maps one structured quarterly or annual financial report period
// to the research_company_financials table.
type XBRLFinancialPeriod struct {
	Symbol            string
	Market            string
	PeriodEnd         string // YYYY-MM-DD
	PeriodType        string // quarterly | annual
	FiledDate         string // 最晚实际申报日期 YYYY-MM-DD
	FiscalYear        int
	FiscalPeriod      string // Q1 | Q2 | Q3 | FY | H1
	Revenue           *float64
	RevenueYoY        *float64
	NetIncome         *float64
	NetIncomeYoY      *float64
	OperatingIncome   *float64
	GrossMargin       *float64
	OperatingMargin   *float64
	OperatingCashFlow *float64
	FreeCashFlow      *float64
	TotalAssets       *float64
	TotalLiabilities  *float64
	TotalEquity       *float64
	EPSActual         *float64
	EPSEstimate       *float64
	EPSSurprisePct    *float64
	Source            string
	FilingURL         string
	RawJSON           string
}

type xbrlFactPoint struct {
	End   string  `json:"end"`
	Start string  `json:"start"`
	Val   float64 `json:"val"`
	Form  string  `json:"form"`
	FY    int     `json:"fy"`
	FP    string  `json:"fp"`
	Filed string  `json:"filed"`
}

type companyFactsPayload struct {
	EntityName string `json:"entityName"`
	Facts      struct {
		USGAAP map[string]xbrlFactEntry `json:"us-gaap"`
		IFRS   map[string]xbrlFactEntry `json:"ifrs-full"`
	} `json:"facts"`
}
type xbrlFactEntry struct {
	Units map[string][]xbrlFactPoint `json:"units"`
}

func extractGAAPSeries(facts map[string]xbrlFactEntry, tags []string, unitPref []string) map[string]xbrlFactPoint {
	out := map[string]xbrlFactPoint{}
	for _, tag := range tags {
		entry, ok := facts[tag]
		if !ok {
			continue
		}
		var pts []xbrlFactPoint
		for _, u := range unitPref {
			if p, has := entry.Units[u]; has && len(p) > 0 {
				pts = p
				break
			}
		}
		if len(pts) == 0 {
			continue
		}
		for _, p := range pts {
			if len(p.End) < 10 {
				continue
			}
			formU := strings.ToUpper(strings.TrimSpace(p.Form))
			if formU != "10-Q" && formU != "10-K" && formU != "20-F" && formU != "6-K" {
				continue
			}
			pEnd := p.End[:10]
			pType := "quarterly"
			if formU == "10-K" || formU == "20-F" || strings.EqualFold(p.FP, "FY") {
				pType = "annual"
			}
			// Prefer standalone quarter (~<= 120d) over YTD 6m/9m durations for flow tags when Start is present
			if len(p.Start) >= 10 {
				if st, e1 := time.Parse("2006-01-02", p.Start[:10]); e1 == nil {
					if en, e2 := time.Parse("2006-01-02", pEnd); e2 == nil {
						dur := en.Sub(st).Hours() / 24
						if formU == "10-K" && (dur < 330 || dur > 400) {
							continue
						}
						if pType == "quarterly" && dur > 125 {
							continue
						}
					}
				}
			}
			key := pEnd + "|" + pType
			prev, exists := out[key]
			if !exists || p.Filed > prev.Filed {
				out[key] = p
			}
		}
	}
	return out
}

func xbrlP4FlowSeries(facts map[string]xbrlFactEntry, tags, units []string) map[string]xbrlFactPoint {
	type factPair struct {
		q, ytd       xbrlFactPoint
		hasQ, hasYTD bool
	}
	byEnd := map[string]factPair{}
	for _, tag := range tags {
		entry, ok := facts[tag]
		if !ok {
			continue
		}
		for _, unit := range units {
			for _, p := range entry.Units[unit] {
				if len(p.End) < 10 {
					continue
				}
				form := strings.ToUpper(strings.TrimSpace(p.Form))
				if form != "10-Q" && form != "10-K" && form != "20-F" && form != "6-K" {
					continue
				}
				end, e2 := time.Parse("2006-01-02", p.End[:10])
				if e2 != nil {
					continue
				}
				pair := byEnd[p.End[:10]]
				if len(p.Start) < 10 {
					// Some companyfacts points omit start; for 10-Q/6-K data the report
					// end still identifies a direct quarter point.
					if form == "10-Q" || form == "6-K" {
						if !pair.hasQ || p.Filed > pair.q.Filed {
							pair.q, pair.hasQ = p, true
						}
					}
					byEnd[p.End[:10]] = pair
					continue
				}
				start, e1 := time.Parse("2006-01-02", p.Start[:10])
				if e1 != nil {
					continue
				}
				dur := int(end.Sub(start).Hours() / 24)
				if dur >= 70 && dur <= 125 {
					if !pair.hasQ || p.Filed > pair.q.Filed {
						pair.q = p
						pair.hasQ = true
					}
				} else if dur >= 150 && dur <= 400 {
					if !pair.hasYTD || p.Filed > pair.ytd.Filed {
						pair.ytd = p
						pair.hasYTD = true
					}
				}
				byEnd[p.End[:10]] = pair
			}
		}
	}
	ends := make([]string, 0, len(byEnd))
	for end := range byEnd {
		ends = append(ends, end)
	}
	sort.Strings(ends)
	out := map[string]xbrlFactPoint{}
	prevYTD := map[int]float64{}
	q1 := map[int]float64{}
	for _, end := range ends {
		pair := byEnd[end]
		dt, e := time.Parse("2006-01-02", end)
		if e != nil {
			continue
		}
		year, month := dt.Year(), dt.Month()
		if pair.hasQ {
			out[end+"|quarterly"] = pair.q
			if month <= 3 {
				q1[year] = pair.q.Val
			}
		}
		if pair.hasYTD && !pair.hasQ {
			p := pair.ytd
			if month == 6 {
				if prior, ok := q1[year]; ok {
					p.Val -= prior
				}
			} else if month == 9 {
				if prior, ok := prevYTD[year]; ok {
					p.Val -= prior
				}
			}
			if month == 6 || month == 9 {
				prevYTD[year] = pair.ytd.Val
			}
			out[end+"|quarterly"] = p
		}
	}
	return out
}

func optF64(v float64) *float64 {
	c := math.Round(v*10000) / 10000
	return &c
}

func xbrlP4Liabilities(assets, equity *float64) *float64 {
	if assets == nil || equity == nil {
		return nil
	}
	return optF64(*assets - *equity)
}
func xbrlP4FScore(ni, ocf *float64) int {
	score := 0
	if ni != nil && *ni > 0 {
		score++
	}
	if ocf != nil && *ocf > 0 {
		score++
	}
	if ni != nil && ocf != nil && *ocf > *ni {
		score++
	}
	return score
}

func xbrlP4FullFScore(cur, prev XBRLFinancialPeriod, curQ, prevQ map[string]interface{}) int {
	score := xbrlP4FScore(cur.NetIncome, cur.OperatingCashFlow)
	if cur.NetIncome != nil && prev.NetIncome != nil && cur.TotalAssets != nil && prev.TotalAssets != nil && *cur.TotalAssets > 0 && *prev.TotalAssets > 0 && *cur.NetIncome / *cur.TotalAssets > *prev.NetIncome / *prev.TotalAssets {
		score++
	}
	if cur.TotalLiabilities != nil && prev.TotalLiabilities != nil && cur.TotalAssets != nil && prev.TotalAssets != nil && *cur.TotalAssets > 0 && *prev.TotalAssets > 0 && *cur.TotalLiabilities / *cur.TotalAssets < *prev.TotalLiabilities / *prev.TotalAssets {
		score++
	}
	if ca, ok := curQ["assetsCurrent"].(float64); ok {
		if cl, ok := curQ["liabilitiesCurrent"].(float64); ok && cl > 0 {
			if pa, ok := prevQ["assetsCurrent"].(float64); ok {
				if pl, ok := prevQ["liabilitiesCurrent"].(float64); ok && pl > 0 && ca/cl > pa/pl {
					score++
				}
			}
		}
	}
	if cs, ok := curQ["commonStockSharesOutstanding"].(float64); ok {
		if ps, ok := prevQ["commonStockSharesOutstanding"].(float64); ok && cs <= ps {
			score++
		}
	}
	if cur.GrossMargin != nil && prev.GrossMargin != nil && *cur.GrossMargin > *prev.GrossMargin {
		score++
	}
	if cur.Revenue != nil && prev.Revenue != nil && cur.TotalAssets != nil && prev.TotalAssets != nil && *cur.TotalAssets > 0 && *prev.TotalAssets > 0 && *cur.Revenue / *cur.TotalAssets > *prev.Revenue / *prev.TotalAssets {
		score++
	}
	if score > 9 {
		return 9
	}
	return score
}

func computeYoYIfMatch(cur, prior *float64) *float64 {
	if cur == nil || prior == nil || math.Abs(*prior) < 1e-6 {
		return nil
	}
	yoy := ((*cur - *prior) / math.Abs(*prior)) * 100.0
	return optF64(yoy)
}

func parseCompanyFactsPeriods(sym, filingURL string, raw []byte) ([]XBRLFinancialPeriod, error) {
	var payload companyFactsPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse SEC XBRL companyfacts: %w", err)
	}
	if len(payload.Facts.USGAAP) == 0 && len(payload.Facts.IFRS) == 0 {
		return nil, nil
	}

	g := map[string]xbrlFactEntry{}
	for k, v := range payload.Facts.USGAAP {
		g[k] = v
	}
	for k, v := range payload.Facts.IFRS {
		if _, ok := g[k]; !ok {
			g[k] = v
		}
	}
	units := []string{"USD", "EUR", "GBP", "JPY", "CNY", "HKD"}
	series := func(tags ...string) map[string]xbrlFactPoint { return extractGAAPSeries(g, tags, units) }
	revMap := series("RevenueFromContractWithCustomerExcludingAssessedTax", "Revenues", "SalesRevenueNet", "RevenueFromContractWithCustomerIncludingAssessedTax", "Revenue")
	niMap := series("NetIncomeLoss", "ProfitLoss", "ProfitLossAttributableToOwnersOfParent")
	opMap := series("OperatingIncomeLoss", "ProfitLossFromOperatingActivities")
	gpMap := series("GrossProfit", "GrossProfitLoss")
	ocfMap := xbrlP4FlowSeries(g, []string{"NetCashProvidedByUsedInOperatingActivities", "CashFlowsFromUsedInOperatingActivities"}, units)
	capexMap := xbrlP4FlowSeries(g, []string{"PaymentsToAcquirePropertyPlantAndEquipment", "PurchaseOfPropertyPlantAndEquipmentClassifiedAsInvestingActivities"}, units)
	assetsMap := series("Assets")
	assetsCurrentMap := series("AssetsCurrent")
	liabilitiesCurrentMap := series("LiabilitiesCurrent")
	longTermDebtMap := series("LongTermDebtCurrent", "LongTermDebtNoncurrent", "LongTermDebt")
	sharesMap := extractGAAPSeries(g, []string{"CommonStockSharesOutstanding"}, []string{"shares"})
	liabMap := series("Liabilities")
	eqMap := series("StockholdersEquity", "StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest", "Equity")
	epsMap := extractGAAPSeries(g, []string{"EarningsPerShareDiluted", "EarningsPerShareBasic", "EarningsPerShareBasicAndDiluted"}, []string{"USD/shares", "EUR/shares", "GBP/shares", "CNY/shares", "HKD/shares"})

	keySet := map[string]struct{}{}
	for _, m := range []map[string]xbrlFactPoint{revMap, niMap, epsMap, assetsMap} {
		for k := range m {
			keySet[k] = struct{}{}
		}
	}

	var periods []XBRLFinancialPeriod
	qualityByKey := map[string]map[string]interface{}{}
	for key := range keySet {
		parts := strings.SplitN(key, "|", 2)
		if len(parts) != 2 {
			continue
		}
		pEnd, pType := parts[0], parts[1]
		p := XBRLFinancialPeriod{
			Symbol:     strings.ToUpper(strings.TrimSpace(sym)),
			Market:     "US",
			PeriodEnd:  pEnd,
			PeriodType: pType,
			Source:     "sec_xbrl",
			FilingURL:  filingURL,
		}
		setMeta := func(pt xbrlFactPoint) {
			if p.FiscalYear == 0 && pt.FY > 0 {
				p.FiscalYear = pt.FY
			}
			if p.FiscalPeriod == "" && strings.TrimSpace(pt.FP) != "" {
				p.FiscalPeriod = strings.TrimSpace(pt.FP)
			}
		}
		if v, ok := revMap[key]; ok {
			setMeta(v)
			p.Revenue = optF64(v.Val)
		}
		if v, ok := niMap[key]; ok {
			setMeta(v)
			p.NetIncome = optF64(v.Val)
		}
		if v, ok := opMap[key]; ok {
			setMeta(v)
			p.OperatingIncome = optF64(v.Val)
		}
		var gpVal *float64
		if v, ok := gpMap[key]; ok {
			gpVal = optF64(v.Val)
		}
		if p.Revenue != nil && *p.Revenue > 0 {
			if gpVal != nil {
				p.GrossMargin = optF64(*gpVal / *p.Revenue * 100.0)
			}
			if p.OperatingIncome != nil {
				p.OperatingMargin = optF64(*p.OperatingIncome / *p.Revenue * 100.0)
			}
		}
		if v, ok := ocfMap[key]; ok {
			p.OperatingCashFlow = optF64(v.Val)
			if capV, hasCap := capexMap[key]; hasCap {
				p.FreeCashFlow = optF64(v.Val - math.Abs(capV.Val))
			}
		}
		if v, ok := assetsMap[key]; ok {
			setMeta(v)
			p.TotalAssets = optF64(v.Val)
		}
		quality := map[string]interface{}{}
		if v, ok := assetsCurrentMap[key]; ok {
			quality["assetsCurrent"] = v.Val
		}
		if v, ok := liabilitiesCurrentMap[key]; ok {
			quality["liabilitiesCurrent"] = v.Val
		}
		if v, ok := longTermDebtMap[key]; ok {
			quality["longTermDebt"] = v.Val
		}
		if v, ok := sharesMap[key]; ok {
			quality["commonStockSharesOutstanding"] = v.Val
		}
		qualityByKey[key] = quality
		if v, ok := liabMap[key]; ok {
			p.TotalLiabilities = optF64(v.Val)
		}
		if v, ok := eqMap[key]; ok {
			p.TotalEquity = optF64(v.Val)
		}
		if p.TotalLiabilities == nil {
			p.TotalLiabilities = xbrlP4Liabilities(p.TotalAssets, p.TotalEquity)
		}
		if v, ok := epsMap[key]; ok {
			setMeta(v)
			p.EPSActual = optF64(v.Val)
		}
		for _, series := range []map[string]xbrlFactPoint{revMap, niMap, opMap, gpMap, ocfMap, capexMap, assetsMap, liabMap, eqMap, epsMap} {
			if pt, ok := series[key]; ok && len(pt.Filed) >= 10 && pt.Filed[:10] > p.FiledDate {
				p.FiledDate = pt.Filed[:10]
			}
		}
		periods = append(periods, p)
	}

	sort.Slice(periods, func(i, j int) bool {
		if periods[i].PeriodEnd != periods[j].PeriodEnd {
			return periods[i].PeriodEnd > periods[j].PeriodEnd
		}
		return periods[i].PeriodType < periods[j].PeriodType
	})

	// Compute YoY & EPS surprise relative to trailing prior-year same periodType (~330..400 days earlier)
	for i := range periods {
		curDt, err := time.Parse("2006-01-02", periods[i].PeriodEnd)
		if err != nil {
			continue
		}
		for j := i + 1; j < len(periods); j++ {
			if periods[j].PeriodType != periods[i].PeriodType {
				continue
			}
			prevDt, perr := time.Parse("2006-01-02", periods[j].PeriodEnd)
			if perr != nil {
				continue
			}
			diffDays := curDt.Sub(prevDt).Hours() / 24
			if diffDays >= 325 && diffDays <= 405 {
				periods[i].RevenueYoY = computeYoYIfMatch(periods[i].Revenue, periods[j].Revenue)
				periods[i].NetIncomeYoY = computeYoYIfMatch(periods[i].NetIncome, periods[j].NetIncome)
				if periods[i].EPSActual != nil && periods[j].EPSActual != nil && math.Abs(*periods[j].EPSActual) > 1e-4 {
					// Proxy baseline prior-year EPS as baseline estimate if no external consensus stored yet
					periods[i].EPSEstimate = optF64(*periods[j].EPSActual)
					surp := ((*periods[i].EPSActual - *periods[j].EPSActual) / math.Abs(*periods[j].EPSActual)) * 100.0
					periods[i].EPSSurprisePct = optF64(surp)
				}
				break
			}
		}
		quality := qualityByKey[periods[i].PeriodEnd+"|"+periods[i].PeriodType]
		if quality == nil {
			quality = map[string]interface{}{}
		}
		if periods[i].NetIncome != nil && periods[i].OperatingCashFlow != nil {
			quality["ocfToNi"] = nil
			quality["fcfToNi"] = nil
			if math.Abs(*periods[i].NetIncome) > 1e-9 {
				quality["ocfToNi"] = *periods[i].OperatingCashFlow / *periods[i].NetIncome
				if periods[i].FreeCashFlow != nil {
					quality["fcfToNi"] = *periods[i].FreeCashFlow / *periods[i].NetIncome
				}
			}
		}
		if periods[i].TotalAssets != nil && periods[i].NetIncome != nil && periods[i].OperatingCashFlow != nil {
			avgAssets := *periods[i].TotalAssets
			if i+1 < len(periods) && periods[i+1].TotalAssets != nil {
				avgAssets = (avgAssets + *periods[i+1].TotalAssets) / 2
			}
			if avgAssets > 0 {
				quality["accruals"] = (*periods[i].NetIncome - *periods[i].OperatingCashFlow) / avgAssets
			}
		}
		if periods[i].RevenueYoY != nil && i+1 < len(periods) && periods[i+1].RevenueYoY != nil {
			quality["revenueAcceleration"] = *periods[i].RevenueYoY - *periods[i+1].RevenueYoY
		}
		if periods[i].GrossMargin != nil && i+1 < len(periods) && periods[i+1].GrossMargin != nil {
			quality["grossMarginAcceleration"] = *periods[i].GrossMargin - *periods[i+1].GrossMargin
		}
		var prior XBRLFinancialPeriod
		priorQuality := map[string]interface{}{}
		if i+1 < len(periods) {
			prior = periods[i+1]
			priorQuality = qualityByKey[prior.PeriodEnd+"|"+prior.PeriodType]
		}
		quality["piotroskiFScore"] = xbrlP4FullFScore(periods[i], prior, quality, priorQuality)
		var obj map[string]interface{}
		rawObj, _ := json.Marshal(periods[i])
		_ = json.Unmarshal(rawObj, &obj)
		obj["quality"] = quality
		rawObj, _ = json.Marshal(obj)
		periods[i].RawJSON = string(rawObj)
	}

	if len(periods) > 8 {
		periods = periods[:8]
	}
	return periods, nil
}

// FetchAndSyncUSCompanyFacts downloads SEC EDGAR companyfacts XBRL JSON, parses up to 8 periods,
// upserts them into research_company_financials, and builds numbered EvidenceItems.
func FetchAndSyncUSCompanyFacts(ctx context.Context, db *sql.DB, sym, cikOverride, filingURL string) ([]XBRLFinancialPeriod, []EvidenceItem, error) {
	cik := strings.TrimSpace(cikOverride)
	if cik == "" && db != nil {
		c, err := rrCIK(ctx, db, sym)
		if err != nil {
			return nil, nil, err
		}
		cik = c
	}
	if cik == "" {
		return nil, nil, fmt.Errorf("%s 缺少 SEC CIK", sym)
	}
	padded := fmt.Sprintf("%010s", strings.TrimLeft(cik, "0"))
	url := strings.TrimRight(secDataBaseURL, "/") + "/api/xbrl/companyfacts/CIK" + padded + ".json"
	raw, err := secXBRLGetFn(ctx, url)
	if err != nil {
		return nil, nil, err
	}
	periods, err := parseCompanyFactsPeriods(sym, filingURL, raw)
	if err != nil {
		return nil, nil, err
	}
	if db != nil && len(periods) > 0 {
		if uerr := UpsertCompanyFinancials(ctx, db, periods); uerr != nil {
			return periods, buildFinancialEvidences(periods), uerr
		}
	}
	return periods, buildFinancialEvidences(periods), nil
}

func buildFinancialEvidences(periods []XBRLFinancialPeriod) []EvidenceItem {
	out := make([]EvidenceItem, 0, len(periods))
	limit := 4
	if len(periods) < limit {
		limit = len(periods)
	}
	for i := 0; i < limit; i++ {
		p := periods[i]
		parts := []string{fmt.Sprintf("期间 %s (%s %s)", p.PeriodEnd, p.PeriodType, p.FiscalPeriod)}
		if p.Revenue != nil {
			revStr := fmt.Sprintf("营收=%.2f百万", *p.Revenue/1e6)
			if p.RevenueYoY != nil {
				revStr += fmt.Sprintf("(YoY %.2f%%)", *p.RevenueYoY)
			}
			parts = append(parts, revStr)
		}
		if p.NetIncome != nil {
			niStr := fmt.Sprintf("净利润=%.2f百万", *p.NetIncome/1e6)
			if p.NetIncomeYoY != nil {
				niStr += fmt.Sprintf("(YoY %.2f%%)", *p.NetIncomeYoY)
			}
			parts = append(parts, niStr)
		}
		if p.GrossMargin != nil {
			parts = append(parts, fmt.Sprintf("毛利率=%.2f%%", *p.GrossMargin))
		}
		if p.OperatingCashFlow != nil {
			parts = append(parts, fmt.Sprintf("OCF=%.2f百万", *p.OperatingCashFlow/1e6))
		}
		if p.FreeCashFlow != nil {
			parts = append(parts, fmt.Sprintf("FCF=%.2f百万", *p.FreeCashFlow/1e6))
		}
		if p.EPSActual != nil {
			eStr := fmt.Sprintf("EPS=%.2f", *p.EPSActual)
			if p.EPSSurprisePct != nil {
				eStr += fmt.Sprintf("(预期差%.2f%%)", *p.EPSSurprisePct)
			}
			parts = append(parts, eStr)
		}
		out = append(out, EvidenceItem{
			ID:      fmt.Sprintf("src%d", i+1),
			Source:  strings.ToUpper(p.Source) + " " + p.PeriodEnd,
			Summary: strings.Join(parts, "，"),
		})
	}
	return out
}

// UpsertCompanyFinancials idempotently inserts/updates financial statement snapshots.
func UpsertCompanyFinancials(ctx context.Context, db *sql.DB, periods []XBRLFinancialPeriod) error {
	if db == nil || len(periods) == 0 {
		return nil
	}
	const legacyQuery = `
INSERT INTO research_company_financials
(symbol, market, period_end, period_type, fiscal_year, fiscal_period,
 revenue, revenue_yoy, net_income, net_income_yoy, operating_income,
 gross_margin, operating_margin, operating_cash_flow, free_cash_flow,
 total_assets, total_liabilities, total_equity,
 eps_actual, eps_estimate, eps_surprise_pct, source, filing_url, raw_json, create_time, update_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP(),UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE
 fiscal_year=VALUES(fiscal_year),
 fiscal_period=VALUES(fiscal_period),
 revenue=VALUES(revenue),
 revenue_yoy=VALUES(revenue_yoy),
 net_income=VALUES(net_income),
 net_income_yoy=VALUES(net_income_yoy),
 operating_income=VALUES(operating_income),
 gross_margin=VALUES(gross_margin),
 operating_margin=VALUES(operating_margin),
 operating_cash_flow=VALUES(operating_cash_flow),
 free_cash_flow=VALUES(free_cash_flow),
 total_assets=VALUES(total_assets),
 total_liabilities=VALUES(total_liabilities),
 total_equity=VALUES(total_equity),
 eps_actual=VALUES(eps_actual),
 eps_estimate=IFNULL(research_company_financials.eps_estimate, VALUES(eps_estimate)),
	eps_surprise_pct=IF(research_company_financials.eps_estimate IS NOT NULL,research_company_financials.eps_surprise_pct,VALUES(eps_surprise_pct)),
 filing_url=IF(VALUES(filing_url)<>'', VALUES(filing_url), research_company_financials.filing_url),
 raw_json=VALUES(raw_json),
 update_time=UTC_TIMESTAMP()`
	query := strings.Replace(legacyQuery, "period_type, fiscal_year", "period_type, filed_date, fiscal_year", 1)
	query = strings.Replace(query, "VALUES (?,?,?,?,", "VALUES (?,?,?,?,?,", 1)
	query = strings.Replace(query, "ON DUPLICATE KEY UPDATE", "ON DUPLICATE KEY UPDATE\n filed_date=IF(VALUES(filed_date) IS NOT NULL, VALUES(filed_date), research_company_financials.filed_date),", 1)
	for _, p := range periods {
		args := []any{
			p.Symbol, p.Market, p.PeriodEnd, p.PeriodType, p.FiscalYear, p.FiscalPeriod,
			p.Revenue, p.RevenueYoY, p.NetIncome, p.NetIncomeYoY, p.OperatingIncome,
			p.GrossMargin, p.OperatingMargin, p.OperatingCashFlow, p.FreeCashFlow,
			p.TotalAssets, p.TotalLiabilities, p.TotalEquity,
			p.EPSActual, p.EPSEstimate, p.EPSSurprisePct, p.Source, p.FilingURL, p.RawJSON,
		}
		var filedDate any
		if p.FiledDate != "" {
			filedDate = p.FiledDate
		}
		filedArgs := append([]any{}, args[:4]...)
		filedArgs = append(filedArgs, filedDate)
		filedArgs = append(filedArgs, args[4:]...)
		_, err := db.ExecContext(ctx, query, filedArgs...)
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "unknown column 'filed_date'") {
			_, err = db.ExecContext(ctx, legacyQuery, args...)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
