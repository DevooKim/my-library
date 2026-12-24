package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"my-library/server/internal/auth"
	"my-library/server/internal/db"
)

func TestAuthFlow(t *testing.T) {
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	dist := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<!doctype html>")}}
	h := New(dist, conn, Options{Auth: testGuard(t), DataDir: t.TempDir()})
	do := func(method, path, body string, cookie *http.Cookie, hdr map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "192.0.2.10:4000"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		return resp
	}

	// Public: health, SPA shell, session check.
	for _, p := range []string{"/healthz", "/", "/library"} {
		if r := do("GET", p, "", nil, nil); r.Code != 200 {
			t.Fatalf("%s: %d", p, r.Code)
		}
	}
	if r := do("GET", "/healthz", "", nil, nil); !strings.Contains(r.Body.String(), `"status":"ok"`) {
		t.Fatalf("healthz body = %s", r.Body)
	}
	r := do("GET", "/api/auth/session", "", nil, nil)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"authenticated":false`) || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("anonymous session: %d %s %q", r.Code, r.Body, r.Header().Get("Cache-Control"))
	}

	// Protected without a session.
	for _, p := range []string{"/api/works", "/api/works/x", "/api/search?q=a", "/api/events", "/api/images/" + strings.Repeat("a", 64) + ".jpg",
		"/api/catalog/detail?type=movie&source=tmdb&sourceId=1", "/api/catalog/posters/test.jpg",
		"/api/catalog/covers/1-20261202115814.jpg", "/api/catalog/videos/jNQXAC9IVRw.jpg",
		"/api/backup", "/api/export.json", "/api/export.csv", "/openapi.json", "/openapi.yaml", "/docs", "/schemas/Work.json"} {
		r := do("GET", p, "", nil, nil)
		if r.Code != 401 || r.Header().Get("Content-Type") != "application/problem+json" || r.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %q", p, r.Code, r.Header().Get("Content-Type"))
		}
	}
	if r := do("PATCH", "/api/works/x/entry", `{"rating":2}`, nil, nil); r.Code != 401 {
		t.Fatalf("anonymous patch: %d", r.Code)
	}
	forged := &http.Cookie{Name: auth.CookieName, Value: "djE.AAAA"}
	if r := do("GET", "/api/works", "", forged, nil); r.Code != 401 {
		t.Fatalf("forged cookie: %d", r.Code)
	}

	// Cross-site login is refused before the password is checked; the Vite proxy case passes.
	if r := do("POST", "/api/auth/login", `{"password":"`+testPassword+`"}`, nil, map[string]string{"Sec-Fetch-Site": "cross-site"}); r.Code != 403 {
		t.Fatalf("cross-site login: %d", r.Code)
	}
	if r := do("POST", "/api/auth/login", `{"password":"`+testPassword+`"}`, nil, map[string]string{"Origin": "https://evil.example"}); r.Code != 403 {
		t.Fatalf("foreign origin login: %d", r.Code)
	}
	if r := do("POST", "/api/auth/login", `{"password":"wrong-password"}`, nil, nil); r.Code != 401 {
		t.Fatalf("wrong password: %d", r.Code)
	}
	login := do("POST", "/api/auth/login", `{"password":"`+testPassword+`"}`, nil, map[string]string{"Origin": "http://example.com", "Sec-Fetch-Site": "same-origin"})
	if login.Code != 204 || login.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("login: %d %s", login.Code, login.Body)
	}
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Secure {
		t.Fatalf("cookies = %+v", cookies)
	}
	session := cookies[0]
	if raw := login.Header().Get("Set-Cookie"); strings.Contains(raw, testPassword) {
		t.Fatal("cookie leaks password")
	}

	r = do("GET", "/api/works", "", session, nil)
	if r.Code != 200 || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("works with session: %d %q", r.Code, r.Header().Get("Cache-Control"))
	}
	if r := do("GET", "/api/missing", "", session, nil); r.Code != 404 {
		t.Fatalf("unknown api with session: %d", r.Code)
	}
	if r := do("GET", "/openapi.json", "", session, nil); r.Code != 200 {
		t.Fatalf("openapi with session: %d", r.Code)
	}
	r = do("GET", "/api/auth/session", "", session, nil)
	var status SessionStatus
	if err := json.Unmarshal(r.Body.Bytes(), &status); err != nil || !status.Authenticated || status.ExpiresAt == nil {
		t.Fatalf("session = %s", r.Body)
	}
	// Cross-site writes with a valid cookie are still refused.
	if r := do("PATCH", "/api/works/x/entry", `{"rating":2}`, session, map[string]string{"Sec-Fetch-Site": "cross-site"}); r.Code != 403 {
		t.Fatalf("cross-site patch: %d", r.Code)
	}

	logout := do("POST", "/api/auth/logout", "", session, nil)
	if logout.Code != 204 {
		t.Fatalf("logout: %d", logout.Code)
	}
	if c := logout.Result().Cookies(); len(c) != 1 || c[0].MaxAge >= 0 {
		t.Fatalf("logout cookie = %+v", c)
	}
	if r := do("GET", "/api/works", "", session, nil); r.Code != 401 {
		t.Fatalf("after logout: %d", r.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	h := New(fstest.MapFS{}, nil, Options{Auth: testGuard(t)})
	var last *httptest.ResponseRecorder
	for range 5 {
		req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"password":"nope-nope"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.7:1"
		// Proxy headers must not let a client pick its own limiter key.
		req.Header.Set("X-Forwarded-For", "203.0.113.99")
		last = httptest.NewRecorder()
		h.ServeHTTP(last, req)
	}
	if last.Code != 429 || last.Header().Get("Retry-After") == "" {
		t.Fatalf("5th failure: %d %q", last.Code, last.Header().Get("Retry-After"))
	}
	req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"password":"`+testPassword+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.7:2"
	req.Header.Set("X-Forwarded-For", "203.0.113.100")
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	if resp.Code != 429 {
		t.Fatalf("blocked client with right password: %d", resp.Code)
	}
}

func TestNilAuthFailsClosed(t *testing.T) {
	h := New(fstest.MapFS{}, nil, Options{})
	for _, p := range []string{"/api/works", "/api/backup", "/openapi.json"} {
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest("GET", p, nil))
		if resp.Code != 401 {
			t.Fatalf("%s: %d", p, resp.Code)
		}
	}
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"password":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(resp, req)
	if resp.Code != 503 {
		t.Fatalf("login without guard: %d", resp.Code)
	}
}

func TestImageCacheHeaders(t *testing.T) {
	dataDir := t.TempDir()
	name := strings.Repeat("b", 64) + ".jpg"
	if err := writeFile(filepath.Join(dataDir, "images", name), []byte("jpeg")); err != nil {
		t.Fatal(err)
	}
	h := authed(t, fstest.MapFS{}, nil, Options{DataDir: dataDir})
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, httptest.NewRequest("GET", "/api/images/"+name, nil))
	if resp.Code != 200 || resp.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" || resp.Header().Get("ETag") != `"`+name+`"` {
		t.Fatalf("image: %d cc=%q etag=%q", resp.Code, resp.Header().Get("Cache-Control"), resp.Header().Get("ETag"))
	}
	req304 := httptest.NewRequest("GET", "/api/images/"+name, nil)
	req304.Header.Set("If-None-Match", `"`+name+`"`)
	resp304 := httptest.NewRecorder()
	h.ServeHTTP(resp304, req304)
	if resp304.Code != http.StatusNotModified {
		t.Fatalf("image 304: %d", resp304.Code)
	}
}
