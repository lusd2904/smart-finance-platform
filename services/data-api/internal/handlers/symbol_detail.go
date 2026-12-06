package handlers

// 标的详情增强（detail-agent 2026-10-30）：用收盘预计算快照补全 quote/techSnapshot，
// 拍平 AI 研判字段并转北京时间，补市场动态/市场扫描。只读。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

func detailF(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	}
	return 0, false
}

func detailFmt(v interface{}, digits int) string {
	if f, ok := detailF(v); ok {
		return fmt.Sprintf("%.*f", digits, f)
	}
	return "--"
}

// enrichSymbolDetail 就地修改 core。失败静默降级（保持原行为）。
func (s *Server) enrichSymbolDetail(ctx context.Context, symbol, market string, core map[string]interface{}) {
	if snap, err := s.DB.SymbolDetailSnapshot(ctx, symbol, market); err == nil && snap != nil {
		q, _ := core["quote"].(map[string]interface{})
		if q == nil {
			q = map[string]interface{}{}
		}
		sq := snap["quote"].(map[string]interface{})
		// Influx 末根日线比快照新时只补缺字段，不覆盖 last/changeRate
		newer := true
		if td, ok := q["tradeDate"].(string); ok && td != "" {
			if st, ok2 := sq["tradeDate"].(string); ok2 && st < td[:minInt(len(td), 10)] {
				newer = false
			}
		}
		if newer {
			for k, v := range sq {
				if v != nil {
					q[k] = v
				}
			}
		} else {
			q["eodSnapshotDate"] = sq["tradeDate"]
		}
		core["quote"] = q
		core["techSnapshot"] = snap["tech"]
		if meta, ok := core["meta"].(map[string]interface{}); ok {
			meta["detailSnapshot"] = true
		}
		core["marketScan"] = detailScan(snap["tech"].(map[string]interface{}), sq)
	}
	if norm := store.NormalizeDetailSymbol(symbol, market); norm != strings.ToUpper(symbol) {
		if core["name"] == symbol {
			if inst, err := s.DB.GetInstrumentBySymbol(ctx, norm); err == nil && inst != nil && inst["name"] != nil {
				core["name"] = fmt.Sprint(inst["name"])
				if f, ok := core["fundamentals"].(map[string]interface{}); ok {
					f["name"] = core["name"]
				}
			}
		}
		if ai, _ := core["latestAiAnalysis"].(map[string]interface{}); ai == nil {
			if alt, err := s.DB.LatestAIAnalysis(ctx, norm, market); err == nil && alt != nil {
				core["latestAiAnalysis"] = alt
			}
		}
	}
	if ai, ok := core["latestAiAnalysis"].(map[string]interface{}); ok && ai != nil {
		flattenAI(ai)
	}
	if mi, err := s.DB.MarketHeatInsight(ctx, symbol, market); err == nil && mi != nil {
		core["marketInsight"] = detailInsight(mi, market)
	}
	if ss, err := s.DB.SymbolAlgoSentiment(ctx, symbol, market); err == nil && ss != nil {
		core["symbolSentiment"] = ss
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func flattenAI(ai map[string]interface{}) {
	raw, _ := ai["raw"].(map[string]interface{})
	for _, k := range []string{"stance", "recommendation", "confidence", "summary", "indicatorReview",
		"sentimentReview", "operationAdvice", "riskWarning", "signal", "digestReason", "sessionDate", "auto"} {
		if raw == nil {
			break
		}
		if v, ok := raw[k]; ok && v != nil {
			if cur, has := ai[k]; !has || cur == nil || cur == "" {
				ai[k] = v
			}
		}
	}
	if t, ok := ai["analysisTime"].(string); ok && len(t) >= 19 {
		if pt, err := time.Parse("2006-01-02 15:04:05", t[:19]); err == nil {
			bj := pt.Add(8 * time.Hour).Format("2006-01-02 15:04")
			ai["analysisTimeUtc"] = t
			label := bj + " 北京"
			if auto, _ := ai["auto"].(bool); auto {
				label += " · 收盘后自动研判"
				if sd, ok := ai["sessionDate"].(string); ok && sd != "" {
					label += "（交易日 " + sd + "）"
				}
			}
			ai["analysisTime"] = label
		}
	}
}

func detailScan(t, q map[string]interface{}) map[string]interface{} {
	parts := []string{}
	if v, ok := t["trendLabel"].(string); ok && v != "" {
		parts = append(parts, "趋势"+v)
	}
	if f, ok := detailF(t["rsi"]); ok {
		zone := ""
		if f >= 70 {
			zone = "超买"
		} else if f <= 30 {
			zone = "超卖"
		}
		parts = append(parts, fmt.Sprintf("RSI %.1f%s", f, zone))
	}
	if sig, ok := t["signals"].(map[string]interface{}); ok {
		names := map[string]string{"bigMove": "大幅波动", "breakSupport": "跌破支撑", "breakResistance": "突破阻力",
			"trendChange": "趋势反转", "rsiZoneChange": "RSI 区间切换"}
		for k, n := range names {
			if _, has := sig[k]; has {
				parts = append(parts, n)
			}
		}
	}
	summary := fmt.Sprintf("交易日 %v 收 %s（%s%%）；支撑 %s / 阻力 %s；ATR14 %s；MA20 %s / MA60 %s；MACD 柱 %s；52周 %s–%s。",
		q["tradeDate"], detailFmt(q["close"], 2), detailFmt(q["changeRate"], 2),
		detailFmt(t["supportPrice"], 2), detailFmt(t["resistancePrice"], 2), detailFmt(t["atr"], 2),
		detailFmt(t["ma20"], 2), detailFmt(t["ma60"], 2), detailFmt(t["macdHist"], 3),
		detailFmt(t["low52w"], 2), detailFmt(t["high52w"], 2))
	if v, ok := t["updatedAt"].(string); ok {
		summary += " 计算于 " + v + " 北京。"
	}
	return map[string]interface{}{"headline": strings.Join(parts, " · "), "summary": summary, "source": "detail_snapshot"}
}

func detailInsight(mi map[string]interface{}, market string) map[string]interface{} {
	head := fmt.Sprintf("%s 市场热度 %s · 涨 %v / 跌 %v", strings.ToUpper(market), detailFmt(mi["heatScore"], 1), mi["advance"], mi["decline"])
	body := ""
	if sym, ok := mi["symbol"].(map[string]interface{}); ok {
		body = fmt.Sprintf("本标的热度 %s，换手 %s%%，量比 %s，5日 %s%%，20日 %s%%。",
			detailFmt(sym["heatScore"], 1), detailFmt(sym["turnoverRate"], 2), detailFmt(sym["volumeRatio"], 2),
			detailFmt(sym["chg5d"], 2), detailFmt(sym["chg20d"], 2))
	}
	if a, ok := mi["analysisText"].(string); ok && a != "" {
		a = strings.NewReplacer("#", "", "**", "", "\n\n", " ", "\n", " ").Replace(a)
		r := []rune(strings.TrimSpace(a))
		if len(r) > 260 {
			r = append(r[:260], '…')
		}
		body += string(r)
	}
	if st, ok := mi["snapTime"].(string); ok {
		body += "（快照 " + st + " 北京）"
	}
	return map[string]interface{}{"headline": head, "summary": body, "tradeDate": mi["tradeDate"], "source": "market_heat_snapshot"}
}
