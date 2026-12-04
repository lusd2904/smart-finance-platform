package halt_test

import (
	"context"
	"errors"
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
