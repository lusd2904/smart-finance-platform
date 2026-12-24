package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/influx"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/queue"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/timeutil"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

const (
	validProfiles         = "conservative|balanced|aggressive"
	backtestMinBars       = 40
	backtestMinDays       = 60
	tradingDays           = 252
	minReturns            = 20
	maxPositionsTearsheet = 20
)

type Service struct {
	Repo             *Repo
	Influx           *influx.Client
	Queue            *queue.Enqueuer
	Broker           tradeexec.Broker
	Redis            *redis.Client
	BarkHTTPClient   *http.Client
	FeishuHTTPClient *http.Client
	CredentialKey    string
	JWTSecret        string
	AppEnv           string
}

func (s *Service) ListNotifications(ctx context.Context, userID, limit int) ([]map[string]interface{}, error) {
	rows, err := s.Repo.ListNotifications(ctx, userID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		out = append(out, map[string]interface{}{
			"id": r.ID, "title": r.Title, "content": r.Content,
			"level": r.Level, "category": r.Category, "read": r.Read, "createTime": r.CreateTime,
		})
	}
	return out, nil
}

func (s *Service) MarkNotificationRead(ctx context.Context, userID int, noticeID *int) (map[string]interface{}, error) {
	n, err := s.Repo.MarkNotificationsRead(ctx, userID, noticeID)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{"updated": n}, nil
}

func (s *Service) ListNotices(ctx context.Context, userID, limit int) ([]map[string]interface{}, error) {
	return s.ListNotifications(ctx, userID, limit)
}

func (s *Service) MarkNoticeRead(ctx context.Context, userID int, noticeID *int) error {
	_, err := s.Repo.MarkNotificationsRead(ctx, userID, noticeID)
	return err
}

func (s *Service) HistoryCoverage(ctx context.Context) (map[string]interface{}, error) {
	instruments, err := s.Repo.ListCoverageInstruments(ctx)
	if err != nil {
		return nil, err
	}
	var latestMap map[string]string
	if s.Repo != nil && s.Repo.DB != nil {
		latestMap, err = s.Repo.LatestDailyDatesMap(ctx)
		if err != nil {
			latestMap = nil
		}
	}
	items := make([]map[string]interface{}, 0, len(instruments))
	covered := 0
	for _, inst := range instruments {
		latest := ""
		if latestMap != nil {
			mkt := strings.ToUpper(strings.TrimSpace(inst.Market))
			sym := strings.ToUpper(strings.TrimSpace(inst.Symbol))
			latest = latestMap[mkt+"|"+sym]
			if latest == "" {
				code, parsedMkt := tradeexec.ParseSymbolMarket(sym, mkt)
				if code != "" {
					latest = latestMap[parsedMkt+"|"+strings.ToUpper(code)]
				}
			}
		} else if s.Influx != nil {
			latest, _ = s.Influx.LatestDate(ctx, inst.Market, inst.Symbol)
		}
		ok := latest != ""
		if ok {
			covered++
		}
		items = append(items, map[string]interface{}{
			"symbol": inst.Symbol, "name": inst.Name, "market": inst.Market, "category": inst.Category,
			"latestDate": latest, "covered": ok, "status": map[bool]string{true: "ok", false: "missing"}[ok],
		})
	}
	total := len(items)
	pct := 0.0
	if total > 0 {
		pct = math.Round(float64(covered)/float64(total)*1000) / 10
	}
	return map[string]interface{}{
		"total": total, "covered": covered, "missing": total - covered,
		"coveragePct": pct, "items": items,
	}, nil
}

func parseJSONMap(raw string) map[string]interface{} {
	var out map[string]interface{}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		return map[string]interface{}{}
	}
	return out
}

func parseJSON(raw string) interface{} {
	if strings.TrimSpace(raw) == "" {
		return map[string]interface{}{}
	}
	var out interface{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []interface{}{}
	}
	return out
}

func str(v interface{}) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func strOr(v interface{}, fallback string) string {
	s := str(v)
	if s == "" {
		return fallback
	}
	return s
}

func num(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return 0
	}
}

func intNum(v interface{}) int {
	return int(num(v))
}

func flag(v interface{}) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "1"
		}
	case string:
		if strings.EqualFold(x, "true") || x == "1" {
			return "1"
		}
	case float64:
		if x != 0 {
			return "1"
		}
	}
	return "0"
}

func nullableString(v sql.NullString) interface{} {
	if v.Valid {
		return v.String
	}
	return nil
}

func nullableInt64(v sql.NullInt64) interface{} {
	if v.Valid {
		return v.Int64
	}
	return nil
}

func nullableFloat64(v sql.NullFloat64) interface{} {
	if v.Valid {
		return v.Float64
	}
	return nil
}

func formatSQLTime(v sql.NullTime) interface{} {
	if v.Valid {
		return timeutil.FormatBeijing(v.Time)
	}
	return nil
}

func formatNullableTime(t sql.NullTime) string {
	if t.Valid {
		return timeutil.FormatBeijing(t.Time)
	}
	return ""
}
