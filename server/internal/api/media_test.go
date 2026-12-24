package api

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-chi/chi/v5"

	"my-library/server/internal/db"
	"my-library/server/internal/jobs"
	"my-library/server/internal/library"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/images"
)

type fakeScreen struct {
	calls int
	cast  []string              // returned by Detail
	fail  error                 // returned by Detail when set
	hook  func(kind, id string) // runs inside Detail, e.g. to race a concurrent write
}

func (f *fakeScreen) Seasons(context.Context, string) ([]catalog.SearchResult, error) {
	return nil, catalog.ErrNotFound
}

func (f *fakeScreen) Search(ctx context.Context, kind, query string) ([]catalog.SearchResult, error) {
	if kind == catalog.TV {
		<-ctx.Done() // a hung provider must only cost its own results
		return nil, ctx.Err()
	}
	return []catalog.SearchResult{{Type: kind, Source: catalog.TMDB, SourceID: "1", Title: "듄",
		PosterURLs: []string{"https://image.tmdb.org/t/p/w780/a.jpg"}}}, nil
}

func (f *fakeScreen) Detail(_ context.Context, kind, id string) (catalog.Metadata, error) {
	f.calls++
	if f.hook != nil {
		f.hook(kind, id)
	}
	if f.fail != nil {
		return catalog.Metadata{}, f.fail
	}
	if id == "404" {
		return catalog.Metadata{}, catalog.ErrNotFound
	}
	if id == "500" {
		return catalog.Metadata{}, catalog.ErrUpstream
	}
	return catalog.Metadata{Type: kind, Source: catalog.TMDB, SourceID: id, Title: "듄 " + kind, Creators: []string{"드니 빌뇌브"},
		ReleaseDate: "2021-10-20", RuntimeMin: 155, Genres: []string{"SF"}, Cast: f.cast, URL: "https://www.themoviedb.org/" + kind + "/" + id,
		PosterURLs: []string{"https://image.tmdb.org/t/p/w780/p.jpg"}, BackdropURLs: []string{"https://image.tmdb.org/t/p/w1280/b.jpg"}}, nil
}

type fakeVideo struct{}

func (fakeVideo) Resolve(_ context.Context, id string) (catalog.Metadata, error) {
	return catalog.Metadata{Type: catalog.YouTube, Source: catalog.YouTube, SourceID: id, Title: "영상", DurationSec: 1065,
		PosterURLs: []string{"https://i.ytimg.com/vi/" + id + "/maxresdefault.jpg"}}, nil
}

type fakeBooks struct {
	err    error
	detail func(context.Context) error
}

func (f fakeBooks) Search(context.Context, string) ([]catalog.SearchResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	return []catalog.SearchResult{{Type: catalog.Book, Source: catalog.Naver, SourceID: "9791158887544", Title: "듄 1"}}, nil
}

func (f fakeBooks) Detail(ctx context.Context, id string) (catalog.Metadata, error) {
	if f.err != nil {
		return catalog.Metadata{}, f.err
	}
	if f.detail != nil {
		if err := f.detail(ctx); err != nil {
			return catalog.Metadata{}, err
		}
	}
	return catalog.Metadata{Type: catalog.Book, Source: catalog.Naver, SourceID: id, Title: "듄 1"}, nil
}

func TestCatalogDetailDoesNotRegister(t *testing.T) {
	h := newHarness(t)
	screen := &fakeScreen{cast: []string{"배우"}}
	handler := authed(t, fstest.MapFS{}, h.conn, Options{Providers: library.Providers{Screen: screen}})
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"type=tv&source=tmdb&sourceId=7-s2", 200},
		{"type=movie&source=youtube&sourceId=7", 422},
		{"type=tv&source=tmdb&sourceId=404", 404},
	} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest("GET", "/api/catalog/detail?"+tc.query, nil))
		if res.Code != tc.code {
			t.Fatalf("%s = %d: %s", tc.query, res.Code, res.Body.String())
		}
		if res.Code == 200 {
			var out library.CatalogDetail
			if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out.Title != "듄 tv" ||
				out.SourceID != "7-s2" || len(out.Cast) != 1 || out.Cast[0] != "배우" {
				t.Fatalf("detail = %+v, %v", out, err)
			}
		}
	}
	for _, query := range []string{"SELECT count(*) FROM works", "SELECT count(*) FROM entries"} {
		var count int
		if err := h.conn.QueryRowContext(t.Context(), query).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s = %d, %v", query, count, err)
		}
	}
}

func TestCatalogPreviewsUseFixedCDNs(t *testing.T) {
	for _, tc := range []struct {
		address func(string) string
		names   map[string]string // name to the address fetched; "" is refused
	}{
		{tmdbPoster, map[string]string{
			"poster_1.jpg":                     "https://image.tmdb.org/t/p/w185/poster_1.jpg",
			"https://other.example/poster.jpg": "",
			"../poster.jpg":                    "",
			"poster.svg":                       "",
		}},
		{kakaoCover, map[string]string{
			"5589569-20261202115814.jpg":      "https://t1.daumcdn.net/lbook/image/5589569?timestamp=20261202115814",
			"5589569.jpg":                     "",
			"5589569-20261202115814&x=1.jpg":  "",
			"../5589569-20261202115814.jpg":   "",
			"5589569-20261202115814.jpg/more": "",
		}},
		{youtubeStill, map[string]string{
			"jNQXAC9IVRw.jpg":    "https://i.ytimg.com/vi/jNQXAC9IVRw/hqdefault.jpg",
			"jNQXAC9IVR.jpg":     "",
			"jNQXAC9IVRwx.jpg":   "",
			"../jNQXAC9IVRw.jpg": "",
		}},
	} {
		for name, want := range tc.names {
			var requested []string
			handler := catalogPreview(tc.address, func(_ context.Context, url string) ([]byte, error) {
				requested = append(requested, url)
				return []byte("thumbnail"), nil
			})
			route := chi.NewRouteContext()
			route.URLParams.Add("name", name)
			req := httptest.NewRequest("GET", "/api/catalog/previews/test?url=https://other.example", nil)
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if want == "" {
				if res.Code != 404 || len(requested) != 0 {
					t.Fatalf("%q: %d, requested %v", name, res.Code, requested)
				}
				continue
			}
			if res.Code != 200 || res.Header().Get("Content-Type") != "image/jpeg" || len(requested) != 1 || requested[0] != want {
				t.Fatalf("%q: %d %q, requested %v", name, res.Code, res.Header().Get("Content-Type"), requested)
			}
		}
	}
}

func TestRegisterConcurrentBookProviders(t *testing.T) {
	h := newHarness(t)
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	client := fakeBooks{detail: func(ctx context.Context) error {
		ready <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	providers := library.Providers{Books: []library.BookSource{
		{Source: catalog.Kakao, Client: client}, {Source: catalog.Naver, Client: client},
	}}
	handler := authed(t, fstest.MapFS{}, h.conn, Options{Providers: providers, Hub: h.hub})
	responses := make(chan *httptest.ResponseRecorder, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, source := range []string{catalog.Kakao, catalog.Naver} {
		go func() {
			body := `{"type":"book","source":"` + source + `","sourceId":"9791158887544"}`
			req := httptest.NewRequestWithContext(ctx, "POST", "/api/works", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			responses <- res
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("both providers did not reach the registration barrier")
		}
	}
	close(release)
	codes := make(map[int]int)
	ids := make(map[string]bool)
	for range 2 {
		res := <-responses
		codes[res.Code]++
		var out RegisterResult
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out.Work.ID == "" {
			t.Fatalf("unexpected registration response: status %d", res.Code)
		}
		ids[out.Work.ID] = true
	}
	if codes[201] != 1 || codes[200] != 1 || len(ids) != 1 {
		t.Fatalf("concurrent registrations did not converge: statuses %v, %d works", codes, len(ids))
	}
}

type harness struct {
	t       *testing.T
	conn    *sql.DB
	dataDir string
	hub     *Hub
	handler http.Handler
	screen  *fakeScreen
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dataDir := t.TempDir()
	conn, err := db.Open(t.Context(), filepath.Join(dataDir, "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &harness{t: t, conn: conn, dataDir: dataDir, hub: NewHub(), screen: &fakeScreen{}}
	providers := library.Providers{Screen: h.screen, Video: fakeVideo{}, Books: []library.BookSource{
		{Source: catalog.Kakao, Client: fakeBooks{err: catalog.ErrNotConfigured}},
		{Source: catalog.Naver, Client: fakeBooks{}},
	}}
	h.handler = authed(t, fstest.MapFS{}, conn, Options{DataDir: dataDir, Providers: providers, Hub: h.hub})
	return h
}

func (h *harness) do(method, path, body string, want int) []byte {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	if resp.Code != want {
		h.t.Fatalf("%s %s %s: got %d, want %d: %s", method, path, body, resp.Code, want, resp.Body)
	}
	return resp.Body.Bytes()
}

func (h *harness) register(body string, want int) RegisterResult {
	h.t.Helper()
	var out RegisterResult
	if err := json.Unmarshal(h.do("POST", "/api/works", body, want), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestSearchIsolatesProviderFailures(t *testing.T) {
	old := library.ProviderTimeout
	library.ProviderTimeout = 50 * time.Millisecond
	t.Cleanup(func() { library.ProviderTimeout = old })
	h := newHarness(t)

	var res library.SearchResult
	if err := json.Unmarshal(h.do("GET", "/api/search?q=%EB%93%84", "", 200), &res); err != nil {
		t.Fatal(err)
	}
	if res.Mode != "text" || len(res.Items) != 2 || res.Items[0].Type != "movie" || res.Items[1].Type != "book" {
		t.Fatalf("items = %+v", res.Items)
	}
	if res.Items[0].PreviewURL == nil || res.Items[0].WorkID != nil || res.Items[1].Source != "naver" {
		t.Fatalf("items = %+v", res.Items)
	}
	if len(res.Failures) != 1 || res.Failures[0] != (library.SearchFailure{Type: "tv", Source: "tmdb", Reason: "timeout"}) {
		t.Fatalf("failures = %+v", res.Failures)
	}

	h.register(`{"type":"movie","source":"tmdb","sourceId":"1"}`, 201)
	h.register(`{"type":"book","source":"naver","sourceId":"9791158887544"}`, 201)
	if err := json.Unmarshal(h.do("GET", "/api/search?q=x&types=movie,book", "", 200), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 || res.Items[0].WorkID == nil || res.Items[1].WorkID == nil {
		t.Fatalf("registered items not marked: %+v", res.Items)
	}

	if err := json.Unmarshal(h.do("GET", "/api/search?q="+"https://youtu.be/BMMT97_eSI8%3Fsi%3Dx", "", 200), &res); err != nil {
		t.Fatal(err)
	}
	if res.Mode != "youtube" || len(res.Items) != 1 || res.Items[0].SourceID != "BMMT97_eSI8" || *res.Items[0].DurationSec != 1065 {
		t.Fatalf("youtube = %+v", res)
	}
	h.do("GET", "/api/search?q=", "", 422)
	h.do("GET", "/api/search?q=x&types=music", "", 422)
}

func TestRegisterAndUndo(t *testing.T) {
	h := newHarness(t)
	events, cancel := h.hub.subscribe()
	defer cancel()

	movie := h.register(`{"type":"movie","source":"tmdb","sourceId":"7","rating":8,"review":" 좋다 "}`, 201)
	w := movie.Work
	today := time.Now().Format(time.DateOnly)
	if !movie.Created || movie.UndoToken == "" || w.Status != "done" || *w.Rating != 8 || *w.Review != "좋다" ||
		w.FinishedAt == nil || *w.FinishedAt != today || w.Title != "듄 movie" || w.Source != "tmdb" || w.Genres[0] != "SF" {
		t.Fatalf("movie = %+v", movie)
	}
	if w.PosterURL != nil {
		t.Fatal("provider URL must not be exposed as artwork before download")
	}
	if ev := <-events; ev != (WorkEvent{WorkID: w.ID, Change: "created"}) {
		t.Fatalf("event = %+v", ev)
	}
	var sourceID, extra string
	if err := h.conn.QueryRow(`SELECT source_id, extra FROM works WHERE id = ?`, w.ID).Scan(&sourceID, &extra); err != nil {
		t.Fatal(err)
	}
	if sourceID != "movie:7" || !strings.Contains(extra, "_imagePoster") || !strings.Contains(extra, "_imageBackdrop") {
		t.Fatalf("stored %q %s", sourceID, extra)
	}
	var queued int
	// Poster, backdrop and the KR streaming providers.
	if err := h.conn.QueryRow(`SELECT count(*) FROM jobs WHERE subject_id = ? AND status = 'queued'`, w.ID).Scan(&queued); err != nil || queued != 3 {
		t.Fatalf("queued jobs = %d, %v", queued, err)
	}

	// Duplicate: existing record untouched, no provider call, no undo token.
	calls := h.screen.calls
	dup := h.register(`{"type":"movie","source":"tmdb","sourceId":"7","rating":2}`, 200)
	if dup.Created || dup.UndoToken != "" || dup.Work.ID != w.ID || *dup.Work.Rating != 8 || h.screen.calls != calls {
		t.Fatalf("duplicate = %+v", dup)
	}
	// TMDB TV ids overlap movie ids and are a different work.
	tv := h.register(`{"type":"tv","source":"tmdb","sourceId":"7"}`, 201)
	if tv.Work.ID == w.ID || tv.Work.Status != "wishlist" || tv.Work.FinishedAt != nil {
		t.Fatalf("tv = %+v", tv)
	}

	// Kakao and Naver share ISBNs; Kakao has no key here but the duplicate check runs first.
	book := h.register(`{"type":"book","source":"naver","sourceId":"9791158887544","status":"in_progress"}`, 201)
	if book.Work.StartedAt == nil || *book.Work.StartedAt != today {
		t.Fatalf("book = %+v", book)
	}
	if again := h.register(`{"type":"book","source":"kakao","sourceId":"9791158887544"}`, 200); again.Work.ID != book.Work.ID {
		t.Fatalf("cross-provider duplicate = %+v", again)
	}
	h.do("POST", "/api/works", `{"type":"book","source":"kakao","sourceId":"9780000000002"}`, 503)
	h.do("POST", "/api/works", `{"type":"movie","source":"tmdb","sourceId":"404"}`, 404)
	h.do("POST", "/api/works", `{"type":"movie","source":"tmdb","sourceId":"500"}`, 502)
	h.do("POST", "/api/works", `{"type":"book","source":"tmdb","sourceId":"1"}`, 422)
	h.do("POST", "/api/works", `{"type":"movie","source":"tmdb"}`, 422)
	h.do("POST", "/api/works", `{"type":"movie","source":"tmdb","sourceId":"1","manual":{"title":"x"}}`, 422)
	h.do("POST", "/api/works", `{"type":"movie","source":"tmdb","sourceId":"../1"}`, 422)

	// Manual works need no provider and accept no URLs; a request ID makes retries safe.
	manual := `{"type":"book","source":"manual","sourceId":"req-12345678","manual":{"title":"손글씨 책","creators":["나"],"pageCount":200}}`
	m := h.register(manual, 201)
	if m.Work.Title != "손글씨 책" || *m.Work.PageCount != 200 || m.Work.Status != "wishlist" || m.Work.SourceURL != nil {
		t.Fatalf("manual = %+v", m)
	}
	if retry := h.register(manual, 200); retry.Work.ID != m.Work.ID || retry.Created {
		t.Fatalf("manual retry = %+v", retry)
	}
	h.do("POST", "/api/works", `{"type":"book","source":"manual","manual":{"title":"x","posterUrl":"https://evil.example/a.jpg"}}`, 422)
	var jobsForManual int
	_ = h.conn.QueryRow(`SELECT count(*) FROM jobs WHERE subject_id = ?`, m.Work.ID).Scan(&jobsForManual)
	if jobsForManual != 0 {
		t.Fatal("manual registration queued image jobs")
	}

	// Undo: wrong token and edited entries are refused; existing works are never deleted.
	undo := func(id, token string, want int) {
		h.do("POST", "/api/works/"+id+"/undo-registration", `{"undoToken":"`+token+`"}`, want)
	}
	undo(w.ID, "bad", 409)
	undo(w.ID, tv.UndoToken, 409)
	h.do("PATCH", "/api/works/"+tv.Work.ID+"/entry", `{"rating":6}`, 200)
	undo(tv.Work.ID, tv.UndoToken, 409)
	for len(events) > 0 {
		<-events
	}
	undo(w.ID, movie.UndoToken, 204)
	if ev := <-events; ev != (WorkEvent{WorkID: w.ID, Change: "deleted"}) {
		t.Fatalf("event = %+v", ev)
	}
	h.do("GET", "/api/works/"+w.ID, "", 404)
	undo(w.ID, movie.UndoToken, 404)
	var left int
	_ = h.conn.QueryRow(`SELECT count(*) FROM jobs WHERE subject_id = ?`, w.ID).Scan(&left)
	if left != 0 {
		t.Fatal("undo left jobs behind")
	}
	// The same item can be registered again after undo.
	h.register(`{"type":"movie","source":"tmdb","sourceId":"7"}`, 201)
}

type fakeStore struct{ path string }

func (s fakeStore) Save(context.Context, images.Kind, []string) (images.Result, error) {
	return images.Result{Path: s.path, ThumbHash: "AAAA", DominantColor: "#112233", Width: 2, Height: 3}, nil
}

func TestImageJobEventsAndServing(t *testing.T) {
	h := newHarness(t)
	name := strings.Repeat("ab", 32) + ".jpg"
	if err := os.MkdirAll(filepath.Join(h.dataDir, "images"), 0o700); err != nil {
		t.Fatal(err)
	}
	jpeg := []byte("\xff\xd8\xff\xe0fake")
	if err := os.WriteFile(filepath.Join(h.dataDir, "images", name), jpeg, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dataDir, "secret.txt"), []byte("no"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(h.handler)
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	lines := bufio.NewScanner(resp.Body)
	next := func(prefix string) string {
		t.Helper()
		for lines.Scan() {
			if strings.HasPrefix(lines.Text(), prefix) {
				return strings.TrimPrefix(lines.Text(), prefix)
			}
		}
		t.Fatalf("stream ended before %q: %v", prefix, lines.Err())
		return ""
	}
	next(": ready") // subscribed

	w := h.register(`{"type":"movie","source":"tmdb","sourceId":"9"}`, 201).Work
	if got := next("data: "); !strings.Contains(got, `"change":"created"`) {
		t.Fatalf("created event %s", got)
	}

	queue := jobs.New(h.conn, fakeStore{path: "images/" + name})
	qctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = queue.Run(qctx, h.hub.JobEvent) }()
	defer func() { stop(); <-done }()
	var ev WorkEvent
	for range 2 {
		if next("event: ") != "work" {
			t.Fatal("unexpected event name")
		}
		if err := json.Unmarshal([]byte(next("data: ")), &ev); err != nil {
			t.Fatal(err)
		}
		if ev.WorkID != w.ID || ev.Change != "image" || ev.ImageStatus == "" {
			t.Fatalf("image event %+v", ev)
		}
	}

	var got library.Work
	if err := json.Unmarshal(h.do("GET", "/api/works/"+w.ID, "", 200), &got); err != nil {
		t.Fatal(err)
	}
	if got.PosterURL == nil || *got.PosterURL != "/api/images/"+name || got.Color != "#112233" || got.ThumbHash == nil || *got.ThumbHash != "AAAA" {
		t.Fatalf("work after job = %+v", got)
	}
	img := httptest.NewRecorder()
	h.handler.ServeHTTP(img, httptest.NewRequest("GET", "/api/images/"+name, nil))
	if img.Code != 200 || img.Body.String() != string(jpeg) || img.Header().Get("Content-Type") != "image/jpeg" ||
		img.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" || img.Header().Get("ETag") != `"`+name+`"` ||
		img.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("image response %d %v", img.Code, img.Header())
	}
	for _, bad := range []string{"/api/images/" + strings.Repeat("cd", 32) + ".jpg", "/api/images/..%2Fsecret.txt",
		"/api/images/secret.txt", "/api/images/" + strings.ToUpper(name), "/api/images/../secret.txt"} {
		r := httptest.NewRecorder()
		h.handler.ServeHTTP(r, httptest.NewRequest("GET", bad, nil))
		if r.Code != 404 {
			t.Fatalf("%s: %d", bad, r.Code)
		}
	}
}

func TestHubCloseEndsStreams(t *testing.T) {
	h := NewHub()
	ch, cancel := h.subscribe()
	h.Publish(WorkEvent{WorkID: "a", Change: "created"})
	h.Close()
	if ev := <-ch; ev.WorkID != "a" {
		t.Fatal("buffered event lost")
	}
	if _, ok := <-ch; ok {
		t.Fatal("channel still open after Close")
	}
	cancel() // safe after Close
	late, _ := h.subscribe()
	if _, ok := <-late; ok {
		t.Fatal("subscribe after Close must end immediately")
	}
	var nilHub *Hub
	nilHub.Publish(WorkEvent{})
	// A slow subscriber never blocks the publisher.
	h2 := NewHub()
	_, cancel2 := h2.subscribe()
	defer cancel2()
	for range subscriberBuffer * 2 {
		h2.Publish(WorkEvent{WorkID: "x"})
	}
}

func TestBookSearchReportsPrimaryFailure(t *testing.T) {
	p := library.Providers{Books: []library.BookSource{
		{Source: catalog.Kakao, Client: fakeBooks{err: catalog.ErrUpstream}},
		{Source: catalog.Naver, Client: fakeBooks{err: catalog.ErrNotConfigured}},
	}}
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	res, err := library.Search(t.Context(), db.New(conn), p, "듄", []string{"book"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failures) != 1 || res.Failures[0] != (library.SearchFailure{Type: "book", Source: "kakao", Reason: "unavailable"}) {
		t.Fatalf("failures = %+v", res.Failures)
	}
}
