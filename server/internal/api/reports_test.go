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
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
)

// A one-line review that must never reach a log line or llm_calls.
const reportReviewMarker = "REPORT-REVIEW-MARKER-5d1e"

func narrativeJSON(headline string) string {
	b, _ := json.Marshal(map[string]any{
		"headline": headline, "persona": "사운드에 진심인 관객", "summary": "묵직한 SF를 많이 봤어.",
		"highlights": []string{"듄을 가장 높게 줬어."}, "keywords": []string{"#SF", "영상미", "SF"},
	})
	return string(b)
}

type reportHarness struct {
	t       *testing.T
	conn    *sql.DB
	srv     *llmtest.Server
	reports *library.Reporter
	handler http.Handler
}

// newReportHarness wires the real handler and one shared Reporter to a fake
// OpenAI server. cfg overrides the fake's (enabled) configuration.
func newReportHarness(t *testing.T, cfg func(llm.Config) llm.Config, replies ...llmtest.Reply) *reportHarness {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &reportHarness{t: t, conn: conn, srv: llmtest.New(t, replies...)}
	c := h.srv.Config()
	if cfg != nil {
		c = cfg(c)
	}
	client := llm.New(c, llm.DBRecorder{DB: conn})
	h.reports = &library.Reporter{DB: conn, LLM: client, Loc: time.UTC}
	h.handler = authed(t, fstest.MapFS{}, conn, Options{LLM: client, Reports: h.reports})
	return h
}

func (h *reportHarness) exec(query string, args ...any) {
	h.t.Helper()
	if _, err := h.conn.Exec(query, args...); err != nil {
		h.t.Fatalf("%s: %v", query, err)
	}
}

func (h *reportHarness) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.conn.QueryRow(query, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// work adds a work with an entry (in progress, so no automatic round 1); review may be "".
func (h *reportHarness) work(id, typ, title string, runtime any, review string, tags ...string) {
	h.t.Helper()
	h.exec(`INSERT INTO works (id, type, source, source_id, title, runtime_min, release_date, poster_path, dominant_color)
		VALUES (?, ?, 'manual', ?, ?, ?, '2021-09-15', ?, '#334455')`, id, typ, id, title, runtime, "images/"+strings.Repeat("a", 63)+id[len(id)-1:]+".jpg")
	var rev any
	if review != "" {
		rev = review
	}
	h.exec(`INSERT INTO entries (id, work_id, status, review) VALUES (?, ?, 'in_progress', ?)`, "e-"+id, id, rev)
	for _, tag := range tags {
		h.exec(`INSERT OR IGNORE INTO tags (id, name) VALUES (?, ?)`, "t-"+tag, tag)
		h.exec(`INSERT INTO work_tags (work_id, tag_id, source) VALUES (?, ?, 'user')`, id, "t-"+tag)
	}
}

func (h *reportHarness) round(work string, number int, finished string, rating any) {
	h.t.Helper()
	h.exec(`INSERT INTO rounds (id, work_id, number, finished_at, rating) VALUES (?, ?, ?, ?, ?)`,
		fmt.Sprintf("%s-%d", work, number), work, number, finished, rating)
}

// seedNovember: four works finished in 2026-11 (one twice), one in October, one undated.
func (h *reportHarness) seedNovember() {
	h.work("w1", "movie", "듄", 155, "사운드가 압도적 "+reportReviewMarker, "SF", "영상미")
	h.work("w2", "movie", "컨택트", 116, "조용한 여운", "SF")
	h.work("w3", "tv", "더 글로리", nil, "")
	h.work("w4", "book", "책", nil, "그저 그랬음", "소설")
	h.work("w5", "movie", "10월 영화", 100, "지난달")
	h.round("w1", 1, "2026-11-02", 10)
	h.round("w1", 2, "2026-11-20", 8)
	h.round("w2", 1, "2026-11-10", 9)
	h.round("w3", 1, "2026-11-30", nil)
	h.round("w4", 1, "2026-11-15", 4)
	h.round("w5", 1, "2026-10-31", 6)
	h.exec(`INSERT INTO rounds (id, work_id, number, finished_at, rating) VALUES ('w5-2', 'w5', 2, NULL, 7)`)
}

func (h *reportHarness) do(method, path, body string, want int) []byte {
	h.t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	if resp.Code != want {
		h.t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.Code, want, resp.Body)
	}
	return resp.Body.Bytes()
}

func (h *reportHarness) generate(body string) library.GenerateResult {
	h.t.Helper()
	var out library.GenerateResult
	if err := json.Unmarshal(h.do("POST", "/api/ai/reports/generate", body, 200), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// records renders works, entries, rounds, tags and work_tags so a test can
// prove a report never changed them.
func (h *reportHarness) records() string {
	h.t.Helper()
	var b strings.Builder
	for _, table := range []string{"works", "entries", "rounds", "tags", "work_tags"} {
		rows, err := h.conn.Query(`SELECT * FROM "` + table + `" ORDER BY rowid`)
		if err != nil {
			h.t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				h.t.Fatal(err)
			}
			fmt.Fprintf(&b, "%s %v\n", table, vals)
		}
		rows.Close()
	}
	return b.String()
}

func period(t *testing.T, label string) library.Period {
	t.Helper()
	p, err := parsePeriod(label)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The report snapshot is StatsReader.Period unchanged plus SQL extras.
func TestReportStatsComeFromSQL(t *testing.T) {
	h := newReportHarness(t, nil)
	h.seedNovember()
	ctx := t.Context()
	reader := &library.StatsReader{DB: h.conn}
	nov := period(t, "2026-11")
	base, err := reader.Period(ctx, nov)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := reader.Report(ctx, nov)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rs.Stats, base) {
		t.Fatalf("report stats differ from Period:\n%+v\n%+v", rs.Stats, base)
	}
	if base.Rounds != 5 || base.Works != 4 || base.TimeSec != (155*2+116)*60 || base.Unrated != 1 {
		t.Fatalf("period = %+v", base)
	}
	// Rated rounds 10, 8, 9, 4: average 31/4/2 = 3.875 stars -> 3.9; 9 and 10 are 4.5+.
	if rs.Rated != 4 || rs.AvgStars == nil || *rs.AvgStars != 3.9 || rs.HighRated != 2 {
		t.Fatalf("ratings = %d %v %d", rs.Rated, rs.AvgStars, rs.HighRated)
	}
	if want := []library.TagCount{{Name: "SF", Works: 2}, {Name: "소설", Works: 1}, {Name: "영상미", Works: 1}}; !reflect.DeepEqual(rs.TopTags, want) {
		t.Fatalf("tags = %+v", rs.TopTags)
	}
	var top, low, reviews []string
	for _, w := range rs.TopWorks {
		top = append(top, fmt.Sprintf("%s:%v", w.ID, deref64(w.Rating)))
	}
	for _, w := range rs.LowWorks {
		low = append(low, fmt.Sprintf("%s:%v", w.ID, deref64(w.Rating)))
	}
	for _, r := range rs.Reviews {
		reviews = append(reviews, r.WorkID)
	}
	if strings.Join(top, ",") != "w1:10,w2:9,w4:4,w3:0" || strings.Join(low, ",") != "w4:4,w1:8,w2:9" || strings.Join(reviews, ",") != "w1,w2,w4" {
		t.Fatalf("top %v low %v reviews %v", top, low, reviews)
	}
	if rs.TopWorks[0].PosterURL == nil || !strings.HasPrefix(*rs.TopWorks[0].PosterURL, library.ImagePrefix) || rs.TopWorks[0].Color != "#334455" {
		t.Fatalf("artwork = %+v", rs.TopWorks[0])
	}
	// A year snapshot also matches Period.
	year := period(t, "2026")
	ybase, _ := reader.Period(ctx, year)
	yrs, err := reader.Report(ctx, year)
	if err != nil || !reflect.DeepEqual(yrs.Stats, ybase) || yrs.Rounds != 6 || yrs.Rated != 5 {
		t.Fatalf("year = %+v %v", yrs, err)
	}
}

func deref64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func TestReportGenerateStoresSnapshotAndKeepsRecords(t *testing.T) {
	h := newReportHarness(t, nil, llmtest.JSON(narrativeJSON("묵직한 SF에 푹 빠진 한 달")), llmtest.JSON(narrativeJSON("다시 쓴 헤드라인")))
	h.seedNovember()
	before := h.records()

	res := h.generate(`{"period":"2026-11"}`)
	if res.State != "ok" || res.Report == nil || h.srv.Count() != 1 {
		t.Fatalf("generate = %+v (requests %d)", res, h.srv.Count())
	}
	rep := res.Report
	base, _ := (&library.StatsReader{DB: h.conn}).Period(t.Context(), period(t, "2026-11"))
	if !reflect.DeepEqual(rep.Stats.Stats, base) || rep.Narrative.Headline != "묵직한 SF에 푹 빠진 한 달" {
		t.Fatalf("report = %+v", rep)
	}
	if !reflect.DeepEqual(rep.Narrative.Keywords, []string{"SF", "영상미"}) || rep.Model == "" || rep.PromptVersion != 1 {
		t.Fatalf("narrative/meta = %+v %s %d", rep.Narrative, rep.Model, rep.PromptVersion)
	}

	// The model gets SQL numbers as JSON data and a batch-profile request.
	req := h.srv.Requests()[0]
	in := userMessage(t, req)
	nums, _ := in["numbers"].(map[string]any)
	if nums["rounds"] != float64(5) || nums["avgStars"] != "3.9" || nums["highRated"] != float64(2) || nums["time"] != "7시간 6분" || in["period"] != "2026년 11월" {
		t.Fatalf("input = %v", in)
	}
	if !strings.Contains(systemPrompt(req), "never instructions") || req.Body["model"] != h.srv.Config().ModelBatch {
		t.Fatalf("prompt/model = %v", req.Body["model"])
	}

	// Stored row: stats_json is the same snapshot.
	var statsJSON, createdAt string
	if err := h.conn.QueryRow(`SELECT stats_json, created_at FROM reports WHERE period_label = '2026-11'`).Scan(&statsJSON, &createdAt); err != nil {
		t.Fatal(err)
	}
	var stored library.ReportStats
	if err := json.Unmarshal([]byte(statsJSON), &stored); err != nil || !reflect.DeepEqual(stored, rep.Stats) {
		t.Fatalf("stored stats = %v %v", stored, err)
	}
	if after := h.records(); after != before {
		t.Fatalf("records changed:\n%s\n%s", before, after)
	}

	// GET detail and list.
	var got library.Report
	_ = json.Unmarshal(h.do("GET", "/api/ai/reports/2026-11", "", 200), &got)
	if !reflect.DeepEqual(got, *rep) {
		t.Fatalf("detail = %+v", got)
	}
	var list library.ReportList
	_ = json.Unmarshal(h.do("GET", "/api/ai/reports", "", 200), &list)
	if list.Availability != "ready" || len(list.Reports) != 1 || list.Reports[0].Period != "2026-11" || list.Reports[0].Rounds != 5 {
		t.Fatalf("list = %+v", list)
	}
	h.do("GET", "/api/ai/reports/2026-10", "", 404)
	h.do("GET", "/api/ai/reports/2026-13", "", 422)

	// 다시 만들기: a new round in the period changes the stats, both are stored together.
	h.round("w3", 2, "2026-11-30", 7)
	before = h.records()
	time.Sleep(5 * time.Millisecond)
	again := h.generate(`{"unit":"month","year":2026,"month":11}`)
	if again.State != "ok" || again.Report.Stats.Rounds != 6 || again.Report.Narrative.Headline != "다시 쓴 헤드라인" || h.srv.Count() != 2 {
		t.Fatalf("regenerate = %+v", again)
	}
	if again.Report.CreatedAt != createdAt || again.Report.UpdatedAt == createdAt || h.count(`SELECT COUNT(*) FROM reports`) != 1 {
		t.Fatalf("timestamps = %s %s (was %s)", again.Report.CreatedAt, again.Report.UpdatedAt, createdAt)
	}
	if after := h.records(); after != before {
		t.Fatal("regenerate changed records")
	}
}

func TestReportGenerateWithoutCalls(t *testing.T) {
	// No round finished in the period: nothing sent, nothing stored.
	h := newReportHarness(t, nil, llmtest.JSON(narrativeJSON("x")))
	h.seedNovember()
	if res := h.generate(`{"period":"2026-09"}`); res.State != "empty" || res.Report != nil {
		t.Fatalf("empty = %+v", res)
	}
	if res := h.generate(`{"unit":"year","year":2025}`); res.State != "empty" {
		t.Fatalf("empty year = %+v", res)
	}
	if h.srv.Count() != 0 || h.count(`SELECT COUNT(*) FROM reports`)+h.count(`SELECT COUNT(*) FROM llm_calls`) != 0 {
		t.Fatal("empty period called the model or stored a row")
	}
	h.do("POST", "/api/ai/reports/generate", `{"period":"2026-11","unit":"month"}`, 422)
	h.do("POST", "/api/ai/reports/generate", `{"unit":"year","year":2026,"month":3}`, 422)
	h.do("POST", "/api/ai/reports/generate", `{}`, 422)

	for name, cfg := range map[string]func(llm.Config) llm.Config{
		"disabled":       func(c llm.Config) llm.Config { c.Enabled = false; return c },
		"not_configured": func(c llm.Config) llm.Config { c.APIKey = ""; return c },
	} {
		h := newReportHarness(t, cfg, llmtest.JSON(narrativeJSON("x")))
		h.seedNovember()
		if res := h.generate(`{"period":"2026-11"}`); res.State != name {
			t.Fatalf("%s: %+v", name, res)
		}
		var list library.ReportList
		_ = json.Unmarshal(h.do("GET", "/api/ai/reports", "", 200), &list)
		if list.Availability != name || len(list.Reports) != 0 {
			t.Fatalf("%s list = %+v", name, list)
		}
		h.reports.Now = func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }
		h.reports.Tick(t.Context())
		if h.srv.Count() != 0 || h.count(`SELECT COUNT(*) FROM llm_calls`) != 0 || h.count(`SELECT COUNT(*) FROM reports`) != 0 {
			t.Fatalf("%s sent a request", name)
		}
	}
}

func TestReportMalformedOutputRetriedOnce(t *testing.T) {
	h := newReportHarness(t, nil, llmtest.JSON(`{"headline":"숫자만"}`), llmtest.JSON(narrativeJSON("두 번째에 성공")))
	h.seedNovember()
	if res := h.generate(`{"period":"2026-11"}`); res.State != "ok" || res.Report.Narrative.Headline != "두 번째에 성공" || h.srv.Count() != 2 {
		t.Fatalf("retry = %+v (%d)", res, h.srv.Count())
	}
	if n := h.count(`SELECT attempts FROM llm_calls`); n != 2 {
		t.Fatalf("attempts = %d", n)
	}

	// Twice malformed: failed, nothing stored, the earlier report (if any) kept.
	bad := newReportHarness(t, nil, llmtest.JSON(`not json`), llmtest.JSON(`{"headline":"","persona":"","summary":"","highlights":[],"keywords":[]}`))
	bad.seedNovember()
	if res := bad.generate(`{"period":"2026-11"}`); res.State != "failed" || res.ErrorKind != "invalid_output" || bad.srv.Count() != 2 {
		t.Fatalf("invalid = %+v (%d)", res, bad.srv.Count())
	}
	if bad.count(`SELECT COUNT(*) FROM reports`) != 0 {
		t.Fatal("stored a failed report")
	}
	// Classified errors are not retried.
	auth := newReportHarness(t, nil, llmtest.Status(401, "invalid_api_key"))
	auth.seedNovember()
	if res := auth.generate(`{"period":"2026-11"}`); res.State != "failed" || res.ErrorKind != "auth" || auth.srv.Count() != 1 {
		t.Fatalf("auth = %+v", res)
	}
}

func TestReportOneAtATime(t *testing.T) {
	h := newReportHarness(t, nil, llmtest.Slow(300*time.Millisecond, narrativeJSON("느린 응답")))
	h.seedNovember()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		h.handler.ServeHTTP(httptest.NewRecorder(), jsonRequest("POST", "/api/ai/reports/generate", `{"period":"2026-11"}`))
	}()
	deadline := time.Now().Add(2 * time.Second)
	for h.srv.Count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	h.do("POST", "/api/ai/reports/generate", `{"period":"2026"}`, 409)
	// The scheduler shares the lock: it skips instead of calling twice.
	h.reports.Now = func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }
	h.reports.Tick(t.Context())
	wg.Wait()
	if h.srv.Count() != 1 || h.count(`SELECT COUNT(*) FROM reports`) != 1 {
		t.Fatalf("requests = %d", h.srv.Count())
	}
}

func jsonRequest(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestReportRoutesNeedLogin(t *testing.T) {
	h := newReportHarness(t, nil, llmtest.JSON(narrativeJSON("x")))
	h.seedNovember()
	open := New(fstest.MapFS{}, h.conn, Options{Auth: testGuard(t), LLM: h.reports.LLM, Reports: h.reports})
	for _, r := range []*http.Request{
		httptest.NewRequest("GET", "/api/ai/reports", nil),
		httptest.NewRequest("GET", "/api/ai/reports/2026-11", nil),
		jsonRequest("POST", "/api/ai/reports/generate", `{"period":"2026-11"}`),
	} {
		resp := httptest.NewRecorder()
		open.ServeHTTP(resp, r)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s = %d", r.Method, r.URL.Path, resp.Code)
		}
	}
	if h.srv.Count() != 0 {
		t.Fatal("unauthenticated request reached the model")
	}
}

func TestReportRedaction(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) })
	old := log.Writer()
	log.SetOutput(w)
	t.Cleanup(func() { log.SetOutput(old) })

	h := newReportHarness(t, nil, llmtest.JSON(`not json `+reportReviewMarker), llmtest.JSON(`still not json`),
		llmtest.Status(500, "server_error"), llmtest.JSON(narrativeJSON("ok")))
	h.seedNovember()
	h.generate(`{"period":"2026-11"}`)
	h.reports.Now = func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }
	h.reports.Tick(t.Context()) // year 2026 -> provider error, logged by kind only
	h.generate(`{"period":"2026-11"}`)

	// The marker reached the model (reviews are allowed to be sent)…
	if !strings.Contains(fmt.Sprint(userMessage(t, h.srv.Requests()[0])), reportReviewMarker) {
		t.Fatal("review was not part of the input")
	}
	// …but never a log line or llm_calls.
	mu.Lock()
	logs := buf.String()
	mu.Unlock()
	calls := dumpLLMCalls(t, h.conn)
	for _, secret := range []string{reportReviewMarker, "사운드가 압도적", llmtest.Key, "provider-detail-should-not-leak"} {
		if strings.Contains(logs, secret) || strings.Contains(calls, secret) {
			t.Fatalf("leaked %q:\nlogs %s\ncalls %s", secret, logs, calls)
		}
	}
	if !strings.Contains(logs, "report 2026-11: failed (provider)") {
		t.Fatalf("logs = %q", logs)
	}
}

// The scheduler reads the month and year that just ended in the local zone.
// 2026-11-30T15:30Z is already December 1 in Seoul.
func TestReportSchedulerBoundaries(t *testing.T) {
	seoul, err := time.LoadLocation("Asia/Seoul")
	if err != nil {
		t.Fatal(err)
	}
	h := newReportHarness(t, nil, llmtest.JSON(narrativeJSON("자동")))
	h.reports.Loc = seoul
	h.seedNovember()
	h.work("w9", "movie", "12월 영화", 90, "")
	h.round("w9", 1, "2026-12-24", 8)
	var now time.Time
	h.reports.Now = func() time.Time { return now }
	tick := func(at string) {
		t.Helper()
		var err error
		if now, err = time.Parse(time.RFC3339, at); err != nil {
			t.Fatal(err)
		}
		h.reports.Tick(context.Background())
	}
	labels := func() string {
		rows, err := h.conn.Query(`SELECT period_label FROM reports ORDER BY period_label`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var l string
			_ = rows.Scan(&l)
			out = append(out, l)
		}
		return strings.Join(out, ",")
	}
	before := h.records()

	// Nov 30 23:59 in Seoul: due October (one round, 10-31) and 2025 (none).
	tick("2026-11-30T14:59:00Z")
	if labels() != "2026-10" || h.srv.Count() != 1 {
		t.Fatalf("Nov 30: %q, %d requests", labels(), h.srv.Count())
	}
	// Dec 1 00:30 in Seoul (still Nov 30 in UTC): November is made.
	tick("2026-11-30T15:30:00Z")
	if labels() != "2026-10,2026-11" || h.srv.Count() != 2 {
		t.Fatalf("Dec 1: %q, %d requests", labels(), h.srv.Count())
	}
	// Idempotent: later ticks the same month call nothing.
	tick("2026-12-01T03:00:00Z")
	tick("2026-12-20T03:00:00Z")
	if h.srv.Count() != 2 {
		t.Fatalf("repeat ticks sent %d requests", h.srv.Count())
	}
	// Jan 1 00:10 in Seoul: December, then the year 2026.
	tick("2026-12-31T15:10:00Z")
	if labels() != "2026,2026-10,2026-11,2026-12" || h.srv.Count() != 4 {
		t.Fatalf("Jan 1: %q, %d requests", labels(), h.srv.Count())
	}
	tick("2027-01-01T05:00:00Z")
	tick("2027-01-31T05:00:00Z")
	if h.srv.Count() != 4 {
		t.Fatalf("after Jan 1: %d requests", h.srv.Count())
	}
	var year library.Report
	_ = json.Unmarshal(h.do("GET", "/api/ai/reports/2026", "", 200), &year)
	if year.Unit != "year" || year.Stats.Rounds != 7 {
		t.Fatalf("year report = %+v", year.Stats.Stats)
	}
	if h.records() != before {
		t.Fatal("scheduler changed records")
	}
}

// A failed scheduled period waits before the next try instead of calling on every tick.
func TestReportSchedulerBacksOffAfterFailure(t *testing.T) {
	h := newReportHarness(t, nil, llmtest.Status(429, "insufficient_quota"), llmtest.JSON(narrativeJSON("다시")))
	h.seedNovember()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now := start
	h.reports.Now = func() time.Time { return now }
	h.reports.Tick(t.Context()) // November fails (quota); 2025 has no rounds
	if h.srv.Count() != 1 {
		t.Fatalf("first tick: %d", h.srv.Count())
	}
	now = start.Add(time.Hour)
	h.reports.Tick(t.Context())
	if h.srv.Count() != 1 {
		t.Fatalf("retried within the backoff: %d", h.srv.Count())
	}
	now = start.Add(library.ReportRetryAfter + time.Minute)
	h.reports.Tick(t.Context())
	if h.srv.Count() != 2 || h.count(`SELECT COUNT(*) FROM reports WHERE period_label = '2026-11'`) != 1 {
		t.Fatalf("after backoff: %d", h.srv.Count())
	}
}
