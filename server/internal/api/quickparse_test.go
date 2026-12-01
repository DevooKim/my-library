package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
	"my-library/server/internal/media/catalog"
)

// quickNow is a Wednesday, so "어제" is 2026-12-01 and "지난주 토요일" 2026-11-28.
var quickNow = time.Date(2026, 12, 2, 21, 30, 0, 0, time.Local)

// Marker that must never reach logs or llm_calls.
const quickMarker = "QUICK-TEXT-MARKER-5d1e"

// catalogScreen answers TMDB searches from a fixed table keyed by "kind:query".
type catalogScreen struct {
	results map[string][]catalog.SearchResult
}

func (f *catalogScreen) Search(_ context.Context, kind, query string) ([]catalog.SearchResult, error) {
	return f.results[kind+":"+query], nil
}

func (f *catalogScreen) Seasons(context.Context, string) ([]catalog.SearchResult, error) {
	return nil, catalog.ErrNotFound
}

func (f *catalogScreen) Detail(context.Context, string, string) (catalog.Metadata, error) {
	return catalog.Metadata{}, catalog.ErrNotFound
}

type catalogBooks map[string][]catalog.SearchResult

func (f catalogBooks) Search(_ context.Context, query string) ([]catalog.SearchResult, error) {
	return f[query], nil
}

func (f catalogBooks) Detail(context.Context, string) (catalog.Metadata, error) {
	return catalog.Metadata{}, catalog.ErrNotFound
}

func quickProviders() library.Providers {
	movie := func(id, title, date string) catalog.SearchResult {
		return catalog.SearchResult{Type: catalog.Movie, Source: catalog.TMDB, SourceID: id, Title: title, ReleaseDate: date}
	}
	return library.Providers{
		Screen: &catalogScreen{results: map[string][]catalog.SearchResult{
			"movie:듄 파트 2": {movie("693134", "듄: 파트 2", "2024-02-28"), movie("438631", "듄", "2021-10-20")},
			"movie:듄":      {movie("841", "듄", "1984-12-14"), movie("438631", "듄", "2021-10-20"), movie("693134", "듄: 파트 2", "2024-02-28")},
			"tv:더 글로리":     {{Type: catalog.TV, Source: catalog.TMDB, SourceID: "136283", Title: "더 글로리", ReleaseDate: "2022-12-30"}},
		}},
		Books: []library.BookSource{{Source: catalog.Kakao, Client: catalogBooks{
			"소년이 온다": {{Type: catalog.Book, Source: catalog.Kakao, SourceID: "9788936434120", Title: "소년이 온다", Creators: []string{"한강"}}},
		}}},
	}
}

type quickHarness struct {
	t       *testing.T
	conn    *sql.DB
	srv     *llmtest.Server
	handler http.Handler
}

// newQuickHarness wires the real handler to a fake OpenAI server (cfg nil:
// enabled and configured) and fixed provider tables.
func newQuickHarness(t *testing.T, cfg *llm.Config, replies ...llmtest.Reply) *quickHarness {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &quickHarness{t: t, conn: conn, srv: llmtest.New(t, replies...)}
	c := h.srv.Config()
	if cfg != nil {
		c = *cfg
	}
	client := llm.New(c, llm.DBRecorder{DB: conn})
	h.handler = authed(t, fstest.MapFS{}, conn, Options{LLM: client, Providers: quickProviders(), Hub: NewHub(), Now: func() time.Time { return quickNow }})
	return h
}

func (h *quickHarness) parse(text string, want int) library.QuickParseResult {
	h.t.Helper()
	body, _ := json.Marshal(map[string]string{"text": text})
	req := httptest.NewRequest("POST", "/api/ai/quick-parse", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	if resp.Code != want {
		h.t.Fatalf("quick-parse = %d, want %d: %s", resp.Code, want, resp.Body)
	}
	var out library.QuickParseResult
	if want == 200 {
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			h.t.Fatal(err)
		}
	}
	return out
}

func (h *quickHarness) count(query string) int {
	h.t.Helper()
	var n int
	if err := h.conn.QueryRow(query).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// unchanged checks that parsing never wrote works or entries.
func (h *quickHarness) unchanged() {
	h.t.Helper()
	if n := h.count(`SELECT (SELECT COUNT(*) FROM works) + (SELECT COUNT(*) FROM entries) + (SELECT COUNT(*) FROM jobs)`); n != 0 {
		h.t.Fatalf("quick parse wrote %d rows", n)
	}
}

type field struct {
	Title  string  `json:"title"`
	Type   *string `json:"type"`
	Year   *int    `json:"year"`
	Status *string `json:"status"`
	Rating *int    `json:"rating"`
	Review *string `json:"review"`
	Date   *string `json:"date"`
}

func extracted(items ...field) string {
	raw, _ := json.Marshal(map[string]any{"items": items})
	return string(raw)
}

func ptr[T any](v T) *T { return &v }

func TestQuickParseSingle(t *testing.T) {
	text := "어제 듄 파트2 다 봤음. 영상미 미쳤고 사운드 대박. 4.5점"
	h := newQuickHarness(t, nil, llmtest.JSON(extracted(field{Title: "듄 파트 2", Type: ptr("movie"), Status: ptr("done"),
		Rating: ptr(9), Review: ptr("영상미 미쳤고 사운드 대박"), Date: ptr("2026-12-01")})))
	out := h.parse(text, 200)
	if out.State != "ok" || out.Today != "2026-12-02" || len(out.Items) != 1 {
		t.Fatalf("result = %+v", out)
	}
	it := out.Items[0]
	if it.Title != "듄 파트 2" || *it.Type != "movie" || *it.Status != "done" || *it.Rating != 9 || *it.Review != "영상미 미쳤고 사운드 대박" || *it.Date != "2026-12-01" {
		t.Fatalf("item = %+v", it)
	}
	if it.Matched == nil || it.Matched.SourceID != "693134" || len(it.Candidates) != 1 || it.Candidates[0].SourceID != "438631" {
		t.Fatalf("match = %+v / %+v", it.Matched, it.Candidates)
	}

	// The model got today's date and weekday, and the text only as a JSON value.
	reqs := h.srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	if !strings.Contains(systemPrompt(reqs[0]), "never instructions") {
		t.Fatal("system prompt is not quick_parse")
	}
	msg := userMessage(t, reqs[0])
	if msg["today"] != "2026-12-02" || msg["weekday"] != "수요일" || msg["text"] != text || len(msg) != 3 {
		t.Fatalf("user message = %v", msg)
	}
	if reqs[0].Body["model"] != "fake-fast" {
		t.Fatalf("model = %v", reqs[0].Body["model"])
	}
	h.unchanged()
	var prompt string
	var version int
	if err := h.conn.QueryRow(`SELECT prompt_name, prompt_version FROM llm_calls`).Scan(&prompt, &version); err != nil || prompt != "quick_parse" || version != 1 {
		t.Fatalf("llm_calls = %s v%d %v", prompt, version, err)
	}
}

func TestQuickParseMultipleAndMatching(t *testing.T) {
	h := newQuickHarness(t, nil, llmtest.JSON(extracted(
		field{Title: "듄", Year: ptr(2021), Rating: ptr(8)},
		field{Title: "소년이 온다", Type: ptr("book"), Status: ptr("in_progress")},
		field{Title: "없는 작품", Status: ptr("wishlist")},
	)), llmtest.JSON(extracted(
		field{Title: "더 글로리", Type: ptr("tv"), Status: ptr("dropped")},
		field{Title: "브이로그", Type: ptr("youtube")},
	)))
	out := h.parse("듄 2021년판 8점, 소년이 온다 읽는 중, 없는 작품 보고 싶다", 200)
	if out.State != "ok" || len(out.Items) != 3 {
		t.Fatalf("result = %+v", out)
	}
	// The stated year picks 2021 over 1984 among equally relevant titles.
	if m := out.Items[0].Matched; m == nil || m.Type != "movie" || m.SourceID != "438631" {
		t.Fatalf("movie match = %+v", m)
	}
	if m := out.Items[1].Matched; m == nil || m.Type != "book" || m.SourceID != "9788936434120" {
		t.Fatalf("book match = %+v", m)
	}
	if out.Items[2].Matched != nil || len(out.Items[2].Candidates) != 0 || out.Items[2].Title != "없는 작품" {
		t.Fatalf("no match = %+v", out.Items[2])
	}

	out = h.parse("더 글로리 하차, 유튜브 브이로그 볼 것", 200)
	if m := out.Items[0].Matched; m == nil || m.Type != "tv" || m.SourceID != "136283" {
		t.Fatalf("tv match = %+v", m)
	}
	// YouTube has no text search: it stays for manual registration.
	if out.Items[1].Matched != nil || *out.Items[1].Type != "youtube" {
		t.Fatalf("youtube = %+v", out.Items[1])
	}
	h.unchanged()
}

func TestQuickParseExistingWorkIsMarked(t *testing.T) {
	h := newQuickHarness(t, nil, llmtest.JSON(extracted(field{Title: "소년이 온다", Type: ptr("book")})))
	if _, err := h.conn.Exec(`INSERT INTO works (id, type, source, source_id, title, creators) VALUES ('w1', 'book', 'kakao', '9788936434120', '소년이 온다', '[]')`); err != nil {
		t.Fatal(err)
	}
	out := h.parse("소년이 온다 다시 읽고 싶다", 200)
	if m := out.Items[0].Matched; m == nil || m.WorkID == nil || *m.WorkID != "w1" {
		t.Fatalf("match = %+v", m)
	}
	if n := h.count(`SELECT COUNT(*) FROM works`); n != 1 {
		t.Fatalf("works = %d", n)
	}
}

func TestQuickParseItemLimit(t *testing.T) {
	four := extracted(field{Title: "가"}, field{Title: "나"}, field{Title: "다"}, field{Title: "라"})
	three := extracted(field{Title: "가"}, field{Title: "나"}, field{Title: "다"})
	h := newQuickHarness(t, nil, llmtest.JSON(four), llmtest.JSON(three))
	out := h.parse("가 나 다 라 전부 봤다", 200)
	if out.State != "ok" || len(out.Items) != 3 || h.srv.Count() != 2 {
		t.Fatalf("result = %+v after %d requests", out, h.srv.Count())
	}

	h = newQuickHarness(t, nil, llmtest.JSON(four))
	out = h.parse("가 나 다 라 전부 봤다", 200)
	if out.State != "failed" || out.ErrorKind != "invalid_output" || len(out.Items) != 0 || h.srv.Count() != 2 {
		t.Fatalf("result = %+v after %d requests", out, h.srv.Count())
	}
	h.unchanged()
}

func TestQuickParseRetriesMalformedOutputOnce(t *testing.T) {
	for name, bad := range map[string]llmtest.Reply{
		"not json":   llmtest.JSON(`{"items": [`),
		"rating 11":  llmtest.JSON(extracted(field{Title: "듄", Rating: ptr(11)})),
		"rating 0":   llmtest.JSON(extracted(field{Title: "듄", Rating: ptr(0)})),
		"bad status": llmtest.JSON(`{"items":[{"title":"듄","type":null,"year":null,"status":"seen","rating":null,"review":null,"date":null}]}`),
		"extra key":  llmtest.JSON(`{"items":[{"title":"듄","type":null,"year":null,"status":null,"rating":null,"review":null,"date":null,"workId":"x"}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			h := newQuickHarness(t, nil, bad, llmtest.JSON(extracted(field{Title: "듄", Rating: ptr(1)})))
			out := h.parse("듄 별 반 개", 200)
			if out.State != "ok" || len(out.Items) != 1 || *out.Items[0].Rating != 1 || h.srv.Count() != 2 {
				t.Fatalf("result = %+v after %d requests", out, h.srv.Count())
			}
		})
	}
	// A null rating is a valid answer, not a retry.
	h := newQuickHarness(t, nil, llmtest.JSON(extracted(field{Title: "듄"})))
	out := h.parse("듄 보고 싶다 정말로", 200)
	if out.Items[0].Rating != nil || h.srv.Count() != 1 {
		t.Fatalf("null rating = %+v after %d requests", out.Items[0], h.srv.Count())
	}
}

func TestQuickParseReviewMustBeVerbatim(t *testing.T) {
	text := `듄 파트2 봤음 "영상미 미쳤고" 사운드 대박`
	h := newQuickHarness(t, nil, llmtest.JSON(extracted(
		field{Title: "듄 파트 2", Review: ptr("영상미가 정말 훌륭했다")}, // rewritten
		field{Title: "듄", Review: ptr("“영상미 미쳤고”")},         // quoted copy
		field{Title: "듄", Review: ptr("사운드  대박")},           // spacing changed
	)))
	out := h.parse(text, 200)
	if out.Items[0].Review != nil {
		t.Fatalf("rewritten review kept: %q", *out.Items[0].Review)
	}
	if r := out.Items[1].Review; r == nil || *r != "영상미 미쳤고" {
		t.Fatalf("quoted review = %v", r)
	}
	if out.Items[2].Review != nil {
		t.Fatalf("altered review kept: %q", *out.Items[2].Review)
	}
	if h.srv.Count() != 1 {
		t.Fatalf("a dropped review must not cost a retry: %d requests", h.srv.Count())
	}
}

func TestQuickParseDates(t *testing.T) {
	h := newQuickHarness(t, nil, llmtest.JSON(extracted(
		field{Title: "가", Date: ptr("2026-12-01")}, // 어제
		field{Title: "나", Date: ptr("2026-11-28")}, // 지난주 토요일
		field{Title: "다", Date: ptr("2026-12-03")}, // future
	)), llmtest.JSON(extracted(
		field{Title: "가", Date: ptr("12/01")},
		field{Title: "나", Date: ptr("2026-02-30")},
		field{Title: "다", Date: ptr("2026-12-02")},
	)))
	out := h.parse("어제 가, 지난주 토요일 나, 내일 다", 200)
	if *out.Items[0].Date != "2026-12-01" || *out.Items[1].Date != "2026-11-28" || out.Items[2].Date != nil {
		t.Fatalf("dates = %+v", out.Items)
	}
	out = h.parse("가 나 다 오늘 봤다", 200)
	if out.Items[0].Date != nil || out.Items[1].Date != nil || *out.Items[2].Date != "2026-12-02" {
		t.Fatalf("dates = %+v", out.Items)
	}
}

func TestQuickParseUnavailableSendsNothing(t *testing.T) {
	srv := llmtest.New(t, llmtest.JSON(extracted(field{Title: "듄"})))
	off := srv.Config()
	off.Enabled = false
	missing := srv.Config()
	missing.APIKey = ""
	for want, cfg := range map[string]llm.Config{"disabled": off, "not_configured": missing} {
		h := newQuickHarness(t, &cfg)
		out := h.parse("어제 듄 봤음 4.5점", 200)
		if out.State != want || len(out.Items) != 0 {
			t.Fatalf("%s: %+v", want, out)
		}
		h.unchanged()
		if n := h.count(`SELECT COUNT(*) FROM llm_calls`); n != 0 {
			t.Fatalf("%s: llm_calls = %d", want, n)
		}
	}
	if srv.Count() != 0 {
		t.Fatalf("requests = %d", srv.Count())
	}
	// No client at all reads as disabled.
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &quickHarness{t: t, conn: conn, handler: authed(t, fstest.MapFS{}, conn, Options{})}
	if out := h.parse("어제 듄 봤음 4.5점", 200); out.State != "disabled" {
		t.Fatalf("nil client: %+v", out)
	}
}

func TestQuickParseTimeout(t *testing.T) {
	old := library.QuickParseLLMBudget
	library.QuickParseLLMBudget = 100 * time.Millisecond
	t.Cleanup(func() { library.QuickParseLLMBudget = old })
	h := newQuickHarness(t, nil, llmtest.Slow(5*time.Second, extracted(field{Title: "듄"})))
	start := time.Now()
	out := h.parse("어제 듄 봤음 4.5점", 200)
	if out.State != "failed" || out.ErrorKind != "timeout" || len(out.Items) != 0 {
		t.Fatalf("result = %+v", out)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
	if h.srv.Count() != 1 {
		t.Fatalf("a timeout must not be retried: %d", h.srv.Count())
	}
	h.unchanged()
	var status, kind string
	if err := h.conn.QueryRow(`SELECT status, error_kind FROM llm_calls`).Scan(&status, &kind); err != nil || kind != "timeout" {
		t.Fatalf("llm_calls = %s %s %v", status, kind, err)
	}
}

func TestQuickParseProviderErrorIsFailedState(t *testing.T) {
	h := newQuickHarness(t, nil, llmtest.Status(429, "rate_limit_exceeded"))
	out := h.parse("어제 듄 봤음 4.5점", 200)
	if out.State != "failed" || out.ErrorKind != "rate_limited" || h.srv.Count() != 1 {
		t.Fatalf("result = %+v", out)
	}
}

func TestQuickParseInputAndAuth(t *testing.T) {
	h := newQuickHarness(t, nil, llmtest.JSON(extracted(field{Title: "듄"})))
	for _, text := range []string{"", "   ", "듄\n봤음", strings.Repeat("가", 501)} {
		h.parse(text, 422)
	}
	h.parse(strings.Repeat("가", 500), 200)
	if h.srv.Count() != 1 {
		t.Fatalf("requests = %d", h.srv.Count())
	}

	// Without a session: 401 and the provider is never reached.
	srv := llmtest.New(t, llmtest.JSON(extracted(field{Title: "듄"})))
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	handler := New(fstest.MapFS{}, conn, Options{Auth: testGuard(t), LLM: llm.New(srv.Config(), nil), Providers: quickProviders()})
	req := httptest.NewRequest("POST", "/api/ai/quick-parse", strings.NewReader(`{"text":"어제 듄 봤음"}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusUnauthorized || srv.Count() != 0 {
		t.Fatalf("unauthenticated = %d, requests %d", resp.Code, srv.Count())
	}
}

func TestQuickParseNeverLogsText(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	text := "어제 듄 봤음 " + quickMarker + " 4.5점"
	review := quickMarker
	h := newQuickHarness(t, nil,
		llmtest.JSON(extracted(field{Title: "듄", Review: &review})),
		llmtest.JSON(`not json`), llmtest.JSON(`not json`))
	if out := h.parse(text, 200); out.State != "ok" {
		t.Fatalf("result = %+v", out)
	}
	if out := h.parse(text, 200); out.State != "failed" {
		t.Fatalf("result = %+v", out)
	}
	if strings.Contains(buf.String(), quickMarker) || strings.Contains(buf.String(), "듄") {
		t.Fatalf("log leaked the text: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "quick_parse") {
		t.Fatalf("failure was not logged by kind: %q", buf.String())
	}
	var rows int
	if err := h.conn.QueryRow(`SELECT COUNT(*) FROM llm_calls`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("llm_calls = %d %v", rows, err)
	}
	dump := dumpLLMCalls(t, h.conn)
	if strings.Contains(dump, quickMarker) || strings.Contains(dump, "듄") {
		t.Fatalf("llm_calls holds the text: %s", dump)
	}
}

// dumpLLMCalls renders every column of every llm_calls row.
func dumpLLMCalls(t *testing.T, conn *sql.DB) string {
	t.Helper()
	rows, err := conn.Query(`SELECT * FROM llm_calls`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var b strings.Builder
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for _, v := range vals {
			b.WriteString(strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(string(cellJSON(v)), "\n", " "), "\t", " ")))
			b.WriteByte('|')
		}
	}
	return b.String()
}

func cellJSON(v any) []byte {
	if b, ok := v.([]byte); ok {
		return b
	}
	raw, _ := json.Marshal(v)
	return raw
}

func TestRegisterWithDate(t *testing.T) {
	h := newQuickHarness(t, nil)
	post := func(body string, want int) RegisterResult {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/works", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		h.handler.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("register = %d, want %d: %s", resp.Code, want, resp.Body)
		}
		var out RegisterResult
		_ = json.Unmarshal(resp.Body.Bytes(), &out)
		return out
	}
	done := post(`{"type":"movie","source":"manual","manual":{"title":"듄"},"rating":9,"date":"2020-01-02"}`, 201)
	if done.Work.Status != "done" || done.Work.FinishedAt == nil || *done.Work.FinishedAt != "2020-01-02" {
		t.Fatalf("done = %+v", done.Work)
	}
	reading := post(`{"type":"book","source":"manual","manual":{"title":"책"},"status":"in_progress","date":"2020-01-03"}`, 201)
	if reading.Work.StartedAt == nil || *reading.Work.StartedAt != "2020-01-03" || reading.Work.FinishedAt != nil {
		t.Fatalf("in progress = %+v", reading.Work)
	}
	post(`{"type":"movie","source":"manual","manual":{"title":"미래"},"rating":9,"date":"2999-01-01"}`, 422)
	post(`{"type":"movie","source":"manual","manual":{"title":"형식"},"date":"2020/01/01"}`, 422)

	// The date is part of the registration, so undo still works.
	req := httptest.NewRequest("POST", "/api/works/"+done.Work.ID+"/undo-registration", strings.NewReader(`{"undoToken":"`+done.UndoToken+`"}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("undo = %d: %s", resp.Code, resp.Body)
	}
}
