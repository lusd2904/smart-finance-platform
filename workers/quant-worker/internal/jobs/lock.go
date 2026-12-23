package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	userTradeRenewLua = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("PEXPIRE", KEYS[1], ARGV[2]) else return 0 end`
	userTradeDelLua   = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`
)

// userTradeLockRenewInterval controls background lock renewal cadence; overridable in tests.
var userTradeLockRenewInterval = userTradeLockTTL / 3

// acquireUserTradeLock 获取用户级分布式交易锁并启动后台续期协程（Fail-Closed）。
// 返回派生的可取消 lockCtx：若续期失败或锁被释放/抢占，立即 cancel() 通知调用方停止下单；
// 调用方务必在退出前同步调用返回的 release()，以先停止续期再有界释放锁。
func acquireUserTradeLock(ctx context.Context, kv kvStore, userID int, ownerToken string) (context.Context, bool, func(), error) {
	if kv == nil {
		return nil, false, func() {}, errors.New("acquire user trade lock: redis store is nil (Fail-Closed)")
	}
	lockKey := userTradeLockKey(userID)
	acquired, err := kv.SetNX(ctx, lockKey, ownerToken, userTradeLockTTL).Result()
	if err != nil {
		return nil, false, func() {}, fmt.Errorf("acquire user trade lock: %w", err)
	}
	if !acquired {
		return nil, false, func() {}, nil
	}

	lockCtx, cancelLock := context.WithCancel(ctx)
	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		interval := userTradeLockRenewInterval
		if interval <= 0 {
			interval = userTradeLockTTL / 3
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-lockCtx.Done():
				return
			case <-ticker.C:
				rCtx, rCancel := context.WithTimeout(context.Background(), 2*time.Second)
				val, rerr := kv.Eval(rCtx, userTradeRenewLua, []string{lockKey}, ownerToken, userTradeLockTTL.Milliseconds()).Int64()
				rCancel()
				if rerr != nil || val == 0 {
					cancelLock()
					return
				}
			}
		}
	}()

	var once sync.Once
	release := func() {
		once.Do(func() {
			close(stopCh)
			wg.Wait()
			cancelLock()
			uCtx, uCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer uCancel()
			_ = kv.Eval(uCtx, userTradeDelLua, []string{lockKey}, ownerToken).Err()
		})
	}
	return lockCtx, true, release, nil
}
