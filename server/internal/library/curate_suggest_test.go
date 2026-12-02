package library

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
)

const exampleReply = `{"suggestions":["퇴근 뒤 볼 짧은 영화","잔잔한 SF 영화","새로운 주말 드라마"]}`
const nextExampleReply = `{"suggestions":["부담 없는 영화","울고 싶은 날 볼 영화","숨은 명작 드라마"]}`

func waitForSuggestions(t *testing.T, s *DailySuggestions) {
	t.Helper()
	s.mu.Lock()
	done := s.running
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("suggestion refresh did not finish")
		}
	}
}

func assertSuggestions(t *testing.T, s *DailySuggestions, source, first string) {
	t.Helper()
	got, err := s.Get(t.Context())
	if err != nil || got.Source != source || len(got.Suggestions) != 3 || got.Suggestions[0] != first {
		t.Fatalf("suggestions = %+v, %v", got, err)
	}
}

func TestDailySuggestionsRolloverAndConcurrency(t *testing.T) {
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	fake := llmtest.New(t, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			llmtest.JSON(exampleReply)(w, r)
		case <-r.Context().Done():
		}
	}, llmtest.JSON(nextExampleReply))
	client := llm.New(fake.Config(), nil)
	day := time.Date(2026, 12, 4, 14, 59, 0, 0, time.UTC) // one minute before Saturday at UTC+9
	loc := time.FixedZone("test local", 9*60*60)
	newService := func() *DailySuggestions {
		return NewDailySuggestions(&Curator{DB: conn, LLM: client}, func() time.Time { return day }, loc)
	}
	s := newService()
	defer s.Close()
	ctx, cancel := context.WithCancel(t.Context())
	out, err := s.Get(ctx)
	cancel()
	if err != nil || out.Source != "default" || !slices.Equal(out.Suggestions, []string{"가볍게 90분 이내", "여운 남는 영화", "인터스텔라 같은 영화 찾아줘"}) {
		t.Fatalf("first read = %+v, %v", out, err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("background request not started")
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			out, err := s.Get(t.Context())
			if err != nil || out.Source != "default" {
				t.Errorf("concurrent read = %+v, %v", out, err)
			}
		})
	}
	group.Wait()
	close(release)
	waitForSuggestions(t, s)
	assertSuggestions(t, s, "ai", "퇴근 뒤 볼 짧은 영화")
	s.Close()
	restarted := newService()
	defer restarted.Close()
	assertSuggestions(t, restarted, "ai", "퇴근 뒤 볼 짧은 영화")
	waitForSuggestions(t, restarted)
	if fake.Count() != 1 {
		t.Fatalf("same day calls = %d", fake.Count())
	}
	day = day.Add(time.Minute)
	assertSuggestions(t, restarted, "ai", "퇴근 뒤 볼 짧은 영화")
	waitForSuggestions(t, restarted)
	assertSuggestions(t, restarted, "ai", "부담 없는 영화")
	if fake.Count() != 2 {
		t.Fatalf("two dates calls = %d", fake.Count())
	}
	row, err := db.New(conn).GetAISuggestions(t.Context())
	if err != nil || row.LocalDate != "2026-12-05" {
		t.Fatalf("stored local date = %q, %v", row.LocalDate, err)
	}
}

func TestDailySuggestionsFailureKeepsSetAndBacksOff(t *testing.T) {
	for _, failure := range []struct {
		name string
		bad  []llmtest.Reply
	}{
		{"provider", []llmtest.Reply{llmtest.Status(500, "provider")}},
		{"output", []llmtest.Reply{
			llmtest.JSON(`{"suggestions":["기분 좋은 SF 영화","기분 좋은 sf영화","한숨 돌릴 드라마"]}`),
			llmtest.JSON(`{"suggestions":["기분 좋은 영화🙂","볼 만한 드라마","한숨 돌릴 코미디"]}`),
		}},
	} {
		t.Run(failure.name, func(t *testing.T) {
			conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			fake := llmtest.New(t, append([]llmtest.Reply{llmtest.JSON(exampleReply)}, append(failure.bad, llmtest.JSON(nextExampleReply))...)...)
			day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			s := NewDailySuggestions(&Curator{DB: conn, LLM: llm.New(fake.Config(), nil)}, func() time.Time { return day }, time.UTC)
			defer s.Close()
			assertSuggestions(t, s, "default", "가볍게 90분 이내")
			waitForSuggestions(t, s)
			day = day.AddDate(0, 0, 1)
			assertSuggestions(t, s, "ai", "퇴근 뒤 볼 짧은 영화")
			waitForSuggestions(t, s)
			day = day.Add(59 * time.Minute)
			assertSuggestions(t, s, "ai", "퇴근 뒤 볼 짧은 영화")
			waitForSuggestions(t, s)
			if got, want := fake.Count(), 1+len(failure.bad); got != want {
				t.Fatalf("calls within an hour = %d, want %d", got, want)
			}
			day = day.Add(time.Minute)
			assertSuggestions(t, s, "ai", "퇴근 뒤 볼 짧은 영화")
			waitForSuggestions(t, s)
			assertSuggestions(t, s, "ai", "부담 없는 영화")
			if got, want := fake.Count(), 2+len(failure.bad); got != want {
				t.Fatalf("calls after retry = %d, want %d", got, want)
			}
		})
	}
}

func TestDailySuggestionsInputAndTasteCache(t *testing.T) {
	ctx := t.Context()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(query string, args ...any) {
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 24 {
		id := fmt.Sprintf("work-%02d", i)
		exec(`INSERT INTO works (id, type, source, source_id, title, runtime_min, extra, description)
			VALUES (?, 'movie', 'manual', ?, ?, 90, '{"genres":["코미디"]}', 'PRIVATE-DESCRIPTION')`, id, id, id)
		exec(`INSERT INTO entries (id, work_id, status, rating, review) VALUES (?, ?, 'wishlist', 7, 'PRIVATE-REVIEW')`, id, id)
		exec(`INSERT INTO ai_messages (created_at, mode, prompt, state, result_json)
			VALUES ('2026-12-01', 'discover', ?, 'ok', '{}')`, id+" 질문")
	}
	fake := llmtest.New(t, llmtest.JSON(`{"summary":"여운 있는 코미디","keywords":[]}`), llmtest.JSON(exampleReply))
	c := &Curator{DB: conn, LLM: llm.New(fake.Config(), llm.DBRecorder{DB: conn})}
	if _, err := c.tasteSummary(ctx, db.New(conn)); err != nil {
		t.Fatal(err)
	}
	s := NewDailySuggestions(c, func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }, time.UTC)
	defer s.Close()
	assertSuggestions(t, s, "default", "가볍게 90분 이내")
	waitForSuggestions(t, s)
	assertSuggestions(t, s, "ai", "퇴근 뒤 볼 짧은 영화")
	requests := fake.Requests()
	if len(requests) != 2 {
		t.Fatalf("wanted one taste call and one suggestion call, got %d", len(requests))
	}
	msg := requests[1].Body["messages"].([]any)[1].(map[string]any)["content"].(string)
	var input struct {
		Wishlist        []map[string]any `json:"wishlist"`
		RecentQuestions []string         `json:"recentQuestions"`
		Taste           string           `json:"taste"`
		Month           int              `json:"month"`
		Weekday         string           `json:"weekday"`
		Weekend         bool             `json:"weekend"`
		Liked           []any            `json:"liked"`
		Previous        []string         `json:"previous"`
	}
	if err := json.Unmarshal([]byte(msg), &input); err != nil {
		t.Fatal(err)
	}
	if len(input.Wishlist) != 20 || len(input.RecentQuestions) != 10 || input.RecentQuestions[0] != "work-23 질문" ||
		input.Taste != "여운 있는 코미디" || input.Month != 12 || input.Weekday != "Saturday" || !input.Weekend ||
		input.Liked == nil || len(input.Liked) != 0 || input.Previous == nil || len(input.Previous) != 0 || !strings.Contains(msg, `"previous":[]`) || strings.Contains(msg, "PRIVATE-") {
		t.Fatalf("unexpected suggestion input: %s", msg)
	}
	for _, item := range input.Wishlist {
		if len(item) != 4 || item["title"] == nil || item["type"] != "movie" || item["minutes"] != float64(90) || item["genres"] == nil {
			t.Fatalf("unexpected wishlist fields: %v", item)
		}
	}
}

func suggestionInput(t *testing.T, req llmtest.Request) (input struct {
	Liked    []map[string]any `json:"liked"`
	Previous []string         `json:"previous"`
}, raw string) {
	t.Helper()
	raw = req.Body["messages"].([]any)[1].(map[string]any)["content"].(string)
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		t.Fatal(err)
	}
	return input, raw
}

func TestDailySuggestionsLikedAndPrevious(t *testing.T) {
	ctx := t.Context()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(query string, args ...any) {
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id, typ string, rating int, removed bool, updated string) {
		var removedAt any
		if removed {
			removedAt = "2026-12-01T00:00:00Z"
		}
		exec(`INSERT INTO works (id, type, source, source_id, title, extra, description, removed_at)
			VALUES (?, ?, 'manual', ?, ?, '{}', 'PRIVATE-DESCRIPTION', ?)`, id, typ, id, "제목 "+id, removedAt)
		exec(`INSERT INTO entries (id, work_id, status, rating, review, updated_at)
			VALUES (?, ?, 'done', ?, 'PRIVATE-REVIEW', ?)`, id, id, rating, updated)
	}
	for i := range 12 { // 4.0 stars or more; the later the number, the newer the record
		add(fmt.Sprintf("hi-%02d", i), []string{"movie", "book"}[i%2], 8+i%3, false, fmt.Sprintf("2026-11-%02dT00:00:00.000Z", i+1))
	}
	add("mid", "movie", 7, false, "2026-12-01T00:00:00.000Z")  // 3.5 stars is not liked
	add("gone", "movie", 10, true, "2026-12-02T00:00:00.000Z") // removed from the library
	exec(`INSERT INTO ai_suggestions (id, local_date, created_at, suggestions_json) VALUES (1, '2026-12-04', '2026-12-04T00:00:00Z', ?)`,
		`["어제 보던 짧은 영화","어제의 잔잔한 영화","제목 hi-00 같은 영화"]`)
	fake := llmtest.New(t, llmtest.JSON(`{"summary":"여운 있는 영화","keywords":[]}`),
		llmtest.JSON(`{"suggestions":["어제 보던 짧은 영화","어제의 잔잔한 영화","제목 hi-00 같은 영화"]}`),
		llmtest.JSON(`{"suggestions":["오늘 볼 짧은 영화","오늘의 잔잔한 영화","제목 hi-11 같은 영화"]}`))
	s := NewDailySuggestions(&Curator{DB: conn, LLM: llm.New(fake.Config(), nil)}, func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }, time.UTC)
	defer s.Close()
	assertSuggestions(t, s, "ai", "어제 보던 짧은 영화")
	waitForSuggestions(t, s)
	assertSuggestions(t, s, "ai", "오늘 볼 짧은 영화")
	requests := fake.Requests()
	if len(requests) != 3 {
		t.Fatalf("calls = %d, want taste, a rejected repeat and one retry", len(requests))
	}
	for _, req := range requests[1:] { // the retry carries the same input
		input, raw := suggestionInput(t, req)
		if len(input.Liked) != 10 || input.Liked[0]["title"] != "제목 hi-11" || input.Liked[9]["title"] != "제목 hi-02" || input.Liked[0]["type"] != "book" ||
			len(input.Liked[0]) != 2 || !slices.Equal(input.Previous, []string{"어제 보던 짧은 영화", "어제의 잔잔한 영화", "제목 hi-00 같은 영화"}) {
			t.Fatalf("unexpected liked or previous: %s", raw)
		}
		for _, banned := range []string{"PRIVATE-", "제목 mid", "제목 gone", "제목 hi-01\""} {
			if strings.Contains(raw, banned) {
				t.Fatalf("input leaked %q: %s", banned, raw)
			}
		}
	}
}

func TestDailySuggestionsRepeatedSentenceKeepsStoredSet(t *testing.T) {
	ctx := t.Context()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `INSERT INTO ai_suggestions (id, local_date, created_at, suggestions_json) VALUES (1, '2026-12-04', '2026-12-04T00:00:00Z', ?)`,
		`["어제 보던 짧은 영화","어제의 잔잔한 SF 영화","인터스텔라 같은 영화"]`); err != nil {
		t.Fatal(err)
	}
	// Spaces and case differ but the sentence is yesterday's; the retry repeats it.
	repeat := llmtest.JSON(`{"suggestions":["오늘 볼 짧은 영화","어제의  잔잔한 sf영화","새로운 주말 드라마"]}`)
	fake := llmtest.New(t, repeat, repeat)
	s := NewDailySuggestions(&Curator{DB: conn, LLM: llm.New(fake.Config(), nil)}, func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }, time.UTC)
	defer s.Close()
	assertSuggestions(t, s, "ai", "어제 보던 짧은 영화")
	waitForSuggestions(t, s)
	assertSuggestions(t, s, "ai", "어제 보던 짧은 영화")
	if fake.Count() != 2 {
		t.Fatalf("calls = %d, want the call and one retry", fake.Count())
	}
	row, err := db.New(conn).GetAISuggestions(ctx)
	if err != nil || row.LocalDate != "2026-12-04" || !strings.Contains(row.SuggestionsJson, "어제의 잔잔한 SF 영화") {
		t.Fatalf("stored set changed: %+v, %v", row, err)
	}
}

func TestDailySuggestionsCloseWaitsForGeneration(t *testing.T) {
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	entered := make(chan struct{})
	fake := llmtest.New(t, func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		time.Sleep(100 * time.Millisecond) // finishing after the cancel, like a slow call record
	})
	s := NewDailySuggestions(&Curator{DB: conn, LLM: llm.New(fake.Config(), llm.DBRecorder{DB: conn})}, func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }, time.UTC)
	if _, err := s.Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("background request not started")
	}
	s.Close()
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	if running != nil {
		t.Fatal("Close returned while the generation was still running")
	}
	if _, err := s.Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	running = s.running
	s.mu.Unlock()
	if running != nil {
		t.Fatal("a closed service started a new generation")
	}
}

func TestCheckSuggestions(t *testing.T) {
	for _, bad := range []string{"짧음", strings.Repeat("영", 23), "좋은\n영화", "좋은\u2028영화", "좋은 영화.", "‘좋은 영화’", "좋은 영화🎞", "좋은 영화 1️⃣", "Only English", "잔잔한sf 영화", "전에 한 질문"} {
		if err := checkSuggestions([]string{"시간 때울 영화", "잔잔한 SF 영화", bad}, []string{"전에 한 질문"}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
