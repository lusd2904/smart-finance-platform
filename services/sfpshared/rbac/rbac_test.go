package rbac

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type memKV struct {
	data map[string]string
}

func (m *memKV) Get(_ context.Context, key string) (string, bool, error) {
	v, ok := m.data[key]
	return v, ok, nil
}

func (m *memKV) Set(_ context.Context, key, val string, _ time.Duration) error {
	m.data[key] = val
	return nil
}

// Minimal driver to verify DB fallback without external sqlmock dependency.
type stubResult struct {
	userFound bool
	userErr   error
	userName  string
	roles     [][]driver.Value
	perms     [][]driver.Value
}

type stubDriver struct{ state *stubResult }

func (d *stubDriver) Open(_ string) (driver.Conn, error) { return &stubConn{state: d.state}, nil }

type stubConn struct{ state *stubResult }

func (c *stubConn) Prepare(_ string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *stubConn) Close() error                          { return nil }
func (c *stubConn) Begin() (driver.Tx, error)             { return nil, errors.New("unused") }

func (c *stubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	q := strings.ToLower(query)
	switch {
	case strings.Contains(q, "select user_name from sys_user"):
		if c.state.userErr != nil {
			return nil, c.state.userErr
		}
		if !c.state.userFound {
			return &memRows{cols: []string{"user_name"}}, nil
		}
		return &memRows{cols: []string{"user_name"}, data: [][]driver.Value{{c.state.userName}}}, nil
	case strings.Contains(q, "from sys_user u") && strings.Contains(q, "r.role_key"):
		return &memRows{cols: []string{"role_id", "role_key"}, data: c.state.roles}, nil
	case strings.Contains(q, "ifnull(m.perms"):
		return &memRows{cols: []string{"perms"}, data: c.state.perms}, nil
	default:
		return nil, errors.New("unexpected query: " + query)
	}
}

type memRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *memRows) Columns() []string { return r.cols }
func (r *memRows) Close() error      { return nil }
func (r *memRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func init() {
	sql.Register("rbac_stub", &stubDriver{state: sharedStub})
}

var sharedStub = &stubResult{}

func TestLoadPermissionsDBFallbackAndEpochHealing(t *testing.T) {
	db, err := sql.Open("rbac_stub", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 1. Stale epoch in Redis triggers DB fallback and writes ONLY to rbac_perms:<uid> (never overwrites current_user:<uid>).
	staleCurrent := `{"epoch":"4","user":{"user":{"userId":9,"userName":"stale"},"permissions":["old"]}}`
	kv := &memKV{data: map[string]string{
		currentUserEpochKey: "5",
		"current_user:9":    staleCurrent,
	}}
	*sharedStub = stubResult{
		userFound: true,
		userName:  "alice",
		roles:     [][]driver.Value{{int64(2), "analyst"}},
		perms:     [][]driver.Value{{"trade:order:add"}, {"market:quote:list"}, {""}},
	}
	perms, name, err := LoadPermissions(context.Background(), kv, db, 9, time.Hour)
	if err != nil {
		t.Fatalf("expected DB fallback success, got %v", err)
	}
	if name != "alice" || len(perms) != 2 || !HasPerm(perms, "trade:order:add") {
		t.Fatalf("unexpected fallback result name=%q perms=%v", name, perms)
	}
	if !strings.Contains(kv.data[PermsCacheKey(9)], `"epoch":"5"`) {
		t.Fatalf("expected re-warmed rbac_perms cache with epoch 5, got %s", kv.data[PermsCacheKey(9)])
	}
	if kv.data["current_user:9"] != staleCurrent {
		t.Fatalf("must not overwrite current_user:9, got %s", kv.data["current_user:9"])
	}

	// 1b. Nested sfp-backend 3-layer payload extracts userName properly.
	kv3 := &memKV{data: map[string]string{
		currentUserEpochKey: "5",
		"current_user:9":    `{"epoch":"5","user":{"user":{"userId":9,"userName":"bob"},"permissions":["trade:order:list"]}}`,
	}}
	perms, name, err = LoadPermissions(context.Background(), kv3, nil, 9, time.Hour)
	if err != nil || name != "bob" || !HasPerm(perms, "trade:order:list") {
		t.Fatalf("3-layer cache parse failed: name=%q perms=%v err=%v", name, perms, err)
	}

	// 2. Transient DB error returns ErrUserLoadFailed (5xx), not 401.
	kvMiss := &memKV{data: map[string]string{}}
	*sharedStub = stubResult{userErr: errors.New("mysql conn refused")}
	if _, _, err := LoadPermissions(context.Background(), kvMiss, db, 9, time.Hour); !errors.Is(err, ErrUserLoadFailed) {
		t.Fatalf("expected ErrUserLoadFailed, got %v", err)
	}

	// 3. Disabled/missing user returns ErrUserInvalid (401).
	*sharedStub = stubResult{userFound: false}
	if _, _, err := LoadPermissions(context.Background(), kvMiss, db, 9, time.Hour); !errors.Is(err, ErrUserInvalid) {
		t.Fatalf("expected ErrUserInvalid, got %v", err)
	}

	// 4. ParsePositiveInt64 rejects overflow values that would wrap around to 1.
	for _, bad := range []string{"", "0", "-1", "abc", "9223372036854775808", "18446744073709551617"} {
		if _, err := ParsePositiveInt64(bad); err == nil {
			t.Fatalf("ParsePositiveInt64(%q) should fail", bad)
		}
	}
	if n, err := ParsePositiveInt64("42"); err != nil || n != 42 {
		t.Fatalf("ParsePositiveInt64(42) = %d, %v", n, err)
	}
}
