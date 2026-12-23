package handlers

// 市场热度快照（2026-10-29）：只读 market_heat_snapshot / _meta（由 market-worker
// market_heat_snapshot 定时任务预计算），页面不再拉全量 board/quotes。

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
)

type capTier struct {
	Key   string   `json:"key"`
	Label string   `json:"label"`
	Min   *float64 `json:"min"`
	Max   *float64 `json:"max"`
}

func fp(v float64) *float64 { return &v }

var heatCapTiers = map[string][]capTier{
	"CN": {{"mega", "大盘(≥1000亿)", fp(1e11), nil}, {"mid", "中盘(200-1000亿)", fp(2e10), fp(1e11)}, {"small", "小盘(50-200亿)", fp(5e9), fp(2e10)}, {"micro", "微盘(<50亿)", nil, fp(5e9)}},
	"HK": {{"mega", "大型(≥1000亿)", fp(1e11), nil}, {"mid", "中型(100-1000亿)", fp(1e10), fp(1e11)}, {"small", "小型(20-100亿)", fp(2e9), fp(1e10)}, {"micro", "微型(<20亿)", nil, fp(2e9)}},
	"US": {{"mega", "超大(≥2000亿)", fp(2e11), nil}, {"large", "大型(100-2000亿)", fp(1e10), fp(2e11)}, {"mid", "中型(20-100亿)", fp(2e9), fp(1e10)}, {"small", "小型(3-20亿)", fp(3e8), fp(2e9)}, {"micro", "微型(<3亿)", nil, fp(3e8)}},
}

var heatSortCols = map[string]string{
	"heatScore": "heat_score", "changePct": "change_pct", "turnover": "turnover", "turnoverRate": "turnover_rate",
	"volumeRatio": "volume_ratio", "amplitude": "amplitude", "marketCap": "market_cap", "pe": "pe", "pb": "pb",
	"chg5d": "chg_5d", "chg20d": "chg_20d", "from52wHigh": "from_52w_high", "upDays": "up_days", "last": "last",
	"symbol": "symbol", "industry": "industry",
}

func heatMarket(q string) string {
	m := strings.ToUpper(strings.TrimSpace(q))
	if _, ok := heatCapTiers[m]; ok {
		return m
	}
	return "CN"
}

func (s *Server) heatLatestDate(r *http.Request, db *sql.DB, market, want string) string {
	if want != "" {
		return want
	}
	var d sql.NullString
	_ = db.QueryRowContext(r.Context(), `SELECT DATE_FORMAT(MAX(trade_date),'%Y-%m-%d') FROM market_heat_snapshot_meta WHERE market=?`, market).Scan(&d)
	return d.String
}

func floatQ(v string) *float64 {
	if v == "" {
		return nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return nil
	}
	return &f
}

// GET /market/heat/snapshot/list
func (s *Server) HeatSnapshotList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	db := s.DB.SQL()
	market := heatMarket(q.Get("market"))
	date := s.heatLatestDate(r, db, market, q.Get("tradeDate"))
	pageNum := intQuery(q.Get("pageNum"), 1)
	pageSize := intQuery(q.Get("pageSize"), 50)
	if pageNum < 1 {
		pageNum = 1
	}
	if pageSize < 1 || pageSize > 200 {
		pageSize = 50
	}
	where := []string{"market=?", "trade_date=?"}
	args := []any{market, date}
	if v := strings.TrimSpace(q.Get("industry")); v != "" {
		parts := strings.Split(v, ",")
		ph := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				ph = append(ph, "?")
				args = append(args, p)
			}
		}
		if len(ph) > 0 {
			where = append(where, "industry IN ("+strings.Join(ph, ",")+")")
		}
	}
	if v := q.Get("capTier"); v != "" {
		for _, t := range heatCapTiers[market] {
			if t.Key == v {
				if t.Min != nil {
					where = append(where, "market_cap>=?")
					args = append(args, *t.Min)
				}
				if t.Max != nil {
					where = append(where, "market_cap<?")
					args = append(args, *t.Max)
				}
			}
		}
	}
	if v := floatQ(q.Get("chgMin")); v != nil {
		where = append(where, "change_pct>=?")
		args = append(args, *v)
	}
	if v := floatQ(q.Get("chgMax")); v != nil {
		where = append(where, "change_pct<=?")
		args = append(args, *v)
	}
	if v := floatQ(q.Get("minTurnover")); v != nil {
		where = append(where, "turnover>=?")
		args = append(args, *v)
	}
	switch q.Get("flag") {
	case "limitUp":
		where = append(where, "limit_flag=1")
	case "limitDown":
		where = append(where, "limit_flag=-1")
	case "near52w":
		where = append(where, "from_52w_high>=-1")
	case "volSpike":
		where = append(where, "volume_ratio>=2.5")
	case "streak":
		where = append(where, "up_days>=3")
	case "active":
		where = append(where, "volume>0")
	}
	if v := strings.TrimSpace(q.Get("keyword")); v != "" {
		where = append(where, "(symbol LIKE ? OR name LIKE ?)")
		args = append(args, v+"%", "%"+v+"%")
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := db.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM market_heat_snapshot WHERE "+clause, args...).Scan(&total); err != nil {
		response.Error(w, "查询热度快照失败")
		return
	}
	col := heatSortCols[q.Get("sort")]
	if col == "" {
		col = "heat_score"
	}
	dir := "DESC"
	if strings.EqualFold(q.Get("order"), "asc") || strings.EqualFold(q.Get("order"), "ascending") {
		dir = "ASC"
	}
	query := `SELECT symbol, IFNULL(name,''), IFNULL(industry,''), last, prev_close, change_pct, turnover, volume, turnover_rate, volume_ratio, amplitude,
market_cap, pe, pb, chg_5d, chg_20d, from_52w_high, up_days, heat_score, limit_flag, IFNULL(currency,''), IFNULL(DATE_FORMAT(snap_time,'%Y-%m-%d %H:%i:%s'),'')
FROM market_heat_snapshot WHERE ` + clause + ` ORDER BY ` + col + ` ` + dir + `, symbol LIMIT ? OFFSET ?`
	args = append(args, pageSize, (pageNum-1)*pageSize)
	rs, err := db.QueryContext(r.Context(), query, args...)
	if err != nil {
		response.Error(w, "查询热度快照失败")
		return
	}
	defer rs.Close()
	out := []map[string]interface{}{}
	snap := ""
	for rs.Next() {
		var sym string
		var name, ind, ccy, st sql.NullString
		var last, prev, chg, to, vol, tr, vr, amp, cap, pe, pb, c5, c20, f52, heat sql.NullFloat64
		var up, lim sql.NullInt64
		if err := rs.Scan(&sym, &name, &ind, &last, &prev, &chg, &to, &vol, &tr, &vr, &amp, &cap, &pe, &pb, &c5, &c20, &f52, &up, &heat, &lim, &ccy, &st); err != nil {
			response.Error(w, "解析热度快照失败")
			return
		}
		nv := func(v sql.NullFloat64) interface{} {
			if v.Valid {
				return v.Float64
			}
			return nil
		}
		if st.Valid && st.String != "" {
			snap = st.String
		}
		out = append(out, map[string]interface{}{
			"symbol": sym, "name": name.String, "industry": ind.String, "last": nv(last), "prevClose": nv(prev), "changePct": nv(chg), "turnover": nv(to),
			"volume": nv(vol), "turnoverRate": nv(tr), "volumeRatio": nv(vr), "amplitude": nv(amp), "marketCap": nv(cap), "pe": nv(pe), "pb": nv(pb),
			"chg5d": nv(c5), "chg20d": nv(c20), "from52wHigh": nv(f52), "upDays": int(up.Int64), "heatScore": nv(heat), "limitFlag": int(lim.Int64), "currency": ccy.String, "market": market,
		})
	}
	if err := rs.Err(); err != nil {
		response.Error(w, "读取热度快照失败")
		return
	}
	page := store.Page{Rows: out, PageNum: pageNum, PageSize: pageSize, Total: total, HasNext: pageNum*pageSize < total}
	SuccessPageExtra(w, page, map[string]interface{}{"tradeDate": date, "snapTime": snap, "market": market})
}

// GET /market/heat/snapshot/meta
func (s *Server) HeatSnapshotMeta(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	db := s.DB.SQL()
	market := heatMarket(q.Get("market"))
	date := s.heatLatestDate(r, db, market, q.Get("tradeDate"))
	data := map[string]interface{}{"market": market, "tradeDate": date, "capTiers": heatCapTiers[market]}
	var snap, aTime, aSrc, aText, sum sql.NullString
	var fin, total, adv, dec, flat, lu, ld sql.NullInt64
	var tt, ta, hs sql.NullFloat64
	err := db.QueryRowContext(r.Context(), `SELECT DATE_FORMAT(snap_time,'%Y-%m-%d %H:%i:%s'), is_final, total, advance, decline, flat, limit_up, limit_down,
turnover_total, turnover_avg5, heat_score, summary_json, analysis_text, analysis_source, DATE_FORMAT(analysis_time,'%Y-%m-%d %H:%i:%s')
FROM market_heat_snapshot_meta WHERE market=? AND trade_date=?`, market, date).Scan(&snap, &fin, &total, &adv, &dec, &flat, &lu, &ld, &tt, &ta, &hs, &sum, &aText, &aSrc, &aTime)
	if err == nil {
		data["snapTime"] = snap.String
		data["isFinal"] = fin.Int64 == 1
		data["total"], data["advance"], data["decline"], data["flat"] = total.Int64, adv.Int64, dec.Int64, flat.Int64
		data["limitUp"], data["limitDown"] = lu.Int64, ld.Int64
		data["turnoverTotal"], data["heatScore"] = tt.Float64, hs.Float64
		if ta.Valid {
			data["turnoverAvg5"] = ta.Float64
		}
		var summary interface{}
		if sum.Valid && json.Unmarshal([]byte(sum.String), &summary) == nil {
			data["summary"] = summary
		}
		data["analysis"] = aText.String
		data["analysisSource"] = aSrc.String
		data["analysisTime"] = aTime.String
	}
	// industries present on that date
	inds := []map[string]interface{}{}
	if rs, err := db.QueryContext(r.Context(), `SELECT industry, COUNT(*) FROM market_heat_snapshot WHERE market=? AND trade_date=? AND industry IS NOT NULL AND industry<>'' GROUP BY industry ORDER BY COUNT(*) DESC`, market, date); err == nil {
		for rs.Next() {
			var n string
			var c int
			if rs.Scan(&n, &c) == nil {
				inds = append(inds, map[string]interface{}{"name": n, "count": c})
			}
		}
		rs.Close()
	}
	data["industries"] = inds
	// recent trading days for the date picker + heat trend
	hist := []map[string]interface{}{}
	if rs, err := db.QueryContext(r.Context(), `SELECT DATE_FORMAT(trade_date,'%Y-%m-%d'), heat_score, turnover_total, advance, decline, is_final FROM market_heat_snapshot_meta WHERE market=? ORDER BY trade_date DESC LIMIT 30`, market); err == nil {
		for rs.Next() {
			var d string
			var h, t sql.NullFloat64
			var a, de, f sql.NullInt64
			if rs.Scan(&d, &h, &t, &a, &de, &f) == nil {
				hist = append(hist, map[string]interface{}{"tradeDate": d, "heatScore": h.Float64, "turnoverTotal": t.Float64, "advance": a.Int64, "decline": de.Int64, "isFinal": f.Int64 == 1})
			}
		}
		rs.Close()
	}
	data["history"] = hist
	Success(w, data)
}

// GET /market/heat/snapshot/treemap?market=CN[&tradeDate=]
// 行业热力图：读取 market_heat_treemap（market-worker 随快照预计算的
// 行业→子行业→个股树），不做任何实时计算。
func (s *Server) HeatSnapshotTreemap(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	db := s.DB.SQL()
	market := heatMarket(q.Get("market"))
	date := s.heatLatestDate(r, db, market, q.Get("tradeDate"))
	var payload sql.NullString
	err := db.QueryRowContext(r.Context(), `SELECT payload FROM market_heat_treemap WHERE market=? AND trade_date=?`, market, date).Scan(&payload)
	if err != nil || !payload.Valid {
		// fall back to the newest treemap available for the market
		_ = db.QueryRowContext(r.Context(), `SELECT payload FROM market_heat_treemap WHERE market=? ORDER BY trade_date DESC LIMIT 1`, market).Scan(&payload)
	}
	if !payload.Valid || payload.String == "" {
		Success(w, map[string]interface{}{"market": market, "tradeDate": date, "sectors": []interface{}{}})
		return
	}
	Success(w, json.RawMessage(payload.String))
}
