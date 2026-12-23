package halt_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
)

var errNotFound = errors.New("redis: nil")

func mapReader(m map[string]string, errOn string) halt.ReadFunc {
	return func(_ context.Context, key string) (string, error) {
		if errOn != "" && key == errOn {
			return "", errors.New("timeout")
		}
		v, ok := m[key]
		if !ok {
			return "", errNotFound
		}
		return v, nil
	}
}

func isMiss(err error) bool { return errors.Is(err, errNotFound) }

func TestReadFailClosedAndContext(t *testing.T) {
	ctx := halt.WithUserID(context.Background(), 42)
	if halt.UserIDFromContext(ctx) != 42 {
		t.Fatal("UserIDFromContext mismatch")
	}

	if st, err := halt.ReadFailClosed(ctx, nil, isMiss, 42); err == nil || !st.Halted {
		t.Fatalf("nil reader must fail closed, got st=%+v err=%v", st, err)
	}

	if st, _ := halt.ReadFailClosed(ctx, mapReader(nil, halt.GlobalKey), isMiss, 42); !st.Halted {
		t.Fatal("redis err must fail closed")
	}

	if st, err := halt.ReadFailClosed(ctx, mapReader(map[string]string{
		halt.UserKey(42): `{"halted":true,"reason":"用户风控"}`,
	}, ""), isMiss, 42); err != nil || !st.Halted {
		t.Fatalf("user halt failed: st=%+v err=%v", st, err)
	}

	if st, err := halt.ReadFailClosed(ctx, mapReader(map[string]string{}, ""), isMiss, 42); err != nil || st.Halted {
		t.Fatalf("expected unhalted, got st=%+v err=%v", st, err)
	}

	if st := halt.Parse(`{"halt":true}`); !st.Halted {
		t.Fatalf("unknown JSON field must fail closed, got %+v", st)
	}
}

func TestStateByCompatibilityAndRoundTrip(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantHalted bool
		wantBy     string
	}{
		{
			name:       "numeric by unhalted",
			raw:        `{"halted":false,"reason":"","by":1,"at":"2026-12-23 10:00:00"}`,
			wantHalted: false,
			wantBy:     "1",
		},
		{
			name:       "numeric by zero unhalted",
			raw:        `{"halted":false,"reason":"","by":0}`,
			wantHalted: false,
			wantBy:     "0",
		},
		{
			name:       "string numeric by unhalted",
			raw:        `{"halted":false,"reason":"","by":"1","at":"2026-12-23 10:00:00"}`,
			wantHalted: false,
			wantBy:     "1",
		},
		{
			name:       "string name by halted",
			raw:        `{"halted":true,"reason":"风控触发","by":"admin"}`,
			wantHalted: true,
			wantBy:     "admin",
		},
		{
			name:       "empty string by unhalted",
			raw:        `{"halted":false,"reason":"","by":""}`,
			wantHalted: false,
			wantBy:     "",
		},
		{
			name:       "null by unhalted",
			raw:        `{"halted":false,"reason":"","by":null}`,
			wantHalted: false,
			wantBy:     "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := halt.Parse(tc.raw)
			if st.Halted != tc.wantHalted || st.By != tc.wantBy {
				t.Fatalf("Parse(%s) = %+v, want halted=%v by=%q", tc.raw, st, tc.wantHalted, tc.wantBy)
			}
			// Round-trip marshal must always serialize "by" as a JSON string (or omit when empty).
			encoded, err := json.Marshal(st)
			if err != nil {
				t.Fatalf("json.Marshal failed: %v", err)
			}
			if tc.wantBy != "" && !strings.Contains(string(encoded), `"by":"`+tc.wantBy+`"`) {
				t.Fatalf("expected string by in marshaled JSON, got %s", string(encoded))
			}
			if tc.wantBy == "" && strings.Contains(string(encoded), `"by"`) {
				t.Fatalf("expected empty by to be omitted, got %s", string(encoded))
			}
			rt := halt.Parse(string(encoded))
			if rt != st {
				t.Fatalf("round-trip mismatch: got %+v want %+v", rt, st)
			}
		})
	}

	// Malformed JSON / wrong field types / trailing tokens must Fail-Closed.
	for _, bad := range []string{
		`{invalid`,
		`null`,
		`[]`,
		`{"halt":true}`,
		`{"halted":false,"unknown":1}`,
		`{"halted":false,"by":true}`,
		`{"halted":false,"by":1.5}`,
		`{"halted":false,"by":{"id":1}}`,
		`{"halted":false}{"extra":1}`,
	} {
		if st := halt.Parse(bad); !st.Halted {
			t.Errorf("Parse(%s) must fail closed, got %+v", bad, st)
		}
	}
}

func TestReadFailClosedWithDB(t *testing.T) {
	ctx := context.Background()

	// 1. Redis miss falls back to DB and honors DB halted=true.
	dbCalls := 0
	dbHalted := func(_ context.Context, key string) (halt.State, bool, error) {
		dbCalls++
		if key == halt.UserKey(42) {
			return halt.State{Halted: true, Reason: "DB持久停机", By: "1"}, true, nil
		}
		return halt.State{}, false, nil
	}
	st, err := halt.ReadFailClosedWithDB(ctx, mapReader(map[string]string{}, ""), isMiss, dbHalted, 42)
	if err != nil || !st.Halted || st.Reason != "DB持久停机" || dbCalls != 2 {
		t.Fatalf("expected DB halt on redis miss, got st=%+v err=%v dbCalls=%d", st, err, dbCalls)
	}

	// 2. Redis empty string also falls back to DB.
	st, err = halt.ReadFailClosedWithDB(ctx, mapReader(map[string]string{
		halt.GlobalKey: "   ",
	}, ""), isMiss, func(_ context.Context, key string) (halt.State, bool, error) {
		if key == halt.GlobalKey {
			return halt.State{Halted: true, Reason: "全局DB停机"}, true, nil
		}
		return halt.State{}, false, nil
	}, 42)
	if err != nil || !st.Halted || st.Reason != "全局DB停机" {
		t.Fatalf("expected DB halt on empty redis value, got st=%+v err=%v", st, err)
	}

	// 3. Redis miss + DB error -> Fail-Closed.
	dbErr := errors.New("mysql connection refused")
	st, err = halt.ReadFailClosedWithDB(ctx, mapReader(map[string]string{}, ""), isMiss, func(_ context.Context, _ string) (halt.State, bool, error) {
		return halt.State{}, false, dbErr
	}, 42)
	if !st.Halted || !errors.Is(err, dbErr) {
		t.Fatalf("expected fail-closed on DB error, got st=%+v err=%v", st, err)
	}

	// 4. Redis cache hit with halted:false and numeric by skips DB lookup.
	dbHit := false
	st, err = halt.ReadFailClosedWithDB(ctx, mapReader(map[string]string{
		halt.GlobalKey:   `{"halted":false,"by":1}`,
		halt.UserKey(42): `{"halted":false,"by":"42"}`,
	}, ""), isMiss, func(_ context.Context, _ string) (halt.State, bool, error) {
		dbHit = true
		return halt.State{Halted: true}, true, nil
	}, 42)
	if err != nil || st.Halted || dbHit {
		t.Fatalf("expected redis cache hit unhalted without DB call, got st=%+v err=%v dbHit=%v", st, err, dbHit)
	}

	// 5. Redis miss + DB not found -> unhalted.
	st, err = halt.ReadFailClosedWithDB(ctx, mapReader(map[string]string{}, ""), isMiss, func(_ context.Context, _ string) (halt.State, bool, error) {
		return halt.State{}, false, nil
	}, 42)
	if err != nil || st.Halted {
		t.Fatalf("expected unhalted when both redis and db miss, got st=%+v err=%v", st, err)
	}

	// 6. Both nil readers -> Fail-Closed.
	if st, err := halt.ReadFailClosedWithDB(ctx, nil, isMiss, nil, 42); !st.Halted || err == nil {
		t.Fatalf("both nil readers must fail closed, got st=%+v err=%v", st, err)
	}
}
