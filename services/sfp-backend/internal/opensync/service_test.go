package opensync

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
)

type memKV struct {
	mu       sync.Mutex
	vals     map[string]string
	sessions map[string]map[string]bool
}

func newMemKV() *memKV {
	return &memKV{vals: map[string]string{}, sessions: map[string]map[string]bool{}}
}

func (m *memKV) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.vals[key]
	if !ok {
		return "", errors.New("not found")
	}
	return v, nil
}

func (m *memKV) GetInt64(ctx context.Context, key string) (int64, error) {
	v, err := m.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

func (m *memKV) IncrWithTTL(_ context.Context, key string, _ time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, _ := strconv.ParseInt(m.vals[key], 10, 64)
	n++
	m.vals[key] = strconv.FormatInt(n, 10)
	return n, nil
}

func (m *memKV) Set(_ context.Context, key, val string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vals[key] = val
	return nil
}

func (m *memKV) Del(_ context.Context, keys ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range keys {
		delete(m.vals, k)
	}
	return nil
}

func (m *memKV) TrackUserSession(_ context.Context, userID int64, tokenKey string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	setKey := auth.UserSessionsKey(userID)
	if m.sessions[setKey] == nil {
		m.sessions[setKey] = map[string]bool{}
	}
	m.sessions[setKey][tokenKey] = true
	return nil
}

type fakeUsers struct {
	byName    map[string]*store.SysUser
	bundles   map[int64]*store.UserBundle
	bundleErr error
}

func (f fakeUsers) GetUserByName(_ context.Context, name string) (*store.SysUser, error) {
	return f.byName[name], nil
}

func (f fakeUsers) GetUserBundle(_ context.Context, userID int64) (*store.UserBundle, error) {
	if f.bundleErr != nil {
		return nil, f.bundleErr
	}
	if f.bundles != nil {
		return f.bundles[userID], nil
	}
	return &store.UserBundle{
		User:  store.SysUser{UserID: userID, Status: "0", DelFlag: "0"},
		Roles: []store.SysRole{{RoleID: 1, RoleKey: "admin"}},
	}, nil
}

type fakeKlineStore struct {
	rows        []klineread.DailyPageRow
	keysetCalls int
	offsetCalls int
}

func (f *fakeKlineStore) QueryDailyPageKeyset(_ context.Context, market, since, afterDate, afterSymbol string, pageSize int) ([]klineread.DailyPageRow, error) {
	f.keysetCalls++
	var out []klineread.DailyPageRow
	for _, r := range f.rows {
		if r.Market != market {
			continue
		}
		if since != "" && r.Date < since {
			continue
		}
		if afterDate != "" && (r.Date < afterDate || (r.Date == afterDate && r.Symbol <= afterSymbol)) {
			continue
		}
		out = append(out, r)
		if len(out) >= pageSize {
			break
		}
	}
	return out, nil
}

func (f *fakeKlineStore) QueryDailyPage(_ context.Context, market, since string, pageSize, offset int) ([]klineread.DailyPageRow, error) {
	f.offsetCalls++
	var all []klineread.DailyPageRow
	for _, r := range f.rows {
		if r.Market == market && (since == "" || r.Date >= since) {
			all = append(all, r)
		}
	}
	if offset >= len(all) {
		return []klineread.DailyPageRow{}, nil
	}
	end := offset + pageSize
	if end > len(all) {
		end = len(all)
	}
	return all[offset:end], nil
}

func TestPullDailyKlinesUsesMySQLKeyset(t *testing.T) {
	fk := &fakeKlineStore{
		rows: []klineread.DailyPageRow{
			{Symbol: "AAPL", Market: "US", Date: "2026-01-02", Open: "100", High: "105", Low: "99", Close: "104", Volume: "1000"},
			{Symbol: "NVDA", Market: "US", Date: "2026-01-02", Open: "120", High: "125", Low: "119", Close: "124", Volume: "2000"},
			{Symbol: "AAPL", Market: "US", Date: "2026-01-03", Open: "104", High: "108", Low: "103", Close: "107", Volume: "1500"},
		},
	}
	svc := &Service{
		cfg:   &config.Config{JWTSecret: "test-secret", JWTAlgorithm: "HS256"},
		kline: fk,
	}
	limit := 2
	p1, err := svc.Pull(context.Background(), PullRequest{
		Datasets: []string{"influx.daily"},
		Markets:  []string{"US"},
		Since:    "2026-01-01",
		Limit:    &limit,
	})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if p1["rowCount"] != 2 {
		t.Fatalf("page 1 rowCount=%v", p1["rowCount"])
	}
	nxt, ok := p1["nextCursor"].(map[string]interface{})
	if !ok || nxt["afterDate"] != "2026-01-02" || nxt["afterSymbol"] != "NVDA" {
		t.Fatalf("unexpected keyset cursor: %#v", p1["nextCursor"])
	}

	p2, err := svc.Pull(context.Background(), PullRequest{
		Datasets: []string{"influx.daily"},
		Markets:  []string{"US"},
		Since:    "2026-01-01",
		Cursor:   nxt,
		Limit:    &limit,
	})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if p2["rowCount"] != 1 || p2["nextCursor"] != nil {
		t.Fatalf("unexpected page 2: %#v", p2)
	}
	if fk.keysetCalls != 2 || fk.offsetCalls != 0 {
		t.Fatalf("expected 2 keyset calls and 0 offset calls, got %d/%d", fk.keysetCalls, fk.offsetCalls)
	}
}

func TestIssueTokenRateLimitUniformErrorsAndRandomSession(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("good-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	kv := newMemKV()
	svc := &Service{
		cfg: &config.Config{JWTSecret: "super-secret-key", JWTAlgorithm: "HS256"},
		users: fakeUsers{byName: map[string]*store.SysUser{
			"admin":    {UserID: 1, UserName: "admin", Password: string(hash), Status: "0"},
			"disabled": {UserID: 2, UserName: "disabled", Password: string(hash), Status: "1"},
		}},
		kv: kv,
	}

	// Missing user, wrong password, and disabled user all return the exact same message.
	_, errMissing := svc.IssueTokenFromIP(context.Background(), "nobody", "x", "10.0.0.1")
	_, errWrong := svc.IssueTokenFromIP(context.Background(), "admin", "bad", "10.0.0.2")
	_, errDisabled := svc.IssueTokenFromIP(context.Background(), "disabled", "good-pass", "10.0.0.3")
	for name, e := range map[string]error{"missing": errMissing, "wrong": errWrong, "disabled": errDisabled} {
		if e == nil || e.Error() != syncLoginFail {
			t.Fatalf("%s expected %q, got %v", name, syncLoginFail, e)
		}
	}

	// 10 failures on same (username, IP) triggers lockout on that IP without locking out other IPs.
	for i := 0; i < 10; i++ {
		_, _ = svc.IssueTokenFromIP(context.Background(), "admin", "wrong", "10.0.0.9")
	}
	if _, err := svc.IssueTokenFromIP(context.Background(), "admin", "good-pass", "10.0.0.9"); err == nil || !strings.Contains(err.Error(), "15分钟") {
		t.Fatalf("expected user+IP lockout after 10 failures on same IP, got %v", err)
	}
	if _, err := svc.IssueTokenFromIP(context.Background(), "admin", "good-pass", "10.0.0.99"); err != nil {
		t.Fatalf("distinct IP must not be locked out by attacker failures, got %v", err)
	}

	// IP lockout across distinct usernames.
	for i := 0; i < 10; i++ {
		_, _ = svc.IssueTokenFromIP(context.Background(), "u"+strconv.Itoa(i), "wrong", "10.0.0.88")
	}
	if _, err := svc.IssueTokenFromIP(context.Background(), "admin", "good-pass", "10.0.0.88"); err == nil || !strings.Contains(err.Error(), "15分钟") {
		t.Fatalf("expected IP lockout after 10 failures, got %v", err)
	}

	// Valid login produces random 32-char hex session_id and verifiable token.
	res, err := svc.IssueTokenFromIP(context.Background(), "admin", "good-pass", "10.0.0.50")
	if err != nil {
		t.Fatalf("valid login failed: %v", err)
	}
	tok := res["token"].(string)
	claims, err := svc.VerifyPullToken(context.Background(), "Bearer "+tok)
	if err != nil {
		t.Fatalf("verify token failed: %v", err)
	}
	sid, _ := claims["session_id"].(string)
	if len(sid) != 32 {
		t.Fatalf("expected 32-char hex session_id, got %q", sid)
	}
	for _, r := range sid {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			t.Fatalf("session_id not hex: %q", sid)
		}
	}

	// Empty authorization returns auth error instead of panicking.
	if _, err := svc.VerifyPullToken(context.Background(), ""); !IsAuthError(err) {
		t.Fatalf("expected auth error on empty header, got %v", err)
	}
	// alg:none token must be rejected.
	noneTok, _ := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"user_id": "1", "session_id": sid, "scope": syncTokenScope, "aud": syncTokenAud,
		"exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if _, err := svc.VerifyPullToken(context.Background(), "Bearer "+noneTok); !IsAuthError(err) {
		t.Fatalf("alg:none must be rejected, got %v", err)
	}
}

func TestVerifyPullTokenFailClosedAndUserStatusCheck(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("good-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{JWTSecret: "super-secret-key-at-least-32-bytes", JWTAlgorithm: "HS256"}
	kv := newMemKV()
	users := &fakeUsers{
		byName: map[string]*store.SysUser{
			"admin": {UserID: 10, UserName: "admin", Password: string(hash), Status: "0", DelFlag: "0"},
		},
		bundles: map[int64]*store.UserBundle{
			10: {
				User:  store.SysUser{UserID: 10, UserName: "admin", Status: "0", DelFlag: "0"},
				Roles: []store.SysRole{{RoleID: 1, RoleKey: "admin"}},
			},
		},
	}
	svc := &Service{cfg: cfg, users: users, kv: kv}
	res, err := svc.IssueTokenFromIP(context.Background(), "admin", "good-pass", "10.0.0.1")
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	tok := res["token"].(string)

	// 1) s.kv == nil must Fail-Closed
	svcNoKV := &Service{cfg: cfg, users: users, kv: nil}
	if _, err := svcNoKV.VerifyPullToken(context.Background(), "Bearer "+tok); !IsAuthError(err) {
		t.Fatalf("expected auth error when kv is nil (fail-closed), got %v", err)
	}

	// 2) s.users == nil must Fail-Closed
	svcNoUsers := &Service{cfg: cfg, users: nil, kv: kv}
	if _, err := svcNoUsers.VerifyPullToken(context.Background(), "Bearer "+tok); !IsAuthError(err) {
		t.Fatalf("expected auth error when users reader is nil (fail-closed), got %v", err)
	}

	// 3) User disabled -> rejected
	users.bundles[10] = &store.UserBundle{
		User:  store.SysUser{UserID: 10, UserName: "admin", Status: "1", DelFlag: "0"},
		Roles: []store.SysRole{{RoleID: 1, RoleKey: "admin"}},
	}
	if _, err := svc.VerifyPullToken(context.Background(), "Bearer "+tok); !IsAuthError(err) {
		t.Fatalf("disabled user pull token must be rejected, got %v", err)
	}

	// 4) User deleted -> rejected
	users.bundles[10] = &store.UserBundle{
		User:  store.SysUser{UserID: 10, UserName: "admin", Status: "0", DelFlag: "2"},
		Roles: []store.SysRole{{RoleID: 1, RoleKey: "admin"}},
	}
	if _, err := svc.VerifyPullToken(context.Background(), "Bearer "+tok); !IsAuthError(err) {
		t.Fatalf("deleted user pull token must be rejected, got %v", err)
	}

	// 5) User absent (GetUserBundle returns nil, as MySQL does for disabled/deleted users) -> rejected
	users.bundles[10] = nil
	if _, err := svc.VerifyPullToken(context.Background(), "Bearer "+tok); !IsAuthError(err) {
		t.Fatalf("missing user bundle pull token must be rejected, got %v", err)
	}

	// 6) User demoted from admin -> forbidden
	users.bundles[10] = &store.UserBundle{
		User:  store.SysUser{UserID: 10, UserName: "admin", Status: "0", DelFlag: "0"},
		Roles: []store.SysRole{{RoleID: 2, RoleKey: "viewer"}},
	}
	if _, err := svc.VerifyPullToken(context.Background(), "Bearer "+tok); !IsForbiddenError(err) {
		t.Fatalf("non-admin user pull token must be forbidden, got %v", err)
	}
}

func TestIssueTokenTrackedAndRevokedByAuthRevokeUserSessions(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	hash, err := bcrypt.GenerateFromPassword([]byte("good-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		JWTSecret:      "super-secret-key-at-least-32-bytes",
		JWTAlgorithm:   "HS256",
		JWTExpire:      time.Hour,
		JWTRedisExpire: time.Hour,
	}
	users := fakeUsers{
		byName: map[string]*store.SysUser{
			"admin": {UserID: 1, UserName: "admin", Password: string(hash), Status: "0", DelFlag: "0"},
		},
	}
	syncSvc := New(cfg, nil, rdb)
	syncSvc.users = users
	authSvc := auth.New(cfg, rdb, nil)

	ctx := context.Background()
	res, err := syncSvc.IssueTokenFromIP(ctx, "admin", "good-pass", "10.0.0.1")
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	tok := res["token"].(string)
	claims, err := syncSvc.VerifyPullToken(ctx, "Bearer "+tok)
	if err != nil {
		t.Fatalf("verify before revoke: %v", err)
	}
	sid := claims["session_id"].(string)
	isMember, err := rdb.SIsMember(ctx, auth.UserSessionsKey(1), syncRedisKeyPrefix+":"+sid).Result()
	if err != nil || !isMember {
		t.Fatalf("expected sync_token:%s tracked in user_sessions:1, err=%v", sid, err)
	}

	// Revoking user sessions must immediately invalidate the sync pull token.
	authSvc.RevokeUserSessions(ctx, 1)
	if _, err := syncSvc.VerifyPullToken(ctx, "Bearer "+tok); !IsAuthError(err) {
		t.Fatalf("expected revoked sync token rejected, got %v", err)
	}
}

func TestIssueTokenGlobalAccountLockoutAcrossIPs(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("good-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		cfg: &config.Config{JWTSecret: "super-secret-key", JWTAlgorithm: "HS256"},
		users: fakeUsers{byName: map[string]*store.SysUser{
			"admin": {UserID: 1, UserName: "admin", Password: string(hash), Status: "0"},
		}},
		kv: newMemKV(),
	}
	for i := 0; i < syncAccountMaxFail; i++ {
		_, _ = svc.IssueTokenFromIP(context.Background(), "admin", "bad", "192.0.2."+strconv.Itoa(i+1))
	}
	if _, err := svc.IssueTokenFromIP(context.Background(), "admin", "good-pass", "198.51.100.77"); err == nil || !strings.Contains(err.Error(), "15分钟") {
		t.Fatalf("expected global account lockout across distinct IPs, got %v", err)
	}
}

func TestBarkSensitiveTablesAndColumnsFiltered(t *testing.T) {
	for _, tbl := range []string{"plat_bark_subscription", "plat_bark_push_log"} {
		if !forbiddenTables[tbl] {
			t.Fatalf("expected %s in forbiddenTables", tbl)
		}
		svc := &Service{}
		if _, err := svc.pullMySQL(context.Background(), []string{"mysql.trade"}, []string{"US"}, "", map[string]interface{}{
			"dataset": "mysql.trade", "table": tbl, "pk": 0,
		}, 100); err == nil {
			t.Fatalf("expected pullMySQL to reject forbidden table %s", tbl)
		}
	}
	for _, col := range []string{"device_key", "DEVICE_KEY", "bark_key", "Bark_Key"} {
		if got := sanitizeValue(col, "v1:secret-key-value", nil); got != nil {
			t.Fatalf("expected sensitive column %s redacted to nil, got %#v", col, got)
		}
	}
}
