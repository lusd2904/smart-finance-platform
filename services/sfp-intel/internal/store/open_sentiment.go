package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
)

// 只读舆情开放接口（/open/sentiment/*）用的轻量查询：全部走索引、限制行数。

var bj = time.FixedZone("CST", 8*3600)

// BJ formats a DB time (stored as UTC) as Beijing ISO-8601.
func BJ(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC).In(bj).Format("2006-01-02T15:04:05+08:00")
}

type OpenBatch struct {
	ID          int64    `json:"id"`
	Time        string   `json:"time"`
	NewsCount   int      `json:"newsCount"`
	Backfill    bool     `json:"backfill"`
	USDirection string   `json:"usDirection"`
	USScore     *float64 `json:"usScore"`
	USReason    string   `json:"usReason,omitempty"`
	HKScore     *float64 `json:"hkScore"`
	AScore      *float64 `json:"aScore"`
	Summary     string   `json:"summary,omitempty"`
	RiskEvents  string   `json:"riskEvents,omitempty"`
	ModelName   string   `json:"modelName,omitempty"`
	NewsIDs     string   `json:"newsIds,omitempty"`
	t           time.Time
}

func nf(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	x := v.Float64
	return &x
}

// OpenBatches returns successful analysis batches with create_time >= since (newest first, ≤limit).
// Uses ix_status_ctime(status, create_time).
func (s *Store) OpenBatches(ctx context.Context, since time.Time, limit int, withText bool) ([]OpenBatch, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT analysis_id, create_time, news_count, COALESCE(title,''), COALESCE(us_direction,''), us_score, COALESCE(us_reason,''),
       hk_score, a_score, COALESCE(summary,''), COALESCE(risk_events,''), COALESCE(model_name,''), COALESCE(news_ids,'')
FROM sentiment_analysis WHERE status='0' AND create_time >= ? ORDER BY create_time DESC LIMIT ?`, since.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenBatch
	for rows.Next() {
		var b OpenBatch
		var title string
		var us, hk, a sql.NullFloat64
		var ct time.Time
		if err := rows.Scan(&b.ID, &ct, &b.NewsCount, &title, &b.USDirection, &us, &b.USReason, &hk, &a, &b.Summary, &b.RiskEvents, &b.ModelName, &b.NewsIDs); err != nil {
			return nil, err
		}
		b.t, b.Time, b.USScore, b.HKScore, b.AScore = ct, BJ(ct), nf(us), nf(hk), nf(a)
		b.Backfill = strings.HasPrefix(title, "补分析")
		if !withText {
			b.USReason, b.Summary, b.RiskEvents, b.NewsIDs = "", "", "", ""
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// OpenAnalysisQuery filters for paginated analysis list.
type OpenAnalysisQuery struct {
	Start, End, UpdatedSince time.Time
	Page, PageSize           int
}

// OpenAnalysisItem represents one AI sentiment analysis batch.
type OpenAnalysisItem struct {
	ID          int64    `json:"id"`
	Time        string   `json:"time"`
	NewsCount   int      `json:"newsCount"`
	NewsIDs     []int64  `json:"newsIds"`
	Backfill    bool     `json:"backfill"`
	Title       string   `json:"title,omitempty"`
	Summary     string   `json:"summary,omitempty"`
	USDirection string   `json:"usDirection"`
	USScore     *float64 `json:"usScore"`
	USReason    string   `json:"usReason,omitempty"`
	HKDirection string   `json:"hkDirection,omitempty"`
	HKScore     *float64 `json:"hkScore"`
	HKReason    string   `json:"hkReason,omitempty"`
	ADirection  string   `json:"aDirection,omitempty"`
	AScore      *float64 `json:"aScore"`
	AReason     string   `json:"aReason,omitempty"`
	RiskEvents  string   `json:"riskEvents,omitempty"`
	ModelName   string   `json:"modelName,omitempty"`
	Status      string   `json:"status"`
}

func parseNewsIDs(s string) []int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return []int64{}
	}
	parts := strings.Split(s, ",")
	out := make([]int64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if id, err := strconv.ParseInt(p, 10, 64); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// OpenAnalysisPage returns paginated successful sentiment analysis batches.
func (s *Store) OpenAnalysisPage(ctx context.Context, q OpenAnalysisQuery) ([]OpenAnalysisItem, int64, error) {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 {
		q.PageSize = 50
	}
	if q.PageSize > 200 {
		q.PageSize = 200
	}
	where := []string{"status='0'"}
	args := []interface{}{}
	if !q.Start.IsZero() {
		where = append(where, "create_time >= ?")
		args = append(args, q.Start.UTC())
	}
	if !q.End.IsZero() {
		where = append(where, "create_time <= ?")
		args = append(args, q.End.UTC())
	}
	if !q.UpdatedSince.IsZero() {
		where = append(where, "create_time >= ?")
		args = append(args, q.UpdatedSince.UTC())
	}
	clause := strings.Join(where, " AND ")
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sentiment_analysis WHERE "+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	offset := (q.Page - 1) * q.PageSize
	rows, err := s.db.QueryContext(ctx, `
SELECT analysis_id, create_time, news_count, COALESCE(news_ids,''), COALESCE(title,''), COALESCE(summary,''),
       COALESCE(us_direction,''), us_score, COALESCE(us_reason,''),
       COALESCE(hk_direction,''), hk_score, COALESCE(hk_reason,''),
       COALESCE(a_direction,''), a_score, COALESCE(a_reason,''),
       COALESCE(risk_events,''), COALESCE(model_name,''), status
FROM sentiment_analysis WHERE `+clause+` ORDER BY create_time DESC LIMIT ? OFFSET ?`,
		append(args, q.PageSize, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]OpenAnalysisItem, 0, q.PageSize)
	for rows.Next() {
		var it OpenAnalysisItem
		var ct time.Time
		var newsIDs string
		var us, hk, a sql.NullFloat64
		var status string
		if err := rows.Scan(&it.ID, &ct, &it.NewsCount, &newsIDs, &it.Title, &it.Summary,
			&it.USDirection, &us, &it.USReason, &it.HKDirection, &hk, &it.HKReason,
			&it.ADirection, &a, &it.AReason, &it.RiskEvents, &it.ModelName, &status); err != nil {
			return nil, 0, err
		}
		it.Time = BJ(ct)
		it.USScore, it.HKScore, it.AScore = nf(us), nf(hk), nf(a)
		it.NewsIDs = parseNewsIDs(newsIDs)
		it.Backfill = strings.HasPrefix(it.Title, "补分析")
		it.Status = status
		out = append(out, it)
	}
	return out, total, rows.Err()
}

// OpenNews represents a raw sentiment news item with optional batch AI analysis.
type OpenNews struct {
	ID             int64              `json:"id"`
	Source         string             `json:"source"`
	Title          string             `json:"title"`
	URL            string             `json:"url,omitempty"`
	PubTime        string             `json:"pubTime"`
	CreateTime     string             `json:"createTime,omitempty"`
	Content        string             `json:"content,omitempty"`
	SkipAnalysis   int                `json:"skipAnalysis"`
	NewsType       string             `json:"newsType"`
	Analyzed       bool               `json:"analyzed"`
	AnalysisStatus string             `json:"analysisStatus"`
	Analysis       *OpenAnalysisBrief `json:"analysis"`
}

// OpenAnalysisBrief is the AI result attached to a single news item (from its batch).
type OpenAnalysisBrief struct {
	ID          int64    `json:"id"`
	Time        string   `json:"time"`
	Summary     string   `json:"summary,omitempty"`
	USDirection string   `json:"usDirection,omitempty"`
	USScore     *float64 `json:"usScore"`
	USReason    string   `json:"usReason,omitempty"`
	HKScore     *float64 `json:"hkScore"`
	AScore      *float64 `json:"aScore"`
	RiskEvents  string   `json:"riskEvents,omitempty"`
	ModelName   string   `json:"modelName,omitempty"`
	NewsCount   int      `json:"newsCount"`
}

type OpenNewsQuery struct {
	Start, End, UpdatedSince time.Time
	Source                   string
	SkipAnalysis             *int // nil=all, 0=单条, 1=早报
	Page, PageSize           int
	LegacyLimit              int // hours-mode limit
}

func newsTypeOf(skip int) string {
	if skip == 1 {
		return "早报"
	}
	return "单条"
}

func analysisStatusOf(skip int, analyzed bool) string {
	if skip == 1 {
		return "not_applicable"
	}
	if analyzed {
		return "ready"
	}
	return "pending"
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// OpenNewsSince returns news in the legacy hours window (newest first).
func (s *Store) OpenNewsSince(ctx context.Context, since time.Time, limit int) ([]OpenNews, error) {
	q := OpenNewsQuery{Start: since, End: time.Now().UTC().Add(10 * time.Minute), LegacyLimit: limit, Page: 1, PageSize: limit}
	items, _, err := s.OpenNewsPage(ctx, q)
	return items, err
}

// OpenNewsPage returns paginated news filtered by time window, source, and skip_analysis.
func (s *Store) OpenNewsPage(ctx context.Context, q OpenNewsQuery) ([]OpenNews, int64, error) {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 {
		if q.LegacyLimit > 0 {
			q.PageSize = q.LegacyLimit
		} else {
			q.PageSize = 50
		}
	}
	if q.PageSize > 200 {
		q.PageSize = 200
	}
	where := []string{"1=1"}
	args := []interface{}{}
	if !q.Start.IsZero() {
		where = append(where, "pub_time >= ?")
		args = append(args, q.Start.UTC())
	}
	if !q.End.IsZero() {
		where = append(where, "pub_time <= ?")
		args = append(args, q.End.UTC())
	}
	if !q.UpdatedSince.IsZero() {
		where = append(where, "create_time >= ?")
		args = append(args, q.UpdatedSince.UTC())
	}
	if q.Source != "" {
		where = append(where, "source = ?")
		args = append(args, q.Source)
	}
	if q.SkipAnalysis != nil {
		where = append(where, "skip_analysis = ?")
		args = append(args, *q.SkipAnalysis)
	}
	clause := strings.Join(where, " AND ")
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sentiment_news WHERE "+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	offset := (q.Page - 1) * q.PageSize
	rows, err := s.db.QueryContext(ctx, `
SELECT news_id, COALESCE(source,''), COALESCE(title,''), COALESCE(content,''), COALESCE(url,''),
       pub_time, create_time, COALESCE(analyzed,'0'), skip_analysis
FROM sentiment_news WHERE `+clause+` ORDER BY pub_time DESC LIMIT ? OFFSET ?`,
		append(args, q.PageSize, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]OpenNews, 0, q.PageSize)
	var minCT, maxCT time.Time
	needIDs := make([]int64, 0, q.PageSize)
	for rows.Next() {
		var n OpenNews
		var pt, ct sql.NullTime
		var an string
		var skip int
		var content string
		if err := rows.Scan(&n.ID, &n.Source, &n.Title, &content, &n.URL, &pt, &ct, &an, &skip); err != nil {
			return nil, 0, err
		}
		n.Content = truncateRunes(content, 2000)
		n.SkipAnalysis = skip
		n.NewsType = newsTypeOf(skip)
		n.Analyzed = an == "1"
		n.AnalysisStatus = analysisStatusOf(skip, n.Analyzed)
		n.Analysis = nil
		if pt.Valid {
			n.PubTime = BJ(pt.Time)
		}
		if ct.Valid {
			n.CreateTime = BJ(ct.Time)
			if minCT.IsZero() || ct.Time.Before(minCT) {
				minCT = ct.Time
			}
			if maxCT.IsZero() || ct.Time.After(maxCT) {
				maxCT = ct.Time
			}
		}
		if skip == 0 && n.Analyzed {
			needIDs = append(needIDs, n.ID)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(needIDs) > 0 {
		amap, err := s.openAnalysisByNewsIDs(ctx, needIDs, minCT, maxCT)
		if err != nil {
			return nil, 0, err
		}
		for i := range out {
			if out[i].SkipAnalysis == 1 {
				out[i].Analysis = nil
				out[i].AnalysisStatus = "not_applicable"
				continue
			}
			if a, ok := amap[out[i].ID]; ok {
				out[i].Analysis = a
				out[i].AnalysisStatus = "ready"
			} else if out[i].Analyzed {
				out[i].AnalysisStatus = "ready"
			} else {
				out[i].AnalysisStatus = "pending"
			}
		}
	}
	return out, total, nil
}

func (s *Store) openAnalysisByNewsIDs(ctx context.Context, ids []int64, minCT, maxCT time.Time) (map[int64]*OpenAnalysisBrief, error) {
	out := map[int64]*OpenAnalysisBrief{}
	if len(ids) == 0 {
		return out, nil
	}
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	since := minCT
	if since.IsZero() {
		since = time.Now().Add(-30 * 24 * time.Hour)
	} else {
		since = since.Add(-14 * 24 * time.Hour)
	}
	until := maxCT
	if until.IsZero() {
		until = time.Now().Add(24 * time.Hour)
	} else {
		until = until.Add(14 * 24 * time.Hour)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT analysis_id, create_time, news_count, COALESCE(news_ids,''), COALESCE(summary,''),
       COALESCE(us_direction,''), us_score, COALESCE(us_reason,''), hk_score, a_score,
       COALESCE(risk_events,''), COALESCE(model_name,'')
FROM sentiment_analysis
WHERE status='0' AND create_time >= ? AND create_time <= ?
ORDER BY create_time DESC LIMIT 2000`, since.UTC(), until.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var brief OpenAnalysisBrief
		var ct time.Time
		var newsIDs string
		var us, hk, a sql.NullFloat64
		if err := rows.Scan(&brief.ID, &ct, &brief.NewsCount, &newsIDs, &brief.Summary,
			&brief.USDirection, &us, &brief.USReason, &hk, &a, &brief.RiskEvents, &brief.ModelName); err != nil {
			return nil, err
		}
		brief.Time = BJ(ct)
		brief.USScore, brief.HKScore, brief.AScore = nf(us), nf(hk), nf(a)
		for _, id := range parseNewsIDs(newsIDs) {
			if !want[id] {
				continue
			}
			if _, ok := out[id]; ok {
				continue // keep newest
			}
			cp := brief
			out[id] = &cp
		}
	}
	return out, rows.Err()
}

type OpenEvent struct {
	Symbol      string  `json:"symbol"`
	Market      string  `json:"market"`
	Name        string  `json:"name"`
	Day         string  `json:"day"`
	NewsCount   int     `json:"newsCount"`
	Ratio       float64 `json:"ratio"`
	SampleTitle string  `json:"sampleTitle"`
}

// OpenEvents: per-symbol news-volume spikes from algo_news_event for days >= sinceDay (≤limit rows).
func (s *Store) OpenEvents(ctx context.Context, sinceDay string, market string, limit int) ([]OpenEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, COALESCE(market,''), COALESCE(name,''), DATE_FORMAT(day,'%Y-%m-%d'), COALESCE(news_count,0), COALESCE(ratio,0), COALESCE(sample_title,'')
FROM algo_news_event WHERE day >= ? AND (?='' OR market=?) ORDER BY day DESC, ratio DESC LIMIT ?`, sinceDay, market, market, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenEvent
	for rows.Next() {
		var e OpenEvent
		if err := rows.Scan(&e.Symbol, &e.Market, &e.Name, &e.Day, &e.NewsCount, &e.Ratio, &e.SampleTitle); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

type OpenSymbol struct {
	Symbol          string   `json:"symbol"`
	Market          string   `json:"market"`
	Name            string   `json:"name"`
	Score           *float64 `json:"score"`
	NewsCount       int      `json:"newsCount"`
	LastTitle       string   `json:"lastTitle"`
	AsOf            string   `json:"asOf"`
	UpdatedAt       string   `json:"updatedAt"`
	ABSAScore       *float64 `json:"absa_score,omitempty"`
	DominantEvent   string   `json:"dominant_event,omitempty"`
	PropagatedScore *float64 `json:"propagated_score,omitempty"`
	Divergence      *float64 `json:"divergence,omitempty"`
	HighRiskCount   *int64   `json:"high_risk_count,omitempty"`
}

// OpenSymbols: latest-day per-symbol sentiment (PK symbol,as_of). If syms empty, top N by news_count for market.
func (s *Store) OpenSymbols(ctx context.Context, syms []string, market string, limit int) ([]OpenSymbol, string, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	if limit <= 0 {
		limit = 100
	}
	var asOf sql.NullString
	var q string
	var args []interface{}
	if len(syms) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(syms)), ",")
		q = `SELECT s.symbol, COALESCE(s.market,''), COALESCE(s.name,''), s.score, COALESCE(s.news_count,0), COALESCE(s.last_title,''), DATE_FORMAT(s.as_of,'%Y-%m-%d'), s.update_time
FROM algo_symbol_sentiment s JOIN (SELECT market,symbol,MAX(as_of) max_as_of FROM algo_symbol_sentiment WHERE (?='' OR UPPER(market)=?) AND symbol IN (` + ph + `) GROUP BY market,symbol) x ON x.market=s.market AND x.symbol=s.symbol AND x.max_as_of=s.as_of
WHERE (?='' OR UPPER(s.market)=?) ORDER BY s.news_count DESC LIMIT ?`
		args = append(args, market, market)
		for _, sym := range syms {
			args = append(args, sym)
		}
		args = append(args, market, market, limit)
		if err := s.db.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(as_of),'%Y-%m-%d') FROM algo_symbol_sentiment WHERE (?='' OR UPPER(market)=?)`, market, market).Scan(&asOf); err != nil {
			return nil, "", err
		}
	} else if market != "" {
		if err := s.db.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(as_of),'%Y-%m-%d') FROM algo_symbol_sentiment WHERE UPPER(market)=?`, market).Scan(&asOf); err != nil {
			return nil, "", err
		}
		if !asOf.Valid {
			return []OpenSymbol{}, "", nil
		}
		q = `SELECT symbol,COALESCE(market,''),COALESCE(name,''),score,COALESCE(news_count,0),COALESCE(last_title,''),DATE_FORMAT(as_of,'%Y-%m-%d'),update_time FROM algo_symbol_sentiment WHERE UPPER(market)=? AND as_of=? ORDER BY news_count DESC LIMIT ?`
		args = []interface{}{market, asOf.String, limit}
	} else {
		if err := s.db.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(as_of),'%Y-%m-%d') FROM algo_symbol_sentiment`).Scan(&asOf); err != nil {
			return nil, "", err
		}
		q = `SELECT s.symbol,COALESCE(s.market,''),COALESCE(s.name,''),s.score,COALESCE(s.news_count,0),COALESCE(s.last_title,''),DATE_FORMAT(s.as_of,'%Y-%m-%d'),s.update_time FROM algo_symbol_sentiment s JOIN (SELECT market,MAX(as_of) max_as_of FROM algo_symbol_sentiment GROUP BY market) x ON x.market=s.market AND x.max_as_of=s.as_of ORDER BY s.news_count DESC LIMIT ?`
		args = []interface{}{limit}
	}

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, asOf.String, err
	}
	defer rows.Close()
	out := []OpenSymbol{}
	for rows.Next() {
		var o OpenSymbol
		var sc sql.NullFloat64
		var ut sql.NullTime
		if err := rows.Scan(&o.Symbol, &o.Market, &o.Name, &sc, &o.NewsCount, &o.LastTitle, &o.AsOf, &ut); err != nil {
			return nil, asOf.String, err
		}
		o.Score = nf(sc)
		if ut.Valid {
			o.UpdatedAt = BJ(ut.Time)
		}
		var absa, propagated, divergence sql.NullFloat64
		var dominant sql.NullString
		var high sql.NullInt64
		if s.db.QueryRowContext(ctx, "SELECT absa_score,dominant_event,propagated_score,divergence,high_risk_count FROM algo_symbol_sentiment WHERE symbol=? AND UPPER(market)=? AND as_of=?", o.Symbol, strings.ToUpper(o.Market), o.AsOf).Scan(&absa, &dominant, &propagated, &divergence, &high) == nil {
			o.ABSAScore = nf(absa)
			o.PropagatedScore = nf(propagated)
			o.Divergence = nf(divergence)
			if dominant.Valid {
				o.DominantEvent = dominant.String
			}
			if high.Valid {
				x := high.Int64
				o.HighRiskCount = &x
			}
		}
		out = append(out, o)
	}
	return out, asOf.String, rows.Err()
}
