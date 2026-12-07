package store

import (
	"database/sql"
	"math"
	"testing"
)

func TestBuildStockPickRanking_MergeAndCount(t *testing.T) {
	items := []perfItem{
		// DIS 同一市场多日推荐，故意乱序输入且包含同日重复记录
		{
			PickID: 12, TradeDate: "2026-11-20", Symbol: "DIS", Name: "迪士尼", Mkt: "US", Rank: 2,
			Rec: sql.NullString{String: "关注", Valid: true},
		},
		{
			PickID: 10, TradeDate: "2026-11-12", Symbol: "DIS", Name: "", Mkt: "US", Rank: 1,
			Rec:    sql.NullString{String: "关注", Valid: true},
			Stance: sql.NullString{String: "bull", Valid: true},
		},
		// 同交易日异常重复记录，不应重复累加 pickCount
		{
			PickID: 11, TradeDate: "2026-11-12", Symbol: "DIS", Name: "迪士尼", Mkt: "US", Rank: 3,
			Rec: sql.NullString{String: "观察", Valid: true},
		},
		{
			PickID: 15, TradeDate: "2026-11-23", Symbol: "DIS", Name: "迪士尼", Mkt: "US", Rank: 1,
			Rec: sql.NullString{String: "买入", Valid: true},
		},
		// 另一只有效美股 HON
		{
			PickID: 12, TradeDate: "2026-11-20", Symbol: "HON", Name: "霍尼韦尔", Mkt: "US", Rank: 1,
			Rec: sql.NullString{String: "关注", Valid: true},
		},
		// 疑似除权 A股（单日涨超 +22% 阈值）
		{
			PickID: 12, TradeDate: "2026-11-18", Symbol: "600000.SH", Name: "浦发银行", Mkt: "CN", Rank: 1,
		},
		// 无行情港股
		{
			PickID: 12, TradeDate: "2026-11-18", Symbol: "09988.HK", Name: "阿里巴巴", Mkt: "HK", Rank: 1,
		},
	}

	bars := map[string][]perfBar{
		"DIS": {
			{d: "2026-11-12", c: 100.0},
			{d: "2026-11-20", c: 110.0},
			{d: "2026-11-23", c: 115.0},
			{d: "2026-12-04", c: 120.0},
		},
		"HON": {
			{d: "2026-11-20", c: 200.0},
			{d: "2026-12-04", c: 210.0},
		},
		"^GSPC": {
			{d: "2026-11-12", c: 5000.0},
			{d: "2026-11-20", c: 5000.0},
			{d: "2026-12-04", c: 5500.0}, // 相比 11-12 和 11-20 均为 +10%
		},
		"600000.SH": {
			{d: "2026-11-18", c: 10.0},
			{d: "2026-11-19", c: 14.0}, // +40% 触发 A股疑似除权
		},
	}

	list, summary := buildStockPickRanking(items, bars, true)
	if len(list) != 4 {
		t.Fatalf("expected 4 merged symbols, got %d", len(list))
	}
	if summary["count"] != 2 {
		t.Fatalf("expected summary.count=2 valid symbols, got %v", summary["count"])
	}
	if summary["totalPicks"] != 6 {
		t.Fatalf("expected summary.totalPicks=6 distinct (symbol,date) picks, got %v", summary["totalPicks"])
	}
	if summary["excluded"] != 2 {
		t.Fatalf("expected summary.excluded=2 (split+nobars), got %v", summary["excluded"])
	}

	// 第 1 名应为 DIS（按 2026-11-12 收盘 100 -> 120 = +20%，超越 HON +5%）
	first := list[0]
	if first["symbol"] != "DIS" || first["rank"] != 1 {
		t.Fatalf("unexpected rank 1 item: %+v", first)
	}
	if first["firstTradeDate"] != "2026-11-12" || first["tradeDate"] != "2026-11-12" {
		t.Fatalf("expected firstTradeDate=tradeDate=2026-11-12, got first=%v trade=%v", first["firstTradeDate"], first["tradeDate"])
	}
	if first["lastTradeDate"] != "2026-11-23" {
		t.Fatalf("expected lastTradeDate=2026-11-23, got %v", first["lastTradeDate"])
	}
	if first["pickCount"] != 3 {
		t.Fatalf("expected DIS pickCount=3 (same-day dup collapsed), got %v", first["pickCount"])
	}
	if first["recommendation"] != "买入" {
		t.Fatalf("expected latest non-empty recommendation='买入', got %v", first["recommendation"])
	}
	if first["name"] != "迪士尼" {
		t.Fatalf("expected non-empty name='迪士尼', got %v", first["name"])
	}
	if first["days"] != 3 {
		t.Fatalf("expected days=3 from 2026-11-12 bar index, got %v", first["days"])
	}
	if got, ok := first["baseClose"].(float64); !ok || math.Abs(got-100.0) > 1e-6 {
		t.Fatalf("expected baseClose=100, got %v", first["baseClose"])
	}
	if got, ok := first["returnPct"].(float64); !ok || math.Abs(got-20.0) > 1e-6 {
		t.Fatalf("expected returnPct=20.0, got %v", first["returnPct"])
	}
	if got, ok := first["excessPct"].(float64); !ok || math.Abs(got-10.0) > 1e-6 {
		t.Fatalf("expected excessPct=10.0, got %v", first["excessPct"])
	}

	// 第 2 名应为 HON
	second := list[1]
	if second["symbol"] != "HON" || second["rank"] != 2 || second["pickCount"] != 1 {
		t.Fatalf("unexpected rank 2 item: %+v", second)
	}

	// 末尾两项为疑似除权/无行情，不应分配 rank
	for idx := 2; idx < 4; idx++ {
		if _, hasRank := list[idx]["rank"]; hasRank {
			t.Fatalf("excluded item at idx %d should not have rank: %+v", idx, list[idx])
		}
		if list[idx]["flag"] == "" {
			t.Fatalf("excluded item at idx %d should have flag: %+v", idx, list[idx])
		}
	}

	// 验证显式 merge=false 保持未合并逐条明细兼容
	unmerged, sumUnmerged := buildStockPickRanking(items, bars, false)
	if len(unmerged) != len(items) {
		t.Fatalf("expected %d unmerged rows, got %d", len(items), len(unmerged))
	}
	if sumUnmerged["totalPicks"] != len(items) {
		t.Fatalf("expected unmerged totalPicks=%d, got %v", len(items), sumUnmerged["totalPicks"])
	}
	for i, row := range unmerged {
		if row["pickCount"] != 1 {
			t.Fatalf("expected unmerged row[%d] pickCount=1, got %v", i, row["pickCount"])
		}
	}
}
