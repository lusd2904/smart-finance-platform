package middleware

import (
	"errors"
	"net/http"

	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/rbac"
)

type Middleware struct {
	Auth *auth.Authenticator
}

func (m *Middleware) RequirePerms(perms ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok, fromCookie, err := rbac.ExtractRequestToken(r)
			if err != nil {
				response.Unauthorized(w, err.Error())
				return
			}
			if fromCookie {
				if cerr := rbac.ValidateCookieCSRF(r); cerr != nil {
					response.Forbidden(w, cerr.Error())
					return
				}
			}
			user, err := m.Auth.AuthenticateToken(r.Context(), tok)
			if err != nil {
				if errors.Is(err, auth.ErrUserLoadFailed) {
					response.Error(w, auth.ErrUserLoadFailed.Error())
					return
				}
				response.Unauthorized(w, err.Error())
				return
			}
			if !user.HasPerm(perms...) {
				response.Forbidden(w, "该用户无此接口权限")
				return
			}
			next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), user)))
		})
	}
}

func (m *Middleware) OptionalUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, fromCookie, err := rbac.ExtractRequestToken(r)
		if err == nil && (!fromCookie || rbac.ValidateCookieCSRF(r) == nil) {
			if user, aerr := m.Auth.AuthenticateToken(r.Context(), tok); aerr == nil {
				r = r.WithContext(auth.WithUser(r.Context(), user))
			}
		}
		next.ServeHTTP(w, r)
	})
}
