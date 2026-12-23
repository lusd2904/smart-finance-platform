package jobs

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

const StopLossPct = -8.0

type KlineCloseFn func(ctx context.Context, market string, symbols []string) (map[string]float64, error)

func RunPositionMonitor(ctx context.Context, repo *Repo, broker tradeexec.Broker, rdb *redis.Client, keys EncKeys, kline KlineCloseFn) (map[string]interface{}, error) {
	return runPositionMonitorWithStore(ctx, repo, broker, wrapRedis(rdb), keys, kline, time.Now())
}

func runPositionMonitorWithStore(ctx context.Context, repo *Repo, broker tradeexec.Broker, kv kvStore, keys EncKeys, kline KlineCloseFn, now time.Time) (map[string]interface{}, error) {
	userIDs, err := repo.ListConfiguredUserIDs(ctx)
	if err != nil {
		return nil, err
	}
	asOf := tradeexec.BeijingNow()
	if len(userIDs) == 0 {
		payload := map[string]interface{}{
			"configured": false,
			"message":    "没有已配置长桥的账户，跳过持仓监控",
			"alerts":     []interface{}{},
			"asOf":       asOf,
		}
		_ = putScheduledKV(ctx, kv, "positions", payload)
		return payload, nil
	}

	halt, haltErr := readHaltFailClosedWithRepo(ctx, kv, repo)
	haltMsg := tradeexec.HaltBlockReason(halt)
	if haltErr != nil && haltMsg == "" {
		haltMsg = "停机状态校验异常(Fail-Closed)，已阻断止损卖出"
	}

	var alerts []map[string]interface{}
	sold := 0
	unknownCount := 0
	positionCount := 0
	for _, uid := range userIDs {
		uPosCount, uSold, uUnknown, uAlerts := monitorUserPositions(ctx, repo, broker, kv, keys, kline, uid, haltMsg, now)
		positionCount += uPosCount
		sold += uSold
		unknownCount += uUnknown
		alerts = append(alerts, uAlerts...)
	}
	payload := map[string]interface{}{
		"configured":   true,
		"count":        positionCount,
		"alertCount":   len(alerts),
		"soldCount":    sold,
		"unknownCount": unknownCount,
		"alerts":       alerts,
		"asOf":         asOf,
	}
	_ = repo.InsertReadmodel(ctx, "positions", payload)
	_ = putScheduledKV(ctx, kv, "positions", payload)
	return map[string]interface{}{
		"configured":   true,
		"count":        positionCount,
		"alertCount":   len(alerts),
		"soldCount":    sold,
		"unknownCount": unknownCount,
	}, nil
}

func monitorUserPositions(
	ctx context.Context,
	repo *Repo,
	broker tradeexec.Broker,
	kv kvStore,
	keys EncKeys,
	kline KlineCloseFn,
	uid int,
	haltMsg string,
	now time.Time,
) (posCount, sold, unknownCount int, alerts []map[string]interface{}) {
	// FIX 2026-11-22 (T1) + ARCH-01: 全局未停机时检查用户级停机键（Redis + MySQL 真源 Fail-Closed）。
	userHaltMsg := haltMsg
	if userHaltMsg == "" {
		uh, uerr := readHaltFailClosedWithRepo(ctx, kv, repo, uid)
		userHaltMsg = tradeexec.HaltBlockReason(uh)
		if uerr != nil && userHaltMsg == "" {
			userHaltMsg = "停机状态校验异常(Fail-Closed)，已阻断止损卖出"
		}
	}
	settings := repo.LoadSettings(ctx, uid)
	creds, err := repo.LoadCreds(ctx, uid, keys.CredentialKey, keys.JWTSecret, keys.AppEnv)
	if err != nil || !creds.Configured() {
		return 0, 0, 0, nil
	}

	// D1-06: 先获取用户级分布式交易锁，再拉取 Positions 与 TodayOrders，彻底消除 TOCTOU 竞态。
	workCtx := ctx
	var todayOrders []tradeexec.Order
	var ordErr error
	var releaseLock func()
	lockBusy := false
	if settings.AutoTradeEnabled && userHaltMsg == "" {
		lctx, acquired, rel, lerr := acquireUserTradeLock(ctx, kv, uid, fmt.Sprintf("sl_%d_%d", uid, now.UnixNano()))
		if lerr != nil || !acquired {
			lockBusy = true
		} else {
			workCtx = lctx
			releaseLock = rel
			defer releaseLock()
		}
	}

	positions, err := broker.Positions(workCtx, creds)
	if err != nil {
		return 0, 0, 0, nil
	}
	if releaseLock != nil {
		todayOrders, ordErr = broker.TodayOrders(workCtx, creds)
	}

	posCount = len(positions)
	for _, pos := range positions {
		raw := pos.Symbol
		if raw == "" {
			continue
		}
		symbol, market := tradeexec.ParseSymbolMarket(raw, "US")
		qty := tradeexec.PositionQuantity(&pos)
		sellable := tradeexec.SellableQuantity(&pos)
		cost := pos.CostPrice
		last := pos.LastPrice
		hasRealtimePrice := last > 0
		if !hasRealtimePrice {
			quotes, qerr := broker.RealtimeQuotes(workCtx, creds, []string{symbol}, market)
			if qerr == nil {
				last = tradeexec.QuoteLastForSymbol(quotes, symbol, market, 1)
				hasRealtimePrice = last > 0
			}
		}
		// 历史日 K 收盘价仅允许用于风险告警展示，严禁在无实时有效报价时驱动实盘止损卖出。
		if !hasRealtimePrice && kline != nil {
			closes, _ := kline(workCtx, market, []string{symbol})
			last = closes[symbol]
		}
		if cost <= 0 || last <= 0 {
			continue
		}
		pnlPct := (last - cost) / cost * 100
		stopLossPct := repo.EffectiveStopLossPct(workCtx, uid, symbol, market)
		if pnlPct > stopLossPct {
			canSell := hasRealtimePrice && settings.AutoTradeEnabled && userHaltMsg == "" && !lockBusy &&
				workCtx.Err() == nil && tradeexec.IsMarketSessionOpen(market, now) && ordErr == nil && sellable > 0 && kv != nil
			openSell := tradeexec.OpenSellQuantity(todayOrders, symbol, market)
			availSell := int(math.Floor(sellable - openSell))
			sub, unk, _, dynAlert := processPositionDynamicExit(
				workCtx, repo, broker, creds, kv, uid, pos, symbol, market,
				cost, last, stopLossPct, now, canSell, availSell,
			)
			if sub {
				sold++
			}
			if unk {
				unknownCount++
			}
			if dynAlert != nil {
				alerts = append(alerts, dynAlert)
			}
			continue
		}
		alert := map[string]interface{}{
			"userId":    uid,
			"symbol":    symbol,
			"market":    market,
			"quantity":  qty,
			"costPrice": cost,
			"lastPrice": last,
			"pnlPct":    round4(pnlPct),
			"level":     "danger",
			"title":     fmt.Sprintf("持仓止损 · %s", symbol),
			"content":   fmt.Sprintf("用户%d %s 现价 %v 相对成本 %v 浮亏 %.4f%%，触发 %.1f%% 止损线", uid, symbol, last, cost, pnlPct, stopLossPct),
		}
		var orderOK bool
		if !settings.AutoTradeEnabled {
			alert["content"] = alert["content"].(string) + "；本账户自动交易未开，仅记录"
		} else if userHaltMsg != "" {
			alert["content"] = alert["content"].(string) + "；" + userHaltMsg
		} else if lockBusy {
			alert["content"] = alert["content"].(string) + "；该账户存在并发自动交易任务执行中，本次暂缓自动卖出"
		} else if !hasRealtimePrice {
			alert["content"] = alert["content"].(string) + "；当前仅获取到历史日K参考价，无有效盘中实时报价(Fail-Closed)，仅告警不触发自动止损卖出"
		} else if workCtx.Err() != nil {
			alert["content"] = alert["content"].(string) + "；交易锁已失效或任务已取消(Fail-Closed)，跳过自动卖出"
		} else if !tradeexec.IsMarketSessionOpen(market, now) {
			alert["content"] = alert["content"].(string) + "；非交易时段，暂不自动卖出"
		} else if ordErr != nil {
			alert["content"] = alert["content"].(string) + "；当日委托查询失败，暂不自动卖出以防超卖"
		} else if sellable <= 0 {
			alert["content"] = alert["content"].(string) + "；当前无可卖持仓(T+1冻结或不足)，跳过自动卖出"
		} else {
			openSell := tradeexec.OpenSellQuantity(todayOrders, symbol, market)
			sellQty := int(math.Floor(sellable - openSell))
			if sellQty <= 0 {
				alert["content"] = alert["content"].(string) + "；已有在途卖单，跳过重复止损"
			} else if kv == nil {
				alert["content"] = alert["content"].(string) + "；冷却锁服务不可用(Fail-Closed)，跳过自动卖出"
			} else {
				coolKey := stopLossCooldownKey(uid, symbol, market)
				acquired, lerr := kv.SetNX(workCtx, coolKey, "1", stopLossCooldownTTL).Result()
				if lerr != nil || !acquired {
					alert["content"] = alert["content"].(string) + "；止损冷却期内，跳过重复卖出"
				} else {
					limitPrice := tradeexec.CollarLimitPrice(last, "SELL", market, 0.015)
					if limitPrice <= 0 {
						limitPrice = tradeexec.RoundLimitPrice(last, market)
					}
					if limitPrice <= 0 {
						_ = kv.Set(workCtx, coolKey, "invalid_price", time.Minute).Err()
						alert["content"] = alert["content"].(string) + "；限价计算无效，跳过卖出"
					} else if workCtx.Err() != nil {
						relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
						_ = kv.Set(relCtx, coolKey, "lock_lost", time.Minute).Err()
						relCancel()
						alert["content"] = alert["content"].(string) + "；交易锁已失效或任务已取消(Fail-Closed)，跳过自动卖出"
					} else {
						cycleID := fmt.Sprintf("stoploss_%s", now.Format("20060102_150405"))
						cleanSym := strings.NewReplacer(".", "_", "-", "_", " ", "_").Replace(strings.ToUpper(strings.TrimSpace(symbol)))
						clientOrderID := fmt.Sprintf("sl_%d_%s_%s", uid, cleanSym, now.Format("20060102150405"))
						decision := DecisionRow{
							CycleID:  cycleID,
							UserID:   uid,
							Symbol:   symbol,
							Market:   market,
							Side:     "SELL",
							Quantity: sellQty,
							Price:    limitPrice,
							Status:   "pending",
							Reason:   alert["content"].(string),
							Source:   "stop_loss",
							Error:    "cid=" + clientOrderID,
						}
						decisionID, derr := repo.InsertPendingDecision(workCtx, decision)
						if derr != nil {
							relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
							_ = kv.Set(relCtx, coolKey, "db_error", time.Minute).Err()
							relCancel()
							alert["content"] = alert["content"].(string) + "；决策落库失败(Fail-Closed)，跳过自动卖出"
						} else if workCtx.Err() != nil {
							decision.Status = "rejected"
							decision.Error = "交易锁已失效或任务已取消(Fail-Closed)，未提交券商"
							finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
							_ = repo.FinalizeDecision(finCtx, decisionID, decision)
							_ = kv.Set(finCtx, coolKey, "lock_lost", time.Minute).Err()
							finCancel()
							alert["content"] = alert["content"].(string) + "；" + decision.Error
						} else {
							res := broker.SubmitOrder(tradeexec.WithHaltUserID(workCtx, int64(uid)), creds, tradeexec.SubmitReq{
								Symbol:        symbol,
								Side:          "SELL",
								Quantity:      float64(sellQty),
								OrderType:     "LO",
								Price:         limitPrice,
								Market:        market,
								ClientOrderID: clientOrderID,
							})
							orderOK = res.OK
							status := "rejected"
							orderID := ""
							errText := res.Message
							if orderOK {
								status = "submitted"
								orderID = res.OrderID
								errText = ""
								sold++
								alert["content"] = alert["content"].(string) + fmt.Sprintf("；已限价(LO %.4f)提交止损卖出 %d 股", limitPrice, sellQty)
							} else {
								if !res.Unknown {
									// Explicit rejection: shorten cooldown to 1m so next poll can recover without spamming.
									relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
									_ = kv.Set(relCtx, coolKey, "rejected", time.Minute).Err()
									relCancel()
								} else {
									status = "unknown" // T3: 结果未知，保留冷却锁与 cid 供对账
									unknownCount++
									errText = fmt.Sprintf("cid=%s 止损下单结果未知，待对账: %s", clientOrderID, res.Message)
								}
								if errText == "" {
									errText = "止损下单失败"
								}
								alert["content"] = alert["content"].(string) + "；下单失败 " + res.Message
							}
							decision.Status = status
							decision.Reason = alert["content"].(string)
							decision.OrderID = orderID
							decision.Error = truncate(errText, 500)
							finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
							_ = repo.FinalizeDecision(finCtx, decisionID, decision)
							finCancel()
						}
					}
				}
			}
		}
		alerts = append(alerts, alert)
		riskCtx, riskCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		dup, _ := repo.HasPendingRisk(riskCtx, uid, symbol)
		if !dup {
			review := "pending_review"
			handled := "0"
			if orderOK {
				review = "confirmed"
				handled = "1"
				_ = repo.DeletePositionExitState(riskCtx, uid, symbol, market)
			}
			_ = repo.InsertRiskEvent(riskCtx, uid, "danger", alert["title"].(string), alert["content"].(string), symbol, review, handled)
		}
		riskCancel()
	}
	return posCount, sold, unknownCount, alerts
}

func putScheduledKV(ctx context.Context, kv kvStore, kind string, payload interface{}) error {
	if kv == nil {
		return nil
	}
	raw, err := jsonBytes(payload)
	if err != nil {
		return err
	}
	return kv.Set(ctx, "readmodel:scheduled:"+kind, raw, 15*time.Minute).Err()
}
