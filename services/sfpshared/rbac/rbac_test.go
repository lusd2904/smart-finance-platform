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

	// 1. Stale epoch in Redis triggers DB fallback and re-warms Redis with current epoch.
	kv := &memKV{data: map[string]string{
		currentUserEpochKey: "5",
		"current_user:9":    `{"epoch":"4","user":{"userName":"stale","permissions":["old"]}}`,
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
	if !strings.Contains(kv.data["current_user:9"], `"epoch":"5"`) {
		t.Fatalf("expected re-warmed cache with epoch 5, got %s", kv.data["current_user:9"])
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
}
