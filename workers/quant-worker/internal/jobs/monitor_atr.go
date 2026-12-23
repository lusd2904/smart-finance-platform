package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lusd2904/smart-finance-platform/services/klineread"
	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

const (
	defaultATRTrailMult = 2.5
	tpStage1Pct         = 0.12
	tpStage2Pct         = 0.22
	timeStopDays        = 20
	timeStopMinProfit   = 0.03
)

// PositionExitState tracks high-water mark, ATR14, and take-profit stage in quant_position_exit_state.
type PositionExitState struct {
	UserID            int
	Market            string
	Symbol            string
	EntryDate         string
	EntryPrice        float64
	HighWaterMark     float64
	TPStage           int
	LastATR           float64
	TrailingStopPrice float64
	UpdateTime        time.Time
}

// DynamicExitInput holds evaluation inputs for dynamic position exit rules.
type DynamicExitInput struct {
	EntryPrice    float64
	CurPrice      float64
	HighWaterMark float64
	ATR14         float64
	HardStopPct   float64 // negative e.g. -8.0 or positive e.g. 8.0
	TrailMult     float64 // defaults to 2.5 when <= 0
	TPStage       int
	EntryDate     string
	Now           time.Time
}

// ExitDecision is the output of EvaluateDynamicExit.
type ExitDecision struct {
	ShouldExit   bool
	Action       string // hard_stop | atr_trail_stop | tp_stage1 | tp_stage2 | time_stop
	SellRatio    float64
	NextStage    int
	NewHighWater float64
	TrailingStop float64
	Reason       string
	IsRiskStop   bool
}

// ComputeATR14 computes 14-period Average True Range from daily OHLC bars.
func ComputeATR14(bars []factor.Bar) float64 {
	if len(bars) < 2 {
		return 0
	}
	trs := make([]float64, 0, len(bars)-1)
	for i := 1; i < len(bars); i++ {
		prevC := bars[i-1].Close
		hi := bars[i].High
		lo := bars[i].Low
		c := bars[i].Close
		if prevC <= 0 || hi <= 0 || lo <= 0 || c <= 0 {
			continue
		}
		tr := math.Max(hi-lo, math.Max(math.Abs(hi-prevC), math.Abs(lo-prevC)))
		if tr >= 0 && !math.IsNaN(tr) && !math.IsInf(tr, 0) {
			trs = append(trs, tr)
		}
	}
	if len(trs) == 0 {
		return 0
	}
	win := 14
	if len(trs) < win {
		win = len(trs)
	}
	start := len(trs) - win
	sum := 0.0
	for i := start; i < len(trs); i++ {
		sum += trs[i]
	}
	return math.Round((sum/float64(win))*10000) / 10000
}

// EvaluateDynamicExit evaluates hard stop, ATR trailing stop, staged take-profit, and time stop.
func EvaluateDynamicExit(in DynamicExitInput) ExitDecision {
	if in.EntryPrice <= 0 || in.CurPrice <= 0 || math.IsNaN(in.CurPrice) || math.IsInf(in.CurPrice, 0) {
		return ExitDecision{}
	}
	hw := in.HighWaterMark
	if hw < in.EntryPrice {
		hw = in.EntryPrice
	}
	if in.CurPrice > hw {
		hw = in.CurPrice
	}
	mult := in.TrailMult
	if mult <= 0 {
		mult = defaultATRTrailMult
	}
	trailStop := 0.0
	if in.ATR14 > 0 {
		trailStop = math.Round(math.Max(0, hw-mult*in.ATR14)*10000) / 10000
	}

	hardFrac := math.Abs(in.HardStopPct) / 100.0
	if hardFrac <= 0 {
		hardFrac = math.Abs(StopLossPct) / 100.0
	}
	pnlPct := (in.CurPrice - in.EntryPrice) / in.EntryPrice

	// 1. 保底硬止损（最高优先，fail-closed）
	if pnlPct <= -hardFrac {
		return ExitDecision{
			ShouldExit:   true,
			Action:       "hard_stop",
			SellRatio:    1.0,
			NextStage:    in.TPStage,
			NewHighWater: hw,
			TrailingStop: trailStop,
			Reason:       fmt.Sprintf("触发保底硬止损 %.2f%% (阈值 -%.1f%%)", pnlPct*100, hardFrac*100),
			IsRiskStop:   true,
		}
	}

	// 2. ATR14 追踪止损（盈利后回撤触及高点下方 N*ATR）
	if in.ATR14 > 0 && hw > in.EntryPrice*1.01 && trailStop > 0 && in.CurPrice <= trailStop && in.CurPrice < hw {
		return ExitDecision{
			ShouldExit:   true,
			Action:       "atr_trail_stop",
			SellRatio:    1.0,
			NextStage:    in.TPStage,
			NewHighWater: hw,
			TrailingStop: trailStop,
			Reason:       fmt.Sprintf("触发 ATR 移动追踪止损：现价 %.2f <= 追踪线 %.2f (高点 %.2f, ATR14 %.2f)", in.CurPrice, trailStop, hw, in.ATR14),
			IsRiskStop:   true,
		}
	}

	// 3. 阶梯分批止盈（+12% 减半仓，+22% 再减剩余半仓）
	if in.TPStage == 0 && pnlPct >= tpStage1Pct {
		return ExitDecision{
			ShouldExit:   true,
			Action:       "tp_stage1",
			SellRatio:    0.50,
			NextStage:    1,
			NewHighWater: hw,
			TrailingStop: trailStop,
			Reason:       fmt.Sprintf("触发一档分批止盈 (+%.2f%% >= +12.0%%)，锁定 50%% 仓位利润", pnlPct*100),
			IsRiskStop:   false,
		}
	}
	if in.TPStage == 1 && pnlPct >= tpStage2Pct {
		return ExitDecision{
			ShouldExit:   true,
			Action:       "tp_stage2",
			SellRatio:    0.50,
			NextStage:    2,
			NewHighWater: hw,
			TrailingStop: trailStop,
			Reason:       fmt.Sprintf("触发二档分批止盈 (+%.2f%% >= +22.0%%)，再减仓 50%% 利润", pnlPct*100),
			IsRiskStop:   false,
		}
	}

	// 4. 时间止损（持有满 20 天且浮盈不足 3%）
	if strings.TrimSpace(in.EntryDate) != "" {
		now := in.Now
		if now.IsZero() {
			now = time.Now().UTC()
		}
		if entryDt, err := time.Parse("2006-01-02", strings.TrimSpace(in.EntryDate)); err == nil {
			heldDays := int(now.UTC().Sub(entryDt).Hours() / 24)
			if heldDays >= timeStopDays && pnlPct < timeStopMinProfit {
				return ExitDecision{
					ShouldExit:   true,
					Action:       "time_stop",
					SellRatio:    1.0,
					NextStage:    in.TPStage,
					NewHighWater: hw,
					TrailingStop: trailStop,
					Reason:       fmt.Sprintf("触发时间止损：持仓 %d 天 (>=%d天) 且浮盈 %.2f%% < 3%%", heldDays, timeStopDays, pnlPct*100),
					IsRiskStop:   true,
				}
			}
		}
	}

	return ExitDecision{
		ShouldExit:   false,
		NextStage:    in.TPStage,
		NewHighWater: hw,
		TrailingStop: trailStop,
	}
}

func sellQuantityForRatio(sellable, lot int, ratio float64) int {
	if sellable <= 0 {
		return 0
	}
	if lot <= 0 {
		lot = 1
	}
	if ratio >= 0.999 || sellable <= lot {
		return sellable
	}
	qty := int(math.Floor(float64(sellable)*ratio/float64(lot))) * lot
	if qty <= 0 {
		qty = lot
	}
	if qty > sellable {
		qty = sellable
	}
	return qty
}

// dynamicExitStore is an optional mock hook for testing dynamic exit monitoring end-to-end
// without altering the existing repoStore interface used by legacy unit tests.
type dynamicExitStore interface {
	LoadPositionExitState(ctx context.Context, userID int, symbol, market string) (*PositionExitState, error)
	UpsertPositionExitState(ctx context.Context, st PositionExitState) error
	DeletePositionExitState(ctx context.Context, userID int, symbol, market string) error
	LoadDailyBars(ctx context.Context, market, symbol string, limit int) ([]factor.Bar, error)
}

func (r *Repo) dynamicHook() dynamicExitStore {
	if r != nil && r.mock != nil {
		if h, ok := r.mock.(dynamicExitStore); ok {
			return h
		}
	}
	return nil
}

// LoadPositionExitState loads persisted exit state from quant_position_exit_state.
func (r *Repo) LoadPositionExitState(ctx context.Context, userID int, symbol, market string) (*PositionExitState, error) {
	if h := r.dynamicHook(); h != nil {
		return h.LoadPositionExitState(ctx, userID, symbol, market)
	}
	if r == nil || r.DB == nil {
		return nil, nil
	}
	var st PositionExitState
	st.UserID = userID
	st.Market = strings.ToUpper(strings.TrimSpace(market))
	st.Symbol = strings.TrimSpace(symbol)
	err := r.DB.QueryRowContext(ctx, `
SELECT entry_date, entry_price, high_water_mark, tp_stage, last_atr, trailing_stop_price, update_time
FROM quant_position_exit_state
WHERE user_id = ? AND market = ? AND symbol = ?`, userID, st.Market, st.Symbol).Scan(
		&st.EntryDate, &st.EntryPrice, &st.HighWaterMark, &st.TPStage, &st.LastATR, &st.TrailingStopPrice, &st.UpdateTime,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// UpsertPositionExitState inserts or updates a position's exit tracking row.
func (r *Repo) UpsertPositionExitState(ctx context.Context, st PositionExitState) error {
	if h := r.dynamicHook(); h != nil {
		return h.UpsertPositionExitState(ctx, st)
	}
	if r == nil || r.DB == nil {
		return nil
	}
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO quant_position_exit_state
(user_id, market, symbol, entry_date, entry_price, high_water_mark, tp_stage, last_atr, trailing_stop_price, update_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE
  entry_price = IF(VALUES(entry_price) > 0, VALUES(entry_price), entry_price),
  high_water_mark = GREATEST(high_water_mark, VALUES(high_water_mark)),
  tp_stage = VALUES(tp_stage),
  last_atr = VALUES(last_atr),
  trailing_stop_price = VALUES(trailing_stop_price),
  update_time = UTC_TIMESTAMP()`,
		st.UserID, strings.ToUpper(strings.TrimSpace(st.Market)), strings.TrimSpace(st.Symbol),
		st.EntryDate, st.EntryPrice, st.HighWaterMark, st.TPStage, st.LastATR, st.TrailingStopPrice,
	)
	return err
}

// DeletePositionExitState cleans up tracking state after a position is exited.
func (r *Repo) DeletePositionExitState(ctx context.Context, userID int, symbol, market string) error {
	if h := r.dynamicHook(); h != nil {
		return h.DeletePositionExitState(ctx, userID, symbol, market)
	}
	if r == nil || r.DB == nil {
		return nil
	}
	_, err := r.DB.ExecContext(ctx, `
DELETE FROM quant_position_exit_state WHERE user_id = ? AND market = ? AND symbol = ?`,
		userID, strings.ToUpper(strings.TrimSpace(market)), strings.TrimSpace(symbol),
	)
	return err
}

// LoadDailyBars loads forward-adjusted daily OHLCV bars from market_price_history_daily via klineread.
func (r *Repo) LoadDailyBars(ctx context.Context, market, symbol string, limit int) ([]factor.Bar, error) {
	if h := r.dynamicHook(); h != nil {
		return h.LoadDailyBars(ctx, market, symbol, limit)
	}
	if r == nil || r.DB == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 90
	}
	ks := &klineread.SQLStore{DB: r.DB}
	bars, err := ks.QueryDaily(ctx, market, symbol, "", "", &limit)
	if err != nil {
		return nil, err
	}
	vbars := klineread.ToValueBars(bars)
	out := make([]factor.Bar, 0, len(vbars))
	for _, b := range vbars {
		if b.Close <= 0 {
			continue
		}
		out = append(out, factor.Bar{
			Date:     b.Date,
			Open:     b.Open,
			High:     b.High,
			Low:      b.Low,
			Close:    b.Close,
			Volume:   b.Volume,
			Turnover: b.Turnover,
		})
	}
	return out, nil
}

// processPositionDynamicExit evaluates ATR trailing stop, staged take-profit, and time stop
// when a position did not trigger hard stop loss. Safe no-op when neither DB nor dynamicExitStore exists.
func processPositionDynamicExit(
	ctx context.Context,
	repo *Repo,
	broker tradeexec.Broker,
	creds tradeexec.Creds,
	kv kvStore,
	uid int,
	pos tradeexec.Position,
	symbol, market string,
	cost, last, hardStopPct float64,
	now time.Time,
	autoSellAllowed bool,
	sellable int,
) (submitted bool, unknown bool, riskStopped bool, alert map[string]interface{}) {
	if repo == nil || (repo.DB == nil && repo.dynamicHook() == nil) {
		return false, false, false, nil
	}
	if cost <= 0 || last <= 0 {
		return false, false, false, nil
	}
	st, err := repo.LoadPositionExitState(ctx, uid, symbol, market)
	if err != nil {
		st = nil
	}
	entryDate := now.UTC().Format("2006-01-02")
	highWater := math.Max(cost, last)
	tpStage := 0
	if st != nil {
		if strings.TrimSpace(st.EntryDate) != "" {
			entryDate = strings.TrimSpace(st.EntryDate)
		}
		if st.HighWaterMark > highWater {
			highWater = st.HighWaterMark
		}
		tpStage = st.TPStage
	}
	bars, barErr := repo.LoadDailyBars(ctx, market, symbol, 35)
	atr14 := 0.0
	if barErr == nil && len(bars) >= 2 {
		atr14 = ComputeATR14(bars)
	} else if st != nil && st.LastATR > 0 {
		atr14 = st.LastATR
	}

	dec := EvaluateDynamicExit(DynamicExitInput{
		EntryPrice:    cost,
		CurPrice:      last,
		HighWaterMark: highWater,
		ATR14:         atr14,
		HardStopPct:   hardStopPct,
		TrailMult:     defaultATRTrailMult,
		TPStage:       tpStage,
		EntryDate:     entryDate,
		Now:           now,
	})

	_ = repo.UpsertPositionExitState(ctx, PositionExitState{
		UserID:            uid,
		Market:            market,
		Symbol:            symbol,
		EntryDate:         entryDate,
		EntryPrice:        cost,
		HighWaterMark:     dec.NewHighWater,
		TPStage:           tpStage,
		LastATR:           atr14,
		TrailingStopPrice: dec.TrailingStop,
	})

	if !dec.ShouldExit || !autoSellAllowed || sellable <= 0 || ctx.Err() != nil {
		return false, false, false, nil
	}

	lot := tradeexec.ResolveLotSize(ctx, broker, creds, symbol, market)
	qty := sellQuantityForRatio(sellable, lot, dec.SellRatio)
	if qty <= 0 {
		return false, false, false, nil
	}
	coolKey := ""
	if dec.IsRiskStop {
		if kv == nil {
			return false, false, false, nil
		}
		coolKey = stopLossCooldownKey(uid, symbol, market)
		acquired, kerr := kv.SetNX(ctx, coolKey, "1", stopLossCooldownTTL).Result()
		if kerr != nil || !acquired {
			return false, false, false, nil
		}
	}
	shortenCooldown := func(reason string) {
		if coolKey != "" && kv != nil {
			relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			_ = kv.Set(relCtx, coolKey, reason, time.Minute).Err()
			relCancel()
		}
	}
	limitPrice := tradeexec.CollarLimitPrice(last, "SELL", market, 0.015)
	if limitPrice <= 0 {
		limitPrice = tradeexec.RoundLimitPrice(last, market)
	}
	if limitPrice <= 0 {
		shortenCooldown("invalid_price")
		return false, false, false, nil
	}
	if ctx.Err() != nil {
		shortenCooldown("lock_lost")
		return false, false, false, nil
	}
	cid := fmt.Sprintf("dx_%d_%s", uid, uuid.NewString()[:8])
	cycleID := fmt.Sprintf("monitor_%s_%s", dec.Action, now.UTC().Format("20060102_150405"))
	dRow := DecisionRow{
		CycleID: cycleID, UserID: uid, Symbol: symbol, Market: market,
		Side: "SELL", Quantity: qty, Price: limitPrice, Confidence: 90,
		Status: "pending", Reason: dec.Reason, Source: "monitor", Error: "cid=" + cid,
	}
	decisionID, derr := repo.InsertPendingDecision(ctx, dRow)
	if derr != nil {
		shortenCooldown("db_error")
		return false, false, false, nil
	}
	if ctx.Err() != nil {
		dRow.Status = "rejected"
		dRow.Error = "交易锁已失效或任务已取消(Fail-Closed)，未提交券商"
		finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_ = repo.FinalizeDecision(finCtx, decisionID, dRow)
		finCancel()
		shortenCooldown("lock_lost")
		return false, false, false, nil
	}
	res := broker.SubmitOrder(tradeexec.WithHaltUserID(ctx, int64(uid)), creds, tradeexec.SubmitReq{
		Symbol: symbol, Side: "SELL", Quantity: float64(qty),
		OrderType: "LO", Price: limitPrice, Market: market, ClientOrderID: cid,
	})
	if res.OK {
		dRow.Status = "submitted"
		dRow.OrderID = res.OrderID
		dRow.Error = ""
		if dec.SellRatio >= 0.999 || qty >= sellable {
			_ = repo.DeletePositionExitState(ctx, uid, symbol, market)
		} else {
			_ = repo.UpsertPositionExitState(ctx, PositionExitState{
				UserID:            uid,
				Market:            market,
				Symbol:            symbol,
				EntryDate:         entryDate,
				EntryPrice:        cost,
				HighWaterMark:     dec.NewHighWater,
				TPStage:           dec.NextStage,
				LastATR:           atr14,
				TrailingStopPrice: dec.TrailingStop,
			})
		}
		if dec.IsRiskStop {
			_ = repo.InsertRiskEvent(ctx, uid, "warning", "动态出场触发: "+symbol, dec.Reason, symbol, "done", "1")
		} else {
			_ = repo.InsertRiskEvent(ctx, uid, "info", "分批止盈触发: "+symbol, dec.Reason, symbol, "done", "1")
		}
	} else if res.Unknown {
		dRow.Status = "unknown"
		dRow.Error = "动态出场结果未知(cid=" + cid + "): " + res.Message
	} else {
		shortenCooldown("rejected")
		dRow.Status = "rejected"
		dRow.Error = res.Message
	}
	finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	_ = repo.FinalizeDecision(finCtx, decisionID, dRow)
	finCancel()

	pnlPct := round4((last - cost) / cost * 100)
	lvl := "info"
	if dec.IsRiskStop {
		lvl = "warning"
	}
	alert = map[string]interface{}{
		"userId":    uid,
		"symbol":    symbol,
		"market":    market,
		"quantity":  tradeexec.PositionQuantity(&pos),
		"costPrice": cost,
		"lastPrice": last,
		"pnlPct":    pnlPct,
		"level":     lvl,
		"title":     fmt.Sprintf("动态出场 (%s) · %s", dec.Action, symbol),
		"content":   fmt.Sprintf("%s；委托卖出 %d 股 @ %v (status=%s)", dec.Reason, qty, limitPrice, dRow.Status),
	}
	return res.OK, res.Unknown, res.OK && dec.IsRiskStop, alert
}
