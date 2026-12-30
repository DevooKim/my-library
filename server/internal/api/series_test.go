package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
	"my-library/server/internal/media/catalog"
)

func newSeriesHarness(t *testing.T, providers library.Providers) *harness {
	t.Helper()
	dataDir := t.TempDir()
	conn, err := db.Open(t.Context(), filepath.Join(dataDir, "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h := &harness{t: t, conn: conn, dataDir: dataDir, hub: NewHub()}
	h.handler = authed(t, fstest.MapFS{}, conn, Options{DataDir: dataDir, Providers: providers, Hub: h.hub})
	return h
}

type localOnlyTestScreen struct {
	details map[string]catalog.Metadata
}

func (f localOnlyTestScreen) Search(context.Context, string, string) ([]catalog.SearchResult, error) {
	return nil, nil
}

func (f localOnlyTestScreen) Seasons(context.Context, string) ([]catalog.SearchResult, error) {
	return nil, catalog.ErrNotFound
}

func (f localOnlyTestScreen) Detail(_ context.Context, kind, id string) (catalog.Metadata, error) {
	if m, ok := f.details[kind+":"+id]; ok {
		return m, nil
	}
	return catalog.Metadata{}, catalog.ErrNotFound
}

type seriesTestScreen struct {
	localOnlyTestScreen
	series map[string]catalog.Series
}

func (f seriesTestScreen) Series(_ context.Context, kind, sourceID string) (catalog.Series, error) {
	if s, ok := f.series[kind+":"+sourceID]; ok {
		return s, nil
	}
	return catalog.Series{}, nil
}

func TestSeriesAndBatchRegisterAPI(t *testing.T) {
	s1 := catalog.Metadata{Type: catalog.TV, Source: catalog.TMDB, SourceID: "1399-s1", Title: "기묘한 이야기 시즌 1", ReleaseDate: "2016-07-15"}
	s2 := catalog.Metadata{Type: catalog.TV, Source: catalog.TMDB, SourceID: "1399-s2", Title: "기묘한 이야기 시즌 2", ReleaseDate: "2017-10-27"}
	s3 := catalog.Metadata{Type: catalog.TV, Source: catalog.TMDB, SourceID: "1399-s3", Title: "기묘한 이야기 시즌 3", ReleaseDate: "2019-07-04"}
	tvSeries := catalog.Series{ID: "tv:1399", Title: "기묘한 이야기", Items: []catalog.Metadata{s1, s2, s3}}

	m1 := catalog.Metadata{Type: catalog.Movie, Source: catalog.TMDB, SourceID: "671", Title: "해리 포터와 마법사의 돌", ReleaseDate: "2001-11-16"}
	m2 := catalog.Metadata{Type: catalog.Movie, Source: catalog.TMDB, SourceID: "672", Title: "해리 포터와 비밀의 방", ReleaseDate: "2002-11-15"}
	movieSeries := catalog.Series{ID: "collection:1241", Title: "해리 포터 시리즈", Items: []catalog.Metadata{m1, m2}}

	screen := seriesTestScreen{
		localOnlyTestScreen: localOnlyTestScreen{
			details: map[string]catalog.Metadata{
				"tv:1399-s1": s1,
				"tv:1399-s2": s2,
				"tv:1399-s3": s3,
				"movie:671":  m1,
				"movie:672":  m2,
			},
		},
		series: map[string]catalog.Series{
			"tv:1399-s1": tvSeries,
			"tv:1399-s2": tvSeries,
			"tv:1399-s3": tvSeries,
			"movie:671":  movieSeries,
			"movie:672":  movieSeries,
		},
	}
	h := newSeriesHarness(t, library.Providers{Screen: screen})

	// Register season 1 first.
	var reg1 RegisterResult
	if err := json.Unmarshal(h.do("POST", "/api/works", `{"type":"tv","source":"tmdb","sourceId":"1399-s1","status":"done","rating":9}`, http.StatusCreated), &reg1); err != nil {
		t.Fatal(err)
	}
	if reg1.Work.SeriesKey == nil || *reg1.Work.SeriesKey != "tv:1399" || reg1.Work.SeriesTitle == nil || *reg1.Work.SeriesTitle != "기묘한 이야기" {
		t.Fatalf("reg1 series fields = key:%v title:%v", reg1.Work.SeriesKey, reg1.Work.SeriesTitle)
	}

	// GET /api/works/{id}/series marks season 1 as current & saved, seasons 2 & 3 as unsaved.
	var series library.SeriesResult
	if err := json.Unmarshal(h.do("GET", "/api/works/"+reg1.Work.ID+"/series", "", http.StatusOK), &series); err != nil {
		t.Fatal(err)
	}
	if series.Title != "기묘한 이야기" || len(series.Items) != 3 {
		t.Fatalf("series = %+v", series)
	}
	if !series.Items[0].Current || series.Items[0].WorkID == nil || *series.Items[0].WorkID != reg1.Work.ID {
		t.Fatalf("item 0 = %+v", series.Items[0])
	}
	if series.Items[1].WorkID != nil || series.Items[2].WorkID != nil {
		t.Fatalf("expected unsaved items 1,2: %+v", series.Items)
	}

	// POST /api/works/batch registers seasons 1, 2, 3 at once: skips season 1, creates 2 and 3.
	var batch BatchRegisterResult
	if err := json.Unmarshal(h.do("POST", "/api/works/batch",
		`{"status":"wishlist","items":[{"type":"tv","source":"tmdb","sourceId":"1399-s1"},{"type":"tv","source":"tmdb","sourceId":"1399-s2"},{"type":"tv","source":"tmdb","sourceId":"1399-s3"}]}`,
		http.StatusOK), &batch); err != nil {
		t.Fatal(err)
	}
	if batch.CreatedCount != 2 || batch.SkippedCount != 1 || batch.FailedCount != 0 || len(batch.Works) != 3 {
		t.Fatalf("batch = %+v", batch)
	}

	// After batch registration, all 3 seasons have WorkIDs.
	var after library.SeriesResult
	if err := json.Unmarshal(h.do("GET", "/api/works/"+reg1.Work.ID+"/series", "", http.StatusOK), &after); err != nil {
		t.Fatal(err)
	}
	for i, it := range after.Items {
		if it.WorkID == nil {
			t.Fatalf("item %d missing WorkID after batch: %+v", i, it)
		}
	}

	// GET /api/catalog/series works for a movie collection before any movie is saved.
	var catSeries library.SeriesResult
	if err := json.Unmarshal(h.do("GET", "/api/catalog/series?type=movie&source=tmdb&sourceId=671", "", http.StatusOK), &catSeries); err != nil {
		t.Fatal(err)
	}
	if catSeries.SeriesKey != "collection:1241" || catSeries.Title != "해리 포터 시리즈" || catSeries.Grouped || len(catSeries.Items) != 2 || !catSeries.Items[0].Current || catSeries.Items[1].Current {
		t.Fatalf("catalog movie series = %+v", catSeries)
	}

	// PUT /api/series/groups opts tv:1399 into grouping; DELETE removes it.
	var grp struct {
		GroupedSeries []string `json:"groupedSeries"`
	}
	if err := json.Unmarshal(h.do("PUT", "/api/series/groups", `{"seriesKey":"tv:1399","title":"기묘한 이야기"}`, http.StatusOK), &grp); err != nil {
		t.Fatal(err)
	}
	if len(grp.GroupedSeries) != 1 || grp.GroupedSeries[0] != "tv:1399" {
		t.Fatalf("grouped = %+v", grp)
	}
	var groupedView library.SeriesResult
	if err := json.Unmarshal(h.do("GET", "/api/works/"+reg1.Work.ID+"/series", "", http.StatusOK), &groupedView); err != nil {
		t.Fatal(err)
	}
	if !groupedView.Grouped || groupedView.SeriesKey != "tv:1399" {
		t.Fatalf("grouped series view = %+v", groupedView)
	}
	if err := json.Unmarshal(h.do("DELETE", "/api/series/groups/tv:1399", "", http.StatusOK), &grp); err != nil {
		t.Fatal(err)
	}
	if len(grp.GroupedSeries) != 0 {
		t.Fatalf("after delete grouped = %+v", grp)
	}
}

func TestManualSeriesAPI(t *testing.T) {
	movie := func(id, title string) catalog.Metadata {
		return catalog.Metadata{Type: catalog.Movie, Source: catalog.TMDB, SourceID: id, Title: title}
	}
	potter := movie("671", "해리 포터와 마법사의 돌")
	potter.SeriesKey, potter.SeriesTitle = "collection:1241", "해리 포터 시리즈"
	details := map[string]catalog.Metadata{
		"tv:1399-s1": {Type: catalog.TV, Source: catalog.TMDB, SourceID: "1399-s1", Title: "기묘한 이야기 시즌 1"},
		"movie:671":  potter, "movie:1": movie("1", "첫 영화"), "movie:2": movie("2", "둘째 영화"),
	}
	h := newSeriesHarness(t, library.Providers{Screen: localOnlyTestScreen{details: details}})
	add := func(kind, id string) string {
		return h.register(`{"type":"`+kind+`","source":"tmdb","sourceId":"`+id+`"}`, http.StatusCreated).Work.ID
	}
	tv, hp, one, two := add("tv", "1399-s1"), add("movie", "671"), add("movie", "1"), add("movie", "2")

	const a, b = "manual:0b4ff1f4-5c1c-4b39-9a55-8f3e0c5b7f01", "manual:0b4ff1f45c1c4b399a558f3e0c5b7f02"
	set := func(want int, key, title string, ids ...string) {
		t.Helper()
		body, err := json.Marshal(library.SetSeriesGroupRequest{SeriesKey: key, Title: title, WorkIDs: ids})
		if err != nil {
			t.Fatal(err)
		}
		h.do("PUT", "/api/series/groups", string(body), want)
	}
	check := func(step string, want ...string) {
		t.Helper()
		var works []library.Work
		if err := json.Unmarshal(h.do("GET", "/api/works", "", http.StatusOK), &works); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, w := range works {
			if w.SeriesKey != nil {
				got[w.ID] = *w.SeriesKey + " " + *w.SeriesTitle
			}
		}
		for i, id := range []string{tv, hp, one, two} {
			if got[id] != want[i] {
				t.Errorf("%s: work %d is in %q, want %q", step, i, got[id], want[i])
			}
		}
	}
	grouped := func() string { return strings.Join(h.settings("GET", "", http.StatusOK).GroupedSeries, " ") }

	set(http.StatusOK, a, " 겨울 정주행 ", tv, hp, one)
	check("made", a+" 겨울 정주행", a+" 겨울 정주행", a+" 겨울 정주행", "")
	if grouped() != a {
		t.Fatalf("grouped = %s", grouped())
	}

	// Asking TMDB again rewrites the provider's own series, not the user's.
	potter.Title = "해리 포터와 마법사의 돌 (확장판)"
	details["movie:671"] = potter
	h.do("POST", "/api/works/"+hp+"/metadata-refresh", "", http.StatusOK)
	check("refreshed", a+" 겨울 정주행", a+" 겨울 정주행", a+" 겨울 정주행", "")

	// The list is the whole series: a work left out goes back to where TMDB has it.
	set(http.StatusOK, a, "새 이름", hp, one)
	check("edited", "tv:1399 기묘한 이야기", a+" 새 이름", a+" 새 이름", "")
	set(http.StatusOK, b, "둘", one, two)
	check("moved", "tv:1399 기묘한 이야기", a+" 새 이름", b+" 둘", b+" 둘")

	// Refused requests change nothing, not even the name.
	set(http.StatusUnprocessableEntity, b, "하나", one)
	set(http.StatusUnprocessableEntity, b, "없는 작품", one, "nobody")
	set(http.StatusUnprocessableEntity, b, "  ", one, two)
	set(http.StatusUnprocessableEntity, "manual:1", "짧은 키", one, two)
	check("refused", "tv:1399 기묘한 이야기", a+" 새 이름", b+" 둘", b+" 둘")

	events, stop := h.hub.subscribe()
	defer stop()
	h.do("DELETE", "/api/series/groups/"+b, "", http.StatusOK)
	h.do("DELETE", "/api/series/groups/"+a, "", http.StatusOK)
	check("taken apart", "tv:1399 기묘한 이야기", "collection:1241 해리 포터 시리즈", "", "")
	if grouped() != "" {
		t.Fatalf("grouped = %s", grouped())
	}
	// Other devices hear about every work that left.
	told := map[string]bool{}
	for len(events) > 0 {
		if ev := <-events; ev.Change == "metadata" {
			told[ev.WorkID] = true
		}
	}
	if len(told) != 3 || !told[one] || !told[two] || !told[hp] {
		t.Fatalf("told about %v", told)
	}

	// A work taken out of the library does not count as one of the two.
	h.do("PATCH", "/api/works/"+two+"/entry", `{"status":null}`, http.StatusOK)
	set(http.StatusUnprocessableEntity, b, "둘", one, two)
}

func TestSeriesLocalTVFallbackWithoutSeriesClient(t *testing.T) {
	s1 := catalog.Metadata{Type: catalog.TV, Source: catalog.TMDB, SourceID: "999-s1", Title: "테스트 드라마 시즌 1", ReleaseDate: "2020-01-01"}
	s2 := catalog.Metadata{Type: catalog.TV, Source: catalog.TMDB, SourceID: "999-s2", Title: "테스트 드라마 시즌 2", ReleaseDate: "2021-01-01"}
	// localOnlyTestScreen does not implement SeriesClient, exercising the local SQLite TV fallback.
	h := newSeriesHarness(t, library.Providers{Screen: localOnlyTestScreen{details: map[string]catalog.Metadata{"tv:999-s1": s1, "tv:999-s2": s2}}})

	var r1, r2 RegisterResult
	if err := json.Unmarshal(h.do("POST", "/api/works", `{"type":"tv","source":"tmdb","sourceId":"999-s1"}`, http.StatusCreated), &r1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(h.do("POST", "/api/works", `{"type":"tv","source":"tmdb","sourceId":"999-s2"}`, http.StatusCreated), &r2); err != nil {
		t.Fatal(err)
	}

	var series library.SeriesResult
	if err := json.Unmarshal(h.do("GET", "/api/works/"+r1.Work.ID+"/series", "", http.StatusOK), &series); err != nil {
		t.Fatal(err)
	}
	if len(series.Items) != 2 || !series.Items[0].Current || series.Items[1].WorkID == nil || *series.Items[1].WorkID != r2.Work.ID {
		t.Fatalf("local fallback series = %+v", series)
	}
}
