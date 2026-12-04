package influx

import (
	"context"
	"database/sql"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/kline"
)

// barSource is the MySQL (or test) kline store. Read paths must not call Influx.
type barSource interface {
	QueryDaily(ctx context.Context, market, symbol, start, stop string, limit *int) ([]klineread.Bar, error)
	QueryMinute(ctx context.Context, market, symbol, start, stop string, limit *int) ([]klineread.Bar, error)
}

type Client struct {
	src barSource
}

func New(_ *config.Config, db *sql.DB) *Client {
	return &Client{src: klineread.NewSQL(db)}
}

func NewWithSource(src barSource) *Client {
	return &Client{src: src}
}

func (c *Client) Close() {}

func (c *Client) QueryKlines(ctx context.Context, market, symbol, start, stop string, limit *int) ([]kline.Bar, error) {
	if c == nil || c.src == nil {
		return []kline.Bar{}, nil
	}
	bars, err := c.src.QueryDaily(ctx, market, symbol, start, stop, limit)
	if err != nil {
		return nil, err
	}
	return toKlineBars(bars), nil
}

func (c *Client) QueryMinuteKlines(ctx context.Context, market, symbol, start, stop string, limit *int) ([]kline.Bar, error) {
	if c == nil || c.src == nil {
		return []kline.Bar{}, nil
	}
	bars, err := c.src.QueryMinute(ctx, market, symbol, start, stop, limit)
	if err != nil {
		return nil, err
	}
	return toKlineBars(bars), nil
}

func scaledRawLimit(p string, limit *int) *int {
	if limit == nil || *limit <= 0 {
		return kline.DefaultLimit(p, limit)
	}
	raw := *limit
	switch kline.NormalizePeriod(p) {
	case "5min":
		raw = raw*5 + 5
	case "15min":
		raw = raw*15 + 15
	case "weekly":
		raw = raw*5 + 10
	case "monthly":
		raw = raw*23 + 31
	}
	if raw > 5000 {
		raw = 5000
	}
	return &raw
}

func trimToLimit(bars []kline.Bar, limit *int) []kline.Bar {
	if limit != nil && *limit > 0 && len(bars) > *limit {
		return bars[len(bars)-*limit:]
	}
	return bars
}

func (c *Client) GetKlineSeries(ctx context.Context, market, symbol, period, start, stop string, limit *int) ([]kline.Bar, error) {
	p := kline.NormalizePeriod(period)
	start = kline.DefaultRangeStart(p, start)
	lim := scaledRawLimit(p, limit)
	if kline.IsMinutePeriod(p) {
		bars, err := c.QueryMinuteKlines(ctx, market, symbol, start, stop, lim)
		if err != nil {
			return nil, err
		}
		if how := kline.MinuteResampleRule(p); how != "" && len(bars) > 0 {
			return trimToLimit(kline.ResampleMinuteBars(bars, how), limit), nil
		}
		return bars, nil
	}
	bars, err := c.QueryKlines(ctx, market, symbol, start, stop, lim)
	if err != nil {
		return nil, err
	}
	if how := kline.DailyResampleRule(p); how != "" {
		return trimToLimit(kline.ResampleDailyBars(bars, how), limit), nil
	}
	return bars, nil
}

func toKlineBars(in []klineread.Bar) []kline.Bar {
	out := make([]kline.Bar, 0, len(in))
	for _, b := range in {
		out = append(out, kline.Bar{
			Date: b.Date, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume,
		})
	}
	return out
}
