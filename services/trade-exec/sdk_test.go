package tradeexec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// sfpsharedHaltState mirrors services/sfpshared/halt.State (strict string By + DisallowUnknownFields)
// to verify 100% wire interoperability without adding external module dependencies.
type sfpsharedHaltState struct {
	Halted bool   `json:"halted"`
	Reason string `json:"reason"`
	By     string `json:"by,omitempty"`
	At     string `json:"at,omitempty"`
}

func decodeAsSfpsharedHalt(raw []byte) (sfpsharedHaltState, error) {
	var st sfpsharedHaltState
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return st, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err != nil {
			return st, fmt.Errorf("trailing token: %w", err)
		}
		return st, fmt.Errorf("trailing token")
	}
	return st, nil
}

func TestHaltStateParseAndMarshalInteroperability(t *testing.T) {
	// 1. ParseHalt accepts legacy numeric `by`, numeric string `by`, actor string `by`, null and omitted `by`.
	cases := []struct {
		raw        string
		wantHalted bool
		wantBy     string
		wantReason string
	}{
		{`{"halted":true,"reason":"ops","by":1,"at":"2026-12-01 10:00:00"}`, true, "1", "ops"},
		{`{"halted":false,"reason":"","by":1,"at":"2026-12-01 10:05:00"}`, false, "1", ""},
		{`{"halted":true,"reason":"risk","by":"1","at":"2026-12-01 10:00:00"}`, true, "1", "risk"},
		{`{"halted":true,"reason":"manual","by":"admin","at":"2026-12-01 10:00:00"}`, true, "admin", "manual"},
		{`{"halted":false,"reason":"","by":null}`, false, "", ""},
		{`{"halted":false,"reason":""}`, false, "", ""},
		{``, false, "", ""},
	}
	for _, tc := range cases {
		h := ParseHalt(tc.raw)
		if h.Halted != tc.wantHalted || h.ByString() != tc.wantBy || h.Reason != tc.wantReason {
			t.Fatalf("ParseHalt(%q) = %+v (ByString=%q), want halted=%v by=%q reason=%q",
				tc.raw, h, h.ByString(), tc.wantHalted, tc.wantBy, tc.wantReason)
		}
	}

	// 2. MarshalJSON always emits `by` as JSON string so sfpshared/halt.Parse never fails closed on int userIDs.
	for _, h := range []HaltState{
		{Halted: false, Reason: "", By: 1, At: "2026-12-01 10:00:00"},
		{Halted: true, Reason: "紧急停机", By: int64(42), At: "2026-12-01 10:00:00"},
		{Halted: true, Reason: "admin stop", By: "admin", At: "2026-12-01 10:00:00"},
		{Halted: false, Reason: "", By: nil, At: ""},
	} {
		b, err := json.Marshal(h)
		if err != nil {
			t.Fatalf("json.Marshal(%+v) failed: %v", h, err)
		}
		shared, err := decodeAsSfpsharedHalt(b)
		if err != nil {
			t.Fatalf("sfpshared/halt strict decoder failed on %s: %v", string(b), err)
		}
		if shared.Halted != h.Halted || shared.Reason != h.Reason || shared.By != h.ByString() || shared.At != h.At {
			t.Fatalf("wire mismatch: got %+v from %s, want halted=%v reason=%q by=%q at=%q",
				shared, string(b), h.Halted, h.Reason, h.ByString(), h.At)
		}
		roundTrip := ParseHalt(string(b))
		if roundTrip.Halted != h.Halted || roundTrip.ByString() != h.ByString() || roundTrip.Reason != h.Reason {
			t.Fatalf("ParseHalt roundtrip mismatch: %+v vs %+v", roundTrip, h)
		}
	}

	// 3. Corrupt, unknown-field, non-object, trailing-token, or invalid `by` type payloads MUST Fail-Closed.
	for _, bad := range []string{
		"{corrupt",
		"null",
		"[]",
		`"false"`,
		`{"halt":true}`,
		`{"halted":false,"unknown_key":1}`,
		`{"halted":false}{"extra":1}`,
		`{"halted":false,"by":true}`,
		`{"halted":false,"by":{"id":1}}`,
		`{"halted":false,"by":[1]}`,
	} {
		if h := ParseHalt(bad); !h.Halted {
			t.Fatalf("ParseHalt(%q) must Fail-Closed (Halted=true), got %+v", bad, h)
		}
	}
}

func TestFetchHistoryOrdersWindowPaginationAndDedup(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	start := now.Add(-14 * 24 * time.Hour)

	// Simulate 3 broker pages (oldest->newest returned out of order with overlapping boundary order IDs).
	pageCalls := 0
	all := make([]Order, 0, 260)
	for i := 0; i < 260; i++ {
		ts := start.Unix() + int64(i+1)*3600
		all = append(all, Order{
			OrderID:     fmt.Sprintf("ORD-%03d", i+1),
			Symbol:      "AAPL.US",
			Side:        "Buy",
			Status:      "FilledStatus",
			SubmittedAt: fmt.Sprintf("%d", ts),
		})
	}
	fetch := func(_ context.Context, sAt, eAt int64) ([]Order, bool, error) {
		pageCalls++
		var matched []Order
		for _, o := range all {
			ts := orderSortTimestamp(o)
			if ts >= sAt && ts <= eAt {
				matched = append(matched, o)
			}
		}
		// Return at most 100 latest entries per page (in ascending order to test sort-newest-first).
		if len(matched) > 100 {
			return matched[len(matched)-100:], true, nil
		}
		return matched, false, nil
	}

	// 1. Default maxCount (500) must retrieve all 260 orders across pages without truncating at 50 or 100.
	got, err := fetchHistoryOrdersWindow(context.Background(), fetch, start, now, DefaultHistoryOrdersLimit)
	if err != nil {
		t.Fatalf("fetchHistoryOrdersWindow failed: %v", err)
	}
	if len(got) != 260 {
		t.Fatalf("expected 260 deduplicated orders, got %d (pages=%d)", len(got), pageCalls)
	}
	if pageCalls < 3 {
		t.Fatalf("expected multi-page fetch (>=3), got %d", pageCalls)
	}
	if got[0].OrderID != "ORD-260" || got[len(got)-1].OrderID != "ORD-001" {
		t.Fatalf("expected newest-first sort (ORD-260..ORD-001), got %s..%s", got[0].OrderID, got[len(got)-1].OrderID)
	}

	// 2. Explicit smaller limit preserves the newest N orders (not the oldest).
	top15, err := fetchHistoryOrdersWindow(context.Background(), fetch, start, now, 15)
	if err != nil {
		t.Fatalf("fetchHistoryOrdersWindow(15) failed: %v", err)
	}
	if len(top15) != 15 || top15[0].OrderID != "ORD-260" || top15[14].OrderID != "ORD-246" {
		t.Fatalf("expected newest 15 orders ORD-260..ORD-246, got len=%d first=%s last=%s",
			len(top15), top15[0].OrderID, top15[len(top15)-1].OrderID)
	}

	// 3. Stagnant hasMore=true broker response terminates cleanly without infinite looping.
	stagnantCalls := 0
	stagnant, err := fetchHistoryOrdersWindow(context.Background(), func(_ context.Context, _, _ int64) ([]Order, bool, error) {
		stagnantCalls++
		return []Order{{OrderID: "SAME-1", SubmittedAt: fmt.Sprintf("%d", now.Unix()-10)}}, true, nil
	}, start, now, 500)
	if err != nil {
		t.Fatalf("stagnant fetch failed: %v", err)
	}
	if len(stagnant) != 1 || stagnantCalls != 2 {
		t.Fatalf("expected stagnant pagination to stop after 2 calls with 1 order, got len=%d calls=%d", len(stagnant), stagnantCalls)
	}
}

func TestSubmitOrderRejectsSymbolMarketConflict(t *testing.T) {
	b := NewSDKBrokerWithHalt(func(context.Context) (HaltState, error) {
		return HaltState{}, nil
	})
	res := b.SubmitOrder(context.Background(), Creds{
		UserID: 1, AppKey: "ak", AppSecret: "sk", AccessToken: "tok",
	}, SubmitReq{
		Symbol: "AAPL.US", Side: "buy", Quantity: 1, OrderType: "LO", Price: 100, Market: "HK",
	})
	if res.OK || !strings.Contains(res.Message, "冲突") {
		t.Fatalf("expected SubmitOrder to reject conflicting symbol/market, got %+v", res)
	}
}
