package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Test-only token; never used outside this process.
const testToken = "test-api-token-0123456789abcdef-0123"

func tokenGuard(t *testing.T, token string) (*Guard, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	g, err := New(Config{Password: testPassword, Secret: testSecret, APIToken: token, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	return g, c
}

func TestAPITokenConfig(t *testing.T) {
	short := "short-token-value-SECRET"
	_, err := FromEnv(func(k string) string {
		return map[string]string{"APP_PASSWORD": testPassword, "SESSION_SECRET": testSecret, "API_TOKEN": short}[k]
	})
	if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "API_TOKEN") || strings.Contains(err.Error(), short) {
		t.Fatalf("short token: %v", err)
	}
	if _, err := New(Config{Password: testPassword, Secret: testSecret, APIToken: short}); !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), short) {
		t.Fatalf("New with short token: %v", err)
	}
	cfg, err := FromEnv(func(k string) string {
		return map[string]string{"APP_PASSWORD": testPassword, "SESSION_SECRET": testSecret}[k]
	})
	if err != nil || cfg.APIToken != "" {
		t.Fatalf("token is optional: %+v %v", cfg.APIToken != "", err)
	}
	cfg, err = FromEnv(func(k string) string {
		return map[string]string{"APP_PASSWORD": testPassword, "SESSION_SECRET": testSecret, "API_TOKEN": " " + testToken + "\n"}[k]
	})
	if err != nil || cfg.APIToken != testToken {
		t.Fatalf("token with spaces: %v", err)
	}
}

func TestBearerAuthentication(t *testing.T) {
	req := func(addr, auth string) *http.Request {
		r := httptest.NewRequest("GET", "/api/works", nil)
		r.RemoteAddr = addr
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		return r
	}

	// No API_TOKEN: Bearer is never accepted and does not count as a failure.
	off, _ := tokenGuard(t, "")
	for range 10 {
		if _, err := off.Authenticate(req("192.0.2.1:1", "Bearer "+testToken)); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("disabled token: %v", err)
		}
	}

	g, c := tokenGuard(t, testToken)
	for _, h := range []string{"Bearer " + testToken, "bearer " + testToken, "Bearer  " + testToken + " "} {
		s, err := g.Authenticate(req("192.0.2.2:1", h))
		if err != nil || s.Nonce != APITokenNonce {
			t.Fatalf("%q: %v", h, err)
		}
	}
	for _, h := range []string{"", "Basic " + testToken, testToken, "Bearer", "Bearer " + testToken + "x"} {
		if _, ok := g.FromRequest(req("192.0.2.3:1", h)); ok {
			t.Fatalf("%q accepted", h)
		}
	}

	// Wrong tokens share the login limiter: 4x 401, then 429 even for the right token.
	g, c = tokenGuard(t, testToken)
	for i := range 4 {
		if _, err := g.Authenticate(req("192.0.2.4:1", "Bearer wrong-"+testToken)); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	var limited *LimitedError
	if _, err := g.Authenticate(req("192.0.2.4:2", "Bearer wrong-"+testToken)); !errors.As(err, &limited) || limited.RetryAfter <= 0 {
		t.Fatalf("5th attempt: %v", err)
	}
	if _, err := g.Authenticate(req("192.0.2.4:3", "Bearer "+testToken)); !errors.As(err, &limited) {
		t.Fatalf("right token while blocked: %v", err)
	}
	if _, err := g.Login("192.0.2.4:4", false, testPassword); !errors.As(err, &limited) {
		t.Fatalf("password login shares the block: %v", err)
	}
	// Another client and an existing cookie still work.
	if _, err := g.Authenticate(req("192.0.2.5:1", "Bearer "+testToken)); err != nil {
		t.Fatalf("other client: %v", err)
	}
	c.add(limitWindow)
	if _, err := g.Authenticate(req("192.0.2.4:5", "Bearer "+testToken)); err != nil {
		t.Fatalf("after the window: %v", err)
	}

	cookie, err := g.Login("192.0.2.6:1", false, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	r := req("192.0.2.6:1", "Bearer wrong")
	r.AddCookie(cookie)
	if s, err := g.Authenticate(r); err != nil || s.Nonce == APITokenNonce {
		t.Fatalf("cookie with a wrong bearer: %v", err)
	}
	if err := (&LimitedError{RetryAfter: time.Second}).Error(); strings.Contains(err, testToken) {
		t.Fatal("error mentions the token")
	}
}
