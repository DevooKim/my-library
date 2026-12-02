package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"my-library/server/internal/jobs"
	"my-library/server/internal/library"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/images"
)

// userRecords is every user-owned value: entries and rounds, timestamps included.
func userRecords(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var entries, rounds string
	if err := conn.QueryRow(`SELECT COALESCE(json_group_array(json_array(work_id, status, rating, review, platform, started_at,
		finished_at, seen_in_progress, seen_done, created_at, updated_at)), '[]') FROM (SELECT * FROM entries ORDER BY work_id)`).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT COALESCE(json_group_array(json_array(id, work_id, number, finished_at, rating, platform, request_id,
		created_at, updated_at)), '[]') FROM (SELECT * FROM rounds ORDER BY work_id, number)`).Scan(&rounds); err != nil {
		t.Fatal(err)
	}
	return entries + rounds
}

// workColumns is every works column except extra (metadata jobs only touch extra).
func workColumns(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var out string
	if err := conn.QueryRow(`SELECT COALESCE(json_group_array(json_array(id, type, source, source_id, title, original_title, creators,
		release_date, runtime_min, episode_count, episode_runtime, duration_sec, page_count, description, url, poster_path,
		backdrop_path, thumbhash, dominant_color, created_at, updated_at)), '[]') FROM (SELECT * FROM works ORDER BY id)`).Scan(&out); err != nil {
		t.Fatal(err)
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
	// The manual cast refresh is gone; cast is filled in the background.
	h.do("POST", "/api/works/"+w.ID+"/cast-refresh", "", 404)
}

// jobTMDB answers background calls per remote id. Behaviours:
// ok, empty, 404, limited-once, down (always 5xx), unconfigured, delete (the work is deleted mid-call).
type jobTMDB struct {
	mu       sync.Mutex
	behave   map[string]string
	limited  map[string]bool
	calls    []string
	onDelete func(remote string)
}

func (f *jobTMDB) Configured() bool { return true }

func (f *jobTMDB) answer(call, remote string) error {
	f.mu.Lock()
	f.calls = append(f.calls, call+" "+remote)
	b := f.behave[remote]
	first := !f.limited[call+remote]
	if b == "limited-once" {
		f.limited[call+remote] = true
	}
	f.mu.Unlock()
	switch b {
	case "404":
		return catalog.ErrNotFound
	case "down":
		return fmt.Errorf("TMDB HTTP 503: %w", catalog.ErrUpstream)
	case "unconfigured":
		return fmt.Errorf("TMDB HTTP 401: %w", catalog.ErrNotConfigured)
	case "limited-once":
		if first {
			return catalog.RateLimitError{RetryAfter: 30 * time.Second}
		}
	case "delete":
		f.onDelete(remote)
	}
	return nil
}

func (f *jobTMDB) Search(context.Context, string, string) ([]catalog.SearchResult, error) {
	return nil, nil
}
func (f *jobTMDB) Seasons(context.Context, string) ([]catalog.SearchResult, error) { return nil, nil }

func (f *jobTMDB) Detail(_ context.Context, kind, remote string) (catalog.Metadata, error) {
	if err := f.answer("cast", remote); err != nil {
		return catalog.Metadata{}, err
	}
	m := catalog.Metadata{Type: kind, Source: catalog.TMDB, SourceID: remote, Title: "t"}
	if f.behave[remote] != "empty" {
		m.Cast = []string{"배우 " + remote, "조연"}
	}
	return m, nil
}

func (f *jobTMDB) WatchProviders(_ context.Context, kind, remote string) (catalog.Watch, error) {
	if err := f.answer("watch", remote); err != nil {
		return catalog.Watch{}, err
	}
	w := catalog.Watch{Region: "KR", Scope: catalog.WatchScopeTitle}
	if strings.Contains(remote, "-s") {
		w.Scope = catalog.WatchScopeSeries
	}
	if f.behave[remote] != "empty" {
		w.Providers = []catalog.WatchProvider{
			{ID: 8, Name: "Netflix", LogoURL: "https://image.tmdb.org/t/p/w154/netflix.jpg"},
			{ID: 1796, Name: "Netflix basic with Ads", LogoURL: "https://image.tmdb.org/t/p/w154/netflix-ads.jpg", Priority: 1},
			{ID: 356, Name: "wavve", LogoURL: "https://image.tmdb.org/t/p/w154/wavve.jpg", Priority: 2},
			{ID: 999, Name: "Some Service", Priority: 3},
		}
	}
	switch f.behave[remote] {
	case "netflix":
		w.Providers = w.Providers[:2] // ad and ad-free tiers count as one platform
	case "unknown":
		w.Providers = w.Providers[3:]
	}
	return w, nil
}

func (f *jobTMDB) ProviderCatalog(context.Context) ([]catalog.WatchProvider, error) {
	if err := f.answer("catalog", "KR"); err != nil {
		return nil, err
	}
	return []catalog.WatchProvider{
		{ID: 1796, Name: "Netflix basic with Ads", LogoURL: "https://image.tmdb.org/t/p/w154/netflix-ads.jpg"},
		{ID: 8, Name: "Netflix", LogoURL: "https://image.tmdb.org/t/p/w154/netflix.jpg", Priority: 5},
		{ID: 97, Name: "Watcha", LogoURL: "https://image.tmdb.org/t/p/w154/watcha.jpg"},
		{ID: 2, Name: "Apple TV", LogoURL: "https://image.tmdb.org/t/p/w154/apple-store.jpg"},
		{ID: 350, Name: "Apple TV Plus", LogoURL: "https://image.tmdb.org/t/p/w154/apple-plus.jpg", Priority: 9},
	}, nil
}

type logoStore struct{ calls int }

func (s *logoStore) Save(_ context.Context, kind images.Kind, c []string) (images.Result, error) {
	s.calls++
	if kind != images.Logo || len(c) != 1 {
		return images.Result{}, errors.New("unexpected logo request")
	}
	return images.Result{Path: fmt.Sprintf("images/%064d.jpg", s.calls)}, nil
}

type jobState struct{ status, err string }

func jobStates(t *testing.T, conn *sql.DB) map[string]jobState {
	t.Helper()
	rows, err := conn.Query(`SELECT kind, subject_id, status, COALESCE(error, '') FROM jobs WHERE kind NOT LIKE 'image.%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]jobState{}
	for rows.Next() {
		var kind, subject string
		var s jobState
		if err := rows.Scan(&kind, &subject, &s.status, &s.err); err != nil {
			t.Fatal(err)
		}
		out[kind+" "+subject] = s
	}
	return out
}

// drain runs every job, moving retries forward in time, until none is left.
func drain(t *testing.T, conn *sql.DB, q *jobs.Queue, clock *time.Time, events *[]jobs.Event) {
	t.Helper()
	for range 20 {
		if _, err := q.RunReady(t.Context(), func(ev jobs.Event) { *events = append(*events, ev) }); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM jobs WHERE status = 'queued'`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			return
		}
		*clock = clock.Add(time.Hour) // past any rate limit pause
		if _, err := conn.Exec(`UPDATE jobs SET run_after = '2000-01-01T00:00:00.000Z' WHERE status = 'queued'`); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("jobs did not settle")
}

func TestNewRegistrationChoosesOnlyOneWatchPlatform(t *testing.T) {
	h := newHarness(t)
	tmdb := &jobTMDB{behave: map[string]string{
		"20": "netflix", "22": "netflix", "23": "netflix", "24": "netflix", "25": "empty", "26-s2": "netflix", "27": "unknown",
	}}
	providers := library.Providers{Screen: tmdb, Watch: tmdb}
	clock := time.Now()
	q := jobs.New(h.conn, &fakeStore{})
	m := library.NewMetadataJobs(h.conn, providers, &logoStore{}, time.Millisecond)
	m.Now = func() time.Time { return clock }
	m.Register(q)

	for _, tc := range []struct {
		remote, want, patch string
		backfill            bool
	}{
		{remote: "20", want: "넷플릭스"},
		{remote: "21"}, // several platforms
		{remote: "22", patch: `{"platform":"극장"}`, want: "극장"},
		{remote: "23", patch: `{"platform":null}`},
		{remote: "24", backfill: true},
		{remote: "25"},    // no platforms
		{remote: "26-s2"}, // availability is for the series, not the season
		{remote: "27"},    // this service is not in the picker
	} {
		t.Run(tc.remote, func(t *testing.T) {
			reg := h.register(fmt.Sprintf(`{"type":"tv","source":"tmdb","sourceId":%q,"rating":8}`, tc.remote), 201)
			id := reg.Work.ID
			if tc.patch != "" {
				if _, err := h.conn.Exec(`UPDATE entries SET created_at = '2000-01-01T00:00:00.000Z' WHERE work_id = ?`, id); err != nil {
					t.Fatal(err)
				}
				h.do("PATCH", "/api/works/"+id+"/entry", tc.patch, 200)
			}
			if tc.backfill {
				if _, err := h.conn.Exec(`DELETE FROM jobs WHERE kind = ? AND subject_id = ?`, jobs.KindTMDBWatch, id); err != nil {
					t.Fatal(err)
				}
				if _, err := library.EnqueueBackfill(t.Context(), h.conn, providers); err != nil {
					t.Fatal(err)
				}
			}
			clock = time.Now().Add(time.Hour)
			var events []jobs.Event
			drain(t, h.conn, q, &clock, &events)

			var work library.Work
			if err := json.Unmarshal(h.do("GET", "/api/works/"+id, "", 200), &work); err != nil {
				t.Fatal(err)
			}
			want := (*string)(nil)
			if tc.want != "" {
				want = &tc.want
			}
			if !reflect.DeepEqual(work.Platform, want) || work.WatchProviders == nil {
				t.Fatalf("want platform %q with watch metadata; got %+v", tc.want, work)
			}
			if tc.remote == "20" {
				items := work.WatchProviders.Items
				if len(items) != 1 || !reflect.DeepEqual(items[0].Platform, want) {
					t.Fatalf("selected platform lost its availability marker: %+v", items)
				}
				var roundPlatform string
				if err := h.conn.QueryRow(`SELECT platform FROM rounds WHERE work_id = ? AND number = 1`, id).Scan(&roundPlatform); err != nil || roundPlatform != tc.want {
					t.Fatalf("round platform %q: %v", roundPlatform, err)
				}
				h.do("POST", "/api/works/"+id+"/undo-registration", `{"undoToken":"`+reg.UndoToken+`"}`, 204)
			}
		})
	}
}

func TestMetadataBackfillLeavesRecordsAlone(t *testing.T) {
	h := newHarness(t)
	undo := make(map[string]string)
	reg := func(source string, cast []string) string {
		h.screen.cast = cast
		result := h.register(`{"type":"`+strings.SplitN(source, ":", 2)[0]+`","source":"tmdb","sourceId":"`+strings.SplitN(source, ":", 2)[1]+`"}`, 201)
		undo[result.Work.ID] = result.UndoToken
		return result.Work.ID
	}
	ids := map[string]string{
		"ok": reg("movie:10", nil), "season": reg("tv:11-s2", nil), "missing": reg("movie:12", nil),
		"limited": reg("movie:13", nil), "down": reg("movie:14", nil), "deleted": reg("movie:15", nil),
		"filled": reg("movie:16", []string{"기존 배우"}), "empty": reg("movie:17", nil),
	}
	manual := h.register(`{"type":"movie","source":"manual","manual":{"title":"직접"}}`, 201).Work.ID
	// User records with free-text platforms from before the fixed list, and rounds.
	h.do("PATCH", "/api/works/"+ids["ok"]+"/entry", `{"platform":"동네 비디오","rating":8,"finishedAt":"2024-03-01"}`, 200)
	h.do("POST", "/api/works/"+ids["ok"]+"/rounds", `{"finishedAt":"2025-01-02","rating":10,"platform":"넷플릭스","requestId":"r1"}`, 200)
	h.do("PATCH", "/api/works/"+ids["season"]+"/entry", `{"platform":"웨이브","status":"in_progress"}`, 200)
	h.do("PATCH", "/api/works/"+ids["filled"]+"/entry", `{"platform":"극장","rating":6}`, 200)
	// Registration queued watch jobs at priority "new"; pretend these works predate
	// them. Artwork jobs are covered elsewhere and would change poster columns.
	if _, err := h.conn.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	beforeRecords, beforeWorks := userRecords(t, h.conn), workColumns(t, h.conn)

	tmdb := &jobTMDB{limited: map[string]bool{}, behave: map[string]string{
		"12": "404", "13": "limited-once", "14": "down", "15": "delete", "17": "empty",
	}}
	tmdb.onDelete = func(string) {
		id := ids["deleted"]
		h.do("POST", "/api/works/"+id+"/undo-registration", `{"undoToken":"`+undo[id]+`"}`, 204)
	}
	providers := library.Providers{Screen: tmdb, Watch: tmdb}

	first, err := library.EnqueueBackfill(t.Context(), h.conn, providers)
	if err != nil || first.Cast != 7 || first.Watch != 8 || !first.Catalog {
		t.Fatalf("first backfill = %+v, %v", first, err)
	}
	again, err := library.EnqueueBackfill(t.Context(), h.conn, providers)
	if err != nil || again.Cast+again.Watch+again.Reopened != 0 || again.Catalog {
		t.Fatalf("second backfill must add nothing: %+v, %v", again, err)
	}

	clock := time.Now()
	q := jobs.New(h.conn, &fakeStore{})
	m := library.NewMetadataJobs(h.conn, providers, &logoStore{}, time.Millisecond)
	m.Now = func() time.Time { return clock }
	m.Register(q)
	var events []jobs.Event
	drain(t, h.conn, q, &clock, &events)

	// Not a single user-owned value or non-extra work column changed (the deleted work is gone).
	var deletedLeft int
	if err := h.conn.QueryRow(`SELECT (SELECT COUNT(*) FROM works WHERE id = ?1) + (SELECT COUNT(*) FROM entries WHERE work_id = ?1) +
		(SELECT COUNT(*) FROM jobs WHERE subject_id = ?1)`, ids["deleted"]).Scan(&deletedLeft); err != nil || deletedLeft != 0 {
		t.Fatalf("deleted work came back or left rows: %d, %v", deletedLeft, err)
	}
	addedAgain := reg("movie:15", nil) // and can be added again cleanly
	h.do("POST", "/api/works/"+addedAgain+"/undo-registration", `{"undoToken":"`+undo[addedAgain]+`"}`, 204)
	if got, want := filterJSON(t, userRecords(t, h.conn), ids["deleted"]), filterJSON(t, beforeRecords, ids["deleted"]); got != want {
		t.Fatalf("records changed:\n%s\n%s", want, got)
	}
	if got, want := filterJSON(t, workColumns(t, h.conn), ids["deleted"]), filterJSON(t, beforeWorks, ids["deleted"]); got != want {
		t.Fatalf("work columns changed:\n%s\n%s", want, got)
	}

	states := jobStates(t, h.conn)
	want := map[string]string{
		"tmdb.cast " + ids["ok"]: "done", "tmdb.cast " + ids["season"]: "done", "tmdb.cast " + ids["missing"]: "skipped",
		"tmdb.cast " + ids["limited"]: "done", "tmdb.cast " + ids["down"]: "failed", "tmdb.cast " + ids["empty"]: "skipped",
		"tmdb.watch " + ids["ok"]: "done", "tmdb.watch " + ids["season"]: "done", "tmdb.watch " + ids["missing"]: "skipped",
		"tmdb.watch " + ids["limited"]: "done", "tmdb.watch " + ids["down"]: "failed", "tmdb.watch " + ids["filled"]: "done",
		"tmdb.watch " + ids["empty"]: "done", "watch.catalog KR": "done",
		"watch.logo 8": "done", "watch.logo 1796": "done", "watch.logo 356": "done", "watch.logo 97": "done", "watch.logo 350": "done",
	}
	for key, status := range want {
		if states[key].status != status {
			t.Errorf("%s = %+v, want %s", key, states[key], status)
		}
	}
	if _, ok := states["tmdb.cast "+ids["filled"]]; ok {
		t.Error("a filled cast was queued")
	}
	if _, ok := states["watch.logo 2"]; ok {
		t.Error("the Apple TV store was taken for Apple TV+")
	}
	if strings.Contains(fmt.Sprint(states), "image.tmdb.org") {
		t.Error("job errors must not carry URLs")
	}

	work := func(id string) library.Work {
		var w library.Work
		if err := json.Unmarshal(h.do("GET", "/api/works/"+id, "", 200), &w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	ok := work(ids["ok"])
	if !slices.Equal(ok.Cast, []string{"배우 10", "조연"}) || *ok.Platform != "동네 비디오" || ok.WatchProviders == nil {
		t.Fatalf("ok work = %+v", ok)
	}
	wp := ok.WatchProviders
	var keys []string
	for _, it := range wp.Items {
		keys = append(keys, it.Key+"="+it.Name)
	}
	// The ad tier is the same service as Netflix and is shown once, by its Korean name.
	if fmt.Sprint(keys) != "[netflix=넷플릭스 wavve=웨이브 tmdb-999=Some Service]" || wp.Scope != "title" || wp.Region != "KR" || wp.FetchedAt == "" {
		t.Fatalf("watch = %+v", wp)
	}
	if wp.Items[0].LogoURL == nil || !strings.HasPrefix(*wp.Items[0].LogoURL, "/api/images/") || wp.Items[2].LogoURL != nil || *wp.Items[0].Platform != "넷플릭스" {
		t.Fatalf("logos = %+v", wp.Items)
	}
	if s := work(ids["season"]); s.WatchProviders == nil || s.WatchProviders.Scope != "series" || len(s.WatchProviders.Items) == 0 {
		t.Fatalf("season = %+v", s.WatchProviders)
	}
	if e := work(ids["empty"]); e.WatchProviders == nil || len(e.WatchProviders.Items) != 0 || e.Cast != nil {
		t.Fatalf("checked and empty must differ from unchecked: %+v", e.WatchProviders)
	}
	for _, id := range []string{ids["missing"], ids["down"], manual} {
		if w := work(id); w.WatchProviders != nil || w.Cast != nil {
			t.Fatalf("%s = %+v", id, w)
		}
	}
	if f := work(ids["filled"]); !slices.Equal(f.Cast, []string{"기존 배우"}) {
		t.Fatalf("stored cast replaced: %v", f.Cast)
	}
	// The list never carries providers; only the detail does.
	if strings.Contains(string(h.do("GET", "/api/works", "", 200)), "watchProviders") {
		t.Fatal("list carries watchProviders")
	}

	var plats struct{ Platforms []library.Platform }
	if err := json.Unmarshal(h.do("GET", "/api/platforms", "", 200), &plats); err != nil {
		t.Fatal(err)
	}
	logo := map[string]bool{}
	var names []string
	for _, p := range plats.Platforms {
		names = append(names, p.Name)
		logo[p.Key] = p.LogoURL != nil
	}
	if fmt.Sprint(names) != "[넷플릭스 티빙 쿠팡플레이 웨이브 디즈니+ 왓챠 Apple TV+ 극장]" || !logo["netflix"] || !logo["watcha"] || !logo["appletvplus"] || logo["tving"] || logo["theater"] {
		t.Fatalf("platforms = %+v", plats.Platforms)
	}

	metadataEvents := 0
	for _, ev := range events {
		if ev.Kind == jobs.KindTMDBCast || ev.Kind == jobs.KindTMDBWatch {
			metadataEvents++
		}
	}
	if metadataEvents == 0 {
		t.Fatal("no metadata events")
	}
	// Logo jobs finish after the watch job that queued them, so their own
	// completion must reach open details and the platform list.
	hub := NewHub()
	sub, unsub := hub.subscribe()
	defer unsub()
	lastLogo := -1
	for i, ev := range events {
		if ev.Kind == jobs.KindWatchLogo && ev.Status == jobs.StatusDone {
			lastLogo = i
		}
	}
	if lastLogo < 0 {
		t.Fatal("no finished logo job")
	}
	hub.JobEvent(events[lastLogo])
	if ev := <-sub; ev != (WorkEvent{Change: "platforms"}) {
		t.Fatalf("logo job event = %+v", ev)
	}

	// A restart (recover + backfill) repeats no TMDB call for anything already tried.
	calls := len(tmdb.calls)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := q.Run(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if res, err := library.EnqueueBackfill(t.Context(), h.conn, providers); err != nil || res.Cast+res.Watch+res.Reopened != 0 || res.Catalog {
		t.Fatalf("restart backfill = %+v, %v", res, err)
	}
	drain(t, h.conn, q, &clock, &events)
	if len(tmdb.calls) != calls {
		t.Fatalf("restart called TMDB again: %v", tmdb.calls[calls:])
	}
}

func (h *harness) idOf(source string) string {
	h.t.Helper()
	var id string
	if err := h.conn.QueryRow(`SELECT id FROM works WHERE source = 'tmdb' AND source_id = ?`, source).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// filterJSON removes rows mentioning id from one or two concatenated JSON arrays of arrays.
func filterJSON(t *testing.T, s, id string) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	var b strings.Builder
	for dec.More() {
		var rows [][]any
		if err := dec.Decode(&rows); err != nil {
			t.Fatal(err)
		}
		kept := [][]any{}
		for _, r := range rows {
			if !slices.ContainsFunc(r, func(v any) bool { return v == id }) {
				kept = append(kept, r)
			}
		}
		data, _ := json.Marshal(kept)
		b.Write(data)
	}
	return b.String()
}

type unconfigured struct{ *jobTMDB }

func (unconfigured) Configured() bool { return false }

// Without TMDB credentials nothing is queued; a key rejected mid-run skips the
// job as "not configured", and only those skips are retried on a later start.
func TestBackfillWaitsForCredentials(t *testing.T) {
	h := newHarness(t)
	id := h.register(`{"type":"movie","source":"tmdb","sourceId":"21"}`, 201).Work.ID
	if _, err := h.conn.Exec(`DELETE FROM jobs`); err != nil {
		t.Fatal(err)
	}
	tmdb := &jobTMDB{limited: map[string]bool{}, behave: map[string]string{"21": "unconfigured", "KR": "unconfigured"}}
	off := library.Providers{Screen: unconfigured{tmdb}, Watch: unconfigured{tmdb}}
	if res, err := library.EnqueueBackfill(t.Context(), h.conn, off); err != nil || !res.NotConfigured || len(jobStates(t, h.conn)) != 0 {
		t.Fatalf("unconfigured = %+v, %v", res, err)
	}

	on := library.Providers{Screen: tmdb, Watch: tmdb}
	if _, err := library.EnqueueBackfill(t.Context(), h.conn, on); err != nil {
		t.Fatal(err)
	}
	q := jobs.New(h.conn, &fakeStore{})
	m := library.NewMetadataJobs(h.conn, on, &logoStore{}, time.Millisecond)
	m.Register(q)
	if _, err := q.RunReady(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for key, s := range jobStates(t, h.conn) {
		if s.status != "skipped" || s.err != library.ReasonNotConfigured {
			t.Fatalf("%s = %+v", key, s)
		}
	}
	// The key is fixed: the next start retries exactly those jobs.
	tmdb.behave = map[string]string{}
	res, err := library.EnqueueBackfill(t.Context(), h.conn, on)
	if err != nil || res.Reopened != 3 || res.Cast+res.Watch != 0 {
		t.Fatalf("reopen = %+v, %v", res, err)
	}
	if _, err := q.RunReady(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if s := jobStates(t, h.conn)["tmdb.watch "+id]; s.status != "done" {
		t.Fatalf("watch after reopen = %+v", s)
	}
}

func TestMetadataEventsReachClients(t *testing.T) {
	hub := NewHub()
	ch, cancel := hub.subscribe()
	defer cancel()
	hub.JobEvent(jobs.Event{Kind: jobs.KindTMDBWatch, SubjectID: "w1", Status: jobs.StatusDone})
	hub.JobEvent(jobs.Event{Kind: jobs.KindTMDBCast, SubjectID: "w1", Status: jobs.StatusFailed})
	hub.JobEvent(jobs.Event{Kind: jobs.KindWatchLogo, SubjectID: "8", Status: jobs.StatusFailed})
	hub.JobEvent(jobs.Event{Kind: jobs.KindWatchLogo, SubjectID: "9", Status: jobs.StatusSkipped})
	hub.JobEvent(jobs.Event{Kind: jobs.KindWatchCatalog, SubjectID: "KR", Status: jobs.StatusFailed})
	hub.JobEvent(jobs.Event{Kind: jobs.KindWatchLogo, SubjectID: "8", Status: jobs.StatusDone})
	hub.JobEvent(jobs.Event{Kind: jobs.KindWatchCatalog, SubjectID: "KR", Status: jobs.StatusDone})
	if ev := <-ch; ev.WorkID != "w1" || ev.Change != "metadata" {
		t.Fatalf("event = %+v", ev)
	}
	// A stored logo is shared by many works: one event with no work id.
	for range 2 {
		if ev := <-ch; ev != (WorkEvent{Change: "platforms"}) {
			t.Fatalf("logo event = %+v", ev)
		}
	}
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event %+v", ev)
	default:
	}
}
