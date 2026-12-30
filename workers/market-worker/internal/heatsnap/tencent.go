package heatsnap

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
)

var httpClient = &http.Client{Timeout: 20 * time.Second}

// Quote is one parsed Tencent qt.gtimg.cn row. Units are normalised to the
// listing currency (amount, market cap) and shares/lots as the vendor gives.
type Quote struct {
	Code         string
	Name         string
	Last         float64
	PrevClose    float64
	Open         float64
	High         float64
	Low          float64
	Volume       float64
	ChangePct    *float64
	Amount       *float64
	TurnoverRate *float64
	PE           *float64
	PB           *float64
	Amplitude    *float64
	MarketCap    *float64
	VolumeRatio  *float64
	LimitUp      float64
	LimitDown    float64
	QuoteTime    string
	TradeDate    string
}

// tencentCode maps an instrument symbol to the Tencent qt code.
func tencentCode(market, symbol string) string {
	s := strings.ToUpper(strings.TrimSpace(symbol))
	switch market {
	case "CN":
		s = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(s, ".SH"), ".SZ"), ".BJ")
		if len(s) != 6 {
			return ""
		}
		switch {
		case strings.HasPrefix(s, "920") || strings.HasPrefix(s, "4") || strings.HasPrefix(s, "8"):
			return "bj" + s
		case strings.HasPrefix(s, "6") || strings.HasPrefix(s, "9"):
			return "sh" + s
		case strings.HasPrefix(s, "0") || strings.HasPrefix(s, "3") || strings.HasPrefix(s, "2"):
			return "sz" + s
		}
		return ""
	case "HK":
		s = strings.TrimSuffix(s, ".HK")
		if s == "" {
			return ""
		}
		for len(s) < 5 {
			s = "0" + s
		}
		return "hk" + s
	default:
		if s == "" || strings.HasPrefix(s, "^") {
			return ""
		}
		return "us" + s
	}
}

const quoteFetchTimeout = 3 * time.Minute

func fetchQuotes(ctx context.Context, codes []string) map[string]Quote {
	out := map[string]Quote{}
	fetchCtx, cancel := context.WithTimeout(ctx, quoteFetchTimeout)
	defer cancel()
	var mu sync.Mutex
	batches := [][]string{}
	for i := 0; i < len(codes); i += 60 {
		j := i + 60
		if j > len(codes) {
			j = len(codes)
		}
		batches = append(batches, codes[i:j])
	}
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
batchLoop:
	for _, b := range batches {
		select {
		case <-fetchCtx.Done():
			break batchLoop
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(b []string) {
			defer wg.Done()
			defer func() { <-sem }()
			var text string
			var err error
			for attempt := 0; attempt < 3; attempt++ {
				text, err = getTencent(fetchCtx, b)
				if err == nil {
					break
				}
				if ctxutil.Sleep(fetchCtx, time.Duration(500*(attempt+1))*time.Millisecond) != nil {
					return
				}
			}
			if err != nil {
				return
			}
			rows := parseTencent(text)
			mu.Lock()
			for k, v := range rows {
				out[k] = v
			}
			mu.Unlock()
		}(b)
	}
	wg.Wait()
	return out
}

func getTencent(ctx context.Context, codes []string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://qt.gtimg.cn/utf8/q="+strings.Join(codes, ","), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Referer", "https://gu.qq.com/")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("tencent status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func fptr(s string) *float64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &v
}

func fval(s string) float64 {
	if p := fptr(s); p != nil {
		return *p
	}
	return 0
}

func at(f []string, i int) string {
	if i < len(f) {
		return f[i]
	}
	return ""
}

func posPtr(p *float64) *float64 {
	if p == nil || *p <= 0 {
		return nil
	}
	return p
}

func scale(p *float64, k float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p * k
	return &v
}

func parseTencent(text string) map[string]Quote {
	out := map[string]Quote{}
	for _, line := range strings.Split(text, ";") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "v_") {
			continue
		}
		eq := strings.Index(line, "=\"")
		if eq < 0 {
			continue
		}
		code := line[2:eq]
		body := strings.TrimSuffix(line[eq+2:], "\"")
		f := strings.Split(body, "~")
		if len(f) < 46 {
			continue
		}
		q := Quote{
			Code: code, Name: at(f, 1),
			Last: fval(at(f, 3)), PrevClose: fval(at(f, 4)), Open: fval(at(f, 5)), Volume: fval(at(f, 6)),
			High: fval(at(f, 33)), Low: fval(at(f, 34)),
			ChangePct: fptr(at(f, 32)), PE: fptr(at(f, 39)), Amplitude: fptr(at(f, 43)),
			QuoteTime: at(f, 30),
		}
		switch {
		case strings.HasPrefix(code, "sh"), strings.HasPrefix(code, "sz"), strings.HasPrefix(code, "bj"):
			q.Amount = scale(fptr(at(f, 37)), 1e4) // 万元
			q.TurnoverRate = fptr(at(f, 38))
			q.MarketCap = scale(posPtr(fptr(at(f, 45))), 1e8) // 亿
			q.PB = fptr(at(f, 46))
			q.LimitUp = fval(at(f, 47))
			q.LimitDown = fval(at(f, 48))
			q.VolumeRatio = posPtr(fptr(at(f, 49)))
		case strings.HasPrefix(code, "hk"):
			q.Amount = fptr(at(f, 37))
			q.MarketCap = scale(posPtr(fptr(at(f, 44))), 1e8)
			q.VolumeRatio = posPtr(fptr(at(f, 50)))
			q.PB = fptr(at(f, 58))
			q.TurnoverRate = fptr(at(f, 59))
		default: // us
			q.Amount = fptr(at(f, 37))
			q.TurnoverRate = fptr(at(f, 38))
			q.MarketCap = scale(posPtr(fptr(at(f, 45))), 1e8)
			q.PB = fptr(at(f, 51))
		}
		q.TradeDate = quoteDate(q.QuoteTime)
		out[code] = q
	}
	return out
}

// quoteDate extracts YYYY-MM-DD from Tencent time formats:
// 20261028161454 / 2026/10/28 16:08:30 / 2026-10-28 13:04:40.
func quoteDate(t string) string {
	t = strings.TrimSpace(t)
	if len(t) >= 8 && !strings.ContainsAny(t[:8], "/-") {
		return t[0:4] + "-" + t[4:6] + "-" + t[6:8]
	}
	if len(t) >= 10 {
		return strings.ReplaceAll(t[:10], "/", "-")
	}
	return ""
}
