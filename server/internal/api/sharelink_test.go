package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"my-library/server/internal/auth"
	"my-library/server/internal/db"
	"my-library/server/internal/jobs"
	"my-library/server/internal/library"
	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/linkmeta"
)

// Test-only API token; never used outside this process.
const shareToken = "share-test-token-0123456789abcdef-XYZ"

// shareScreen answers TMDB searches from a table and resolves any ID.
type shareScreen struct {
	mu      sync.Mutex
	results map[string][]catalog.SearchResult
	seasons map[string][]catalog.SearchResult
	details []string
}

func (f *shareScreen) Search(_ context.Context, kind, query string) ([]catalog.SearchResult, error) {
	return f.results[kind+":"+query], nil
}

func (f *shareScreen) Seasons(_ context.Context, id string) ([]catalog.SearchResult, error) {
	if s := f.seasons[id]; len(s) > 0 {
		return s, nil
	}
	return nil, catalog.ErrNotFound
}

func (f *shareScreen) Detail(_ context.Context, kind, id string) (catalog.Metadata, error) {
	f.mu.Lock()
	f.details = append(f.details, kind+":"+id)
	f.mu.Unlock()
	return catalog.Metadata{Type: kind, Source: catalog.TMDB, SourceID: id, Title: "작품 " + id}, nil
}

// fakeFetcher records page reads; pages are keyed by URL.
type fakeFetcher struct {
	mu    sync.Mutex
	calls []string
	pages map[string]linkmeta.Metadata
}

func (f *fakeFetcher) Fetch(_ context.Context, raw string) (linkmeta.Metadata, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, raw)
	if m, ok := f.pages[raw]; ok {
		return m, nil
	}
	return linkmeta.Metadata{}, linkmeta.ErrFetch
}

func (f *fakeFetcher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type shareHarness struct {
	t       *testing.T
	conn    *sql.DB
	srv     *llmtest.Server
	screen  *shareScreen
	fetch   *fakeFetcher
	handler http.Handler
}

// newShareHarness serves with a session cookie or the API token. llmOn
// selects an enabled fake OpenAI server; otherwise AI is off.
func newShareHarness(t *testing.T, llmOn bool, replies ...llmtest.Reply) *shareHarness {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	tv := func(id, title string) catalog.SearchResult {
		return catalog.SearchResult{Type: catalog.TV, Source: catalog.TMDB, SourceID: id, Title: title}
	}
	h := &shareHarness{t: t, conn: conn, srv: llmtest.New(t, replies...), fetch: &fakeFetcher{pages: map[string]linkmeta.Metadata{}},
		screen: &shareScreen{
			results: map[string][]catalog.SearchResult{
				"tv:오징어 게임":     {tv("93405", "오징어 게임")},
				"tv:Squid Game": {{Type: catalog.TV, Source: catalog.TMDB, SourceID: "93405", Title: "오징어 게임", OriginalTitle: "Squid Game"}},
				"movie:듄":       {{Type: catalog.Movie, Source: catalog.TMDB, SourceID: "438631", Title: "듄"}},
				"tv:더 글로리":      {tv("136283", "더 글로리")},
			},
			seasons: map[string][]catalog.SearchResult{
				"136283": {tv("136283-s1", "더 글로리 시즌 1"), tv("136283-s2", "더 글로리 시즌 2")},
			},
		}}
	cfg := llm.Config{}
	if llmOn {
		cfg = h.srv.Config()
	}
	guard, err := auth.New(auth.Config{Password: testPassword, Secret: testSecret, APIToken: shareToken})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = New(fstest.MapFS{}, conn, Options{
		Auth: guard, Providers: library.Providers{Screen: h.screen, Video: fakeVideo{}}, Hub: NewHub(),
		LLM: llm.New(cfg, llm.DBRecorder{DB: conn}), LinkFetcher: h.fetch,
	})
	return h
}

func (h *shareHarness) post(body string, want int) ShareLinkResult {
	h.t.Helper()
	resp := h.raw(body, "Bearer "+shareToken, "198.51.100.7:1000")
	if resp.Code != want {
		h.t.Fatalf("from-link %s: got %d, want %d: %s", body, resp.Code, want, resp.Body)
	}
	var out ShareLinkResult
	if want < 300 {
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			h.t.Fatal(err)
		}
	}
	return out
}

func (h *shareHarness) raw(body, authz, addr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/works/from-link", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = addr
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	return resp
}

func (h *shareHarness) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.conn.QueryRow(query, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func (h *shareHarness) entryPlatform(id string) *string {
	h.t.Helper()
	var p *string
	if err := h.conn.QueryRow(`SELECT platform FROM entries WHERE work_id = ?`, id).Scan(&p); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func TestFromLinkDirectURLs(t *testing.T) {
	h := newShareHarness(t, true, llmtest.JSON(`{}`))
	res := h.post(`{"input":"이거 봐 https://youtu.be/BMMT97_eSI8?si=abc","rating":9}`, 201)
	if res.MatchedBy != "youtube" || res.Work.Type != "youtube" || res.Work.Rating == nil || *res.Work.Rating != 9 || res.UndoToken == "" || res.DetectedPlatform != nil {
		t.Fatalf("youtube: %+v", res)
	}
	again := h.post(`{"url":"https://www.youtube.com/watch?v=BMMT97_eSI8","rating":2}`, 200)
	if again.Created || again.Work.ID != res.Work.ID || *again.Work.Rating != 9 || again.UndoToken != "" {
		t.Fatalf("youtube again: %+v", again)
	}

	for url, want := range map[string]string{
		"https://www.themoviedb.org/movie/438631-dune":        "movie:438631",
		"https://www.themoviedb.org/tv/1399-got":              "tv:1399",
		"https://www.themoviedb.org/tv/1399/season/2?x=y":     "tv:1399-s2",
		"https://themoviedb.org/tv/136283-the-glory/season/1": "tv:136283-s1",
	} {
		res := h.post(`{"url":"`+url+`","status":"wishlist"}`, 201)
		h.screen.mu.Lock()
		last := h.screen.details[len(h.screen.details)-1]
		h.screen.mu.Unlock()
		if res.MatchedBy != "tmdb_url" || last != want || res.Work.Status != "wishlist" {
			t.Fatalf("%s: %+v (detail %s)", url, res, last)
		}
	}
	if h.fetch.count() != 0 || h.srv.Count() != 0 {
		t.Fatalf("direct links read pages %d times and called the LLM %d times", h.fetch.count(), h.srv.Count())
	}
}

func TestFromLinkStreamingWithLLM(t *testing.T) {
	h := newShareHarness(t, true, llmtest.JSON(`{"title":"오징어 게임","originalTitle":"Squid Game","type":"tv","year":null,"season":null,"platform":"넷플릭스"}`))
	link := "https://www.netflix.com/title/81040344?s=i&trkid=13747225"
	h.fetch.pages[link] = linkmeta.Metadata{Title: "오징어 게임 | 넷플릭스 공식 사이트", OGDescription: "456명이 게임에 참가한다."}
	res := h.post(`{"input":"넷플릭스에서 오징어 게임 시청하기 `+link+`","rating":8}`, 201)
	if res.MatchedBy != "llm_search" || res.DetectedPlatform == nil || *res.DetectedPlatform != "넷플릭스" {
		t.Fatalf("result %+v", res)
	}
	if p := h.entryPlatform(res.Work.ID); p == nil || *p != "넷플릭스" {
		t.Fatalf("entry platform %v", p)
	}
	if h.screen.details[0] != "tv:93405" || h.fetch.count() != 1 || h.srv.Count() != 1 {
		t.Fatalf("details %v, fetches %d, llm %d", h.screen.details, h.fetch.count(), h.srv.Count())
	}
	// The model sees one JSON value with host and path, never the query string.
	body, _ := json.Marshal(h.srv.Requests()[0].Body)
	if !strings.Contains(string(body), `\"urlPath\":\"/title/81040344\"`) || strings.Contains(string(body), "trkid") {
		t.Fatalf("llm input: %s", body)
	}
	if n := h.count(`SELECT COUNT(*) FROM llm_calls WHERE prompt_name = 'share_link'`); n != 1 {
		t.Fatalf("llm_calls rows = %d", n)
	}
	// Sharing again returns the same work untouched, without a new LLM call being required to dedupe.
	again := h.post(`{"input":"`+link+`","rating":2}`, 200)
	if again.Created || again.Work.ID != res.Work.ID || *again.Work.Rating != 8 {
		t.Fatalf("again %+v", again)
	}
}

func TestFromLinkDeterministicFallback(t *testing.T) {
	h := newShareHarness(t, false)
	// Page read fails: the share text gives the title.
	res := h.post(`{"input":"넷플릭스에서 「오징어 게임」 시청하기 https://www.netflix.com/title/81040344"}`, 201)
	if res.MatchedBy != "text_search" || h.screen.details[0] != "tv:93405" || *res.DetectedPlatform != "넷플릭스" {
		t.Fatalf("text: %+v %v", res, h.screen.details)
	}
	// An allowlisted page's og:title.
	link := "https://www.netflix.com/title/70264888"
	h.fetch.pages[link] = linkmeta.Metadata{Title: "Netflix", OGTitle: "Watch Squid Game | Netflix Official Site"}
	if res := h.post(`{"url":"`+link+`"}`, 200); res.MatchedBy != "metadata_fetch" || res.Created {
		t.Fatalf("page title: %+v", res)
	}
	// A host outside the allowlist is never read; the text still counts.
	before := h.fetch.count()
	res = h.post(`{"input":"듄 https://example.com/watch/dune"}`, 201)
	if res.MatchedBy != "text_search" || res.Work.Type != "movie" || h.fetch.count() != before || res.DetectedPlatform != nil {
		t.Fatalf("other host: %+v, fetches %d", res, h.fetch.count()-before)
	}
	// An explicit title skips the page read.
	before = h.fetch.count()
	res = h.post(`{"url":"https://www.tving.com/contents/P001","title":"더 글로리 시즌 2"}`, 201)
	if res.MatchedBy != "text_search" || h.fetch.count() != before || *res.DetectedPlatform != "티빙" {
		t.Fatalf("explicit title: %+v", res)
	}
	if last := h.screen.details[len(h.screen.details)-1]; last != "tv:136283-s2" {
		t.Fatalf("season hint: %s", last)
	}
	if h.srv.Count() != 0 {
		t.Fatal("LLM called while off")
	}
}

func TestFromLinkLLMFailureFallsBack(t *testing.T) {
	h := newShareHarness(t, true, llmtest.Status(500, "server_error"))
	res := h.post(`{"input":"티빙에서 「더 글로리」 보기 https://www.tving.com/contents/P002"}`, 201)
	if res.MatchedBy != "text_search" || h.srv.Count() == 0 {
		t.Fatalf("%+v, llm %d", res, h.srv.Count())
	}
}

func TestFromLinkManualIsIdempotent(t *testing.T) {
	h := newShareHarness(t, false)
	body := `{"input":"아무도 모르는 영화 https://www.wavve.com/player/vod?programid=A1&contentid=C1&utm_source=share","rating":6,"review":"좋았다"}`
	res := h.post(body, 201)
	if res.MatchedBy != "manual" || res.Work.Source != "manual" || res.Work.Title != "아무도 모르는 영화" || *res.DetectedPlatform != "웨이브" {
		t.Fatalf("manual: %+v", res)
	}
	var sourceID, updated string
	if err := h.conn.QueryRow(`SELECT source_id, updated_at FROM works WHERE id = ?`, res.Work.ID).Scan(&sourceID, &updated); err != nil || !strings.HasPrefix(sourceID, "share-") {
		t.Fatalf("source id %q %v", sourceID, err)
	}
	again := h.post(`{"input":"다른 문구 https://wavve.com/player/vod?contentid=C1&programid=A1","rating":1,"platform":"극장"}`, 200)
	if again.Created || again.Work.ID != res.Work.ID || *again.Work.Rating != 6 || *again.Work.Platform != "웨이브" {
		t.Fatalf("again: %+v", again)
	}
	if n := h.count(`SELECT COUNT(*) FROM works`); n != 1 {
		t.Fatalf("works = %d", n)
	}
}

func TestFromLinkPlatformAndUndo(t *testing.T) {
	h := newShareHarness(t, false)
	res := h.post(`{"url":"https://www.tving.com/contents/P003","title":"듄","platform":"극장","rating":8}`, 201)
	if *res.DetectedPlatform != "티빙" || *res.Work.Platform != "극장" {
		t.Fatalf("%+v", res)
	}
	var round string
	if err := h.conn.QueryRow(`SELECT platform FROM rounds WHERE work_id = ? AND number = 1`, res.Work.ID).Scan(&round); err != nil || round != "극장" {
		t.Fatalf("round platform %q %v", round, err)
	}
	if n := h.count(`SELECT COUNT(*) FROM entries WHERE work_id = ? AND created_at = updated_at`, res.Work.ID); n != 1 {
		t.Fatal("platform made the entry look edited")
	}
	resp := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/works/"+res.Work.ID+"/undo-registration", strings.NewReader(`{"undoToken":"`+res.UndoToken+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+shareToken)
	h.handler.ServeHTTP(resp, req)
	if resp.Code != 204 {
		t.Fatalf("undo: %d %s", resp.Code, resp.Body)
	}
}

func TestFromLinkRejects(t *testing.T) {
	h := newShareHarness(t, false)
	for _, body := range []string{
		`{}`, `{"input":"   "}`, `{"url":"not a link"}`,
		`{"input":"https://www.netflix.com/title/123"}`, // nothing to name the work
		`{"url":"https://www.netflix.com/title/1","platform":"a\nb"}`,
		`{"url":"https://www.netflix.com/title/1","platform":"` + strings.Repeat("가", 41) + `"}`,
		`{"url":"https://www.netflix.com/title/1","title":"듄","rating":11}`,
		`{"url":"https://www.netflix.com/title/1","title":"듄","status":"seen"}`,
		`{"input":"` + strings.Repeat("a", 2001) + `"}`,
	} {
		h.post(body, 422)
	}
	if n := h.count(`SELECT COUNT(*) FROM works`); n != 0 {
		t.Fatalf("works = %d", n)
	}
	// An empty platform (a shortcut's unset variable) is not an error.
	if res := h.post(`{"url":"https://www.netflix.com/title/1","title":"듄","platform":""}`, 201); *res.Work.Platform != "넷플릭스" {
		t.Fatalf("%+v", res)
	}
}

func TestFromLinkBearerAuth(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	h := newShareHarness(t, false)
	body := `{"url":"https://www.themoviedb.org/movie/1"}`
	var seen strings.Builder
	check := func(resp *httptest.ResponseRecorder, want int) {
		t.Helper()
		seen.WriteString(resp.Body.String())
		for k, v := range resp.Header() {
			seen.WriteString(k + strings.Join(v, ""))
		}
		if resp.Code != want {
			t.Fatalf("got %d, want %d: %s", resp.Code, want, resp.Body)
		}
	}
	check(h.raw(body, "", "198.51.100.1:1"), 401)
	check(h.raw(body, "Bearer "+shareToken, "198.51.100.1:1"), 201)
	check(h.raw(body, "Bearer "+shareToken, "198.51.100.1:1"), 200)
	for range 4 {
		check(h.raw(body, "Bearer wrong-"+shareToken, "198.51.100.2:1"), 401)
	}
	resp := h.raw(body, "Bearer wrong-"+shareToken, "198.51.100.2:2")
	check(resp, 429)
	if resp.Header().Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
	check(h.raw(body, "Bearer "+shareToken, "198.51.100.2:3"), 429)

	// The session cookie keeps working next to the token.
	guardCookie := h.login(t)
	req := httptest.NewRequest("POST", "/api/works/from-link", strings.NewReader(`{"url":"https://www.themoviedb.org/movie/2"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.2:4"
	req.AddCookie(guardCookie)
	cookieResp := httptest.NewRecorder()
	h.handler.ServeHTTP(cookieResp, req)
	check(cookieResp, 201)

	// No API_TOKEN configured: Bearer is refused.
	off := New(fstest.MapFS{}, h.conn, Options{Auth: testGuard(t), Providers: library.Providers{Screen: h.screen}, Hub: NewHub()})
	offResp := httptest.NewRecorder()
	offReq := httptest.NewRequest("POST", "/api/works/from-link", strings.NewReader(body))
	offReq.Header.Set("Content-Type", "application/json")
	offReq.Header.Set("Authorization", "Bearer "+shareToken)
	off.ServeHTTP(offResp, offReq)
	check(offResp, 401)

	if strings.Contains(seen.String(), shareToken) || strings.Contains(logs.String(), shareToken) {
		t.Fatal("API_TOKEN leaked into a response or the log")
	}
}

func (h *shareHarness) login(t *testing.T) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"password":"`+testPassword+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.9:1"
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	for _, c := range resp.Result().Cookies() {
		if c.Name == auth.CookieName {
			return c
		}
	}
	t.Fatalf("login: %d", resp.Code)
	return nil
}

// TestRegisterPlatformKeepsSoleProviderPick: without a platform the MY-14
// job still picks the sole streaming platform; a chosen one is kept.
func TestRegisterPlatformKeepsSoleProviderPick(t *testing.T) {
	h := newHarness(t)
	tmdb := &jobTMDB{behave: map[string]string{"40": "netflix", "41": "netflix"}}
	providers := library.Providers{Screen: tmdb, Watch: tmdb}
	clock := time.Now()
	q := jobs.New(h.conn, &fakeStore{})
	m := library.NewMetadataJobs(h.conn, providers, &logoStore{}, time.Millisecond)
	m.Now = func() time.Time { return clock }
	m.Register(q)

	auto := h.register(`{"type":"tv","source":"tmdb","sourceId":"40","rating":8}`, 201)
	chosen := h.register(`{"type":"tv","source":"tmdb","sourceId":"41","rating":8,"platform":"극장"}`, 201)
	h.register(`{"type":"tv","source":"tmdb","sourceId":"42","platform":"`+strings.Repeat("가", 41)+`"}`, 422)
	clock = time.Now().Add(time.Hour)
	var events []jobs.Event
	drain(t, h.conn, q, &clock, &events)
	for id, want := range map[string]string{auto.Work.ID: "넷플릭스", chosen.Work.ID: "극장"} {
		var work library.Work
		if err := json.Unmarshal(h.do("GET", "/api/works/"+id, "", 200), &work); err != nil {
			t.Fatal(err)
		}
		if work.Platform == nil || *work.Platform != want {
			t.Fatalf("%s: platform %v, want %s", id, work.Platform, want)
		}
	}
	h.do("POST", "/api/works/"+chosen.Work.ID+"/undo-registration", `{"undoToken":"`+chosen.UndoToken+`"}`, 204)
}
