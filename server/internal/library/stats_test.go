package library

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"my-library/server/internal/db"
)

type statsFixture struct {
	t    *testing.T
	conn *sql.DB
	n    int
}

// work inserts a work with an entry that has no round yet (wishlist, no dates).
func (f *statsFixture) work(typ string, runtime, epCount, epRuntime, duration, pages any) string {
	f.t.Helper()
	f.n++
	id := fmt.Sprintf("w%d", f.n)
	if _, err := f.conn.Exec(`INSERT INTO works (id, type, source, source_id, title, runtime_min, episode_count, episode_runtime, duration_sec, page_count)
		VALUES (?, ?, 'manual', ?, ?, ?, ?, ?, ?, ?)`, id, typ, id, "작품 "+id, runtime, epCount, epRuntime, duration, pages); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.conn.Exec(`INSERT INTO entries (id, work_id, status) VALUES (?, ?, 'wishlist')`, "e"+id, id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *statsFixture) round(work string, number int, finished, rating, platform any) {
	f.t.Helper()
	if _, err := f.conn.Exec(`INSERT INTO rounds (id, work_id, number, finished_at, rating, platform) VALUES (?, ?, ?, ?, ?, ?)`,
		fmt.Sprintf("%s-%d", work, number), work, number, finished, rating, platform); err != nil {
		f.t.Fatal(err)
	}
}

func newStatsFixture(t *testing.T) *statsFixture {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &statsFixture{t: t, conn: conn}
}

func mustMonth(t *testing.T, y, m int) Period {
	t.Helper()
	p, err := MonthPeriod(y, m)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPeriodValidation(t *testing.T) {
	for _, c := range []struct{ y, m int }{{2026, 0}, {2026, 13}, {999, 1}, {9999, 1}} {
		if _, err := MonthPeriod(c.y, c.m); !errors.Is(err, ErrInvalidPeriod) {
			t.Errorf("MonthPeriod(%d, %d) err = %v", c.y, c.m, err)
		}
	}
	for _, y := range []int{0, 999, 9999, 10000} {
		if _, err := YearPeriod(y); !errors.Is(err, ErrInvalidPeriod) {
			t.Errorf("YearPeriod(%d) err = %v", y, err)
		}
	}
	for _, c := range []struct {
		p               Period
		label, from, to string
	}{
		{mustMonth(t, 2026, 12), "2026-12", "2026-12-01", "2027-01-01"},
		{mustMonth(t, 2028, 2), "2028-02", "2028-02-01", "2028-03-01"},
		{Period{Unit: PeriodYear, Year: MaxStatsYear}, "9998", "9998-01-01", "9999-01-01"},
	} {
		if c.p.Label() != c.label || c.p.From() != c.from || c.p.To() != c.to {
			t.Errorf("%+v = %s [%s, %s)", c.p, c.p.Label(), c.p.From(), c.p.To())
		}
	}
	// Hand-built periods are checked too.
	s := &StatsReader{DB: newStatsFixture(t).conn}
	for _, p := range []Period{{Unit: PeriodMonth, Year: 2026, Month: 13}, {Unit: PeriodYear, Year: 2026, Month: 3}, {Unit: "week", Year: 2026}} {
		if _, err := s.Period(t.Context(), p); !errors.Is(err, ErrInvalidPeriod) {
			t.Errorf("Period(%+v) err = %v", p, err)
		}
	}
}

func TestStatsSplitsCombinedPlatforms(t *testing.T) {
	f := newStatsFixture(t)
	movie := f.work("movie", 100, nil, nil, nil, nil)
	f.round(movie, 1, "2026-12-02", 8, "Apple TV+,극장")
	got, err := (&StatsReader{DB: f.conn}).Period(t.Context(), mustMonth(t, 2026, 12))
	if err != nil {
		t.Fatal(err)
	}
	want := []PlatformBucket{{"Apple TV+", 1}, {"극장", 1}}
	if !reflect.DeepEqual(got.Platforms, want) {
		t.Fatalf("platforms = %+v", got.Platforms)
	}
}

func TestStatsPeriod(t *testing.T) {
	f := newStatsFixture(t)
	s := &StatsReader{DB: f.conn}
	ctx := t.Context()

	movie := f.work("movie", 120, nil, nil, nil, nil)
	f.round(movie, 1, "2026-12-01", 8, "넷플릭스") // first day: included
	f.round(movie, 2, "2026-12-15", 10, "극장")
	f.round(movie, 3, "2026-12-31", 9, "넷플릭스") // last day: included
	f.round(movie, 4, "2027-01-01", 6, "극장")   // next month's first day: excluded
	f.round(movie, 5, "2026-11-30", 6, "극장")   // previous month: excluded

	zeroMovie := f.work("movie", 0, nil, nil, nil, nil) // TMDB 0 = unknown, not 0 minutes
	f.round(zeroMovie, 1, "2026-12-10", nil, nil)
	tv := f.work("tv", nil, 8, 50, nil, nil)
	f.round(tv, 1, "2026-12-10", 7, "디즈니+")
	tvHalf := f.work("tv", nil, 10, nil, nil, nil) // episode runtime missing: unknown
	f.round(tvHalf, 1, "2026-12-11", 3, nil)
	yt := f.work("youtube", nil, nil, nil, 754, nil)
	f.round(yt, 1, "2026-12-20", 1, nil) // no platform: youtube is not "unrecorded"
	ytUnknown := f.work("youtube", nil, nil, nil, nil, nil)
	f.round(ytUnknown, 1, "2026-12-20", nil, nil)
	book := f.work("book", nil, nil, nil, nil, 320)
	f.round(book, 1, "2026-12-05", 9, nil)
	f.round(book, 2, "2026-12-25", nil, nil)
	bookUnknown := f.work("book", nil, nil, nil, nil, nil)
	f.round(bookUnknown, 1, "2026-12-06", nil, nil)
	undated := f.work("movie", 100, nil, nil, nil, nil)
	f.round(undated, 1, nil, 10, "극장") // no finish date: in no period

	// Round 1 created by the entry trigger counts once; the entry itself is not read.
	trig := f.work("movie", 90, nil, nil, nil, nil)
	if _, err := f.conn.Exec(`UPDATE entries SET status = 'done', rating = 4, finished_at = '2026-12-31', platform = '왓챠' WHERE work_id = ?`, trig); err != nil {
		t.Fatal(err)
	}

	got, err := s.Period(ctx, mustMonth(t, 2026, 12))
	if err != nil {
		t.Fatal(err)
	}
	if got.Period != "2026-12" || got.Unit != "month" || got.From != "2026-12-01" || got.To != "2027-01-01" {
		t.Fatalf("period = %s %s [%s, %s)", got.Period, got.Unit, got.From, got.To)
	}
	// movie 3 + zeroMovie 1 + trig 1 = 5; tv 2; youtube 2; book 3.
	if got.Rounds != 12 || got.Works != 9 {
		t.Fatalf("rounds/works = %d/%d; want 12/9", got.Rounds, got.Works)
	}
	wantTypes := []TypeStats{
		{Type: "movie", Rounds: 5, Works: 3, TimeSec: (3*120 + 90) * 60, TimeUnknown: 1},
		{Type: "tv", Rounds: 2, Works: 2, TimeSec: 8 * 50 * 60, TimeUnknown: 1},
		{Type: "youtube", Rounds: 2, Works: 2, TimeSec: 754, TimeUnknown: 1},
		{Type: "book", Rounds: 3, Works: 2, Pages: 640, PagesUnknown: 1},
	}
	if !reflect.DeepEqual(got.ByType, wantTypes) {
		t.Fatalf("byType = %+v\nwant %+v", got.ByType, wantTypes)
	}
	if got.TimeSec != (3*120+90)*60+8*50*60+754 || got.TimeUnknown != 3 || got.Pages != 640 || got.PagesUnknown != 1 {
		t.Fatalf("totals = time %d (%d unknown), pages %d (%d unknown)", got.TimeSec, got.TimeUnknown, got.Pages, got.PagesUnknown)
	}
	if len(got.Trend) != 31 || got.Trend[0] != (TrendBucket{"2026-12-01", 1}) || got.Trend[30] != (TrendBucket{"2026-12-31", 2}) ||
		got.Trend[9] != (TrendBucket{"2026-12-10", 2}) || got.Trend[1].Rounds != 0 {
		t.Fatalf("trend = %+v", got.Trend)
	}
	var trendSum int64
	for _, b := range got.Trend {
		trendSum += b.Rounds
	}
	if trendSum != got.Rounds {
		t.Fatalf("trend sum %d != rounds %d", trendSum, got.Rounds)
	}
	wantRatings := map[int64]int64{1: 1, 3: 1, 4: 1, 7: 1, 8: 1, 9: 2, 10: 1}
	for _, b := range got.Ratings {
		if b.Rounds != wantRatings[b.Rating] {
			t.Fatalf("ratings = %+v", got.Ratings)
		}
	}
	if len(got.Ratings) != 10 || got.Unrated != 4 {
		t.Fatalf("ratings len %d, unrated %d; want 10, 4", len(got.Ratings), got.Unrated)
	}
	wantPlatforms := []PlatformBucket{{"넷플릭스", 2}, {"극장", 1}, {"디즈니+", 1}, {"왓챠", 1}}
	if !reflect.DeepEqual(got.Platforms, wantPlatforms) || got.PlatformUnknown != 2 {
		t.Fatalf("platforms = %+v, unknown %d", got.Platforms, got.PlatformUnknown)
	}
	if got.UndatedAllTime != 1 {
		t.Fatalf("undated = %d", got.UndatedAllTime)
	}

	// Neighbouring months pick up exactly the boundary rounds.
	nov, err := s.Period(ctx, mustMonth(t, 2026, 11))
	if err != nil {
		t.Fatal(err)
	}
	jan, err := s.Period(ctx, mustMonth(t, 2027, 1))
	if err != nil {
		t.Fatal(err)
	}
	if nov.Rounds != 1 || len(nov.Trend) != 30 || nov.Trend[29].Rounds != 1 || jan.Rounds != 1 || jan.Trend[0].Rounds != 1 {
		t.Fatalf("nov %d (%d days), jan %d", nov.Rounds, len(nov.Trend), jan.Rounds)
	}

	// Year view: monthly buckets, year boundary.
	f.round(movie, 6, "2025-12-31", nil, nil)
	f.round(movie, 7, "2026-01-01", nil, nil)
	year, err := s.Period(ctx, Period{Unit: PeriodYear, Year: 2026})
	if err != nil {
		t.Fatal(err)
	}
	if year.Period != "2026" || year.From != "2026-01-01" || year.To != "2027-01-01" || len(year.Trend) != 12 {
		t.Fatalf("year = %s [%s, %s) %d buckets", year.Period, year.From, year.To, len(year.Trend))
	}
	if year.Rounds != 14 || year.Trend[0] != (TrendBucket{"2026-01", 1}) || year.Trend[10] != (TrendBucket{"2026-11", 1}) || year.Trend[11] != (TrendBucket{"2026-12", 12}) {
		t.Fatalf("year rounds %d trend %+v", year.Rounds, year.Trend)
	}
	if prev, _ := s.Period(ctx, Period{Unit: PeriodYear, Year: 2025}); prev.Rounds != 1 || prev.Trend[11].Rounds != 1 {
		t.Fatalf("2025 = %d", prev.Rounds)
	}

	// Empty period: zeros with the full shape.
	empty, err := s.Period(ctx, mustMonth(t, 2030, 2))
	if err != nil {
		t.Fatal(err)
	}
	if empty.Rounds != 0 || len(empty.ByType) != 4 || len(empty.Trend) != 28 || len(empty.Ratings) != 10 || empty.Platforms == nil ||
		len(empty.Platforms) != 0 || empty.UndatedAllTime != 1 {
		t.Fatalf("empty = %+v", empty)
	}
}

func TestStatsUsesWatchedDateOnlyAndExcludesUndated(t *testing.T) {
	f := newStatsFixture(t)
	s := &StatsReader{DB: f.conn}
	ctx := t.Context()

	// Created and updated in 2026-12, released in 2024-01, started in 2026-11, watched in 2025-07.
	watchedPast := f.work("movie", 110, nil, nil, nil, nil)
	if _, err := f.conn.Exec(`UPDATE works SET release_date = '2024-01-10', created_at = '2026-12-08T00:00:00.000Z', updated_at = '2026-12-08T00:00:00.000Z' WHERE id = ?`, watchedPast); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec(`UPDATE entries SET status = 'done', rating = 9, started_at = '2026-11-01', finished_at = '2025-07-15', created_at = '2026-12-08T00:00:00.000Z', updated_at = '2026-12-08T00:00:00.000Z' WHERE work_id = ?`, watchedPast); err != nil {
		t.Fatal(err)
	}

	// Done work created in 2026-12 with no watched date (NULL) and another with blank finished_at.
	noDate := f.work("movie", 100, nil, nil, nil, nil)
	if _, err := f.conn.Exec(`UPDATE entries SET status = 'done', rating = 8, started_at = '2026-12-01', finished_at = NULL, created_at = '2026-12-08T00:00:00.000Z', updated_at = '2026-12-08T00:00:00.000Z' WHERE work_id = ?`, noDate); err != nil {
		t.Fatal(err)
	}
	blankDate := f.work("movie", 95, nil, nil, nil, nil)
	f.round(blankDate, 1, "", 7, nil)

	// Creation month/year must not count any of them.
	dec2026, err := s.Period(ctx, mustMonth(t, 2026, 12))
	if err != nil {
		t.Fatal(err)
	}
	if dec2026.Rounds != 0 || dec2026.Works != 0 || dec2026.UndatedAllTime != 2 {
		t.Fatalf("2026-12 = %+v; want 0 rounds, 2 undated", dec2026)
	}
	y2026, err := s.Period(ctx, Period{Unit: PeriodYear, Year: 2026})
	if err != nil {
		t.Fatal(err)
	}
	if y2026.Rounds != 0 || y2026.UndatedAllTime != 2 {
		t.Fatalf("2026 = %+v; want 0 rounds, 2 undated", y2026)
	}

	// Watched month and year count only the round with finished_at = 2025-07-15.
	jul2025, err := s.Period(ctx, mustMonth(t, 2025, 7))
	if err != nil {
		t.Fatal(err)
	}
	if jul2025.Rounds != 1 || jul2025.Works != 1 || jul2025.Trend[14] != (TrendBucket{"2025-07-15", 1}) || jul2025.UndatedAllTime != 2 {
		t.Fatalf("2025-07 = %+v", jul2025)
	}
	y2025, err := s.Period(ctx, Period{Unit: PeriodYear, Year: 2025})
	if err != nil {
		t.Fatal(err)
	}
	if y2025.Rounds != 1 || y2025.Trend[6] != (TrendBucket{"2025-07", 1}) || y2025.UndatedAllTime != 2 {
		t.Fatalf("2025 = %+v", y2025)
	}
}
