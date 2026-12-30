package heatsnap

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
)

type klineBar struct {
	Date                  string
	Close, High, Low, Vol float64
}

// fetchTencentKline gets n daily qfq bars for one Tencent code (CN only; DB
// daily history for CN only covers ~400 symbols).
func fetchTencentKline(ctx context.Context, code string, n int) ([]klineBar, error) {
	url := fmt.Sprintf("https://web.ifzq.gtimg.cn/appstock/app/fqkline/get?param=%s,day,,,%d,qfq", code, n)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Referer", "https://gu.qq.com/")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var out struct {
		Data map[string]map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	d := out.Data[code]
	if d == nil {
		return nil, nil
	}
	arr := d["qfqday"]
	if len(arr) == 0 {
		arr = d["day"]
	}
	var rows [][]any
	_ = json.Unmarshal(arr, &rows)
	bars := make([]klineBar, 0, len(rows))
	for _, r := range rows {
		if len(r) < 6 {
			continue
		}
		ds, _ := r[0].(string)
		f := func(i int) float64 {
			s, _ := r[i].(string)
			v, _ := strconv.ParseFloat(s, 64)
			return v
		}
		// [date, open, close, high, low, volume]
		b := klineBar{Date: ds, Close: f(2), High: f(3), Low: f(4), Vol: f(5)}
		if b.Close > 0 {
			bars = append(bars, b)
		}
	}
	return bars, nil
}

const klineFetchTimeout = 3 * time.Minute

func fetchKlines(ctx context.Context, codes map[string]string, n int) map[string][]klineBar {
	out := map[string][]klineBar{}
	fetchCtx, cancel := context.WithTimeout(ctx, klineFetchTimeout)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	var failStreak int32
codeLoop:
	for sym, code := range codes {
		// Tencent's WAF answers 501 once it dislikes us; stop instead of
		// hammering it for thousands of symbols.
		if atomic.LoadInt32(&failStreak) >= 20 {
			break
		}
		select {
		case <-fetchCtx.Done():
			break codeLoop
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(sym, code string) {
			defer wg.Done()
			defer func() { <-sem }()
			for attempt := 0; attempt < 2; attempt++ {
				bars, err := fetchTencentKline(fetchCtx, code, n)
				if err == nil {
					atomic.StoreInt32(&failStreak, 0)
					if len(bars) > 0 {
						mu.Lock()
						out[sym] = bars
						mu.Unlock()
					}
					return
				}
				if ctxutil.Sleep(fetchCtx, time.Duration(attempt+1)*500*time.Millisecond) != nil {
					return
				}
			}
			atomic.AddInt32(&failStreak, 1)
		}(sym, code)
	}
	wg.Wait()
	return out
}
