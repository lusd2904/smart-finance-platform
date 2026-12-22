package jobs

import (
	"bytes"
	"compress/zlib"
	"context"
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
	if got := xbrlP4PeriodEnd("", "2025年年度报告", "2026-03-01"); got != "2026-12-31" {
		t.Fatalf("period end=%s", got)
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
