package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/analysis"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/captcha"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/dashboard"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/menurouter"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/scheduler"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/transportcrypto"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/rbac"
)

type Server struct {
	Auth      *auth.Service
	DB        *store.DB
	Config    *config.Config
	Redis     *redis.Client
	Scheduler *scheduler.Runtime
	Commander *scheduler.Commander
	Crypto    *transportcrypto.Provider
	Dashboard *dashboard.Service
	Analysis  *analysis.Service
}

func (s *Server) Health(w http.ResponseWriter, _ *http.Request) {
	response.Success(w, map[string]string{"status": "ok"})
}

var captchaRateScript = redis.NewScript(httpx.FixedWindowLuaScript)

const (
	captchaIPMaxPerMin    = 30
	loginAccountMaxPerMin = 30
)

func (s *Server) CaptchaImage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.Redis != nil {
		if ip := loginClientIP(r); ip != "" {
			key := httpx.FixedWindowKey("captcha_ip_limit", ip, time.Minute, time.Now())
			if n, err := captchaRateScript.Run(ctx, s.Redis, []string{key}, int64(time.Minute/time.Millisecond)).Int64(); err == nil && n > captchaIPMaxPerMin {
				response.Warn(w, "请求过于频繁，请稍后再试")
				return
			}
		}
	}
	captchaEnabled := s.Auth.ConfigFlag(ctx, "sys.account.captchaEnabled", true)
	registerEnabled := s.Auth.ConfigFlag(ctx, "sys.account.registerUser", false)
	uuid := generateUUID()
	img, answer, err := captcha.Generate()
	if err != nil {
		response.Error(w, "验证码生成失败")
		return
	}
	_ = s.Auth.StoreCaptcha(ctx, uuid, answer)
	response.SuccessModel(w, "操作成功", map[string]interface{}{
		"captchaEnabled":  captchaEnabled,
		"registerEnabled": registerEnabled,
		"img":             img,
		"uuid":            uuid,
	})
}

func (s *Server) Login(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		response.Warn(w, "登录失败")
		return
	}
	if s.Auth == nil {
		response.Error(w, "认证服务未就绪")
		return
	}
	ctx := r.Context()
	username := strings.TrimSpace(r.FormValue("username"))
	// D1-14: 按账号维度的全局请求速率兜底，避免换 IP 高频刷登录/验证码接口。
	if s.Redis != nil && username != "" {
		acctKey := httpx.FixedWindowKey("login_account_rate", strings.ToLower(username), time.Minute, time.Now())
		if n, err := captchaRateScript.Run(ctx, s.Redis, []string{acctKey}, int64(time.Minute/time.Millisecond)).Int64(); err == nil && n > loginAccountMaxPerMin {
			response.Warn(w, "该账号登录请求过于频繁，请稍后再试")
			return
		}
	}
	captchaEnabled := s.Auth.ConfigFlag(ctx, "sys.account.captchaEnabled", true)
	token, err := s.Auth.LoginFromIP(ctx, username, r.FormValue("password"),
		r.FormValue("code"), r.FormValue("uuid"), captchaEnabled, loginClientIP(r))
	if err != nil {
		response.Warn(w, httpx.PublicErrorMsg("sfp-backend", err))
		return
	}
	if err := setSessionCookies(w, r, token, s.sessionCookieMaxAge()); err != nil {
		response.Error(w, "会话初始化失败")
		return
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Auth-Mode")), "cookie") {
		response.SuccessFlat(w, "登录成功", map[string]interface{}{"authenticated": true})
		return
	}
	response.SuccessFlat(w, "登录成功", map[string]interface{}{"token": token, "authenticated": true})
}

// CDTokenLogin 通过云壳等可信入口下发的长期可吊销高熵直达令牌换取标准登录会话。
// 公开白名单接口，绕过图形验证码；仅比对 SHA-256 哈希并强制 IP 级失败限流，严禁打印明文令牌。
func (s *Server) CDTokenLogin(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		response.ErrorHTTP(w, "认证服务未就绪")
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := parseJSON(r, &body); err != nil {
		body.Token = ""
	}
	token, err := s.Auth.LoginByDirectToken(r.Context(), body.Token, loginClientIP(r))
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrDirectTokenRateLimited):
			response.TooManyRequestsHTTP(w, "请求过于频繁，请稍后再试", 60)
		case errors.Is(err, auth.ErrDirectTokenInvalid):
			response.UnauthorizedHTTP(w, "直达令牌无效或已失效")
		default:
			response.ErrorHTTP(w, "登录服务暂不可用")
		}
		return
	}
	if err := setSessionCookies(w, r, token, s.sessionCookieMaxAge()); err != nil {
		response.ErrorHTTP(w, "会话初始化失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Auth-Mode")), "cookie") {
		response.SuccessFlat(w, "登录成功", map[string]interface{}{"authenticated": true})
		return
	}
	response.SuccessFlat(w, "登录成功", map[string]interface{}{"token": token, "authenticated": true})
}

func (s *Server) GetInfo(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	if user == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	if c, err := r.Cookie(rbac.SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		if xc, xerr := r.Cookie(rbac.CSRFCookieName); xerr != nil || strings.TrimSpace(xc.Value) == "" {
			if csrfTok, gerr := generateCSRFToken(); gerr == nil {
				setCSRFCookie(w, r, csrfTok, s.sessionCookieMaxAge())
			}
		}
	}
	p := user.Payload
	response.SuccessModel(w, "操作成功", map[string]interface{}{
		"permissions":        p.Permissions,
		"roles":              p.Roles,
		"user":               p.User,
		"isDefaultModifyPwd": p.IsDefaultModifyPwd,
		"isPasswordExpired":  p.IsPasswordExpired,
	})
}

func (s *Server) GetRouters(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	if user == nil {
		response.Unauthorized(w, "用户未登录，请先完成登录")
		return
	}
	if raw, ok := s.Auth.CachedRouters(r.Context(), user.UserID); ok {
		response.Success(w, json.RawMessage(raw))
		return
	}
	bundle, err := s.DB.GetUserBundle(r.Context(), user.UserID)
	if err != nil || bundle == nil {
		response.Error(w, "获取路由失败")
		return
	}
	routers := menurouter.BuildRouters(bundle.Menus)
	if raw, err := json.Marshal(routers); err == nil {
		s.Auth.StoreRouters(r.Context(), user.UserID, raw)
	}
	response.Success(w, routers)
}

func (s *Server) Logout(w http.ResponseWriter, r *http.Request) {
	tok, fromCookie, _ := rbac.ExtractRequestToken(r)
	if fromCookie {
		if err := rbac.ValidateCookieCSRF(r); err != nil {
			response.Forbidden(w, err.Error())
			return
		}
	}
	if s.Auth != nil && tok != "" {
		_ = s.Auth.Logout(r.Context(), tok)
	}
	clearSessionCookies(w, r)
	response.SuccessMsg(w, "退出成功")
}

func (s *Server) sessionCookieMaxAge() int {
	if s != nil && s.Config != nil && s.Config.JWTExpire > 0 {
		return int(s.Config.JWTExpire.Seconds())
	}
	return 8 * 3600
}

func isSecureRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}
	if strings.Contains(strings.ToLower(r.Header.Get("CF-Visitor")), `"https"`) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Origin"))), "https://")
}

func generateCSRFToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func setCSRFCookie(w http.ResponseWriter, r *http.Request, csrfTok string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     rbac.CSRFCookieName,
		Value:    csrfTok,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: false,
		Secure:   isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func setSessionCookies(w http.ResponseWriter, r *http.Request, token string, maxAge int) error {
	csrfTok, err := generateCSRFToken()
	if err != nil {
		return err
	}
	secure := isSecureRequest(r)
	http.SetCookie(w, &http.Cookie{
		Name:     rbac.SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	setCSRFCookie(w, r, csrfTok, maxAge)
	return nil
}

func clearSessionCookies(w http.ResponseWriter, r *http.Request) {
	secure := isSecureRequest(r)
	http.SetCookie(w, &http.Cookie{
		Name:     rbac.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     rbac.CSRFCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func generateUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// loginClientIP returns the client IP for login rate limiting. Forwarded
// headers are trusted only when the direct peer is loopback/private (i.e. the
// frontend nginx / cloudflared path); other peers (e.g. tailnet) use RemoteAddr.
func loginClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer != nil && (peer.IsLoopback() || peer.IsPrivate()) {
		if strings.TrimSpace(os.Getenv("TRUST_CF_HEADERS")) == "1" {
			if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); net.ParseIP(v) != nil {
				return v
			}
		}
		if v := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(v) != nil {
			return v
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if v := strings.TrimSpace(strings.Split(xff, ",")[0]); net.ParseIP(v) != nil {
				return v
			}
		}
	}
	return host
}
