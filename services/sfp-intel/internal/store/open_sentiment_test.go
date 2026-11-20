package store

import (
	"reflect"
	"testing"
	"time"
)

func TestOpenSentimentStoreHelpers(t *testing.T) {
	if got := parseNewsIDs(" 101, 202 , ,abc, 303 "); !reflect.DeepEqual(got, []int64{101, 202, 303}) {
		t.Fatalf("parseNewsIDs mismatch: %v", got)
	}
	if got := parseNewsIDs(""); len(got) != 0 {
		t.Fatalf("empty parseNewsIDs should be empty slice, got %v", got)
	}
	if newsTypeOf(1) != "早报" || newsTypeOf(0) != "单条" {
		t.Fatalf("unexpected newsTypeOf values: %q %q", newsTypeOf(1), newsTypeOf(0))
	}
	if analysisStatusOf(1, true) != "not_applicable" || analysisStatusOf(0, true) != "ready" || analysisStatusOf(0, false) != "pending" {
		t.Fatal("unexpected analysisStatusOf mapping")
	}
	if got := truncateRunes("你好世界abc", 4); got != "你好世界…" {
		t.Fatalf("truncateRunes utf8 mismatch: %q", got)
	}
	if got := BJ(time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)); got != "2026-11-20T09:02:03+08:00" {
		t.Fatalf("BJ format mismatch: %q", got)
	}
}
