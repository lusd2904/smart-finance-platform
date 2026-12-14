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
		USGAAP map[string]struct {
			Units map[string][]xbrlFactPoint `json:"units"`
		} `json:"us-gaap"`
	} `json:"facts"`
}

func extractGAAPSeries(facts map[string]struct {
	Units map[string][]xbrlFactPoint `json:"units"`
}, tags []string, unitPref []string) map[string]xbrlFactPoint {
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
			if pType == "quarterly" && len(p.Start) >= 10 {
				if st, e1 := time.Parse("2006-01-02", p.Start[:10]); e1 == nil {
					if en, e2 := time.Parse("2006-01-02", pEnd); e2 == nil {
						dur := en.Sub(st).Hours() / 24
						if dur > 125 {
							continue
						}
					}
				}
			}
			key := pEnd + "|" + pType
			prev, exists := out[key]
			if !exists || p.Filed >= prev.Filed {
				out[key] = p
			}
		}
		if len(out) > 0 {
			break
		}
	}
	return out
}

func optF64(v float64) *float64 {
	c := math.Round(v*10000) / 10000
	return &c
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
	if len(payload.Facts.USGAAP) == 0 {
		return nil, nil
	}

	g := payload.Facts.USGAAP
	revMap := extractGAAPSeries(g, []string{"RevenueFromContractWithCustomerExcludingAssessedTax", "Revenues", "SalesRevenueNet", "RevenueFromContractWithCustomerIncludingAssessedTax"}, []string{"USD"})
	niMap := extractGAAPSeries(g, []string{"NetIncomeLoss", "ProfitLoss"}, []string{"USD"})
	opMap := extractGAAPSeries(g, []string{"OperatingIncomeLoss"}, []string{"USD"})
	gpMap := extractGAAPSeries(g, []string{"GrossProfit"}, []string{"USD"})
	ocfMap := extractGAAPSeries(g, []string{"NetCashProvidedByUsedInOperatingActivities"}, []string{"USD"})
	capexMap := extractGAAPSeries(g, []string{"PaymentsToAcquirePropertyPlantAndEquipment"}, []string{"USD"})
	assetsMap := extractGAAPSeries(g, []string{"Assets"}, []string{"USD"})
	liabMap := extractGAAPSeries(g, []string{"Liabilities", "LiabilitiesAndStockholdersEquity"}, []string{"USD"})
	eqMap := extractGAAPSeries(g, []string{"StockholdersEquity", "StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest"}, []string{"USD"})
	epsMap := extractGAAPSeries(g, []string{"EarningsPerShareDiluted", "EarningsPerShareBasic"}, []string{"USD/shares"})

	keySet := map[string]struct{}{}
	for _, m := range []map[string]xbrlFactPoint{revMap, niMap, epsMap, assetsMap} {
		for k := range m {
			keySet[k] = struct{}{}
		}
	}

	var periods []XBRLFinancialPeriod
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
		if v, ok := liabMap[key]; ok {
			p.TotalLiabilities = optF64(v.Val)
		}
		if v, ok := eqMap[key]; ok {
			p.TotalEquity = optF64(v.Val)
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
		rawObj, _ := json.Marshal(periods[i])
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
 eps_surprise_pct=VALUES(eps_surprise_pct),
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
