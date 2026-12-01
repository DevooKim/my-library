package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHealth(t *testing.T) {
	response := httptest.NewRecorder()
	New(fstest.MapFS{}, nil, Options{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "ok" {
		t.Fatalf("body = %s", response.Body.String())
	}
}

func TestSPA(t *testing.T) {
	const index = "<!doctype html><title>라이브러리</title>"
	dist := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte(index)},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('app')")},
	}
	handler := New(dist, nil, Options{})
	for _, tc := range []struct {
		method, path string
		status       int
		body         string
	}{
		{"GET", "/", 200, index},
		{"GET", "/library", 200, index},
		{"GET", "/library/", 200, index},
		{"GET", "/../go.mod", 404, ""},
		{"GET", "/assets/../index.html", 404, ""},
		{"GET", "/works/movie-1?from=library", 200, index},
		{"GET", "/assets/app.js", 200, "console.log('app')"},
		{"GET", "/assets/missing.js", 404, ""},
		{"GET", "/assets/missing", 404, ""},
		{"GET", "/missing.svg", 404, ""},
		{"GET", "/api", 401, ""}, // no session: protected before routing
		{"GET", "/api/missing", 401, ""},
		{"POST", "/library", 405, ""},
		{"HEAD", "/works/movie-1", 200, ""},
		{"HEAD", "/assets/app.js", 200, ""},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d", response.Code, tc.status)
			}
			if tc.body != "" && response.Body.String() != tc.body {
				t.Fatalf("body = %q", response.Body.String())
			}
			if tc.method == "HEAD" && response.Body.Len() != 0 {
				t.Fatal("HEAD returned body")
			}
			if tc.body == index && !strings.HasPrefix(response.Header().Get("Content-Type"), "text/html") {
				t.Fatal("HTML content type missing")
			}
			if tc.path == "/assets/app.js" && !strings.Contains(response.Header().Get("Content-Type"), "javascript") {
				t.Fatal("JS content type missing")
			}
		})
	}
}

func TestMissingBuild(t *testing.T) {
	response := httptest.NewRecorder()
	New(fstest.MapFS{}, nil, Options{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/library", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", response.Code)
	}
}
