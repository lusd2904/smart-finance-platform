package store

import (
	"context"
	"database/sql"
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
// Uses ix_analysis_status_time(status, create_time).
func (s *Store) OpenBatches(ctx context.Context, since time.Time, limit int, withText bool) ([]OpenBatch, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT analysis_id, create_time, news_count, COALESCE(title,''), COALESCE(us_direction,''), us_score, COALESCE(us_reason,''),
       hk_score, a_score, COALESCE(summary,''), COALESCE(risk_events,'')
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
		if err := rows.Scan(&b.ID, &ct, &b.NewsCount, &title, &b.USDirection, &us, &b.USReason, &hk, &a, &b.Summary, &b.RiskEvents); err != nil {
			return nil, err
		}
		b.t, b.Time, b.USScore, b.HKScore, b.AScore = ct, BJ(ct), nf(us), nf(hk), nf(a)
		b.Backfill = strings.HasPrefix(title, "补分析")
		if !withText {
			b.USReason, b.Summary, b.RiskEvents = "", "", ""
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

type OpenNews struct {
	ID       int64  `json:"id"`
	Source   string `json:"source"`
	Title    string `json:"title"`
	URL      string `json:"url,omitempty"`
	PubTime  string `json:"pubTime"`
	Analyzed bool   `json:"analyzed"`
}

// OpenNews: news with pub_time >= since (ix_news_pub_time), newest first, ≤limit.
func (s *Store) OpenNewsSince(ctx context.Context, since time.Time, limit int) ([]OpenNews, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT news_id, COALESCE(source,''), COALESCE(title,''), COALESCE(url,''), pub_time, COALESCE(analyzed,'0')
FROM sentiment_news WHERE pub_time >= ? AND pub_time <= ? ORDER BY pub_time DESC LIMIT ?`, since.UTC(), time.Now().UTC().Add(10*time.Minute), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenNews
	for rows.Next() {
		var n OpenNews
		var pt time.Time
		var an string
		if err := rows.Scan(&n.ID, &n.Source, &n.Title, &n.URL, &pt, &an); err != nil {
			return nil, err
		}
		n.PubTime, n.Analyzed = BJ(pt), an == "1"
		out = append(out, n)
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
	Symbol    string   `json:"symbol"`
	Market    string   `json:"market"`
	Name      string   `json:"name"`
	Score     *float64 `json:"score"`
	NewsCount int      `json:"newsCount"`
	LastTitle string   `json:"lastTitle"`
	AsOf      string   `json:"asOf"`
	UpdatedAt string   `json:"updatedAt"`
}

// OpenSymbols: latest-day per-symbol sentiment (PK symbol,as_of). If syms empty, top N by news_count for market.
func (s *Store) OpenSymbols(ctx context.Context, syms []string, market string, limit int) ([]OpenSymbol, string, error) {
	var asOf sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(as_of),'%Y-%m-%d') FROM algo_symbol_sentiment`).Scan(&asOf); err != nil {
		return nil, "", err
	}
	if !asOf.Valid {
		return []OpenSymbol{}, "", nil
	}
	var q string
	args := []interface{}{asOf.String}
	if len(syms) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(syms)), ",")
		q = `SELECT symbol, COALESCE(market,''), COALESCE(name,''), score, COALESCE(news_count,0), COALESCE(last_title,''), DATE_FORMAT(as_of,'%Y-%m-%d'), update_time
FROM algo_symbol_sentiment WHERE as_of=? AND symbol IN (` + ph + `)`
		for _, x := range syms {
			args = append(args, x)
		}
	} else {
		q = `SELECT symbol, COALESCE(market,''), COALESCE(name,''), score, COALESCE(news_count,0), COALESCE(last_title,''), DATE_FORMAT(as_of,'%Y-%m-%d'), update_time
FROM algo_symbol_sentiment WHERE as_of=? AND (?='' OR market=?) ORDER BY news_count DESC LIMIT ?`
		args = append(args, market, market, limit)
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
		out = append(out, o)
	}
	return out, asOf.String, rows.Err()
}
