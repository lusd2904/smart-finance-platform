package middleware

import (
	"errors"
	"net/http"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/response"
)

type Middleware struct {
	Auth *auth.Service
}

func (m *Middleware) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := m.Auth.Authenticate(r.Context(), r.Header.Get("Authorization"))
		if err != nil {
			writeAuthError(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), user)))
	})
}

func (m *Middleware) RequirePerms(perms ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, err := m.Auth.Authenticate(r.Context(), r.Header.Get("Authorization"))
			if err != nil {
				writeAuthError(w, err)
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

// writeAuthError: R7——权限加载时的 DB 故障返回 500（前端不会因此被登出），其余鉴权失败仍为 401。
func writeAuthError(w http.ResponseWriter, err error) {
	if errors.Is(err, auth.ErrUserLoadFailed) {
		response.Error(w, auth.ErrUserLoadFailed.Error())
		return
	}
	response.Unauthorized(w, err.Error())
}
