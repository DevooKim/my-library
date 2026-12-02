package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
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
	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
	"my-library/server/internal/media/catalog"
)

// Markers that must never reach a log line or llm_calls. Reviews must not
// reach ai_messages either; the question may.
const (
	curateQuestionMarker = "CURATE-QUESTION-MARKER-81aa"
	lowReviewMarker      = "LOW-REVIEW-MARKER-2c4f"
	unratedReviewMarker  = "UNRATED-REVIEW-MARKER-77b0"
)

// curateHarness wires the real handler to a fake OpenAI server whose replies
// are queued per JSON schema name (the last reply of a queue repeats), so the
// tests do not depend on how many calls the taste cache saves.
type curateHarness struct {
	t       *testing.T
	conn    *sql.DB
	srv     *llmtest.Server
	handler http.Handler

	mu     sync.Mutex
	queues map[string][]llmtest.Reply
}

func newCurateHarness(t *testing.T, cfg *llm.Config, providers library.Providers) *curateHarness {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &curateHarness{t: t, conn: conn, queues: map[string][]llmtest.Reply{}}
	h.srv = llmtest.New(t, h.route)
	c := h.srv.Config()
	if cfg != nil {
		c = *cfg
	}
	h.handler = authed(t, fstest.MapFS{}, conn, Options{LLM: llm.New(c, llm.DBRecorder{DB: conn}), Providers: providers, Hub: NewHub()})
	return h
}

func schemaName(r llmtest.Request) string {
	rf, _ := r.Body["response_format"].(map[string]any)
	js, _ := rf["json_schema"].(map[string]any)
	name, _ := js["name"].(string)
	return name
}

func (h *curateHarness) route(w http.ResponseWriter, r *http.Request) {
	reqs := h.srv.Requests()
	name := schemaName(reqs[len(reqs)-1])
	h.mu.Lock()
	q := h.queues[name]
	var reply llmtest.Reply
	if len(q) > 0 {
		reply = q[0]
		if len(q) > 1 {
			h.queues[name] = q[1:]
		}
	}
	h.mu.Unlock()
	if reply == nil {
		http.Error(w, `{"error":{"message":"no reply queued"}}`, http.StatusInternalServerError)
		return
	}
	reply(w, r)
}

func (h *curateHarness) on(name string, replies ...llmtest.Reply) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queues[name] = append(h.queues[name], replies...)
}

// sent lists the requests that used one schema, in order.
func (h *curateHarness) sent(name string) []llmtest.Request {
	var out []llmtest.Request
	for _, r := range h.srv.Requests() {
		if schemaName(r) == name {
			out = append(out, r)
		}
	}
	return out
}

func (h *curateHarness) exec(query string, args ...any) {
	h.t.Helper()
	if _, err := h.conn.Exec(query, args...); err != nil {
		h.t.Fatal(err)
	}
}

func (h *curateHarness) count(query string) int {
	h.t.Helper()
	var n int
	if err := h.conn.QueryRow(query).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

type seedWork struct {
	id, typ, title, status string
	rating                 *int
	review                 *string
	runtime, episode, secs *int
	genres                 []string
}

var seedClock = 0

func (h *curateHarness) seed(works ...seedWork) {
	h.t.Helper()
	for _, w := range works {
		seedClock++
		at := fmt.Sprintf("2026-11-01T00:00:%02d.000Z", seedClock%60)
		extra, _ := json.Marshal(map[string]any{"genres": w.genres})
		h.exec(`INSERT INTO works (id, type, source, source_id, title, creators, runtime_min, episode_runtime, duration_sec, extra, description)
			VALUES (?, ?, 'manual', ?, ?, '[]', ?, ?, ?, ?, ?)`, w.id, w.typ, w.id, w.title, w.runtime, w.episode, w.secs, string(extra), w.title+" 설명")
		h.exec(`INSERT INTO entries (id, work_id, status, rating, review, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			"e-"+w.id, w.id, w.status, w.rating, w.review, at, at)
	}
}

func (h *curateHarness) curate(prompt, mode string, want int) library.CurateResult {
	h.t.Helper()
	fields := map[string]string{"prompt": prompt}
	if mode != "" {
		fields["mode"] = mode
	}
	body, _ := json.Marshal(fields)
	req := httptest.NewRequest("POST", "/api/ai/curate", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	if resp.Code != want {
		h.t.Fatalf("curate = %d, want %d: %s", resp.Code, want, resp.Body)
	}
	var out library.CurateResult
	if want == 200 {
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			h.t.Fatal(err)
		}
	}
	return out
}

func tasteReply() llmtest.Reply {
	return llmtest.JSON(`{"summary":"잔잔한 드라마와 여운 있는 SF를 좋아해요.","keywords":["잔잔함","여운"]}`)
}

func filterReply(types []string, maxMin *int, short bool) llmtest.Reply {
	raw, _ := json.Marshal(map[string]any{"types": types, "maxRuntimeMin": maxMin, "moodKeywords": []string{"가볍게"}, "preferShort": short})
	return llmtest.JSON(string(raw))
}

type pickJSON struct {
	WorkID string `json:"workId"`
	Reason string `json:"reason"`
}

func picksReply(picks ...pickJSON) llmtest.Reply {
	raw, _ := json.Marshal(map[string]any{"message": "가볍게 볼 만한 걸로 골랐어요.", "picks": picks})
	return llmtest.JSON(string(raw))
}

// candidateIDs reads the candidate IDs from a curate_wishlist request.
func candidateIDs(t *testing.T, r llmtest.Request) []string {
	t.Helper()
	msg := userMessage(t, r)
	list, _ := msg["candidates"].([]any)
	ids := make([]string, 0, len(list))
	for _, c := range list {
		id, _ := c.(map[string]any)["id"].(string)
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// highRated gives three ★3.0+ records (10, 8 and exactly 6) and the records
// that must never shape the taste: ★2.5 (5), ★2.0 (4) and unrated.
func highRated() []seedWork {
	return []seedWork{
		{id: "h10", typ: "movie", title: "최고의 영화", status: "done", rating: ptr(10), review: ptr("HIGH-REVIEW-10 인생 영화"), genres: []string{"SF"}},
		{id: "h8", typ: "tv", title: "좋은 드라마", status: "done", rating: ptr(8), review: ptr("HIGH-REVIEW-8 잔잔해서 좋음")},
		{id: "h6", typ: "book", title: "괜찮은 책", status: "done", rating: ptr(6), review: ptr("HIGH-REVIEW-6 그럭저럭")},
		{id: "l5", typ: "movie", title: "LOW-TITLE-5", status: "done", rating: ptr(5), review: ptr(lowReviewMarker)},
		{id: "l4", typ: "movie", title: "LOW-TITLE-4", status: "dropped", rating: ptr(4), review: ptr(lowReviewMarker)},
		{id: "u0", typ: "movie", title: "UNRATED-TITLE", status: "done", review: ptr(unratedReviewMarker)},
	}
}

func lightWishlist() []seedWork {
	return []seedWork{
		{id: "w-movie85", typ: "movie", title: "주말의 레시피", status: "wishlist", runtime: ptr(85)},
		{id: "w-movie150", typ: "movie", title: "긴 서사 영화", status: "wishlist", runtime: ptr(150)},
		{id: "w-tv45", typ: "tv", title: "45분 드라마", status: "wishlist", episode: ptr(45)},
		{id: "w-yt20", typ: "youtube", title: "도쿄 브이로그", status: "wishlist", secs: ptr(1150)},
		{id: "w-yt30", typ: "youtube", title: "고양이의 하루", status: "wishlist", secs: ptr(1800)},
		{id: "w-book", typ: "book", title: "찜한 책", status: "wishlist"},
		// Never candidates: watched, dropped or in progress.
		{id: "x-done80", typ: "movie", title: "이미 본 짧은 영화", status: "done", runtime: ptr(80)},
		{id: "x-drop10", typ: "youtube", title: "하차한 영상", status: "dropped", secs: ptr(600)},
		{id: "x-prog70", typ: "movie", title: "보는 중 영화", status: "in_progress", runtime: ptr(70)},
	}
}

func TestCurateTasteUsesOnlyHighRatings(t *testing.T) {
	h := newCurateHarness(t, nil, quickProviders())
	h.seed(highRated()...)
	h.seed(lightWishlist()...)
	h.on("curate_taste", tasteReply())
	h.on("curate_filter", filterReply(nil, nil, false))
	h.on("curate_wishlist", picksReply(pickJSON{"w-movie85", "잔잔한 요리 영화예요."}))
	out := h.curate("뭐 볼까", "wishlist", 200)
	if out.State != "ok" || !out.TasteUsed || len(out.Picks) != 1 {
		t.Fatalf("result = %+v", out)
	}

	taste := h.sent("curate_taste")
	if len(taste) != 1 {
		t.Fatalf("taste requests = %d", len(taste))
	}
	msg := userMessage(t, taste[0])
	records, _ := msg["records"].([]any)
	var titles []string
	for _, r := range records {
		titles = append(titles, r.(map[string]any)["title"].(string))
	}
	slices.Sort(titles)
	if !slices.Equal(titles, []string{"괜찮은 책", "좋은 드라마", "최고의 영화"}) {
		t.Fatalf("taste records = %v", titles)
	}
	raw, _ := json.Marshal(msg)
	for _, leak := range []string{lowReviewMarker, unratedReviewMarker, "LOW-TITLE", "UNRATED-TITLE"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("taste input holds %s: %s", leak, raw)
		}
	}
	if !strings.Contains(string(raw), "HIGH-REVIEW-6") || !strings.Contains(string(raw), `"stars":"3.0"`) {
		t.Fatalf("★3.0 record missing: %s", raw)
	}
	// The pick request gets the cached summary, never the raw records.
	pick := userMessage(t, h.sent("curate_wishlist")[0])
	if s, _ := pick["taste"].(string); !strings.Contains(s, "잔잔한 드라마") {
		t.Fatalf("pick taste = %v", pick["taste"])
	}
	pickRaw, _ := json.Marshal(pick)
	for _, leak := range []string{lowReviewMarker, unratedReviewMarker, "HIGH-REVIEW"} {
		if strings.Contains(string(pickRaw), leak) {
			t.Fatalf("pick input holds %s", leak)
		}
	}

	// Direct check of the taste input builder.
	recs, err := library.TasteInput(t.Context(), db.New(h.conn))
	if err != nil || len(recs) != 3 {
		t.Fatalf("TasteInput = %d %v", len(recs), err)
	}
}

func TestCurateTasteCache(t *testing.T) {
	h := newCurateHarness(t, nil, quickProviders())
	h.seed(highRated()...)
	h.seed(lightWishlist()...)
	h.on("curate_taste", tasteReply())
	h.on("curate_filter", filterReply(nil, nil, false))
	h.on("curate_wishlist", picksReply(pickJSON{"w-movie85", "이유"}))
	run := func(wantTaste int, step string) {
		t.Helper()
		if out := h.curate("뭐 볼까", "wishlist", 200); out.State != "ok" || !out.TasteUsed {
			t.Fatalf("%s: %+v", step, out)
		}
		if n := len(h.sent("curate_taste")); n != wantTaste {
			t.Fatalf("%s: taste requests = %d, want %d", step, n, wantTaste)
		}
	}
	h.on("curate_discover", discoverReply(suggest{"인터스텔라", nil, "movie", ptr(2014), "여운 있는 SF예요."}))
	run(1, "first")
	run(1, "cache hit")
	h.curate("새로운 거", "discover", 200)
	if n := len(h.sent("curate_taste")); n != 1 {
		t.Fatalf("discover reuses the summary: taste requests = %d", n)
	}

	// Records below ★3.0 are not part of the summary: changing them keeps the cache.
	h.exec(`UPDATE entries SET review = 'changed low' WHERE work_id = 'l5'`)
	h.exec(`UPDATE entries SET rating = 3 WHERE work_id = 'u0'`)
	run(1, "low change")

	h.exec(`UPDATE entries SET review = '다시 봐도 좋음' WHERE work_id = 'h8'`)
	run(2, "review change")
	h.exec(`INSERT INTO tags (id, name) VALUES ('t1', '여운')`)
	h.exec(`INSERT INTO work_tags (work_id, tag_id, source) VALUES ('h10', 't1', 'ai')`)
	run(3, "tag added")
	h.exec(`UPDATE entries SET rating = 9 WHERE work_id = 'h10'`)
	run(4, "rating change")

	// Falling below ★3.0 leaves two records: too few for a summary, so none is sent.
	h.exec(`UPDATE entries SET rating = 5 WHERE work_id = 'h6'`)
	if out := h.curate("뭐 볼까", "wishlist", 200); out.State != "ok" || out.TasteUsed {
		t.Fatalf("few records: %+v", out)
	}
	if n := len(h.sent("curate_taste")); n != 4 {
		t.Fatalf("few records: taste requests = %d", n)
	}
	if pick := userMessage(t, h.sent("curate_wishlist")[len(h.sent("curate_wishlist"))-1]); pick["taste"] != nil {
		t.Fatalf("taste without records = %v", pick["taste"])
	}
	// A failed summary is not cached: the next request tries again.
	h.exec(`UPDATE entries SET rating = 7 WHERE work_id = 'u0'`)
	h.on("curate_taste", llmtest.Status(500, "server_error"), tasteReply())
	h.queues["curate_taste"] = h.queues["curate_taste"][1:]
	if out := h.curate("뭐 볼까", "wishlist", 200); out.State != "ok" || out.TasteUsed {
		t.Fatalf("failed summary: %+v", out)
	}
	run(6, "after failure")
}

type suggest struct {
	Title         string  `json:"title"`
	OriginalTitle *string `json:"originalTitle"`
	Type          string  `json:"type"`
	Year          *int    `json:"year"`
	Reason        string  `json:"reason"`
}

func discoverReply(items ...suggest) llmtest.Reply {
	raw, _ := json.Marshal(map[string]any{"message": "새로 볼 만한 작품이에요.", "items": items})
	return llmtest.JSON(string(raw))
}

func TestCurateWishlistSQLFilter(t *testing.T) {
	h := newCurateHarness(t, nil, quickProviders())
	h.seed(lightWishlist()...)
	h.on("curate_filter",
		filterReply([]string{"movie", "youtube"}, ptr(90), false), // strict: 3 matches
		filterReply([]string{"tv"}, ptr(30), false),               // relaxed twice
		filterReply(nil, nil, true))                               // no limits, shortest first
	h.on("curate_wishlist", picksReply(pickJSON{"w-yt20", "짧고 가벼워요."}, pickJSON{"w-movie85", "잔잔한 영화예요."}),
		picksReply(pickJSON{"w-tv45", "이유"}), picksReply(pickJSON{"w-yt20", "이유"}))

	out := h.curate("머리 쓰기 싫어. 90분 이내 영화나 유튜브", "wishlist", 200)
	if out.State != "ok" || out.Candidates != 3 || out.Filter == nil || len(out.Filter.Relaxed) != 0 || *out.Filter.MaxRuntimeMin != 90 {
		t.Fatalf("result = %+v filter %+v", out, out.Filter)
	}
	if got := candidateIDs(t, h.sent("curate_wishlist")[0]); !slices.Equal(got, []string{"w-movie85", "w-yt20", "w-yt30"}) {
		t.Fatalf("candidates = %v", got)
	}
	if len(out.Picks) != 2 || out.Picks[0].Work.ID != "w-yt20" || out.Picks[0].Reason != "짧고 가벼워요." || out.Picks[1].Work.ID != "w-movie85" ||
		out.Picks[0].Work.Status != "wishlist" || out.Picks[0].Rank != 1 || out.Picks[1].Rank != 2 || out.Message == "" {
		t.Fatalf("picks = %+v", out.Picks)
	}
	// The question reached the filter only as a JSON value.
	if q := userMessage(t, h.sent("curate_filter")[0]); q["question"] != "머리 쓰기 싫어. 90분 이내 영화나 유튜브" || len(q) != 1 {
		t.Fatalf("filter input = %v", q)
	}

	out = h.curate("30분 안쪽 드라마", "wishlist", 200)
	if !slices.Equal(out.Filter.Relaxed, []string{"runtime", "type"}) || out.Candidates != 6 {
		t.Fatalf("relaxed = %+v, candidates %d", out.Filter, out.Candidates)
	}
	if got := candidateIDs(t, h.sent("curate_wishlist")[1]); !slices.Equal(got, []string{"w-book", "w-movie150", "w-movie85", "w-tv45", "w-yt20", "w-yt30"}) {
		t.Fatalf("relaxed candidates = %v", got)
	}

	// preferShort orders by time, unknown last; no limit keeps every wishlist work.
	h.curate("짧은 거", "wishlist", 200)
	msg := userMessage(t, h.sent("curate_wishlist")[2])
	list, _ := msg["candidates"].([]any)
	var order []string
	for _, c := range list {
		order = append(order, c.(map[string]any)["id"].(string))
	}
	if !slices.Equal(order, []string{"w-yt20", "w-yt30", "w-tv45", "w-movie85", "w-movie150", "w-book"}) {
		t.Fatalf("short order = %v", order)
	}
	if strings.Contains(fmt.Sprint(msg), "rating") || strings.Contains(fmt.Sprint(msg), "review") {
		t.Fatalf("candidates carry personal fields: %v", msg)
	}
	if h.count(`SELECT COUNT(*) FROM llm_calls WHERE prompt_name IN ('curate_filter', 'curate_wishlist') AND status = 'ok'`) != 6 {
		t.Fatal("llm_calls rows missing")
	}
}

func TestCurateRejectsIDsOutsideCandidates(t *testing.T) {
	h := newCurateHarness(t, nil, quickProviders())
	h.seed(lightWishlist()...)
	h.on("curate_filter", filterReply([]string{"movie", "youtube"}, ptr(90), false))
	h.on("curate_wishlist",
		// 1: an invented ID, then a valid answer.
		picksReply(pickJSON{"made-up-id", "없는 작품"}), picksReply(pickJSON{"w-yt30", "고양이예요."}),
		// 2: a watched work and a filtered-out wishlist work: both outside the candidates, twice.
		picksReply(pickJSON{"x-done80", "이미 본 작품"}), picksReply(pickJSON{"w-movie150", "후보 밖"}),
		// 3: a repeated ID passes the enum but not the server check; then too many picks.
		picksReply(pickJSON{"w-yt20", "a"}, pickJSON{"w-yt20", "b"}),
		picksReply(pickJSON{"w-yt20", "a"}, pickJSON{"w-yt30", "b"}, pickJSON{"w-movie85", "c"}, pickJSON{"w-yt20", "d"}))

	out := h.curate("가볍게 볼 거", "wishlist", 200)
	if out.State != "ok" || len(out.Picks) != 1 || out.Picks[0].Work.ID != "w-yt30" {
		t.Fatalf("retry result = %+v", out)
	}
	if n := len(h.sent("curate_wishlist")); n != 2 {
		t.Fatalf("pick requests = %d, want 2 (one retry)", n)
	}
	// The schema sent to the model allows only the candidate IDs.
	rf := h.sent("curate_wishlist")[0].Body["response_format"].(map[string]any)["json_schema"].(map[string]any)
	list, _ := rf["schema"].(map[string]any)["properties"].(map[string]any)["picks"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)["workId"].(map[string]any)["enum"].([]any)
	enum := make([]string, 0, len(list))
	for _, v := range list {
		enum = append(enum, v.(string))
	}
	slices.Sort(enum)
	if !slices.Equal(enum, []string{"w-movie85", "w-yt20", "w-yt30"}) {
		t.Fatalf("enum = %v", enum)
	}

	for i, want := range []int{4, 6} {
		out = h.curate("가볍게 볼 거", "wishlist", 200)
		if out.State != "failed" || out.ErrorKind != "invalid_output" || len(out.Picks) != 0 {
			t.Fatalf("case %d: %+v", i, out)
		}
		if n := len(h.sent("curate_wishlist")); n != want {
			t.Fatalf("case %d: pick requests = %d, want %d", i, n, want)
		}
	}
	var attempts int
	if err := h.conn.QueryRow(`SELECT attempts FROM llm_calls WHERE prompt_name = 'curate_wishlist' AND error_kind = 'invalid_output' LIMIT 1`).Scan(&attempts); err != nil || attempts != 2 {
		t.Fatalf("attempts = %d %v", attempts, err)
	}
}

func TestCurateEmptyWishlistSendsNothing(t *testing.T) {
	h := newCurateHarness(t, nil, quickProviders())
	h.seed(highRated()...)
	h.on("curate_taste", tasteReply())
	out := h.curate("뭐 볼까", "wishlist", 200)
	if out.State != "empty" || len(out.Picks) != 0 || h.srv.Count() != 0 {
		t.Fatalf("result = %+v, requests %d", out, h.srv.Count())
	}
	if h.count(`SELECT COUNT(*) FROM llm_calls`) != 0 {
		t.Fatal("llm_calls written")
	}
}

func discoverProviders() library.Providers {
	movie := func(id, title, orig, date string) catalog.SearchResult {
		return catalog.SearchResult{Type: catalog.Movie, Source: catalog.TMDB, SourceID: id, Title: title, OriginalTitle: orig, ReleaseDate: date,
			PosterURLs: []string{"https://image.tmdb.org/t/p/w342/" + id + ".jpg"}}
	}
	tv := func(id, title, date string) catalog.SearchResult {
		return catalog.SearchResult{Type: catalog.TV, Source: catalog.TMDB, SourceID: id, Title: title, ReleaseDate: date}
	}
	return library.Providers{Screen: &catalogScreen{results: map[string][]catalog.SearchResult{
		"movie:인터스텔라":    {movie("157336", "인터스텔라", "Interstellar", "2014-11-06")},
		"movie:없는 영화 제목": {movie("999", "전혀 다른 영화", "", "2001-01-01")}, // unrelated hit: not proof it exists
		"movie:Arrival":  {movie("329865", "컨택트", "Arrival", "2016-11-11")},
		"movie:컨택트":      {movie("686", "콘택트", "Contact", "1997-07-11")},
		"movie:듄":        {movie("841", "듄", "Dune", "1984-12-14"), movie("438631", "듄", "Dune", "2021-10-20")},
		"tv:더 글로리":       {tv("136283", "더 글로리", "2022-12-30")},
		"tv:나의 아저씨":      {tv("78188", "나의 아저씨", "2018-03-21")},
		"movie:헤어질 결심":   {movie("705996", "헤어질 결심", "", "2022-06-29")},
	}}}
}

func TestCurateDiscoverVerifiesInCatalog(t *testing.T) {
	h := newCurateHarness(t, nil, discoverProviders())
	h.seed(highRated()...)
	// 더 글로리 is already in the library (TMDB TV source ids carry the type).
	h.exec(`INSERT INTO works (id, type, source, source_id, title, creators) VALUES ('g1', 'tv', 'tmdb', 'tv:136283', '더 글로리', '[]')`)
	h.exec(`INSERT INTO entries (id, work_id, status) VALUES ('eg1', 'g1', 'done')`)
	h.on("curate_taste", tasteReply())
	h.on("curate_discover", discoverReply(
		suggest{"없는 영화 제목", nil, "movie", ptr(2020), "지어낸 작품"},
		suggest{"더 글로리", nil, "tv", ptr(2022), "이미 본 작품"},
		suggest{"컨택트", ptr("Arrival"), "movie", ptr(2016), "언어와 시간을 다룬 SF예요."},
		suggest{"듄", ptr("Dune"), "movie", ptr(2021), "영상미가 압도적이에요."},
		suggest{"인터스텔라", nil, "movie", ptr(2014), "여운 있는 SF예요."},
		suggest{"나의 아저씨", nil, "tv", ptr(2018), "잔잔한 드라마예요."},
	))
	out := h.curate("여운 남는 새 작품 "+curateQuestionMarker, "discover", 200)
	if out.State != "ok" || !out.TasteUsed || len(out.Finds) != 3 || out.Dropped != 3 || out.Message == "" || out.Filter != nil || out.CatalogFailed {
		t.Fatalf("result = %+v", out)
	}
	got := []string{}
	for i, f := range out.Finds {
		got = append(got, f.Item.Type+":"+f.Item.SourceID+":"+f.Reason)
		if f.Item.WorkID != nil || f.Item.Source != "tmdb" || f.Rank != i+1 {
			t.Fatalf("find = %+v", f.Item)
		}
	}
	// 컨택트 (1997, "콘택트") does not match by title, so the original title finds Arrival;
	// the 2021 듄 wins by year. Only three are shown.
	want := []string{"movie:329865:언어와 시간을 다룬 SF예요.", "movie:438631:영상미가 압도적이에요.", "movie:157336:여운 있는 SF예요."}
	if !slices.Equal(got, want) {
		t.Fatalf("finds = %v", got)
	}
	if out.Finds[2].Item.PreviewURL == nil || *out.Finds[2].Item.ReleaseDate != "2014-11-06" {
		t.Fatalf("metadata = %+v", out.Finds[2].Item)
	}

	// The model got the question, the taste summary and a title-only avoid list.
	msg := userMessage(t, h.sent("curate_discover")[0])
	avoid := fmt.Sprint(msg["avoid"])
	if !strings.Contains(avoid, "더 글로리") || !strings.Contains(avoid, "최고의 영화") || len(msg) != 3 || !strings.Contains(fmt.Sprint(msg["taste"]), "잔잔한") {
		t.Fatalf("discover input = %v", msg)
	}
	raw, _ := json.Marshal(msg)
	for _, leak := range []string{lowReviewMarker, unratedReviewMarker, "HIGH-REVIEW", `"rating"`, `"review"`} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("discover input holds %s", leak)
		}
	}
	// Nothing was registered.
	if h.count(`SELECT COUNT(*) FROM works`) != 7 {
		t.Fatal("discover wrote works")
	}

	// A TV match is the series itself, registrable as a wishlist work.
	h.on("curate_discover", discoverReply(suggest{"나의 아저씨", nil, "tv", nil, "잔잔한 드라마예요."}))
	h.queues["curate_discover"] = h.queues["curate_discover"][1:]
	out = h.curate("드라마 추천", "discover", 200)
	if len(out.Finds) != 1 || out.Finds[0].Item.SourceID != "78188" || out.Finds[0].Item.Type != "tv" {
		t.Fatalf("tv = %+v", out.Finds)
	}

	// Without a catalog provider nothing can be verified, so nothing is shown.
	h2 := newCurateHarness(t, nil, library.Providers{})
	h2.on("curate_discover", discoverReply(suggest{"인터스텔라", nil, "movie", ptr(2014), "SF"}))
	if out := h2.curate("SF 추천", "discover", 200); out.State != "ok" || len(out.Finds) != 0 || out.Dropped != 1 || out.TasteUsed || !out.CatalogFailed {
		t.Fatalf("no provider = %+v", out)
	}

	// A failing lookup is reported apart from "nothing matched"; other matches still show.
	h3 := newCurateHarness(t, nil, library.Providers{Screen: &flakyScreen{catalogScreen: discoverProviders().Screen.(*catalogScreen), fail: "movie:듄"}})
	h3.on("curate_discover", discoverReply(suggest{"듄", nil, "movie", nil, "SF"}, suggest{"인터스텔라", nil, "movie", nil, "SF"}))
	if out := h3.curate("SF 추천", "discover", 200); len(out.Finds) != 1 || out.Finds[0].Item.SourceID != "157336" || !out.CatalogFailed {
		t.Fatalf("flaky provider = %+v", out)
	}
}

// flakyScreen fails one "kind:query" lookup like a TMDB timeout.
type flakyScreen struct {
	*catalogScreen
	fail string
}

func (f *flakyScreen) Search(ctx context.Context, kind, query string) ([]catalog.SearchResult, error) {
	if kind+":"+query == f.fail {
		return nil, context.DeadlineExceeded
	}
	return f.catalogScreen.Search(ctx, kind, query)
}

func TestCurateUnavailableSendsNothing(t *testing.T) {
	srv := llmtest.New(t, filterReply(nil, nil, false))
	off := srv.Config()
	off.Enabled = false
	missing := srv.Config()
	missing.ModelFast = ""
	for want, cfg := range map[string]llm.Config{"disabled": off, "not_configured": missing} {
		h := newCurateHarness(t, &cfg, discoverProviders())
		h.seed(highRated()...)
		h.seed(lightWishlist()...)
		for _, mode := range []string{"wishlist", "discover"} {
			if out := h.curate("뭐 볼까", mode, 200); out.State != want || out.Mode != mode || len(out.Picks)+len(out.Finds) != 0 {
				t.Fatalf("%s %s: %+v", want, mode, out)
			}
		}
		if h.srv.Count() != 0 || h.count(`SELECT COUNT(*) FROM llm_calls`) != 0 {
			t.Fatalf("%s: requests %d", want, h.srv.Count())
		}
	}
	if srv.Count() != 0 {
		t.Fatalf("requests = %d", srv.Count())
	}
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &curateHarness{t: t, conn: conn, handler: authed(t, fstest.MapFS{}, conn, Options{})}
	if out := h.curate("뭐 볼까", "discover", 200); out.State != "disabled" {
		t.Fatalf("nil client: %+v", out)
	}
}

func TestCurateFailures(t *testing.T) {
	h := newCurateHarness(t, nil, quickProviders())
	h.seed(lightWishlist()...)
	h.on("curate_filter", llmtest.Status(429, "rate_limit_exceeded"))
	if out := h.curate("뭐 볼까", "wishlist", 200); out.State != "failed" || out.ErrorKind != "rate_limited" || h.srv.Count() != 1 {
		t.Fatalf("rate limited = %+v", out)
	}
	h.on("curate_discover", llmtest.Refusal())
	if out := h.curate("뭐 볼까", "discover", 200); out.State != "failed" || out.ErrorKind != "refused" {
		t.Fatalf("refused = %+v", out)
	}

	old := library.CurateFilterBudget
	library.CurateFilterBudget = 100 * time.Millisecond
	t.Cleanup(func() { library.CurateFilterBudget = old })
	h.queues["curate_filter"] = []llmtest.Reply{llmtest.Slow(5*time.Second, `{}`)}
	start := time.Now()
	if out := h.curate("뭐 볼까", "wishlist", 200); out.State != "failed" || out.ErrorKind != "timeout" {
		t.Fatalf("timeout = %+v", out)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

func TestCurateInputAndAuth(t *testing.T) {
	h := newCurateHarness(t, nil, quickProviders())
	h.on("curate_discover", discoverReply(suggest{"인터스텔라", nil, "movie", nil, "SF"}))
	for _, body := range []string{
		`{"prompt":"","mode":"wishlist"}`, `{"prompt":"   ","mode":"wishlist"}`, `{"prompt":"뭐\n볼까","mode":"wishlist"}`,
		`{"prompt":"` + strings.Repeat("가", 301) + `","mode":"wishlist"}`, `{"prompt":"뭐 볼까","mode":"chat"}`, `{}`,
	} {
		req := httptest.NewRequest("POST", "/api/ai/curate", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		h.handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s = %d", body, resp.Code)
		}
	}
	h.curate(strings.Repeat("가", 300), "discover", 200)
	if h.srv.Count() != 1 {
		t.Fatalf("requests = %d", h.srv.Count())
	}

	srv := llmtest.New(t, filterReply(nil, nil, false))
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	handler := New(fstest.MapFS{}, conn, Options{Auth: testGuard(t), LLM: llm.New(srv.Config(), nil), Providers: discoverProviders()})
	req := httptest.NewRequest("POST", "/api/ai/curate", strings.NewReader(`{"prompt":"뭐 볼까","mode":"discover"}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusUnauthorized || srv.Count() != 0 {
		t.Fatalf("unauthenticated = %d, requests %d", resp.Code, srv.Count())
	}
}

// TestCurateStoresAndLogsNothing: reviews never reach a log line, llm_calls
// or ai_messages. The question is stored only in ai_messages. llm_calls stays
// metadata. No other table changes.
func TestCurateStoresAndLogsNothing(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	h := newCurateHarness(t, nil, discoverProviders())
	h.seed(highRated()...)
	h.seed(lightWishlist()...)
	h.on("curate_taste", tasteReply())
	h.on("curate_filter", filterReply(nil, nil, false))
	h.on("curate_wishlist", picksReply(pickJSON{"w-yt20", "이유"}), llmtest.JSON(`not json`))
	h.on("curate_discover", discoverReply(suggest{"인터스텔라", nil, "movie", nil, "SF"}))
	before := tableDump(t, h.conn, "llm_calls")
	question := "오늘 뭐 볼까 " + curateQuestionMarker
	if out := h.curate(question, "wishlist", 200); out.State != "ok" {
		t.Fatalf("result = %+v", out)
	}
	if out := h.curate(question, "discover", 200); out.State != "ok" {
		t.Fatalf("result = %+v", out)
	}
	if out := h.curate(question, "wishlist", 200); out.State != "failed" {
		t.Fatalf("result = %+v", out)
	}
	if !strings.Contains(h.sent("curate_filter")[0].Body["messages"].([]any)[1].(map[string]any)["content"].(string), curateQuestionMarker) {
		t.Fatal("question not sent")
	}
	logs := buf.String()
	for _, leak := range []string{curateQuestionMarker, "HIGH-REVIEW", lowReviewMarker, "오늘 뭐 볼까"} {
		if strings.Contains(logs, leak) {
			t.Fatalf("log leaked %s: %s", leak, logs)
		}
	}
	if !strings.Contains(logs, "curate_wishlist") {
		t.Fatalf("failure not logged by kind: %q", logs)
	}
	// No table changed except llm_calls and ai_messages.
	if after := tableDump(t, h.conn, "llm_calls", "ai_messages"); after != before {
		t.Fatal("curate changed a table other than llm_calls and ai_messages")
	}
	dump := dumpLLMCalls(t, h.conn)
	for _, leak := range []string{curateQuestionMarker, "HIGH-REVIEW", "잔잔한", "w-yt20"} {
		if strings.Contains(dump, leak) {
			t.Fatalf("llm_calls holds %s: %s", leak, dump)
		}
	}
	if h.count(`SELECT COUNT(*) FROM llm_calls WHERE prompt_name LIKE 'curate_%'`) != 6 { // taste once (cached), filter 2, wishlist 2, discover 1
		t.Fatalf("llm_calls = %s", dump)
	}
	var stored string
	if err := h.conn.QueryRow(`SELECT COALESCE(json_group_array(prompt || result_json), '') FROM ai_messages`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored, curateQuestionMarker) || !strings.Contains(stored, "w-yt20") {
		t.Fatalf("ai_messages missing the question or pick: %s", stored)
	}
	for _, leak := range []string{"HIGH-REVIEW", lowReviewMarker, unratedReviewMarker} {
		if strings.Contains(stored, leak) {
			t.Fatalf("ai_messages holds %s", leak)
		}
	}
}

func TestCurateListsMessages(t *testing.T) {
	h := newCurateHarness(t, nil, quickProviders())
	h.seed(lightWishlist()...)
	h.on("curate_filter", filterReply(nil, nil, false))
	h.on("curate_wishlist", picksReply(pickJSON{"w-yt20", "이유"}))
	q := db.New(h.conn)
	for i := range 40 {
		if _, err := q.InsertAIMessage(t.Context(), db.InsertAIMessageParams{
			CreatedAt: "2026-12-01T00:00:00.000Z", Mode: "wishlist", Prompt: fmt.Sprintf("old-%02d", i),
			State: "ok", Message: "", ResultJson: `{"state":"ok"}`,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if out := h.curate("새 질문입니다", "wishlist", 200); out.State != "ok" || len(out.Picks) != 1 {
		t.Fatalf("result = %+v", out)
	}
	if n := h.count(`SELECT COUNT(*) FROM ai_messages`); n != 40 {
		t.Fatalf("kept %d", n)
	}
	if h.count(`SELECT COUNT(*) FROM ai_messages WHERE prompt = 'old-00'`) != 0 {
		t.Fatal("oldest kept")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/ai/messages", nil)
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("list = %d %s", resp.Code, resp.Body)
	}
	var list aiMessageList
	if err := json.Unmarshal(resp.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Messages) != 40 || list.Messages[0].Prompt != "새 질문입니다" || list.Messages[0].Result.Picks[0].Work.ID != "w-yt20" {
		t.Fatalf("list = %+v", list.Messages[0])
	}
	if list.Messages[0].Result.Picks[0].Work.Review != nil {
		t.Fatal("stored review")
	}

	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	handler := New(fstest.MapFS{}, conn, Options{Auth: testGuard(t)})
	req = httptest.NewRequest(http.MethodGet, "/api/ai/messages", nil)
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", resp.Code)
	}
}

// tableDump renders every row of every table except skip.
func tableDump(t *testing.T, conn *sql.DB, skip ...string) string {
	t.Helper()
	rows, err := conn.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	_ = rows.Close()
	var b strings.Builder
	for _, n := range names {
		if slices.Contains(skip, n) {
			continue
		}
		r, err := conn.Query(`SELECT * FROM "` + n + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := r.Columns()
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%s|%s\n", n, cellJSON(vals))
		}
		_ = r.Close()
	}
	return b.String()
}
