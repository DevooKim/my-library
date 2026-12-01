package api

import (
	"database/sql"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"my-library/server/internal/auth"
)

// Test-only credentials; never used outside this process.
const (
	testPassword = "test-password-1"
	testSecret   = "test-secret-0123456789abcdef0123456789"
)

func testGuard(t *testing.T) *auth.Guard {
	t.Helper()
	g, err := auth.New(auth.Config{Password: testPassword, Secret: testSecret})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// authed builds the real handler and attaches a valid session to every request.
func authed(t *testing.T, dist fs.FS, conn *sql.DB, opts Options) http.Handler {
	t.Helper()
	if opts.Auth == nil {
		opts.Auth = testGuard(t)
	}
	cookie, err := opts.Auth.Login("192.0.2.1:1", false, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	h := New(dist, conn, opts)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(cookie)
		h.ServeHTTP(w, r)
	})
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
