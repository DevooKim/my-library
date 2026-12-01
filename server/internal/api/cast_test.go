package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/fstest"

	"my-library/server/internal/library"
	"my-library/server/internal/media/catalog"
)

// snapshot is every stored value a cast refresh must leave alone.
func snapshot(t *testing.T, conn *sql.DB, id string) (string, map[string]any) {
	t.Helper()
	var work, entry, rounds, extra string
	err := conn.QueryRow(`SELECT json_array(type, source, source_id, title, original_title, creators, release_date, runtime_min,
		episode_count, episode_runtime, duration_sec, page_count, description, url, poster_path, backdrop_path, thumbhash,
		dominant_color, created_at, updated_at), extra FROM works WHERE id = ?`, id).Scan(&work, &extra)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT json_array(status, rating, review, platform, started_at, finished_at, seen_in_progress,
		seen_done, created_at, updated_at) FROM entries WHERE work_id = ?`, id).Scan(&entry); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT COALESCE(json_group_array(json_array(number, finished_at, rating, platform, updated_at)), '[]')
		FROM (SELECT * FROM rounds WHERE work_id = ? ORDER BY number)`, id).Scan(&rounds); err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal([]byte(extra), &keys); err != nil {
		t.Fatal(err)
	}
	return work + entry + rounds, keys
}

func (h *harness) refreshCast(id string, want int) CastRefreshResult {
	h.t.Helper()
	var out CastRefreshResult
	body := h.do("POST", "/api/works/"+id+"/cast-refresh", "", want)
	if want == 200 {
		if err := json.Unmarshal(body, &out); err != nil {
			h.t.Fatal(err)
		}
	}
	return out
}

func TestRegisterStoresCast(t *testing.T) {
	h := newHarness(t)
	h.screen.cast = []string{"티모시 샬라메", "", "젠데이아", "티모시 샬라메", "레베카 퍼거슨", "오스카 아이작", "하비에르 바르뎀", "조시 브롤린"}
	w := h.register(`{"type":"movie","source":"tmdb","sourceId":"10"}`, 201).Work
	if want := []string{"티모시 샬라메", "젠데이아", "레베카 퍼거슨", "오스카 아이작", "하비에르 바르뎀"}; !slices.Equal(w.Cast, want) {
		t.Fatalf("cast = %v", w.Cast)
	}
	// No credits must not block registration.
	h.screen.cast = nil
	if w := h.register(`{"type":"tv","source":"tmdb","sourceId":"11-s2"}`, 201).Work; w.Cast != nil {
		t.Fatalf("cast without credits = %v", w.Cast)
	}
}

// A refresh changes only extra.cast on a work with a record, rounds, stored
// artwork and image job candidates, even while another writer updates extra.
func TestRefreshCastKeepsEverythingElse(t *testing.T) {
	h := newHarness(t)
	w := h.register(`{"type":"tv","source":"tmdb","sourceId":"7-s2","rating":8,"review":"좋다"}`, 201).Work
	h.do("PATCH", "/api/works/"+w.ID+"/entry", `{"platform":"넷플릭스","finishedAt":"2024-03-01"}`, 200)
	h.do("POST", "/api/works/"+w.ID+"/rounds", `{"finishedAt":"2025-01-02","rating":10,"platform":"왓챠","requestId":"req-1"}`, 200)
	if _, err := h.conn.Exec(`UPDATE works SET poster_path = 'images/`+fmt.Sprintf("%064d", 1)+`.jpg', thumbhash = 'AAAA',
		dominant_color = '#112233' WHERE id = ?`, w.ID); err != nil {
		t.Fatal(err)
	}
	before, extra := snapshot(t, h.conn, w.ID)
	if extra["_imagePoster"] == nil || extra["genres"] == nil || extra["cast"] != nil {
		t.Fatalf("extra before = %v", extra)
	}

	var asked string
	h.screen.cast = []string{"홍진호", "서동주"}
	h.screen.hook = func(kind, id string) {
		asked = kind + " " + id
		// An image job candidate written while the provider call is in flight.
		if _, err := h.conn.Exec(`UPDATE works SET extra = json_set(extra, '$._imageBackdrop', json('["https://image.tmdb.org/t/p/w1280/x.jpg"]')) WHERE id = ?`, w.ID); err != nil {
			t.Error(err)
		}
	}
	res := h.refreshCast(w.ID, 200)
	if asked != "tv 7-s2" {
		t.Fatalf("provider asked for %q, want the stored id without its tv: prefix", asked)
	}
	if !res.Updated || !slices.Equal(res.Work.Cast, []string{"홍진호", "서동주"}) || *res.Work.Rating != 8 || *res.Work.Platform != "넷플릭스" {
		t.Fatalf("refresh = %+v", res)
	}
	after, extraAfter := snapshot(t, h.conn, w.ID)
	if after != before {
		t.Fatalf("refresh changed more than cast:\n%s\n%s", before, after)
	}
	if extraAfter["_imagePoster"] == nil || extraAfter["_imageBackdrop"] == nil || fmt.Sprint(extraAfter["genres"]) != fmt.Sprint(extra["genres"]) {
		t.Fatalf("extra keys lost: %v", extraAfter)
	}

	// Failure, timeout-like errors and empty credits keep the stored cast.
	h.screen.hook = nil
	for _, fail := range []error{catalog.ErrUpstream, fmt.Errorf("slow: %w", catalog.ErrUpstream)} {
		h.screen.fail = fail
		h.refreshCast(w.ID, 502)
	}
	h.screen.fail = catalog.ErrNotConfigured
	h.refreshCast(w.ID, 503)
	h.screen.fail = nil
	h.screen.cast = nil
	if res := h.refreshCast(w.ID, 200); res.Updated || !slices.Equal(res.Work.Cast, []string{"홍진호", "서동주"}) {
		t.Fatalf("empty credits = %+v", res)
	}
	if after2, _ := snapshot(t, h.conn, w.ID); after2 != before {
		t.Fatal("failed refreshes changed the work")
	}
}

func TestRefreshCastIDsAndRefusals(t *testing.T) {
	h := newHarness(t)
	var asked []string
	h.screen.hook = func(kind, id string) { asked = append(asked, kind+" "+id) }
	h.screen.cast = []string{"배우"}
	movie := h.register(`{"type":"movie","source":"tmdb","sourceId":"7"}`, 201).Work
	// A series registered before seasons existed keeps its plain series id.
	legacy := h.register(`{"type":"tv","source":"tmdb","sourceId":"8"}`, 201).Work
	asked = nil
	h.refreshCast(movie.ID, 200)
	h.refreshCast(legacy.ID, 200)
	if fmt.Sprint(asked) != "[movie 7 tv 8]" {
		t.Fatalf("asked %v", asked)
	}

	manual := h.register(`{"type":"movie","source":"manual","manual":{"title":"직접"}}`, 201).Work
	book := h.register(`{"type":"book","source":"naver","sourceId":"9791158887544"}`, 201).Work
	video := h.register(`{"type":"youtube","source":"youtube","sourceId":"BMMT97_eSI8"}`, 201).Work
	for _, id := range []string{manual.ID, book.ID, video.ID} {
		h.refreshCast(id, 422)
	}
	if manual.Cast != nil {
		t.Fatal("manual work has cast")
	}
	h.refreshCast("missing", 404)
	h.screen.fail = catalog.ErrNotFound
	h.refreshCast(movie.ID, 502)

	// Without a session the route is refused before any provider call.
	h.screen.fail = nil
	asked = nil
	opts := Options{Auth: testGuard(t), Providers: library.Providers{Screen: h.screen}, Hub: h.hub}
	res := httptest.NewRecorder()
	New(fstest.MapFS{}, h.conn, opts).ServeHTTP(res, httptest.NewRequest("POST", "/api/works/"+movie.ID+"/cast-refresh", nil))
	if res.Code != 401 || len(asked) != 0 {
		t.Fatalf("unauthenticated refresh: %d, asked %v", res.Code, asked)
	}

	// Without a TMDB client the refresh reports not configured and changes nothing.
	noScreen := authed(t, fstest.MapFS{}, h.conn, Options{Hub: h.hub})
	res = httptest.NewRecorder()
	noScreen.ServeHTTP(res, httptest.NewRequest("POST", "/api/works/"+movie.ID+"/cast-refresh", nil))
	if res.Code != 503 {
		t.Fatalf("not configured: %d", res.Code)
	}
}
