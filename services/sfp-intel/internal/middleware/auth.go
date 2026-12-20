package middleware

import (
	"errors"
	"net/http"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/rbac"
)

type Middleware struct {
	Auth *auth.Authenticator
}

func writeAuthError(w http.ResponseWriter, err error) {
	if errors.Is(err, auth.ErrUserLoadFailed) {
		response.Error(w, auth.ErrUserLoadFailed.Error())
		return
	}
	response.Unauthorized(w, err.Error())
}

func (m *Middleware) authenticateRequest(r *http.Request) (*auth.User, bool, error) {
	tok, fromCookie, err := rbac.ExtractRequestToken(r)
	if err != nil {
		return nil, false, err
	}
	if fromCookie {
		if cerr := rbac.ValidateCookieCSRF(r); cerr != nil {
			return nil, true, cerr
		}
	}
	user, err := m.Auth.AuthenticateToken(r.Context(), tok)
	return user, false, err
}

func (m *Middleware) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, csrfErr, err := m.authenticateRequest(r)
		if err != nil {
			if csrfErr {
				response.Forbidden(w, err.Error())
				return
			}
			writeAuthError(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), user)))
	})
}

func (m *Middleware) RequirePerms(perms ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, csrfErr, err := m.authenticateRequest(r)
			if err != nil {
				if csrfErr {
					response.Forbidden(w, err.Error())
					return
				}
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
