package jobs

import (
	"bytes"
	"compress/zlib"
	"context"
	"strings"
	"testing"
)

func TestXBRLP4PDFMagicAndFailClosed(t *testing.T) {
	if !xbrlP4IsPDF("application/pdf", []byte("opaque")) {
		t.Fatal("content type did not identify PDF")
	}
	if !xbrlP4IsPDF("", []byte("%PDF-1.4")) {
		t.Fatal("magic did not identify PDF")
	}
	if text, ok := xbrlP4PDFText(context.Background(), []byte("%PDF-1.4\n%%EOF")); ok || text != "" {
		t.Fatalf("invalid PDF should fail closed, got %q", text)
	}
}

func TestXBRLP4PDFFlateText(t *testing.T) {
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	_, _ = zw.Write([]byte("BT (Revenue 123) Tj ET"))
	_ = zw.Close()
	pdf := append([]byte("%PDF-1.4\nstream\n"), compressed.Bytes()...)
	pdf = append(pdf, []byte("\nendstream\n%%EOF")...)
	got, ok := xbrlP4PDFText(context.Background(), pdf)
	if !ok || !bytes.Contains([]byte(got), []byte("Revenue 123")) {
		t.Fatalf("PDF extraction failed: ok=%v text=%q", ok, got)
	}
}

func TestXBRLP4FiledDatePeriodAndUnits(t *testing.T) {
	if got := xbrlP4PeriodEnd("截至2025年06月30日", "2025年半年度报告", "2025-08-01"); got != "2025-06-30" {
		t.Fatalf("period end=%s", got)
	}
	if got := xbrlP4PeriodEnd("", "2025年年度报告", "2026-03-01"); got != "2025-12-31" {
		t.Fatalf("period end=%s want 2025-12-31", got)
	}
	if got := parseScaledAmount("12.5", "万元"); got == nil || *got != 125000 {
		t.Fatalf("scaled=%v", got)
	}
	if got := parseScaledAmount("3", "千元"); got == nil || *got != 3000 {
		t.Fatalf("scaled=%v", got)
	}
}

func TestXBRLP4CashFlowYTDAndQuality(t *testing.T) {
	facts := map[string]xbrlFactEntry{"OCF": {Units: map[string][]xbrlFactPoint{"USD": {
		{Start: "2025-01-01", End: "2025-03-31", Val: 10, Form: "10-Q", Filed: "2025-05-01"},
		{Start: "2025-01-01", End: "2025-06-30", Val: 25, Form: "10-Q", Filed: "2025-08-01"},
		{Start: "2025-01-01", End: "2025-09-30", Val: 39, Form: "10-Q", Filed: "2025-11-01"},
	}}}}
	got := xbrlP4FlowSeries(facts, []string{"OCF"}, []string{"USD"})
	if got["2025-06-30|quarterly"].Val != 15 || got["2025-09-30|quarterly"].Val != 14 {
		t.Fatalf("quarterly cash flow=%v %v", got["2025-06-30|quarterly"].Val, got["2025-09-30|quarterly"].Val)
	}
	a, e := optF64(100), optF64(40)
	if l := xbrlP4Liabilities(a, e); l == nil || *l != 60 {
		t.Fatalf("liabilities=%v", l)
	}
	if score := xbrlP4FScore(optF64(12), optF64(14)); score != 3 {
		t.Fatalf("F-score=%d", score)
	}
}

func TestXBRLFlowSeriesAnnualSeparateAndNonCalendarFiscalYTD(t *testing.T) {
	// Non-calendar fiscal year (e.g. Oct-Sep like Apple): Q1 ends Dec, Q2 YTD ends Mar, Q3 YTD ends Jun, FY ends Sep
	facts := map[string]xbrlFactEntry{"OCF": {Units: map[string][]xbrlFactPoint{"USD": {
		{Start: "2025-10-01", End: "2025-12-31", Val: 30, Form: "10-Q", FY: 2026, FP: "Q1", Filed: "2026-01-30"},
		{Start: "2025-10-01", End: "2026-03-31", Val: 55, Form: "10-Q", FY: 2026, FP: "Q2", Filed: "2026-05-01"},
		{Start: "2025-10-01", End: "2026-06-30", Val: 82, Form: "10-Q", FY: 2026, FP: "Q3", Filed: "2026-08-01"},
		{Start: "2025-10-01", End: "2026-09-30", Val: 115, Form: "10-K", FY: 2026, FP: "FY", Filed: "2026-11-01"},
	}}}}
	got := xbrlP4FlowSeries(facts, []string{"OCF"}, []string{"USD"})
	if got["2025-12-31|quarterly"].Val != 30 {
		t.Fatalf("Q1=%v want 30", got["2025-12-31|quarterly"])
	}
	if got["2026-03-31|quarterly"].Val != 25 {
		t.Fatalf("non-calendar Q2 diff=%v want 25", got["2026-03-31|quarterly"])
	}
	if got["2026-06-30|quarterly"].Val != 27 {
		t.Fatalf("non-calendar Q3 diff=%v want 27", got["2026-06-30|quarterly"])
	}
	if got["2026-09-30|annual"].Val != 115 {
		t.Fatalf("annual OCF=%v want 115", got["2026-09-30|annual"])
	}
	if _, leaked := got["2026-09-30|quarterly"]; leaked {
		t.Fatalf("10-K full-year fact must not be mislabeled as quarterly")
	}
}

func TestRRRenderDoesNotDoubleEvaluatePressRelease(t *testing.T) {
	vars := map[string]string{
		"symbol":        "NVDA",
		"style_example": "示例标的 {{symbol}}",
		"press_release": "公司公告中恶意包含 {{symbol}} 和 {{style_example}}",
	}
	out := rrRender("分析 {{symbol}}\n{{style_example}}\n原文：{{press_release}}", vars)
	if !strings.Contains(out, "示例标的 NVDA") {
		t.Fatalf("trusted nested variable should expand: %s", out)
	}
	if !strings.Contains(out, "公司公告中恶意包含 {{symbol}} 和 {{style_example}}") {
		t.Fatalf("press_release must NOT undergo second-pass template evaluation: %s", out)
	}
}
