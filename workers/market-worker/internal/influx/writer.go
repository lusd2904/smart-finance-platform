package influx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/config"
)

type Writer struct {
	cfg     config.Config
	client  *http.Client
	enabled bool
}

type Bar struct {
	Symbol    string
	TradeDate time.Time
	Open      float64
	High      float64
	Low       float64
	Close     float64
	Volume    float64
}

func NewWriter(cfg config.Config) (*Writer, error) {
	url := strings.TrimSpace(cfg.InfluxURL)
	enabled := strings.TrimSpace(cfg.InfluxToken) != "" && url != "" && !strings.EqualFold(url, "off")
	return &Writer{
		cfg:     cfg,
		client:  &http.Client{Timeout: 45 * time.Second},
		enabled: enabled,
	}, nil
}

func (w *Writer) Close() {}

// WriteDaily writes daily_kline to Influx (best-effort companion).
// MySQL market_price_history_daily is the read source of truth; this writer
// stays until Influx is shut down and must not block MySQL upserts.
func (w *Writer) WriteDaily(ctx context.Context, market string, rows []Bar) (int, error) {
	return w.write(ctx, market, "daily_kline", rows)
}

// WriteMinute writes minute_kline to Influx (best-effort companion).
// MySQL market_price_history_minute is the read source of truth; this writer
// stays until Influx is shut down and must not block MySQL upserts.
func (w *Writer) WriteMinute(ctx context.Context, market string, rows []Bar) (int, error) {
	return w.write(ctx, market, "minute_kline", rows)
}

func (w *Writer) write(ctx context.Context, market, measurement string, rows []Bar) (int, error) {
	if w == nil || !w.enabled || len(rows) == 0 || strings.EqualFold(strings.TrimSpace(w.cfg.InfluxURL), "off") {
		return 0, nil // Influx is optional/retired by default: MySQL is the source of truth
	}
	bucket := w.cfg.BucketForMarket(market)
	mkt := strings.ToUpper(market)
	var buf bytes.Buffer
	for _, row := range rows {
		ts := row.TradeDate.Unix()
		line := fmt.Sprintf(
			"%s,symbol=%s,market=%s open=%f,high=%f,low=%f,close=%f,volume=%f %d\n",
			measurement,
			escapeTag(row.Symbol),
			escapeTag(mkt),
			row.Open, row.High, row.Low, row.Close, row.Volume,
			ts,
		)
		buf.WriteString(line)
	}
	endpoint := fmt.Sprintf("%s/api/v2/write?org=%s&bucket=%s&precision=s",
		strings.TrimRight(w.cfg.InfluxURL, "/"),
		urlEscape(w.cfg.InfluxOrg),
		urlEscape(bucket),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(buf.Bytes()))
	if err != nil {
		slog.Warn("influx build request failed (non-fatal)", "measurement", measurement, "market", mkt, "err", err)
		return 0, nil
	}
	req.Header.Set("Authorization", "Token "+w.cfg.InfluxToken)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := w.client.Do(req)
	if err != nil {
		slog.Warn("influx write failed (non-fatal)", "measurement", measurement, "market", mkt, "err", err)
		return 0, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		slog.Warn("influx write non-2xx (non-fatal)", "measurement", measurement, "market", mkt, "status", resp.StatusCode, "body", string(body))
		return 0, nil
	}
	return len(rows), nil
}

func escapeTag(v string) string {
	return strings.NewReplacer(",", "\\,", " ", "\\ ", "=", "\\=").Replace(v)
}

func urlEscape(v string) string {
	return strings.ReplaceAll(v, " ", "%20")
}

func ParseDate(s string) (time.Time, error) {
	text := strings.TrimSpace(s)
	if len(text) >= 10 {
		text = text[:10]
	}
	return time.Parse("2006-01-02", text)
}

func ParseMinute(s string) (time.Time, error) {
	text := strings.TrimSpace(strings.ReplaceAll(s, "T", " "))
	if len(text) >= 19 {
		return time.Parse("2006-01-02 15:04:05", text[:19])
	}
	if len(text) >= 16 {
		return time.Parse("2006-01-02 15:04", text[:16])
	}
	return time.Time{}, fmt.Errorf("invalid minute timestamp: %s", s)
}
