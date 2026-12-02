package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
	"my-library/server/internal/media/catalog"
)

// refreshScreen answers Detail with answer(kind, id); every call is recorded.
type refreshScreen struct {
	mu     sync.Mutex
	calls  []string
	answer func(ctx context.Context, kind, id string) (catalog.Metadata, error)
}

func (f *refreshScreen) Search(context.Context, string, string) ([]catalog.SearchResult, error) {
	return nil, nil
}

func (f *refreshScreen) Seasons(context.Context, string) ([]catalog.SearchResult, error) {
	return nil, nil
}

func (f *refreshScreen) Detail(ctx context.Context, kind, id string) (catalog.Metadata, error) {
	f.mu.Lock()
	f.calls = append(f.calls, kind+" "+id)
	answer := f.answer
	f.mu.Unlock()
	return answer(ctx, kind, id)
}

type refreshVideo struct{ meta catalog.Metadata }

func (f refreshVideo) Resolve(_ context.Context, id string) (catalog.Metadata, error) {
	m := f.meta
	m.SourceID = id
	return m, nil
}

type refreshBooks struct{ meta catalog.Metadata }

func (refreshBooks) Search(context.Context, string) ([]catalog.SearchResult, error) { return nil, nil }

func (f refreshBooks) Detail(_ context.Context, isbn string) (catalog.Metadata, error) {
	m := f.meta
	m.SourceID = isbn
	return m, nil
}

// protected is everything a refresh must never write: entries, rounds, tags,
// jobs, image paths, color and the non-provider extra keys.
func protected(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var out string
	if err := conn.QueryRow(`SELECT json_array(
  (SELECT json_group_array(json_array(work_id, status, rating, review, platform, started_at, finished_at, seen_in_progress, seen_done, created_at, updated_at)) FROM (SELECT * FROM entries ORDER BY work_id)),
  (SELECT json_group_array(json_array(id, work_id, number, finished_at, rating, platform, request_id, created_at, updated_at)) FROM (SELECT * FROM rounds ORDER BY id)),
  (SELECT json_group_array(json_array(work_id, tag_id, source, created_at)) FROM (SELECT * FROM work_tags ORDER BY work_id, tag_id)),
  (SELECT json_group_array(json_array(id, kind, subject_id, status, attempts, run_after, input_hash, error, updated_at)) FROM (SELECT * FROM jobs ORDER BY id)),
  (SELECT json_group_array(json_array(id, poster_path, backdrop_path, thumbhash, dominant_color, json_extract(extra, '$.watch'), json_extract(extra, '$._imagePoster'), json_extract(extra, '$._imageBackdrop'), json_extract(extra, '$.videoId'))) FROM (SELECT * FROM works ORDER BY id)))`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func wholeDB(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var works string
	if err := conn.QueryRow(`SELECT COALESCE(json_group_array(json_array(id, type, source, source_id, title, original_title, creators, release_date,
  runtime_min, episode_count, episode_runtime, duration_sec, page_count, description, url, extra, updated_at)), '[]') FROM (SELECT * FROM works ORDER BY id)`).Scan(&works); err != nil {
		t.Fatal(err)
	}
	return works + protected(t, conn)
}

type refreshHarness struct {
	t       *testing.T
	conn    *sql.DB
	screen  *refreshScreen
	handler func(method, path string, want int) []byte
}

func newRefreshHarness(t *testing.T, p library.Providers) *refreshHarness {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &refreshHarness{t: t, conn: conn, screen: &refreshScreen{}}
	if p.Screen == nil {
		p.Screen = h.screen
	}
	handler := authed(t, fstest.MapFS{}, conn, Options{Providers: p, Hub: NewHub()})
	h.handler = func(method, path string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, res.Code, want, res.Body)
		}
		return res.Body.Bytes()
	}
	// A rated, reviewed TMDB movie with an extra round, user and AI tags, a
	// stored poster, a queued backdrop job and streaming data.
	for _, s := range []string{
		`INSERT INTO works (id, type, source, source_id, title, original_title, creators, release_date, runtime_min, description, url, poster_path, thumbhash, dominant_color, extra, created_at, updated_at)
VALUES ('m', 'movie', 'tmdb', 'movie:10', '옛 제목', 'Old', '["감독"]', '2020-01-01', 100, '저장된 줄거리', 'https://www.themoviedb.org/movie/10',
 'images/` + strings.Repeat("a", 64) + `.jpg', 'th', '#123456',
 '{"genres":["드라마"],"cast":["배우 1"],"watch":{"region":"KR","scope":"title","fetchedAt":"2026-11-01T00:00:00.000Z","providers":[]},"_imagePoster":["https://image.tmdb.org/t/p/w780/old.jpg"],"_imageBackdrop":["https://image.tmdb.org/t/p/w1280/old.jpg"]}',
 '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')`,
		`INSERT INTO entries (id, work_id, status, rating, review, platform, started_at, finished_at, seen_done, created_at, updated_at)
VALUES ('m', 'm', 'done', 8, '내 한줄평', '넷플릭스', '2026-01-01', '2026-01-02', 1, '2026-01-01T00:00:00.000Z', '2026-01-02T00:00:00.000Z')`,
		`INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, request_id) VALUES ('r2', 'm', 2, '2026-03-01', 10, '극장', 'req')`,
		`INSERT INTO tags (id, name) VALUES ('t1', '최애'), ('t2', 'sf')`,
		`INSERT INTO work_tags (work_id, tag_id, source) VALUES ('m', 't1', 'user'), ('m', 't2', 'ai')`,
		`INSERT INTO jobs (id, kind, subject_id, status, input_hash) VALUES ('j1', 'image.backdrop', 'm', 'queued', 'h1'), ('j2', 'image.poster', 'm', 'done', 'h2')`,
		`INSERT INTO works (id, type, source, source_id, title) VALUES ('s2', 'tv', 'tmdb', 'tv:8-s2', '시즌'), ('s0', 'tv', 'tmdb', 'tv:8', '시리즈'),
 ('man', 'movie', 'manual', 'man', '직접'), ('ala', 'book', 'aladin', '9788936434120', '알라딘 책'),
 ('yt', 'youtube', 'youtube', 'BMMT97_eSI8', '옛 영상'), ('bk', 'book', 'naver', '9791158887544', '옛 책')`,
		`INSERT INTO entries (id, work_id, status) VALUES ('s2', 's2', 'wishlist'), ('s0', 's0', 'in_progress'), ('man', 'man', 'wishlist'),
 ('ala', 'ala', 'wishlist'), ('yt', 'yt', 'wishlist'), ('bk', 'bk', 'wishlist')`,
		`UPDATE works SET duration_sec = 1065, description = '설명', creators = '["채널"]', extra = '{"videoId":"BMMT97_eSI8"}' WHERE id = 'yt'`,
	} {
		if _, err := conn.Exec(s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	return h
}

type refreshBody struct {
	Work          library.Work `json:"work"`
	Changed       []string     `json:"changed"`
	ArtworkQueued bool         `json:"artworkQueued"`
}

func (h *refreshHarness) refresh(id string, want int) refreshBody {
	h.t.Helper()
	var out refreshBody
	body := h.handler("POST", "/api/works/"+id+"/metadata-refresh", want)
	if want == 200 {
		if err := json.Unmarshal(body, &out); err != nil {
			h.t.Fatal(err)
		}
	}
	return out
}

func TestRefreshMergesProviderFieldsOnly(t *testing.T) {
	h := newRefreshHarness(t, library.Providers{})
	h.screen.answer = func(_ context.Context, kind, id string) (catalog.Metadata, error) {
		// A partial answer: no description, genres or creators.
		return catalog.Metadata{Type: kind, Source: catalog.TMDB, SourceID: id, Title: "새 제목", RuntimeMin: 155,
			Cast: []string{"배우 1", "배우 2"}, URL: "https://www.themoviedb.org/" + kind + "/" + id,
			PosterURLs: []string{"https://image.tmdb.org/t/p/w780/new.jpg"}, BackdropURLs: []string{"https://image.tmdb.org/t/p/w1280/new.jpg"}}, nil
	}
	before := protected(t, h.conn)
	out := h.refresh("m", 200)
	if !slices.Equal(out.Changed, []string{"title", "runtimeMin", "cast"}) || out.ArtworkQueued {
		t.Fatalf("changed = %v, artwork = %v", out.Changed, out.ArtworkQueued)
	}
	w := out.Work
	if w.Title != "새 제목" || *w.RuntimeMin != 155 || *w.Description != "저장된 줄거리" || *w.OriginalTitle != "Old" ||
		!slices.Equal(w.Creators, []string{"감독"}) || !slices.Equal(w.Genres, []string{"드라마"}) || !slices.Equal(w.Cast, []string{"배우 1", "배우 2"}) {
		t.Fatalf("work = %+v", w)
	}
	if *w.Review != "내 한줄평" || *w.Rating != 8 || *w.Platform != "넷플릭스" || w.WatchProviders == nil {
		t.Fatalf("record or streaming data changed: %+v", w)
	}
	if after := protected(t, h.conn); after != before {
		t.Fatalf("protected data changed:\n%s\n%s", before, after)
	}
	if !slices.Equal(h.screen.calls, []string{"movie 10"}) {
		t.Fatalf("calls = %v", h.screen.calls)
	}
	// Nothing new: no write at all, not even updated_at.
	snap := wholeDB(t, h.conn)
	if out := h.refresh("m", 200); len(out.Changed) != 0 || out.ArtworkQueued {
		t.Fatalf("second refresh = %+v", out)
	}
	if wholeDB(t, h.conn) != snap {
		t.Fatal("an unchanged refresh wrote")
	}

	// Seasons and series registered before seasons use their stored IDs as registration does.
	h.screen.calls = nil
	h.refresh("s2", 200)
	h.refresh("s0", 200)
	if !slices.Equal(h.screen.calls, []string{"tv 8-s2", "tv 8"}) {
		t.Fatalf("tv calls = %v", h.screen.calls)
	}
}

func TestRefreshQueuesOnlyMissingArtwork(t *testing.T) {
	h := newRefreshHarness(t, library.Providers{})
	h.screen.answer = func(_ context.Context, kind, id string) (catalog.Metadata, error) {
		return catalog.Metadata{Type: kind, Source: catalog.TMDB, SourceID: id, Title: "시즌 2",
			PosterURLs: []string{"https://image.tmdb.org/t/p/w780/p.jpg"}, BackdropURLs: []string{"https://image.tmdb.org/t/p/w1280/b.jpg"}}, nil
	}
	// An imported work has no artwork and no jobs: both slots are queued once.
	if out := h.refresh("s2", 200); !out.ArtworkQueued {
		t.Fatalf("artwork not queued: %+v", out)
	}
	var n int
	if err := h.conn.QueryRow(`SELECT COUNT(*) FROM jobs WHERE subject_id = 's2' AND status = 'queued'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("jobs = %d (%v)", n, err)
	}
	if out := h.refresh("s2", 200); out.ArtworkQueued {
		t.Fatal("artwork queued twice while jobs are pending")
	}
	// The movie has a poster and a queued backdrop job: neither is touched.
	before := protected(t, h.conn)
	h.refresh("m", 200)
	if protected(t, h.conn) != before {
		t.Fatal("existing artwork or job changed")
	}
}

func TestRefreshFailuresKeepEverything(t *testing.T) {
	old := library.RefreshTimeout
	library.RefreshTimeout = 50 * time.Millisecond
	t.Cleanup(func() { library.RefreshTimeout = old })
	h := newRefreshHarness(t, library.Providers{})
	cases := map[string]struct {
		err  error
		meta func(kind, id string) catalog.Metadata
		hang bool
		want int
	}{
		"upstream":   {err: catalog.ErrUpstream, want: 502},
		"rate limit": {err: catalog.RateLimitError{}, want: 502},
		"timeout":    {hang: true, want: 502},
		"not found":  {err: catalog.ErrNotFound, want: 502},
		"no key":     {err: catalog.ErrNotConfigured, want: 503},
		"other item": {meta: func(kind, _ string) catalog.Metadata {
			return catalog.Metadata{Type: kind, SourceID: "99", Title: "다른 작품"}
		}, want: 502},
		"empty title": {meta: func(kind, id string) catalog.Metadata {
			return catalog.Metadata{Type: kind, SourceID: id, RuntimeMin: 1}
		}, want: 502},
	}
	for name, c := range cases {
		h.screen.answer = func(ctx context.Context, kind, id string) (catalog.Metadata, error) {
			if c.hang {
				<-ctx.Done()
				return catalog.Metadata{}, ctx.Err()
			}
			if c.meta != nil {
				return c.meta(kind, id), nil
			}
			return catalog.Metadata{}, c.err
		}
		before := wholeDB(t, h.conn)
		h.refresh("m", c.want)
		if wholeDB(t, h.conn) != before {
			t.Fatalf("%s: the database changed", name)
		}
	}
}

func TestRefreshRefusals(t *testing.T) {
	h := newRefreshHarness(t, library.Providers{})
	h.screen.answer = func(context.Context, string, string) (catalog.Metadata, error) {
		return catalog.Metadata{}, errors.New("must not be called")
	}
	before := wholeDB(t, h.conn)
	h.refresh("man", 422)
	h.refresh("ala", 422)
	h.refresh("missing", 404)
	h.refresh("yt", 503) // no YouTube client configured
	h.refresh("bk", 503) // no book client configured
	// Without a session nothing runs.
	conn := h.conn
	handler := New(fstest.MapFS{}, conn, Options{Auth: testGuard(t), Providers: library.Providers{Screen: h.screen}})
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest("POST", "/api/works/m/metadata-refresh", nil))
	if res.Code != 401 {
		t.Fatalf("unauthenticated = %d", res.Code)
	}
	if len(h.screen.calls) != 0 || wholeDB(t, h.conn) != before {
		t.Fatalf("refusals called the provider (%v) or wrote", h.screen.calls)
	}
}

func TestRefreshDeletedDuringLookup(t *testing.T) {
	h := newRefreshHarness(t, library.Providers{})
	h.screen.answer = func(ctx context.Context, kind, id string) (catalog.Metadata, error) {
		// Exercise a physically missing row, not reversible removal from the library.
		if _, err := h.conn.ExecContext(ctx, `DELETE FROM work_tags WHERE work_id = 'm';
			DELETE FROM rounds WHERE work_id = 'm'; DELETE FROM entries WHERE work_id = 'm';
			DELETE FROM jobs WHERE subject_id = 'm'; DELETE FROM works WHERE id = 'm'`); err != nil {
			return catalog.Metadata{}, err
		}
		return catalog.Metadata{Type: kind, Source: catalog.TMDB, SourceID: id, Title: "새 제목",
			PosterURLs: []string{"https://image.tmdb.org/t/p/w780/p.jpg"}}, nil
	}
	h.refresh("m", 404)
	var n int
	if err := h.conn.QueryRow(`SELECT (SELECT COUNT(*) FROM works WHERE id = 'm') + (SELECT COUNT(*) FROM jobs WHERE subject_id = 'm')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("deleted work came back: %d (%v)", n, err)
	}
}

func TestRefreshYouTubeAndBooks(t *testing.T) {
	h := newRefreshHarness(t, library.Providers{
		// oEmbed-like answer: no duration or description.
		Video: refreshVideo{meta: catalog.Metadata{Type: catalog.YouTube, Source: catalog.YouTube, Title: "새 영상", Creators: []string{"채널"}}},
		Books: []library.BookSource{{Source: catalog.Naver, Client: refreshBooks{meta: catalog.Metadata{Type: catalog.Book, Source: catalog.Naver,
			Title: "새 책", Creators: []string{"저자"}, PageCount: 320}}}},
	})
	yt := h.refresh("yt", 200)
	if yt.Work.Title != "새 영상" || yt.Work.DurationSec == nil || *yt.Work.DurationSec != 1065 || *yt.Work.Description != "설명" || *yt.Work.VideoID != "BMMT97_eSI8" {
		t.Fatalf("youtube = %+v", yt.Work)
	}
	bk := h.refresh("bk", 200)
	if bk.Work.Title != "새 책" || *bk.Work.PageCount != 320 || !slices.Equal(bk.Work.Creators, []string{"저자"}) {
		t.Fatalf("book = %+v", bk.Work)
	}
}
