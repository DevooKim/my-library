package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/auth"
)

const authPrefix = "/api/auth/"

// clientInfo captures connection facts the auth layer needs. Proxy headers
// are deliberately ignored.
type clientInfo struct {
	remoteAddr string
	tls        bool
	cookie     string
}

func (c *clientInfo) Resolve(ctx huma.Context) []error {
	c.remoteAddr = ctx.RemoteAddr()
	c.tls = ctx.TLS() != nil
	if v, err := huma.ReadCookie(ctx, auth.CookieName); err == nil {
		c.cookie = v.Value
	}
	return nil
}

type loginInput struct {
	clientInfo
	Body struct {
		Password string `json:"password" minLength:"1" maxLength:"1024"`
	}
}

type cookieOutput struct {
	SetCookie []http.Cookie `header:"Set-Cookie"`
}

type sessionInput struct{ clientInfo }

// SessionStatus tells the web app whether to show the login screen.
type SessionStatus struct {
	Authenticated bool       `json:"authenticated"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
}

type sessionOutput struct {
	SetCookie []http.Cookie `header:"Set-Cookie"`
	Body      SessionStatus
}

func registerAuth(api huma.API, guard *auth.Guard) {
	huma.Post(api, authPrefix+"login", func(ctx context.Context, in *loginInput) (*cookieOutput, error) {
		if guard == nil {
			return nil, huma.Error503ServiceUnavailable("로그인을 쓸 수 없어요.")
		}
		cookie, err := guard.Login(in.remoteAddr, in.tls, in.Body.Password)
		var limited *auth.LimitedError
		switch {
		case errors.As(err, &limited):
			secs := int(math.Ceil(limited.RetryAfter.Seconds()))
			return nil, huma.ErrorWithHeaders(huma.Error429TooManyRequests("잠시 뒤 다시 시도해 주세요."),
				http.Header{"Retry-After": {strconv.Itoa(secs)}})
		case errors.Is(err, auth.ErrBadPassword):
			return nil, huma.Error401Unauthorized("비밀번호가 맞지 않아요.")
		case err != nil:
			return nil, huma.Error500InternalServerError("로그인하지 못했어요.")
		}
		return &cookieOutput{SetCookie: []http.Cookie{*cookie}}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "login"
		op.Tags = []string{"auth"}
		op.DefaultStatus = http.StatusNoContent
		op.Description = "Checks APP_PASSWORD and sets the HttpOnly session cookie. 429 with Retry-After after 5 failures per client in 15 minutes (50 overall)."
		op.Errors = []int{401, 403, 422, 429}
		op.MaxBodyBytes = 4 << 10
	})

	huma.Post(api, authPrefix+"logout", func(ctx context.Context, in *sessionInput) (*cookieOutput, error) {
		if guard == nil {
			return &cookieOutput{}, nil
		}
		return &cookieOutput{SetCookie: []http.Cookie{*guard.Logout(in.cookie, in.tls)}}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "logout"
		op.Tags = []string{"auth"}
		op.DefaultStatus = http.StatusNoContent
		op.Description = "Revokes the current session and clears the cookie. Always succeeds."
		op.Errors = []int{403}
	})

	huma.Get(api, authPrefix+"session", func(ctx context.Context, in *sessionInput) (*sessionOutput, error) {
		out := &sessionOutput{}
		s, ok := guard.Check(in.cookie)
		if !ok {
			return out, nil
		}
		if fresh, err := guard.Refresh(s, in.tls); err == nil && fresh != nil {
			out.SetCookie = []http.Cookie{*fresh}
			s.Expires = fresh.Expires
		}
		exp := s.Expires.UTC()
		out.Body = SessionStatus{Authenticated: true, ExpiresAt: &exp}
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "get-session"
		op.Tags = []string{"auth"}
		op.Description = "Public. Always 200. Renews the cookie when less than half of its 30 days remain."
	})
}

// public reports paths reachable without a session: health, login routes and
// the SPA shell with its static files. Everything else under /api, the MCP
// endpoint and the OpenAPI documents need a session.
func public(p string) bool {
	switch {
	case p == "/healthz", strings.HasPrefix(p, authPrefix):
		return true
	case p == "/api", strings.HasPrefix(p, "/api/"):
		return false
	case p == mcpPath:
		return false
	case strings.HasPrefix(p, "/openapi"), p == "/docs", strings.HasPrefix(p, "/docs/"), strings.HasPrefix(p, "/schemas/"):
		return false
	}
	return true
}

// guardHandler applies CSRF protection, the session check and cache headers.
// A nil guard rejects every protected path (fail closed).
func guardHandler(guard *auth.Guard, next http.Handler) http.Handler {
	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		problem(w, http.StatusForbidden, "Forbidden", "다른 사이트에서 온 요청이에요.")
	}))
	return csrf.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		p := r.URL.Path
		if p == "/api" || strings.HasPrefix(p, "/api/") || !public(p) {
			h.Set("Cache-Control", "no-store")
		}
		// A tool's in-process request was authenticated as the MCP request.
		if !public(p) && !trusted(r) {
			_, err := guard.Authenticate(r)
			var limited *auth.LimitedError
			switch {
			case errors.As(err, &limited):
				h.Set("Retry-After", strconv.Itoa(int(math.Ceil(limited.RetryAfter.Seconds()))))
				problem(w, http.StatusTooManyRequests, "Too Many Requests", "잠시 뒤 다시 시도해 주세요.")
				return
			case err != nil:
				problem(w, http.StatusUnauthorized, "Unauthorized", "로그인이 필요해요.")
				return
			}
		}
		next.ServeHTTP(w, r)
	}))
}

func problem(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"title":"` + title + `","status":` + strconv.Itoa(status) + `,"detail":"` + detail + `"}`))
}
