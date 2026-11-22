package jobs

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	userTradeRenewLua = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("PEXPIRE", KEYS[1], ARGV[2]) else return 0 end`
	userTradeDelLua   = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`
)

// acquireUserTradeLock 获取用户级分布式交易锁并启动后台续期协程；
// 调用方务必在退出前同步调用返回的 release()，以先停止续期再有界释放锁。
func acquireUserTradeLock(ctx context.Context, kv kvStore, userID int, ownerToken string) (bool, func(), error) {
	if kv == nil {
		return true, func() {}, nil
	}
	lockKey := userTradeLockKey(userID)
	acquired, err := kv.SetNX(ctx, lockKey, ownerToken, userTradeLockTTL).Result()
	if err != nil {
		return false, nil, fmt.Errorf("acquire user trade lock: %w", err)
	}
	if !acquired {
		return false, func() {}, nil
	}

	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(userTradeLockTTL / 3)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				rCtx, rCancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = kv.Eval(rCtx, userTradeRenewLua, []string{lockKey}, ownerToken, userTradeLockTTL.Milliseconds()).Err()
				rCancel()
			}
		}
	}()

	var once sync.Once
	release := func() {
		once.Do(func() {
			close(stopCh)
			wg.Wait()
			uCtx, uCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer uCancel()
			_ = kv.Eval(uCtx, userTradeDelLua, []string{lockKey}, ownerToken).Err()
		})
	}
	return true, release, nil
}
