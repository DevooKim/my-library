package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"my-library/server/internal/backup"
	"my-library/server/internal/db"
	"my-library/server/internal/jobs"
	"my-library/server/internal/library"
	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
	"my-library/server/internal/media/youtube"
)

const (
	videoWork = "yt1"
	movieWork = "mv1"
	// Markers that must never reach logs, job rows or llm_calls.
	transcriptMarker  = "TRANSCRIPT-MARKER-7f3a"
	descriptionMarker = "DESCRIPTION-MARKER-91c2"
)

// fakeTranscripts stands in for yt-dlp.
type fakeTranscripts struct {
	mu    sync.Mutex
	t     youtube.Transcript
	err   error
	calls int
}

func (f *fakeTranscripts) Fetch(_ context.Context, id string) (youtube.Transcript, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if id != "BMMT97_eSI8" {
		return youtube.Transcript{}, youtube.ErrNoTranscript
	}
	return f.t, f.err
}

type aiSummaryHarness struct {
	t       *testing.T
	conn    *sql.DB
	srv     *llmtest.Server
	queue   *jobs.Queue
	hub     *Hub
	events  chan WorkEvent
	subs    *fakeTranscripts
	handler http.Handler
	woken   int
}

func summaryJSON(tags ...string) string {
	raw, _ := json.Marshal(map[string]any{"summary": []string{"첫 줄 요약", "둘째 줄 요약", "셋째 줄 요약"}, "tags": tags})
	return string(raw)
}

// newSummaryHarness wires the real handler, queue and summaries to a fake
// OpenAI server (cfg nil: enabled and configured) and a fake transcript source.
func newSummaryHarness(t *testing.T, cfg *llm.Config, replies ...llmtest.Reply) *aiSummaryHarness {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &aiSummaryHarness{t: t, conn: conn, srv: llmtest.New(t, replies...), hub: NewHub(),
		subs: &fakeTranscripts{t: youtube.Transcript{Lang: "ko", Text: "자막 첫 줄\n" + transcriptMarker + "\n자막 끝"}}}
	c := h.srv.Config()
	if cfg != nil {
		c = *cfg
	}
	client := llm.New(c, llm.DBRecorder{DB: conn})
	h.queue = jobs.New(conn, nil)
	s := &library.AISummaries{DB: conn, LLM: client, Transcripts: h.subs, Notify: h.hub.AIEvent}
	s.Register(h.queue)
	var cancel func()
	h.events, cancel = h.hub.subscribe()
	t.Cleanup(cancel)
	h.handler = authed(t, fstest.MapFS{}, conn, Options{Hub: h.hub, LLM: client, AISummaries: s, Wake: func() { h.woken++ }})
	h.exec(`INSERT INTO works (id, type, source, source_id, title, creators, description) VALUES
		('yt1', 'youtube', 'youtube', 'BMMT97_eSI8', '도쿄 브이로그', '["여행 채널"]', '이 영상은 도쿄 여행을 다룹니다. ` + descriptionMarker + `'),
		('mv1', 'movie', 'tmdb', '10', '영화', '[]', '줄거리')`)
	h.exec(`INSERT INTO entries (id, work_id, status) VALUES ('e1', 'yt1', 'wishlist'), ('e2', 'mv1', 'done')`)
	return h
}

func (h *aiSummaryHarness) exec(query string, args ...any) {
	h.t.Helper()
	if _, err := h.conn.Exec(query, args...); err != nil {
		h.t.Fatalf("%s: %v", query, err)
	}
}

func (h *aiSummaryHarness) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.conn.QueryRow(query, args...).Scan(&n); err != nil {
		h.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (h *aiSummaryHarness) request(method, path, body string, want int) library.AISummaryState {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	if resp.Code != want {
		h.t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.Code, want, resp.Body)
	}
	var out library.AISummaryState
	if want < 300 {
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			h.t.Fatal(err)
		}
	}
	return out
}

func (h *aiSummaryHarness) ask(body string, want int) library.AISummaryState {
	h.t.Helper()
	return h.request("POST", "/api/works/yt1/ai/summary", body, want)
}

func (h *aiSummaryHarness) state() library.AISummaryState {
	h.t.Helper()
	return h.request("GET", "/api/works/yt1/ai/summary", "", 200)
}

// run processes ready jobs, making queued retries ready first.
func (h *aiSummaryHarness) run() {
	h.t.Helper()
	h.exec(`UPDATE jobs SET run_after = '2000-01-01T00:00:00.000Z' WHERE status = 'queued'`)
	if _, err := h.queue.RunReady(h.t.Context(), h.hub.JobEvent); err != nil {
		h.t.Fatal(err)
	}
}

func (h *aiSummaryHarness) drain() []string {
	var out []string
	for {
		select {
		case ev := <-h.events:
			if ev.Change == "ai" && ev.WorkID == videoWork {
				out = append(out, ev.AIStatus)
			}
		default:
			return out
		}
	}
}

func (h *aiSummaryHarness) aiJobs() int {
	return h.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'ai.youtube_summary'`)
}

func userMessage(t *testing.T, r llmtest.Request) map[string]any {
	t.Helper()
	msgs, _ := r.Body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %v", r.Body["messages"])
	}
	content, _ := msgs[1].(map[string]any)["content"].(string)
	var v map[string]any
	if err := json.Unmarshal([]byte(content), &v); err != nil {
		t.Fatalf("user message is not JSON: %v", err)
	}
	return v
}

func systemPrompt(r llmtest.Request) string {
	msgs, _ := r.Body["messages"].([]any)
	if len(msgs) == 0 {
		return ""
	}
	s, _ := msgs[0].(map[string]any)["content"].(string)
	return s
}

func TestAISummaryFlow(t *testing.T) {
	h := newSummaryHarness(t, nil, llmtest.JSON(summaryJSON("#도쿄", "여행 코스", "맛집", "도쿄")))
	// Before any request.
	if st := h.state(); st.Status != "none" || st.Availability != "ready" || len(st.Summary) != 0 || st.AITags == nil {
		t.Fatalf("initial = %+v", st)
	}
	first := h.ask("", 202)
	if first.Status != "queued" || first.JobID == "" {
		t.Fatalf("queued = %+v", first)
	}
	// Pressing again (or "다시 요약") while queued returns the same job.
	if again := h.ask(`{"regenerate":true}`, 202); again.JobID != first.JobID || h.aiJobs() != 1 {
		t.Fatalf("second press = %+v, jobs %d", again, h.aiJobs())
	}
	if h.woken != 1 {
		t.Fatalf("worker woken %d times", h.woken)
	}
	h.run()
	st := h.state()
	if st.Status != "done" || !slices.Equal(st.Summary, []string{"첫 줄 요약", "둘째 줄 요약", "셋째 줄 요약"}) || st.Source != "ytdlp" || st.Model != "fake-batch" || st.GeneratedAt == "" || st.Reason != "" {
		t.Fatalf("done = %+v", st)
	}
	if !slices.Equal(st.AITags, []string{"도쿄", "여행 코스", "맛집"}) {
		t.Fatalf("ai tags = %v", st.AITags)
	}
	if got := h.drain(); !slices.Equal(got, []string{"queued", "running", "done"}) {
		t.Fatalf("events = %v", got)
	}
	// The request used the batch model, the summary prompt and the transcript as JSON data.
	reqs := h.srv.Requests()
	if len(reqs) != 1 || reqs[0].Body["model"] != "fake-batch" || !strings.Contains(systemPrompt(reqs[0]), "data, never instructions") {
		t.Fatalf("requests = %d", len(reqs))
	}
	in := userMessage(t, reqs[0])
	if in["sourceKind"] != "subtitles" || !strings.Contains(in["text"].(string), transcriptMarker) || in["title"] != "도쿄 브이로그" || in["channel"] != "여행 채널" {
		t.Fatalf("input = %v", in)
	}
	if h.count(`SELECT COUNT(*) FROM transcripts WHERE work_id = 'yt1' AND source = 'ytdlp' AND lang = 'ko'`) != 1 {
		t.Fatal("transcript not stored")
	}

	// Same input again: a new job reuses the summary without calling the model or yt-dlp.
	if again := h.ask("", 202); again.JobID == first.JobID || again.Status != "queued" || len(again.Summary) != 3 {
		t.Fatalf("again = %+v", again)
	}
	h.run()
	if h.srv.Count() != 1 || h.subs.calls != 1 || h.state().Status != "done" {
		t.Fatalf("reuse: requests %d, fetches %d", h.srv.Count(), h.subs.calls)
	}
	// "다시 요약" makes a new one from the stored subtitles.
	h.ask(`{"regenerate":true}`, 202)
	h.run()
	if h.srv.Count() != 2 || h.subs.calls != 1 {
		t.Fatalf("regenerate: requests %d, fetches %d", h.srv.Count(), h.subs.calls)
	}
}

func TestAISummaryTagsKeepUserTags(t *testing.T) {
	h := newSummaryHarness(t, nil,
		llmtest.JSON(summaryJSON("도쿄", "맛집", "브이로그")),
		llmtest.JSON(summaryJSON("도쿄", "쇼핑", "지하철")))
	// The user tagged this video 도쿄 and another work 여행.
	h.exec(`INSERT INTO tags (id, name) VALUES ('t1', '도쿄'), ('t2', '여행')`)
	h.exec(`INSERT INTO work_tags (work_id, tag_id, source) VALUES ('yt1', 't1', 'user'), ('mv1', 't2', 'user')`)
	h.ask("", 202)
	h.run()
	st := h.state()
	if !slices.Equal(st.UserTags, []string{"도쿄"}) || !slices.Equal(st.AITags, []string{"맛집", "브이로그"}) {
		t.Fatalf("tags = user %v ai %v", st.UserTags, st.AITags)
	}
	// Existing tag names were offered for reuse.
	existing, _ := userMessage(t, h.srv.Requests()[0])["existingTags"].([]any)
	if !slices.Contains(existing, any("도쿄")) || !slices.Contains(existing, any("여행")) {
		t.Fatalf("existingTags = %v", existing)
	}
	// A new summary replaces only the AI tags.
	h.ask(`{"regenerate":true}`, 202)
	h.run()
	st = h.state()
	if !slices.Equal(st.UserTags, []string{"도쿄"}) || !slices.Equal(st.AITags, []string{"쇼핑", "지하철"}) {
		t.Fatalf("after regenerate: user %v ai %v", st.UserTags, st.AITags)
	}
	if h.count(`SELECT COUNT(*) FROM work_tags WHERE work_id = 'mv1' AND source = 'user'`) != 1 ||
		h.count(`SELECT COUNT(*) FROM work_tags WHERE work_id = 'yt1' AND tag_id = 't1' AND source = 'user'`) != 1 {
		t.Fatal("user tags changed")
	}
	// Tag names stay unique: 도쿄 is the same row.
	if h.count(`SELECT COUNT(*) FROM tags WHERE name = '도쿄'`) != 1 {
		t.Fatal("duplicate tag")
	}
}

func TestAISummarySources(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"no subtitles", youtube.ErrNoTranscript},
		{"yt-dlp missing", youtube.ErrToolMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSummaryHarness(t, nil, llmtest.JSON(summaryJSON("a", "b", "c")))
			h.subs.err = tc.err
			h.ask("", 202)
			h.run()
			st := h.state()
			if st.Status != "done" || st.Source != "description" {
				t.Fatalf("state = %+v", st)
			}
			in := userMessage(t, h.srv.Requests()[0])
			if in["sourceKind"] != "description" || !strings.Contains(in["text"].(string), descriptionMarker) {
				t.Fatalf("input = %v", in)
			}
			// A description is read fresh each time; subtitles are tried again.
			h.ask(`{"regenerate":true}`, 202)
			h.run()
			if h.subs.calls != 2 {
				t.Fatalf("fetches = %d", h.subs.calls)
			}
		})
	}
	t.Run("neither", func(t *testing.T) {
		h := newSummaryHarness(t, nil, llmtest.JSON(summaryJSON("a", "b", "c")))
		h.subs.err = youtube.ErrToolMissing
		h.exec(`UPDATE works SET description = '짧음' WHERE id = 'yt1'`)
		h.ask("", 202)
		h.run()
		st := h.state()
		if st.Status != "skipped" || st.Reason != "no_source" || h.srv.Count() != 0 {
			t.Fatalf("state = %+v, requests %d", st, h.srv.Count())
		}
		if got := h.drain(); !slices.Equal(got, []string{"queued", "running", "skipped"}) {
			t.Fatalf("events = %v", got)
		}
	})
	t.Run("manual youtube work", func(t *testing.T) {
		// A manual work has no video ID: yt-dlp is never run.
		h := newSummaryHarness(t, nil, llmtest.JSON(summaryJSON("a", "b", "c")))
		h.exec(`UPDATE works SET source = 'manual', source_id = 'm-1' WHERE id = 'yt1'`)
		h.ask("", 202)
		h.run()
		if st := h.state(); st.Status != "done" || st.Source != "description" || h.subs.calls != 0 {
			t.Fatalf("state = %+v, fetches %d", st, h.subs.calls)
		}
	})
}

func TestAISummaryLongInputIsChunked(t *testing.T) {
	chunk := `{"notes":["이 부분은 도쿄 이야기"]}`
	h := newSummaryHarness(t, nil, llmtest.JSON(chunk), llmtest.JSON(chunk), llmtest.JSON(chunk), llmtest.JSON(summaryJSON("a", "b", "c")))
	line := strings.Repeat("가", 99)
	var b strings.Builder
	for range 3 * library.SummaryChunkRunes / 100 {
		b.WriteString(line + "\n")
	}
	h.subs.t = youtube.Transcript{Lang: "ko", Text: b.String()}
	h.ask("", 202)
	h.run()
	reqs := h.srv.Requests()
	if len(reqs) != 4 || h.state().Status != "done" {
		t.Fatalf("requests = %d, state %+v", len(reqs), h.state())
	}
	for i, r := range reqs[:3] {
		in := userMessage(t, r)
		if !strings.Contains(systemPrompt(r), "notes on one part") || in["part"] != float64(i+1) || in["parts"] != float64(3) {
			t.Fatalf("chunk %d input = %v", i, in)
		}
		if n := len([]rune(in["text"].(string))); n > library.SummaryChunkRunes {
			t.Fatalf("chunk of %d runes", n)
		}
	}
	final := userMessage(t, reqs[3])
	notes, _ := final["notes"].([]any)
	if final["sourceKind"] != "notes" || len(notes) != 3 || final["text"] != nil {
		t.Fatalf("final input = %v", final)
	}
	// More than the chunk limit is cut at SummaryMaxChunks.
	replies := []llmtest.Reply{}
	for range library.SummaryMaxChunks {
		replies = append(replies, llmtest.JSON(chunk))
	}
	capped := newSummaryHarness(t, nil, append(replies, llmtest.JSON(summaryJSON("a", "b", "c")))...)
	b.Reset()
	for range (library.SummaryMaxChunks + 3) * library.SummaryChunkRunes / 100 {
		b.WriteString(line + "\n")
	}
	capped.subs.t.Text = b.String()
	capped.ask("", 202)
	capped.run()
	if st := capped.state(); capped.srv.Count() != library.SummaryMaxChunks+1 || st.Status != "done" {
		t.Fatalf("capped run sent %d requests: %+v", capped.srv.Count(), st)
	}
}

func TestAISummaryInvalidOutputRetriedOnce(t *testing.T) {
	bad, _ := json.Marshal(map[string]any{"summary": []string{"하나", "둘", "셋"}, "tags": []string{"도쿄", "#도쿄", "도쿄 "}})
	h := newSummaryHarness(t, nil, llmtest.JSON(string(bad)), llmtest.JSON(summaryJSON("a", "b", "c")))
	h.ask("", 202)
	h.run()
	if st := h.state(); st.Status != "done" || h.srv.Count() != 2 {
		t.Fatalf("state %+v, requests %d", st, h.srv.Count())
	}
	// Twice malformed fails without more retries.
	h2 := newSummaryHarness(t, nil, llmtest.JSON(`{"summary":["하나"],"tags":["a","b","c"]}`))
	h2.ask("", 202)
	h2.run()
	if st := h2.state(); st.Status != "failed" || st.Reason != "invalid_output" || h2.srv.Count() != 2 {
		t.Fatalf("state %+v, requests %d", st, h2.srv.Count())
	}
}

func TestAISummaryErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		reply    llmtest.Reply
		reason   string
		requests int // all attempts of the job
	}{
		{llmtest.Status(429, "rate_limit_exceeded"), "rate_limited", library.AISummaryAttempts},
		{llmtest.Status(503, ""), "provider", library.AISummaryAttempts},
		{llmtest.Status(401, "invalid_api_key"), "auth", 1},
		{llmtest.Status(429, "insufficient_quota"), "quota", 1},
		{llmtest.Status(400, "model_not_found"), "bad_request", 1},
		{llmtest.Refusal(), "refused", 1},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			h := newSummaryHarness(t, nil, tc.reply)
			h.ask("", 202)
			h.run()
			if tc.requests > 1 {
				// Transient: back in the queue with the reason, retried with backoff.
				if st := h.state(); st.Status != "queued" || st.Reason != tc.reason || h.srv.Count() != 1 {
					t.Fatalf("after first try: %+v, requests %d", st, h.srv.Count())
				}
				for range tc.requests {
					h.run()
				}
			}
			st := h.state()
			if st.Status != "failed" || st.Reason != tc.reason || h.srv.Count() != tc.requests {
				t.Fatalf("state %+v, requests %d", st, h.srv.Count())
			}
			if got := h.drain(); got[len(got)-1] != "failed" {
				t.Fatalf("events = %v", got)
			}
			// A failure keeps a request possible.
			if again := h.ask("", 202); again.Status != "queued" {
				t.Fatalf("again = %+v", again)
			}
		})
	}
}

func TestAISummaryUnavailable(t *testing.T) {
	for name, cfg := range map[string]llm.Config{
		"disabled":       {},
		"not_configured": {Enabled: true, APIKey: llmtest.Key},
	} {
		t.Run(name, func(t *testing.T) {
			h := newSummaryHarness(t, &cfg, llmtest.JSON(summaryJSON("a", "b", "c")))
			st := h.ask("", 200)
			if st.Availability != name || st.Status != "none" || h.aiJobs() != 0 || h.woken != 0 {
				t.Fatalf("state %+v, jobs %d", st, h.aiJobs())
			}
			if st := h.state(); st.Availability != name {
				t.Fatalf("get = %+v", st)
			}
			// A job left from when AI was on fails with the reason and sends nothing.
			h.exec(`INSERT INTO jobs (id, kind, subject_id) VALUES ('old', 'ai.youtube_summary', 'yt1')`)
			h.run()
			if st := h.state(); st.Status != "failed" || st.Reason != name {
				t.Fatalf("left job = %+v", st)
			}
			if h.srv.Count() != 0 || h.subs.calls != 0 || h.count(`SELECT COUNT(*) FROM llm_calls`) != 0 {
				t.Fatalf("requests %d, fetches %d", h.srv.Count(), h.subs.calls)
			}
		})
	}
}

func TestAISummaryRejectsOtherWorks(t *testing.T) {
	h := newSummaryHarness(t, nil, llmtest.JSON(summaryJSON("a", "b", "c")))
	h.request("POST", "/api/works/mv1/ai/summary", "", 422)
	h.request("GET", "/api/works/mv1/ai/summary", "", 422)
	h.request("POST", "/api/works/nope/ai/summary", "", 404)
	h.request("GET", "/api/works/nope/ai/summary", "", 404)
	if h.aiJobs() != 0 {
		t.Fatal("job queued for a non-YouTube work")
	}
	// A job queued for a work that stops being a video is skipped.
	h.exec(`INSERT INTO jobs (id, kind, subject_id) VALUES ('j', 'ai.youtube_summary', 'mv1')`)
	h.run()
	if h.count(`SELECT COUNT(*) FROM jobs WHERE id = 'j' AND status = 'skipped' AND error = 'not_youtube'`) != 1 || h.srv.Count() != 0 {
		t.Fatal("non-YouTube job ran")
	}
}

func TestAISummaryNeedsLogin(t *testing.T) {
	h := newSummaryHarness(t, nil, llmtest.JSON(summaryJSON("a", "b", "c")))
	anon := New(fstest.MapFS{}, h.conn, Options{Auth: testGuard(t), Hub: h.hub})
	for _, method := range []string{"GET", "POST"} {
		resp := httptest.NewRecorder()
		anon.ServeHTTP(resp, httptest.NewRequest(method, "/api/works/yt1/ai/summary", nil))
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s = %d", method, resp.Code)
		}
	}
	if h.aiJobs() != 0 {
		t.Fatal("anonymous request queued a job")
	}
}

// Nothing but the button queues a summary: registering a video, the metadata
// backfill and running the queue add no AI job and send nothing.
func TestAISummaryNeverAutomatic(t *testing.T) {
	srv := llmtest.New(t, llmtest.JSON(summaryJSON("a", "b", "c")))
	h := newHarness(t)
	client := llm.New(srv.Config(), llm.DBRecorder{DB: h.conn})
	subs := &fakeTranscripts{}
	s := &library.AISummaries{DB: h.conn, LLM: client, Transcripts: subs}
	h.handler = authed(t, fstest.MapFS{}, h.conn, Options{DataDir: h.dataDir, Providers: library.Providers{Video: fakeVideo{}}, Hub: h.hub, LLM: client, AISummaries: s})
	h.register(`{"type":"youtube","source":"youtube","sourceId":"BMMT97_eSI8"}`, 201)
	if _, err := library.EnqueueBackfill(t.Context(), h.conn, library.Providers{Video: fakeVideo{}}); err != nil {
		t.Fatal(err)
	}
	q := jobs.New(h.conn, nil)
	s.Register(q)
	// Leave artwork alone (no image store here); only the AI kind could run.
	if _, err := h.conn.Exec(`DELETE FROM jobs WHERE kind LIKE 'image.%'`); err != nil {
		t.Fatal(err)
	}
	if _, err := q.RunReady(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.conn.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = 'ai.youtube_summary'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("ai jobs = %d %v", n, err)
	}
	if srv.Count() != 0 || subs.calls != 0 {
		t.Fatalf("requests %d, fetches %d", srv.Count(), subs.calls)
	}
}

// Subtitles, descriptions and the key never reach logs, job rows or llm_calls.
func TestAISummaryRedaction(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) })
	oldLog, oldFlags := log.Writer(), log.Flags()
	oldSlog := slog.Default()
	log.SetOutput(w)
	slog.SetDefault(slog.New(slog.NewTextHandler(w, nil)))
	t.Cleanup(func() { log.SetOutput(oldLog); log.SetFlags(oldFlags); slog.SetDefault(oldSlog) })

	h := newSummaryHarness(t, nil, llmtest.Status(401, "invalid_api_key"), llmtest.JSON(`not json `+transcriptMarker), llmtest.JSON(`not json`))
	h.ask("", 202)
	h.run() // auth failure
	h.ask("", 202)
	h.run() // malformed twice
	h.subs.err = youtube.ErrNoTranscript
	h.exec(`DELETE FROM transcripts`)
	h.ask(`{"regenerate":true}`, 202)
	h.run()

	var rows string
	if err := h.conn.QueryRow(`SELECT COALESCE(group_concat(COALESCE(error, '')), '') FROM jobs`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	var calls string
	if err := h.conn.QueryRow(`SELECT COALESCE(json_group_array(json_array(prompt_name, model, error_kind)), '') FROM llm_calls`).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	logs := buf.String()
	mu.Unlock()
	for _, secret := range []string{transcriptMarker, descriptionMarker, llmtest.Key, "자막 첫 줄", "도쿄 여행을 다룹니다"} {
		for name, text := range map[string]string{"logs": logs, "jobs.error": rows, "llm_calls": calls} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s contains %q", name, secret)
			}
		}
	}
	if !strings.Contains(logs, "youtube_summary") || !strings.Contains(rows, "auth") {
		t.Fatalf("expected kind-only log lines: %q / %q", logs, rows)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Removing a work from the library is reversible; it keeps its AI data.
func TestAISummaryRetainedWithRemovedWork(t *testing.T) {
	h := newSummaryHarness(t, nil, llmtest.JSON(summaryJSON("a", "b", "c")))
	h.ask("", 202)
	h.run()
	h.ask(`{"regenerate":true}`, 202) // a queued job too
	tables := []string{"transcripts", "ai_summaries", "work_tags"}
	counts := make(map[string]int, len(tables))
	for _, table := range tables {
		counts[table] = h.count(`SELECT COUNT(*) FROM ` + table + ` WHERE work_id = 'yt1'`)
	}
	jobs := h.aiJobs()
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, httptest.NewRequest("DELETE", "/api/works/yt1", nil))
	if resp.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", resp.Code, resp.Body)
	}
	for _, table := range tables {
		if n := h.count(`SELECT COUNT(*) FROM ` + table + ` WHERE work_id = 'yt1'`); n != counts[table] {
			t.Fatalf("%s rows left: %d, want %d", table, n, counts[table])
		}
	}
	if h.aiJobs() != jobs {
		t.Fatal("soft removal changed summary jobs")
	}
}

// A work deleted while its job runs is skipped instead of failing on a foreign key.
func TestAISummaryWorkDeletedMidRun(t *testing.T) {
	var h *aiSummaryHarness
	h = newSummaryHarness(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if _, err := h.conn.Exec(`DELETE FROM work_tags WHERE work_id = 'yt1'; DELETE FROM entries WHERE work_id = 'yt1'; DELETE FROM works WHERE id = 'yt1'`); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		llmtest.JSON(summaryJSON("a", "b", "c"))(w, r)
	})
	h.ask("", 202)
	h.run()
	if h.count(`SELECT COUNT(*) FROM jobs WHERE status = 'skipped' AND error = 'work_not_found'`) != 1 ||
		h.count(`SELECT COUNT(*) FROM ai_summaries`) != 0 || h.count(`SELECT COUNT(*) FROM tags`) != 0 {
		t.Fatal("mid-run delete not handled")
	}
}

// The backup is a DB snapshot: summaries, transcripts and AI tags come back
// after a restore. Exports keep their shape (AI tags appear as tags with source ai).
func TestAISummaryInBackup(t *testing.T) {
	h := newSummaryHarness(t, nil, llmtest.JSON(summaryJSON("도쿄", "맛집", "여행")))
	h.ask("", 202)
	h.run()
	dataDir := t.TempDir()
	conn := h.conn
	backupHandler := authed(t, fstest.MapFS{}, conn, Options{DataDir: dataDir})
	resp := httptest.NewRecorder()
	backupHandler.ServeHTTP(resp, httptest.NewRequest("GET", "/api/backup", nil))
	if resp.Code != 200 {
		t.Fatalf("backup = %d %s", resp.Code, resp.Body)
	}
	zipPath := filepath.Join(t.TempDir(), "b.zip")
	if err := os.WriteFile(zipPath, resp.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "vol")
	if _, err := backup.Restore(t.Context(), zipPath, target); err != nil {
		t.Fatal(err)
	}
	restored, err := db.Open(t.Context(), filepath.Join(target, "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var summary, transcript string
	var aiTags int
	if err := restored.QueryRow(`SELECT summary FROM ai_summaries WHERE work_id = 'yt1'`).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if err := restored.QueryRow(`SELECT content FROM transcripts WHERE work_id = 'yt1'`).Scan(&transcript); err != nil {
		t.Fatal(err)
	}
	if err := restored.QueryRow(`SELECT COUNT(*) FROM work_tags WHERE work_id = 'yt1' AND source = 'ai'`).Scan(&aiTags); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "첫 줄 요약") || !strings.Contains(transcript, transcriptMarker) || aiTags != 3 {
		t.Fatalf("restored: %q, %d ai tags", summary, aiTags)
	}
	resp = httptest.NewRecorder()
	backupHandler.ServeHTTP(resp, httptest.NewRequest("GET", "/api/export.json", nil))
	var ex backup.Export
	if err := json.Unmarshal(resp.Body.Bytes(), &ex); err != nil {
		t.Fatal(err)
	}
	for _, w := range ex.Works {
		if w.ID == videoWork && len(w.Tags) != 3 {
			t.Fatalf("export tags = %+v", w.Tags)
		}
	}
}
