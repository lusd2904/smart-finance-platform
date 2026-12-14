package jobs

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestClassifyLiquidity(t *testing.T) {
	for _, tc := range []struct {
		name      string
		avg       float64
		n         int
		threshold float64
		want      string
	}{
		{"无成交额数据", 0, 0, 2_000_000, "missingLiquidity"},
		{"无样本即使均值非零", 3_000_000, 0, 2_000_000, "missingLiquidity"},
		{"均值为零", 0, 20, 2_000_000, "missingLiquidity"},
		{"均值为负", -1, 20, 2_000_000, "missingLiquidity"},
		{"低于阈值", 1_999_999, 20, 2_000_000, "lowLiquidity"},
		{"等于阈值", 2_000_000, 20, 2_000_000, ""},
		{"高于阈值", 3_000_000, 20, 2_000_000, ""},
		{"未启用且缺数据", 0, 0, 0, ""},
		{"未启用且有数据", 1, 20, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filteredOut := map[string]int{"missingLiquidity": 0, "lowLiquidity": 0}
			reason := classifyLiquidity(tc.avg, tc.n, tc.threshold)
			if reason != tc.want {
				t.Fatalf("过滤原因=%q，期望=%q", reason, tc.want)
			}
			if reason != "" {
				filteredOut[reason]++
			}
			for _, key := range []string{"missingLiquidity", "lowLiquidity"} {
				want := 0
				if key == tc.want {
					want = 1
				}
				if filteredOut[key] != want {
					t.Fatalf("%s=%d，期望=%d", key, filteredOut[key], want)
				}
			}
		})
	}
}

func TestLoadPickedSymbolNewsConcurrentOrdered(t *testing.T) {
	const count = pickNewsConcurrency*2 + 1
	picked := make([]map[string]interface{}, count)
	want := make([]map[string]interface{}, count)
	gates := make([]chan struct{}, count)
	for i := range picked {
		picked[i] = map[string]interface{}{"symbol": strconv.Itoa(i), "name": fmt.Sprintf("名称%d", i)}
		want[i] = map[string]interface{}{"symbol": strconv.Itoa(i), "score": float64(i)}
		gates[i] = make(chan struct{})
	}
	// 保留空 bundle 的字段/切片类型以及注入函数返回的 nil。
	var svc *Service
	want[count-2] = svc.loadSymbolNewsBundle(context.Background(), "US", "EMPTY", "空新闻", "")
	want[count-1] = nil
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan int, count)
	finished := make(chan int, count)
	errs := make(chan string, count)
	done := make(chan struct{})
	go func() {
		defer close(done)
		loadPickedSymbolNews(ctx, picked, func(ctx context.Context, symbol, name string) map[string]interface{} {
			i, err := strconv.Atoi(symbol)
			if err != nil || name != fmt.Sprintf("名称%d", i) {
				errs <- fmt.Sprintf("错误参数：%q %q", symbol, name)
				return nil
			}
			started <- i
			select {
			case <-gates[i]:
			case <-ctx.Done():
				return emptySymbolNewsBundle()
			}
			finished <- i
			return want[i]
		})
	}()
	for i := 0; i < pickNewsConcurrency; i++ {
		select {
		case index := <-started:
			if index >= pickNewsConcurrency {
				t.Fatalf("首批不应启动下标 %d", index)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("新闻加载未并发启动")
		}
	}
	select {
	case index := <-started:
		t.Fatalf("超过并发上限，提前启动下标 %d", index)
	default:
	}
	// 首批倒序完成，后续批次在各自 gate 上等待。
	for i := pickNewsConcurrency - 1; i >= 0; i-- {
		close(gates[i])
		select {
		case got := <-finished:
			if got != i {
				t.Fatalf("完成下标=%d，期望=%d", got, i)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("已放行的新闻加载未完成")
		}
	}
	for i := pickNewsConcurrency; i < count; i++ {
		close(gates[i])
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("新闻加载挂起")
	}
	select {
	case err := <-errs:
		t.Fatal(err)
	default:
	}
	if len(started) != count-pickNewsConcurrency || len(finished) != count-pickNewsConcurrency {
		t.Fatal("部分标的未加载或被重复加载")
	}
	for i, row := range picked {
		if row["symbol"] != strconv.Itoa(i) || !reflect.DeepEqual(row["symbolNews"], want[i]) {
			t.Fatalf("下标 %d 结果不一致：%#v，期望=%#v", i, row, want[i])
		}
	}
}

func TestLoadPickedSymbolNewsCancellation(t *testing.T) {
	for _, preCanceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("预先取消=%v", preCanceled), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			picked := make([]map[string]interface{}, pickNewsConcurrency*3)
			for i := range picked {
				picked[i] = map[string]interface{}{"symbol": strconv.Itoa(i)}
			}
			started := make(chan struct{}, len(picked))
			if preCanceled {
				cancel()
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				loadPickedSymbolNews(ctx, picked, func(ctx context.Context, _, _ string) map[string]interface{} {
					started <- struct{}{}
					<-ctx.Done()
					return emptySymbolNewsBundle()
				})
			}()
			if !preCanceled {
				for i := 0; i < pickNewsConcurrency; i++ {
					select {
					case <-started:
					case <-time.After(5 * time.Second):
						t.Fatal("首批加载未启动")
					}
				}
				cancel()
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("ctx 取消后仍挂起")
			}
			if len(started) != 0 {
				t.Fatal("ctx 取消后启动了新加载")
			}
			for i, row := range picked {
				if !reflect.DeepEqual(row["symbolNews"], emptySymbolNewsBundle()) {
					t.Fatalf("下标 %d 未保留空新闻值：%#v", i, row)
				}
			}
		})
	}
}

func TestLoadPickedSymbolNewsSharedRow(t *testing.T) {
	row := map[string]interface{}{"symbol": "SHARED", "name": "共享行"}
	picked := make([]map[string]interface{}, pickNewsConcurrency*3)
	for i := range picked {
		picked[i] = row
	}
	var mu sync.Mutex
	calls := 0
	loadPickedSymbolNews(context.Background(), picked, func(context.Context, string, string) map[string]interface{} {
		mu.Lock()
		calls++
		mu.Unlock()
		return map[string]interface{}{"lastTitle": "共享行新闻"}
	})
	if calls != len(picked) || !reflect.DeepEqual(row["symbolNews"], map[string]interface{}{"lastTitle": "共享行新闻"}) {
		t.Fatalf("共享行结果不一致：调用=%d，行=%#v", calls, row)
	}
}
