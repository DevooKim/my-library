package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"my-library/server/internal/backup"
	"my-library/server/internal/db"
)

func TestBackupAndExportAPI(t *testing.T) {
	dataDir := t.TempDir()
	conn, err := db.Open(t.Context(), filepath.Join(dataDir, "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.Exec(`INSERT INTO works (id, type, source, source_id, title) VALUES ('w1', 'movie', 'manual', 'm1', '테스트')`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO entries (id, work_id, status, rating, finished_at) VALUES ('e1', 'w1', 'done', 7, '2026-11-30')`); err != nil {
		t.Fatal(err)
	}
	h := authed(t, fstest.MapFS{}, conn, Options{DataDir: dataDir})
	get := func(path string) *httptest.ResponseRecorder {
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest("GET", path, nil))
		if resp.Code != 200 {
			t.Fatalf("%s: %d %s", path, resp.Code, resp.Body)
		}
		if resp.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(resp.Header().Get("Content-Disposition"), "attachment;") {
			t.Fatalf("%s headers: %v", path, resp.Header())
		}
		return resp
	}

	resp := get("/api/backup")
	if resp.Header().Get("Content-Type") != "application/zip" || resp.Header().Get("Content-Length") != strconv.Itoa(resp.Body.Len()) {
		t.Fatalf("backup headers: %v (len %d)", resp.Header(), resp.Body.Len())
	}
	zipPath := filepath.Join(t.TempDir(), "b.zip")
	if err := os.WriteFile(zipPath, resp.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "vol")
	if _, err := backup.Restore(t.Context(), zipPath, target); err != nil {
		t.Fatal(err)
	}

	var ex backup.Export
	if err := json.Unmarshal(get("/api/export.json").Body.Bytes(), &ex); err != nil {
		t.Fatal(err)
	}
	if len(ex.Works) != 1 || *ex.Works[0].Entry.FinishedAt != "2026-11-30" {
		t.Fatalf("export = %+v", ex)
	}
	csv := get("/api/export.csv")
	if !strings.HasPrefix(csv.Header().Get("Content-Type"), "text/csv") || !strings.Contains(csv.Body.String(), "테스트") {
		t.Fatalf("csv: %v %s", csv.Header(), csv.Body)
	}
}
