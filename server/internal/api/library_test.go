package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

func TestLibraryAPI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "library.db")
	open := func() *sql.DB {
		t.Helper()
		conn, err := db.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	conn := open()
	handler := authed(t, fstest.MapFS{}, conn, Options{})
	request := func(method, path, body string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if method == http.MethodPatch {
			req.Header.Set("Content-Type", "application/json")
		}
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s %s: got %d, want %d: %s", method, path, body, resp.Code, want, resp.Body)
		}
		return resp.Body.Bytes()
	}
	list := func() []library.Work {
		t.Helper()
		var works []library.Work
		if err := json.Unmarshal(request("GET", "/api/works", "", 200), &works); err != nil {
			t.Fatal(err)
		}
		return works
	}
	workResponse := func(body []byte) library.Work {
		t.Helper()
		var work library.Work
		if err := json.Unmarshal(body, &work); err != nil {
			t.Fatal(err)
		}
		return work
	}
	patch := func(id, body string) library.Work {
		t.Helper()
		return workResponse(request("PATCH", "/api/works/"+id+"/entry", body, 200))
	}

	if works := list(); works == nil || len(works) != 0 {
		t.Fatalf("empty list = %#v; want []", works)
	}
	if _, err := conn.ExecContext(t.Context(), `
		INSERT INTO works (id, type, source, source_id, title, creators, extra, runtime_min)
		VALUES ('film', 'movie', 'manual', 'film', '영화', '["감독"]', '{"genres":["SF"]}', 100),
		       ('book', 'book', 'manual', 'book', '책', '[]', '{}', NULL);
		INSERT INTO entries (id, work_id, status, updated_at)
		VALUES ('film-entry', 'film', 'wishlist', '2020-01-01T00:00:00.000Z'),
		       ('book-entry', 'book', 'wishlist', '2020-01-02T00:00:00.000Z');`); err != nil {
		t.Fatal(err)
	}
	if works := list(); len(works) != 2 || works[0].ID != "book" || works[1].ID != "film" || works[0].Creators == nil {
		t.Fatalf("list should be recent-first with [] for empty creators: %+v", works)
	}
	const detail = "/api/works/film"
	const update = detail + "/entry"
	original := workResponse(request("GET", detail, "", 200))
	if original.ID != "film" || len(original.Creators) != 1 || original.Creators[0] != "감독" || len(original.Genres) != 1 || original.Genres[0] != "SF" || original.RuntimeMin == nil || *original.RuntimeMin != 100 || original.Rating != nil {
		t.Fatalf("initial detail did not round-trip: %+v", original)
	}
	request("GET", "/api/works/missing", "", 404)
	request("PATCH", "/api/works/missing/entry", `{"rating":2}`, 404)
	for _, invalid := range []struct {
		body string
		code int
	}{
		{"", 400}, {`{`, 400}, {`null`, 422}, {`[]`, 422},
		{`{"rating":0}`, 422}, {`{"rating":11}`, 422}, {`{"rating":7.5}`, 422}, {`{"rating":"7"}`, 422},
		{`{"status":null}`, 422}, {`{"status":"watched"}`, 422}, {`{"title":"바꾸기"}`, 422},
		{`{"startedAt":"2026-02-29"}`, 422}, {`{"finishedAt":"2026-1-2"}`, 422},
		{`{"review":1}`, 422}, {`{"review":"한 줄\n두 줄"}`, 422},
		{`{"rating":1,"rating":2}`, 400}, {`{"review":"` + strings.Repeat("x", 17<<10) + `"}`, 413},
	} {
		request("PATCH", update, invalid.body, invalid.code)
	}
	if work := patch("film", `{}`); work.UpdatedAt != original.UpdatedAt || work.Status != "wishlist" || work.Rating != nil {
		t.Fatalf("empty or invalid patch changed entry: %+v", work)
	}

	today := time.Now().Format(time.DateOnly)
	isToday := func(value *string) bool {
		return value != nil && (*value == today || *value == time.Now().Format(time.DateOnly))
	}
	work := patch("film", `{"status":"in_progress","rating":9,"review":"좋아요"}`)
	if work.Status != "in_progress" || work.Rating == nil || *work.Rating != 9 || work.Review == nil || *work.Review != "좋아요" || !isToday(work.StartedAt) || work.FinishedAt != nil {
		t.Fatalf("first start did not persist fields/date: %+v", work)
	}
	work = patch("film", `{"status":"done","startedAt":"2024-02-29","finishedAt":"2024-03-01"}`)
	if work.Status != "done" || work.StartedAt == nil || *work.StartedAt != "2024-02-29" || work.FinishedAt == nil || *work.FinishedAt != "2024-03-01" || work.Rating == nil || *work.Rating != 9 || work.Review == nil {
		t.Fatalf("manual dates should override defaults, omitted fields should stay: %+v", work)
	}
	work = patch("film", `{"status":"done","review":null,"rating":null,"finishedAt":null}`)
	if work.FinishedAt != nil || work.Rating != nil || work.Review != nil || work.StartedAt == nil || *work.StartedAt != "2024-02-29" {
		t.Fatalf("explicit null should clear only selected fields: %+v", work)
	}
	// Keep the latest response: the restart check compares its updatedAt.
	if work = patch("film", `{"status":"done"}`); work.FinishedAt != nil {
		t.Fatal("repeating the same status restored a cleared date")
	}
	if book := patch("book", `{"status":"in_progress","startedAt":null}`); book.StartedAt != nil {
		t.Fatal("explicit null should win over first-transition autofill")
	}
	book := patch("book", `{"status":"done","rating":7,"review":"책 한 줄"}`)
	if !isToday(book.FinishedAt) {
		t.Fatal("first done transition did not fill finishedAt")
	}

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	handler = authed(t, fstest.MapFS{}, open(), Options{})
	if persisted := workResponse(request("GET", detail, "", 200)); persisted.Status != "done" || persisted.FinishedAt != nil || persisted.StartedAt == nil || *persisted.StartedAt != "2024-02-29" || persisted.UpdatedAt != work.UpdatedAt {
		t.Fatalf("restart lost edits: %+v", persisted)
	}
	if persisted := workResponse(request("GET", "/api/works/book", "", 200)); persisted.Rating == nil || *persisted.Rating != 7 || persisted.Review == nil || *persisted.Review != "책 한 줄" || persisted.FinishedAt == nil || *persisted.FinishedAt != *book.FinishedAt {
		t.Fatalf("restart lost rating, review, or automatic date: %+v", persisted)
	}
	patch("film", `{"status":"dropped"}`)
	// Keep the latest response: the restart check compares its updatedAt.
	if work = patch("film", `{"status":"done"}`); work.FinishedAt != nil {
		t.Fatal("status re-entry restored a cleared date after restart")
	}
	if book := patch("book", `{"status":"in_progress"}`); book.StartedAt != nil {
		t.Fatal("status re-entry restored a date suppressed by explicit null")
	}
}
