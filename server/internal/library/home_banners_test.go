package library

import (
	"database/sql"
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

const bannerReply = `{"items":[{"kind":"ai_pick","workId":"wish-a","eyebrow":"주말 밤 찜 추천","note":"조용한 밤에 어울리는 영화예요"},{"kind":"ai_revisit","workId":"fav-a","eyebrow":"다시 꺼낼 명작","note":"한 번 더 봐도 좋을 작품이에요"}]}`
const nextBannerReply = `{"items":[{"kind":"ai_pick","workId":"wish-b","eyebrow":"오늘의 찜 추천","note":"가볍게 시작하기 좋은 영화예요"}]}`

func openBannerDB(t *testing.T) (conn *sql.DB, exec func(string, ...any)) {
	t.Helper()
	c, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, func(q string, args ...any) {
		t.Helper()
		if _, err := c.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
}

func addBannerWork(exec func(string, ...any), id, typ, title, status string, rating any, finished any, updated string) {
	exec(`INSERT INTO works (id, type, source, source_id, title, runtime_min, extra, description)
		VALUES (?, ?, 'manual', ?, ?, 100, '{"genres":["SF","드라마","코미디"]}', 'PRIVATE-DESCRIPTION')`, id, typ, id, title)
	exec(`INSERT INTO entries (id, work_id, status, rating, review, finished_at, started_at, updated_at)
		VALUES (?, ?, ?, ?, 'PRIVATE-REVIEW', ?, '2026-11-20', ?)`, id, id, status, rating, finished, updated)
}

func bannerKinds(set HomeBannerSet) []string {
	kinds := make([]string, 0, len(set.Items))
	for _, item := range set.Items {
		kinds = append(kinds, item.Kind)
	}
	return kinds
}

func TestHomeBannersEmptyLibrary(t *testing.T) {
	conn, _ := openBannerDB(t)
	fake := llmtest.New(t, llmtest.JSON(bannerReply))
	s := NewHomeBanners(&Curator{DB: conn, LLM: llm.New(fake.Config(), nil)}, nil, time.UTC)
	defer s.Close()
	set, err := s.Get(t.Context())
	if err != nil || len(set.Items) != 0 || set.Items == nil || fake.Count() != 0 {
		t.Fatalf("set = %+v, calls = %d, %v", set, fake.Count(), err)
	}
}

func TestHomeBannersRuleSlidesRotateBySlot(t *testing.T) {
	conn, exec := openBannerDB(t)
	addBannerWork(exec, "recent-a", "movie", "최근 영화", "done", 6, "2026-12-03", "2026-12-06T00:00:00.000Z")
	addBannerWork(exec, "watch-a", "tv", "보는 중 드라마", "in_progress", nil, nil, "2026-12-05T00:00:00.000Z")
	addBannerWork(exec, "book-a", "book", "읽는 책", "in_progress", nil, nil, "2026-12-04T00:00:00.000Z")
	addBannerWork(exec, "wish-a", "movie", "찜 영화 A", "wishlist", nil, nil, "2026-12-03T00:00:00.000Z")
	addBannerWork(exec, "wish-b", "movie", "찜 영화 B", "wishlist", nil, nil, "2026-12-02T00:00:00.000Z")
	addBannerWork(exec, "fav-a", "movie", "인생 영화", "done", 10, "2025-12-07", "2026-11-01T00:00:00.000Z")
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	s := NewHomeBanners(&Curator{DB: conn, LLM: llm.New(llm.Config{}, nil)}, func() time.Time { return now }, time.UTC)
	s.shuffle = func(int, func(int, int)) {}
	defer s.Close()

	first, err := s.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	kinds := bannerKinds(first)
	if first.Slot != "2026-12-07T00" || first.AISourced || len(kinds) != 4 || !slices.Contains(kinds, "recent") ||
		!slices.Contains(kinds, "in_progress") || !slices.Contains(kinds, "anniversary") || !slices.Contains(kinds, "wishlist") ||
		slices.Contains(kinds, "recap") {
		t.Fatalf("first = %+v", first)
	}
	ids := map[string]bool{}
	for _, item := range first.Items {
		if id := *item.Target.WorkID; ids[id] {
			t.Fatalf("work %s repeated in %v", id, kinds)
		} else {
			ids[id] = true
		}
	}
	for _, item := range first.Items {
		if item.Kind == "anniversary" && (item.Eyebrow != "1년 전 오늘의 기록" || *item.Target.WorkID != "fav-a") {
			t.Fatalf("anniversary = %+v", item)
		}
	}
	now = now.Add(6 * time.Hour)
	second, err := s.Get(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if second.Slot != "2026-12-07T06" || len(second.Items) != len(first.Items) {
		t.Fatalf("second = %v, first = %v", bannerKinds(second), kinds)
	}
	// Work picks rotate between slots (e.g. wishlist wish-a vs wish-b, in_progress watch-a vs book-a).
	firstIDs := make([]string, len(first.Items))
	secondIDs := make([]string, len(second.Items))
	for i := range first.Items {
		firstIDs[i] = *first.Items[i].Target.WorkID
		secondIDs[i] = *second.Items[i].Target.WorkID
	}
	if slices.Equal(firstIDs, secondIDs) {
		t.Fatalf("picks did not rotate across slots: %v", firstIDs)
	}
}

func TestHomeBannersRandomOrder(t *testing.T) {
	conn, exec := openBannerDB(t)
	addBannerWork(exec, "recent-a", "movie", "최근 영화", "done", 6, "2026-12-03", "2026-12-06T00:00:00.000Z")
	addBannerWork(exec, "watch-a", "tv", "보는 중 드라마", "in_progress", nil, nil, "2026-12-05T00:00:00.000Z")
	addBannerWork(exec, "wish-a", "movie", "찜 영화 A", "wishlist", nil, nil, "2026-12-03T00:00:00.000Z")
	addBannerWork(exec, "fav-a", "movie", "인생 영화", "done", 10, "2025-11-07", "2026-11-01T00:00:00.000Z")
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	s := NewHomeBanners(&Curator{DB: conn, LLM: llm.New(llm.Config{}, nil)}, func() time.Time { return now }, time.UTC)
	defer s.Close()

	seen := map[string]bool{}
	for range 30 {
		set, err := s.Get(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		seen[strings.Join(bannerKinds(set), ",")] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected shuffled banner order across requests, got only %v", seen)
	}
}

func waitForBanners(t *testing.T, s *HomeBanners) {
	t.Helper()
	s.mu.Lock()
	done := s.running
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("banner refresh did not finish")
		}
	}
}

func seedAIBannerWorks(exec func(string, ...any)) {
	addBannerWork(exec, "recent-a", "movie", "최근 영화", "done", 6, "2026-12-03", "2026-12-06T00:00:00.000Z")
	addBannerWork(exec, "wish-a", "movie", "찜 영화 A", "wishlist", nil, nil, "2026-12-03T00:00:00.000Z")
	addBannerWork(exec, "wish-b", "movie", "찜 영화 B", "wishlist", nil, nil, "2026-12-02T00:00:00.000Z")
	addBannerWork(exec, "fav-a", "movie", "인생 영화", "done", 10, "2025-11-07", "2026-11-01T00:00:00.000Z")
}

func TestHomeBannersAIDailyRefresh(t *testing.T) {
	conn, exec := openBannerDB(t)
	seedAIBannerWorks(exec)
	entered, release := make(chan struct{}), make(chan struct{})
	fake := llmtest.New(t, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			llmtest.JSON(bannerReply)(w, r)
		case <-r.Context().Done():
		}
	}, llmtest.JSON(nextBannerReply))
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	newService := func() *HomeBanners {
		return NewHomeBanners(&Curator{DB: conn, LLM: llm.New(fake.Config(), nil)}, func() time.Time { return now }, time.UTC)
	}
	s := newService()
	defer s.Close()
	set, err := s.Get(t.Context())
	if err != nil || set.AISourced {
		t.Fatalf("first read = %+v, %v", set, err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("background request not started")
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if out, err := s.Get(t.Context()); err != nil || out.AISourced {
				t.Errorf("concurrent read = %+v, %v", out, err)
			}
		})
	}
	group.Wait()
	close(release)
	waitForBanners(t, s)
	set, err = s.Get(t.Context())
	if err != nil || !set.AISourced || fake.Count() != 1 {
		t.Fatalf("after refresh = %+v, calls = %d, %v", set, fake.Count(), err)
	}
	var aiKinds []string
	for _, item := range set.Items {
		if item.Source == "ai" {
			aiKinds = append(aiKinds, item.Kind)
			if item.Note == nil || item.Eyebrow == "" {
				t.Fatalf("ai item = %+v", item)
			}
		}
	}
	slices.Sort(aiKinds)
	if !slices.Equal(aiKinds, []string{"ai_pick", "ai_revisit"}) {
		t.Fatalf("ai kinds = %v", aiKinds)
	}
	for _, req := range fake.Requests() {
		raw := fmt.Sprint(req.Body["messages"])
		if strings.Contains(raw, "PRIVATE-") {
			t.Fatalf("input leaked private text: %s", raw)
		}
	}
	// A restart on the same day reuses the stored set.
	s.Close()
	restarted := newService()
	defer restarted.Close()
	if set, err = restarted.Get(t.Context()); err != nil || !set.AISourced {
		t.Fatalf("restarted = %+v, %v", set, err)
	}
	waitForBanners(t, restarted)
	if fake.Count() != 1 {
		t.Fatalf("same day calls = %d", fake.Count())
	}
	// A picked wishlist work that is no longer a wishlist work drops out live.
	exec(`UPDATE entries SET status = 'done' WHERE work_id = 'wish-a'`)
	if set, err = restarted.Get(t.Context()); err != nil || slices.Contains(bannerKinds(set), "ai_pick") {
		t.Fatalf("stale pick kept: %v, %v", bannerKinds(set), err)
	}
	// The next slot asks again and passes the previous picks.
	now = now.Add(6 * time.Hour)
	if _, err = restarted.Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitForBanners(t, restarted)
	row, err := db.New(conn).GetHomeBanners(t.Context())
	if err != nil || row.LocalDate != "2026-12-07T12" {
		t.Fatalf("stored = %+v, %v", row, err)
	}
	last := fmt.Sprint(fake.Requests()[fake.Count()-1].Body["messages"])
	if !strings.Contains(last, "wish-a") || !strings.Contains(last, "previousWorkIds") || !strings.Contains(last, "오후") {
		t.Fatalf("previous ids or timeOfDay missing: %s", last)
	}
}

func TestHomeBannersSchedulerPreGenerates(t *testing.T) {
	conn, exec := openBannerDB(t)
	seedAIBannerWorks(exec)
	fake := llmtest.New(t, llmtest.JSON(bannerReply), llmtest.JSON(nextBannerReply))
	now := time.Date(2026, 12, 7, 7, 0, 0, 0, time.UTC)
	s := NewHomeBanners(&Curator{DB: conn, LLM: llm.New(fake.Config(), nil)}, func() time.Time { return now }, time.UTC)
	defer s.Close()

	// Scheduler runs before any Get: the very first Get serves pre-generated AI slides immediately.
	s.Tick(t.Context())
	if fake.Count() != 1 {
		t.Fatalf("tick calls = %d, want 1", fake.Count())
	}
	// A second tick in the same 6-hour slot is a no-op.
	s.Tick(t.Context())
	if fake.Count() != 1 {
		t.Fatalf("same-slot tick calls = %d, want 1", fake.Count())
	}
	set, err := s.Get(t.Context())
	if err != nil || !set.AISourced || set.Slot != "2026-12-07T06" || fake.Count() != 1 {
		t.Fatalf("first Get after Tick = %+v, calls = %d, %v", set, fake.Count(), err)
	}
	// Advancing to the next 6-hour slot pre-generates a new set.
	now = now.Add(6 * time.Hour)
	s.Tick(t.Context())
	if fake.Count() != 2 {
		t.Fatalf("next-slot tick calls = %d, want 2", fake.Count())
	}
	row, err := db.New(conn).GetHomeBanners(t.Context())
	if err != nil || row.LocalDate != "2026-12-07T12" {
		t.Fatalf("stored slot = %+v, %v", row, err)
	}
}

func TestHomeBannersFailureKeepsSetAndBacksOff(t *testing.T) {
	conn, exec := openBannerDB(t)
	seedAIBannerWorks(exec)
	exec(`INSERT INTO home_banners (id, local_date, created_at, items_json) VALUES (1, '2026-12-06', '2026-12-06T00:00:00Z', ?)`,
		`[{"kind":"ai_note","workId":"fav-a","eyebrow":"어제의 한 줄","note":"어제 고른 작품에 붙인 설명이에요"}]`)
	fake := llmtest.New(t, llmtest.Status(500, "provider"), llmtest.JSON(bannerReply))
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	s := NewHomeBanners(&Curator{DB: conn, LLM: llm.New(fake.Config(), nil)}, func() time.Time { return now }, time.UTC)
	defer s.Close()
	set, err := s.Get(t.Context())
	if err != nil || len(set.Items) == 0 || set.Items[slices.IndexFunc(set.Items, func(i HomeBanner) bool { return i.Source == "ai" })].Eyebrow != "어제의 한 줄" {
		t.Fatalf("stored set = %+v, %v", set, err)
	}
	waitForBanners(t, s)
	calls := fake.Count()
	now = now.Add(59 * time.Minute)
	if _, err := s.Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitForBanners(t, s)
	if fake.Count() != calls {
		t.Fatalf("called again within the hour: %d vs %d", fake.Count(), calls)
	}
	now = now.Add(2 * time.Minute)
	if _, err := s.Get(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitForBanners(t, s)
	if fake.Count() <= calls {
		t.Fatal("no retry after the hour")
	}
}

func TestHomeBannersCloseWaitsForGeneration(t *testing.T) {
	conn, exec := openBannerDB(t)
	seedAIBannerWorks(exec)
	entered := make(chan struct{})
	var once sync.Once
	fake := llmtest.New(t, func(_ http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-r.Context().Done()
		time.Sleep(100 * time.Millisecond)
	})
	s := NewHomeBanners(&Curator{DB: conn, LLM: llm.New(fake.Config(), nil)}, func() time.Time { return time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC) }, time.UTC)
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
		t.Fatal("Close returned while generating")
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

func TestCheckAIBanners(t *testing.T) {
	wish, fav := []string{"w1", "w2"}, []string{"f1"}
	all := []string{"w1", "w2", "f1"}
	good := storedAIBanner{Kind: "ai_pick", WorkID: "w1", Eyebrow: "주말 밤 찜 추천", Note: "조용한 밤에 어울리는 영화예요"}
	if err := checkAIBanners([]storedAIBanner{good}, wish, fav, all, nil); err != nil {
		t.Fatalf("rejected a good set: %v", err)
	}
	with := func(edit func(*storedAIBanner)) []storedAIBanner {
		item := good
		edit(&item)
		return []storedAIBanner{item}
	}
	for name, items := range map[string][]storedAIBanner{
		"emoji":         with(func(i *storedAIBanner) { i.Note = "조용한 밤에 어울리는 영화예요🙂" }),
		"newline":       with(func(i *storedAIBanner) { i.Note = "조용한 밤에\n어울리는 영화예요" }),
		"english":       with(func(i *storedAIBanner) { i.Note = "A quiet movie for tonight" }),
		"quotes":        with(func(i *storedAIBanner) { i.Eyebrow = "‘주말 밤 찜’" }),
		"short eyebrow": with(func(i *storedAIBanner) { i.Eyebrow = "찜" }),
		"long note":     with(func(i *storedAIBanner) { i.Note = strings.Repeat("영", 71) }),
		"bad kind":      with(func(i *storedAIBanner) { i.Kind = "ai_other" }),
		"unknown work":  with(func(i *storedAIBanner) { i.WorkID = "zz" }),
		"pick not wish": with(func(i *storedAIBanner) { i.WorkID = "f1" }),
		"two same kind": {good, {Kind: "ai_pick", WorkID: "w2", Eyebrow: good.Eyebrow, Note: good.Note}},
		"none":          {},
	} {
		if err := checkAIBanners(items, wish, fav, all, nil); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := checkAIBanners([]storedAIBanner{good}, wish, fav, all, []string{"w1"}); err == nil {
		t.Error("repeated previous work accepted while another exists")
	}
	if err := checkAIBanners([]storedAIBanner{good}, []string{"w1"}, fav, []string{"w1", "f1"}, []string{"w1"}); err != nil {
		t.Errorf("only candidate rejected: %v", err)
	}
	if _, err := json.Marshal(good); err != nil {
		t.Fatal(err)
	}
}
