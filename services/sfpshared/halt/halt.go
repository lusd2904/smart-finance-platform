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
	"strconv"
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

// StringOrInt decodes JSON strings, 64-bit integers, or null into a canonical string
// and always serializes back as a JSON string.
type StringOrInt string

func (s *StringOrInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = ""
		return nil
	}
	if trimmed[0] == '"' {
		var str string
		if err := json.Unmarshal(trimmed, &str); err != nil {
			return err
		}
		*s = StringOrInt(str)
		return nil
	}
	n, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil {
		return fmt.Errorf("invalid halt by value: %w", err)
	}
	*s = StringOrInt(strconv.FormatInt(n, 10))
	return nil
}

func (s StringOrInt) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(s))
}

func (s StringOrInt) String() string {
	return string(s)
}

type State struct {
	Halted bool   `json:"halted"`
	Reason string `json:"reason"`
	By     string `json:"by,omitempty"`
	At     string `json:"at,omitempty"`
}

// UnmarshalJSON enforces DisallowUnknownFields while accepting JSON integers,
// strings, or null for the "by" field so legacy numeric writers (e.g. by: 1)
// never cause Fail-Closed lockouts after unhalting. Marshaling always emits "by"
// as a JSON string (omitted when empty).
func (s *State) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("halt state must be a JSON object")
	}
	var aux struct {
		Halted bool        `json:"halted"`
		Reason string      `json:"reason"`
		By     StringOrInt `json:"by,omitempty"`
		At     string      `json:"at,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&aux); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing JSON data in halt state")
	}
	s.Halted = aux.Halted
	s.Reason = aux.Reason
	s.By = string(aux.By)
	s.At = aux.At
	return nil
}

func Parse(raw string) State {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return State{}
	}
	if trimmed[0] != '{' {
		return State{Halted: true, Reason: "紧急停机状态解析异常(Fail-Closed)"}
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

// DBReadFunc reads durable halt state for a key (GlobalKey or UserKey(uid)) from
// persistent storage. found=false with err=nil means no record exists in DB.
type DBReadFunc func(ctx context.Context, key string) (State, bool, error)

// ReadFailClosed checks GlobalKey and (when userIDs > 0) each UserKey with Fail-Closed semantics.
// A nil reader or any non-miss error returns Halted=true.
func ReadFailClosed(ctx context.Context, read ReadFunc, isMiss IsMissFunc, userIDs ...int64) (State, error) {
	return ReadFailClosedWithDB(ctx, read, isMiss, nil, userIDs...)
}

// ReadFailClosedWithDB checks GlobalKey and (when userIDs > 0) each UserKey with
// Fail-Closed semantics. Redis (read) acts solely as an acceleration cache: on cache
// miss (isMiss), empty value, or nil read, dbRead is consulted as the durable source
// of truth. Any non-nil error from read (non-miss) or dbRead fails closed with Halted=true.
func ReadFailClosedWithDB(ctx context.Context, read ReadFunc, isMiss IsMissFunc, dbRead DBReadFunc, userIDs ...int64) (State, error) {
	if read == nil && dbRead == nil {
		return State{Halted: true, Reason: "停机状态校验异常(Redis未初始化，Fail-Closed)"}, errors.New("halt reader is nil")
	}
	if isMiss == nil {
		isMiss = func(err error) bool { return err != nil && err.Error() == "redis: nil" }
	}
	keys := make([]string, 0, 1+len(userIDs))
	keys = append(keys, GlobalKey)
	seen := make(map[int64]struct{}, len(userIDs))
	for _, uid := range userIDs {
		if uid > 0 {
			if _, dup := seen[uid]; dup {
				continue
			}
			seen[uid] = struct{}{}
			keys = append(keys, UserKey(uid))
		}
	}
	for _, key := range keys {
		needDB := read == nil
		if read != nil {
			raw, err := read(ctx, key)
			if err != nil {
				if !isMiss(err) {
					return State{Halted: true, Reason: "停机状态校验异常(Fail-Closed): " + err.Error()}, err
				}
				needDB = true
			} else if strings.TrimSpace(raw) == "" {
				needDB = true
			} else {
				st := Parse(raw)
				if st.Halted {
					return st, nil
				}
			}
		}
		if needDB && dbRead != nil {
			st, found, dbErr := dbRead(ctx, key)
			if dbErr != nil {
				return State{Halted: true, Reason: "停机状态数据库校验异常(Fail-Closed): " + dbErr.Error()}, dbErr
			}
			if found && st.Halted {
				return st, nil
			}
		}
	}
	return State{}, nil
}
