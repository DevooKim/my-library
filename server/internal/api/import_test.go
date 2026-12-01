package api

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"my-library/server/internal/backup"
)

func TestImportCSVAPI(t *testing.T) {
	h := newHarness(t)
	post := func(query string, body []byte, want int) backup.ImportReport {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/import.csv"+query, bytes.NewReader(body))
		req.Header.Set("Content-Type", "text/csv")
		res := httptest.NewRecorder()
		h.handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("import%s: got %d, want %d: %s", query, res.Code, want, res.Body)
		}
		var out backup.ImportReport
		if want == 200 {
			if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	// A real registration and an export of it.
	existing := h.register(`{"type":"movie","source":"tmdb","sourceId":"7","rating":8}`, 201).Work
	csvText := string(h.do("GET", "/api/export.csv", "", 200))
	header, _, _ := strings.Cut(csvText, "\n")
	file := []byte(csvText +
		`,movie,새 영화,,,,done,10,5,"좋았다, 정말",극장,,2026-12-01,,tmdb,movie:8,,,,"[{""number"":1},{""number"":2,""finishedAt"":""2026-12-02"",""rating"":6}]",` + "\n" +
		`,movie,깨진 행,,,,done,99,,,,,,,tmdb,movie:9,,,,,` + "\n")

	preview := post("", file, 200)
	if preview.Committed || preview.Added != 1 || preview.Duplicates != 1 || preview.Invalid != 1 {
		t.Fatalf("preview = %+v", preview)
	}
	if n := len(h.stats("2026-12").Platforms); n != 0 {
		t.Fatalf("preview changed stats: %d platforms", n)
	}
	report := post("?commit=true", file, 200)
	if !report.Committed || report.Added != 1 || report.Rounds != 1 {
		t.Fatalf("report = %+v", report)
	}
	// The imported record shows up in the same library list and statistics.
	var list []struct {
		Title    string  `json:"title"`
		Rating   *int64  `json:"rating"`
		Platform *string `json:"platform"`
	}
	if err := json.Unmarshal(h.do("GET", "/api/works", "", 200), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("works = %+v", list)
	}
	dec := h.stats("2026-12")
	if dec.Rounds < 2 || len(dec.Platforms) == 0 || dec.Platforms[0].Platform != "극장" {
		t.Fatalf("stats = %+v", dec)
	}
	_ = existing

	// Whole-file errors: 422 with a message, nothing saved.
	post("?commit=true", []byte("name,score\n"), 422)
	post("?commit=true", append([]byte(header+"\n,movie,"), 0xC1, 0xA6), 422)
	post("?commit=true", bytes.Repeat([]byte("a"), backup.ImportMaxBytes+1), 413)

	// No session, no import.
	anon := New(fstest.MapFS{}, h.conn, Options{Auth: testGuard(t)})
	req := httptest.NewRequest("POST", "/api/import.csv?commit=true", bytes.NewReader(file))
	req.Header.Set("Content-Type", "text/csv")
	res := httptest.NewRecorder()
	anon.ServeHTTP(res, req)
	if res.Code != 401 {
		t.Fatalf("unauthenticated = %d", res.Code)
	}
}
