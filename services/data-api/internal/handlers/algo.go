package handlers

// 2026-11-01 算法结果只读接口：全部读 sfp-algo 预计算的 algo_* 表，不做实时计算。

import (
	"database/sql"
	"log/slog"
	"net/http"
	"strings"
)

func algoRows(r *http.Request, db *sql.DB, query string, args ...interface{}) ([]map[string]interface{}, error) {
	rs, err := db.QueryContext(r.Context(), query, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	cols, _ := rs.Columns()
	out := []map[string]interface{}{}
	for rs.Next() {
		vals := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]interface{}, len(cols))
		for i, c := range cols {
			switch v := vals[i].(type) {
			case []byte:
				m[c] = string(v)
			default:
				m[c] = v
			}
		}
		out = append(out, m)
	}
	return out, rs.Err()
}

func algoMarket(v string) string {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "US", "HK", "CN":
		return strings.ToUpper(strings.TrimSpace(v))
	}
	return ""
}

func (s *Server) algoReply(w http.ResponseWriter, r *http.Request, query string, args ...interface{}) {
	rows, err := algoRows(r, s.DB.SQL(), query, args...)
	if err != nil {
		slog.Error("algo query failed", "path", r.URL.Path, "err", err)
		rows = []map[string]interface{}{}
	}
	Success(w, rows)
}

// GET /market/algo/backtest[?market=US]
func (s *Server) AlgoBacktest(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	s.algoReply(w, r, `SELECT market, recommendation, horizon, version, n, hit_rate AS hitRate, avg_ret AS avgRet, avg_excess AS avgExcess,
median_ret AS medianRet, profit_loss_ratio AS profitLossRatio, ret_std AS retStd, excess_ir AS excessIr,
DATE_FORMAT(DATE_ADD(update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime
FROM algo_pick_backtest_summary WHERE (?='' OR market=?) ORDER BY version DESC, market, horizon, n DESC`, m, m)
}

// GET /market/algo/sentiment-corr[?market=US]
func (s *Server) AlgoSentimentCorr(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	s.algoReply(w, r, `SELECT market, window_days AS windowDays, n, corr_same AS corrSame, corr_next AS corrNext,
hit_next AS hitNext, spearman_same AS spearmanSame, spearman_next AS spearmanNext,
t_stat_same AS tStatSame, t_stat_next AS tStatNext,
DATE_FORMAT(DATE_ADD(update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime
FROM algo_sentiment_price_corr WHERE (?='' OR market=?) ORDER BY market, window_days`, m, m)
}

// GET /market/algo/symbol-sentiment?symbol=AAPL  或  ?market=US&limit=20（按热度取前 N）
func (s *Server) AlgoSymbolSentiment(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if sym := strings.TrimSpace(q.Get("symbol")); sym != "" {
		s.algoReply(w, r, `SELECT symbol, market, name, score, news_count AS newsCount, last_title AS lastTitle, DATE_FORMAT(as_of,'%Y-%m-%d') AS asOf
FROM algo_symbol_sentiment WHERE symbol=? ORDER BY as_of DESC LIMIT 1`, sym)
		return
	}
	m := algoMarket(q.Get("market"))
	limit := intQuery(q.Get("limit"), 30)
	if limit < 1 {
		limit = 1
	} else if limit > 100 {
		limit = 100
	}
	s.algoReply(w, r, `SELECT symbol, market, name, score, news_count AS newsCount, last_title AS lastTitle, DATE_FORMAT(as_of,'%Y-%m-%d') AS asOf
FROM algo_symbol_sentiment WHERE as_of=(SELECT MAX(as_of) FROM algo_symbol_sentiment) AND (?='' OR market=?) ORDER BY news_count DESC LIMIT ?`, m, m, limit)
}

// GET /market/algo/events
func (s *Server) AlgoEvents(w http.ResponseWriter, r *http.Request) {
	s.algoReply(w, r, `SELECT symbol, market, name, DATE_FORMAT(day,'%Y-%m-%d') AS day, news_count AS newsCount, baseline, ratio, sample_title AS sampleTitle
FROM algo_news_event WHERE day >= DATE_SUB(CURDATE(), INTERVAL 7 DAY) ORDER BY day DESC, ratio DESC LIMIT 50`)
}

// GET /market/algo/heat-anomaly[?market=CN]
func (s *Server) AlgoHeatAnomaly(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	s.algoReply(w, r, `SELECT a.market, a.trade_date AS tradeDate, a.symbol, a.name, a.change_pct AS changePct, a.volume_ratio AS volumeRatio, a.turnover, a.turnover_z AS turnoverZ, a.score
FROM algo_heat_anomaly a JOIN (SELECT market, MAX(trade_date) d FROM algo_heat_anomaly GROUP BY market) t ON t.market=a.market AND t.d=a.trade_date
WHERE (?='' OR a.market=?) ORDER BY a.score DESC LIMIT 50`, m, m)
}

// GET /market/algo/rating-changes[?symbol=]
func (s *Server) AlgoRatingChanges(w http.ResponseWriter, r *http.Request) {
	sym := strings.TrimSpace(r.URL.Query().Get("symbol"))
	s.algoReply(w, r, `SELECT symbol, version_no AS versionNo, old_rating AS oldRating, new_rating AS newRating, old_score AS oldScore, new_score AS newScore, direction,
DATE_FORMAT(DATE_ADD(change_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS changeTime
FROM algo_rating_change WHERE (?='' OR symbol=?) ORDER BY change_time DESC LIMIT 50`, sym, sym)
}
