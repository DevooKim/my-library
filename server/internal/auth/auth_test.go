package auth

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testPassword = "test-password-1"
	testSecret   = "test-secret-0123456789abcdef0123456789"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newGuard(t *testing.T, mode SecureMode) (*Guard, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	g, err := New(Config{Password: testPassword, Secret: testSecret, Secure: mode, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	return g, c
}

func TestFromEnvFailsClosed(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"empty":        {},
		"no secret":    {"APP_PASSWORD": testPassword},
		"short secret": {"APP_PASSWORD": testPassword, "SESSION_SECRET": "short"},
		"no password":  {"SESSION_SECRET": testSecret},
		"bad secure":   {"APP_PASSWORD": testPassword, "SESSION_SECRET": testSecret, "COOKIE_SECURE": "yes"},
	} {
		if _, err := FromEnv(func(k string) string { return env[k] }); !errors.Is(err, ErrConfig) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	cfg, err := FromEnv(func(k string) string {
		return map[string]string{"APP_PASSWORD": testPassword, "SESSION_SECRET": testSecret}[k]
	})
	if err != nil || cfg.Secure != SecureAuto {
		t.Fatalf("cfg = %+v, err = %v", cfg.Secure, err)
	}
	if _, err := New(Config{}); !errors.Is(err, ErrConfig) {
		t.Fatalf("zero config accepted: %v", err)
	}
}

func TestSessionLifecycle(t *testing.T) {
	g, c := newGuard(t, SecureAuto)
	if _, err := g.Login("10.0.0.1:1", false, "wrong"); !errors.Is(err, ErrBadPassword) {
		t.Fatalf("wrong password: %v", err)
	}
	cookie, err := g.Login("10.0.0.1:1", false, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Secure || cookie.Path != "/" || cookie.MaxAge <= 0 {
		t.Fatalf("cookie attrs = %+v", cookie)
	}
	if strings.Contains(cookie.Value, testPassword) {
		t.Fatal("cookie leaks password")
	}
	s, ok := g.Check(cookie.Value)
	if !ok {
		t.Fatal("fresh session rejected")
	}
	// Tampering, other keys, and expiry are rejected.
	if _, ok := g.Check(cookie.Value[:len(cookie.Value)-2] + "AA"); ok {
		t.Fatal("tampered cookie accepted")
	}
	other, err := New(Config{Password: "another-password", Secret: testSecret, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := other.Check(cookie.Value); ok {
		t.Fatal("session survived a password change")
	}
	if r, _ := g.Refresh(s, false); r != nil {
		t.Fatal("refreshed too early")
	}
	c.add(DefaultTTL/2 + time.Hour)
	fresh, err := g.Refresh(s, false)
	if err != nil || fresh == nil {
		t.Fatalf("refresh: %v %v", fresh, err)
	}
	if _, ok := g.Check(cookie.Value); !ok {
		t.Fatal("refresh logged out the old cookie")
	}
	c.add(DefaultTTL)
	if _, ok := g.Check(fresh.Value); ok {
		t.Fatal("expired session accepted")
	}

	cookie, _ = g.Login("10.0.0.1:1", true, testPassword)
	clear := g.Logout(cookie.Value, true)
	if clear.MaxAge >= 0 || clear.Value != "" {
		t.Fatalf("logout cookie = %+v", clear)
	}
	if _, ok := g.Check(cookie.Value); ok {
		t.Fatal("logged-out session accepted")
	}
}

func TestSecureModes(t *testing.T) {
	for _, tc := range []struct {
		mode SecureMode
		tls  bool
		want bool
	}{{SecureAuto, false, false}, {SecureAuto, true, true}, {SecureAlways, false, true}, {SecureNever, true, false}} {
		g, _ := newGuard(t, tc.mode)
		cookie, err := g.Login("10.0.0.1:1", tc.tls, testPassword)
		if err != nil {
			t.Fatal(err)
		}
		if cookie.Secure != tc.want {
			t.Errorf("%s tls=%v: secure=%v", tc.mode, tc.tls, cookie.Secure)
		}
	}
}

func TestLoginLimit(t *testing.T) {
	g, c := newGuard(t, SecureAuto)
	var limited *LimitedError
	for i := 1; i <= limitPerClient; i++ {
		_, err := g.Login("10.0.0.2:5555", false, "nope")
		if i < limitPerClient && !errors.Is(err, ErrBadPassword) {
			t.Fatalf("attempt %d: %v", i, err)
		}
		if i == limitPerClient && !errors.As(err, &limited) {
			t.Fatalf("attempt %d not limited: %v", i, err)
		}
	}
	// Even the right password is refused while blocked; other clients still work.
	if _, err := g.Login("10.0.0.2:6000", false, testPassword); !errors.As(err, &limited) || limited.RetryAfter <= 0 {
		t.Fatalf("blocked client logged in: %v", err)
	}
	if _, err := g.Login("10.0.0.3:1", false, testPassword); err != nil {
		t.Fatalf("other client: %v", err)
	}
	c.add(limitWindow)
	if _, err := g.Login("10.0.0.2:1", false, testPassword); err != nil {
		t.Fatalf("after window: %v", err)
	}
}

func TestGlobalLimitConcurrent(t *testing.T) {
	g, _ := newGuard(t, SecureAuto)
	var wg sync.WaitGroup
	for i := range limitGlobal + 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = g.Login(fmt.Sprintf("10.1.%d.%d:1", i/200, i%200), false, "nope")
		}()
	}
	wg.Wait()
	var limited *LimitedError
	if _, err := g.Login("10.9.9.9:1", false, testPassword); !errors.As(err, &limited) {
		t.Fatalf("global limit not applied: %v", err)
	}
}
