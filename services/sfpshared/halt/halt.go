// Package halt provides fail-closed global and per-user trading halt checks
// shared across trade-api, data-api, and quant-worker with zero external module dependencies.
package halt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const GlobalKey = "sfp:trade:halt"

// UserKey returns the Redis key for per-user emergency halt (sfp:trade:halt:user:<id>).
func UserKey(userID int64) string {
	return fmt.Sprintf("%s:user:%d", GlobalKey, userID)
}

type userCtxKey struct{}

// WithUserID binds a user ID into ctx so downstream broker/halt checks inspect both global and user halts.
func WithUserID(ctx context.Context, userID int64) context.Context {
	if ctx == nil || userID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, userCtxKey{}, userID)
}

// UserIDFromContext returns the bound user ID or 0.
func UserIDFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	v, _ := ctx.Value(userCtxKey{}).(int64)
	return v
}

type State struct {
	Halted bool   `json:"halted"`
	Reason string `json:"reason"`
	By     string `json:"by,omitempty"`
	At     string `json:"at,omitempty"`
}

func Parse(raw string) State {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return State{}
	}
	var st State
	dec := json.NewDecoder(bytes.NewReader([]byte(trimmed)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return State{Halted: true, Reason: "紧急停机状态解析异常(Fail-Closed)"}
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return State{Halted: true, Reason: "紧急停机状态解析异常(Fail-Closed)"}
	}
	return st
}

func BlockReason(st State) string {
	if !st.Halted {
		return ""
	}
	if strings.TrimSpace(st.Reason) != "" {
		return "紧急停机中：" + strings.TrimSpace(st.Reason)
	}
	return "紧急停机中，禁止新委托"
}

// ReadFunc fetches a Redis key value as string; missIsNil treats redis.Nil / missing keys as non-halted.
type ReadFunc func(ctx context.Context, key string) (string, error)

// IsMissFunc returns true when an error from ReadFunc indicates the key simply does not exist.
type IsMissFunc func(err error) bool

// ReadFailClosed checks GlobalKey and (when userIDs > 0) each UserKey with Fail-Closed semantics.
// A nil reader or any non-miss error returns Halted=true.
func ReadFailClosed(ctx context.Context, read ReadFunc, isMiss IsMissFunc, userIDs ...int64) (State, error) {
	if read == nil {
		return State{Halted: true, Reason: "停机状态校验异常(Redis未初始化，Fail-Closed)"}, errors.New("halt reader is nil")
	}
	if isMiss == nil {
		isMiss = func(err error) bool { return err != nil && err.Error() == "redis: nil" }
	}
	keys := []string{GlobalKey}
	for _, uid := range userIDs {
		if uid > 0 {
			keys = append(keys, UserKey(uid))
		}
	}
	for _, key := range keys {
		raw, err := read(ctx, key)
		if err != nil {
			if isMiss(err) {
				continue
			}
			return State{Halted: true, Reason: "停机状态校验异常(Fail-Closed): " + err.Error()}, err
		}
		if strings.TrimSpace(raw) == "" {
			continue
		}
		st := Parse(raw)
		if st.Halted {
			return st, nil
		}
	}
	return State{}, nil
}
