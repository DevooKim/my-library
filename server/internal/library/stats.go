package library

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sort"
	"time"

	"my-library/server/internal/db"
)

// ErrInvalidPeriod rejects a period outside the supported calendar range.
var ErrInvalidPeriod = errors.New("invalid period")

// Period bounds. The exclusive end must stay a four-digit year so that
// YYYY-MM-DD string comparison keeps calendar order.
const (
	MinStatsYear = 1000
	MaxStatsYear = 9998
)

// Period units.
const (
	PeriodMonth = "month"
	PeriodYear  = "year"
)

// Period is one calendar month or year: From <= finished_at < To (dates, To excluded).
type Period struct {
	Unit  string // PeriodMonth or PeriodYear
	Year  int
	Month int // 1..12 for PeriodMonth, 0 for PeriodYear
}

// MonthPeriod validates and returns one calendar month.
func MonthPeriod(year, month int) (Period, error) {
	if year < MinStatsYear || year > MaxStatsYear || month < 1 || month > 12 {
		return Period{}, fmt.Errorf("%w: month %04d-%02d", ErrInvalidPeriod, year, month)
	}
	return Period{Unit: PeriodMonth, Year: year, Month: month}, nil
}

// YearPeriod validates and returns one calendar year.
func YearPeriod(year int) (Period, error) {
	if year < MinStatsYear || year > MaxStatsYear {
		return Period{}, fmt.Errorf("%w: year %d", ErrInvalidPeriod, year)
	}
	return Period{Unit: PeriodYear, Year: year}, nil
}

func (p Period) valid() bool {
	switch p.Unit {
	case PeriodMonth:
		_, err := MonthPeriod(p.Year, p.Month)
		return err == nil
	case PeriodYear:
		_, err := YearPeriod(p.Year)
		return err == nil && p.Month == 0
	}
	return false
}

func (p Period) start() time.Time {
	if p.Unit == PeriodYear {
		return time.Date(p.Year, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	return time.Date(p.Year, time.Month(p.Month), 1, 0, 0, 0, 0, time.UTC)
}

func (p Period) end() time.Time {
	if p.Unit == PeriodYear {
		return p.start().AddDate(1, 0, 0)
	}
	return p.start().AddDate(0, 1, 0)
}

// Label is "2026-12" for a month and "2026" for a year.
func (p Period) Label() string {
	if p.Unit == PeriodYear {
		return fmt.Sprintf("%04d", p.Year)
	}
	return fmt.Sprintf("%04d-%02d", p.Year, p.Month)
}

// From is the first date in the period.
func (p Period) From() string { return p.start().Format(time.DateOnly) }

// To is the first date after the period (excluded).
func (p Period) To() string { return p.end().Format(time.DateOnly) }

// TypeStats counts one work type. Time is known seconds only; books report pages.
type TypeStats struct {
	Type         string `json:"type" enum:"movie,tv,youtube,book"`
	Rounds       int64  `json:"rounds" doc:"Rounds finished in the period."`
	Works        int64  `json:"works" doc:"Distinct works among those rounds."`
	TimeSec      int64  `json:"timeSec" doc:"Known time, once per round: movie runtime, TV episodeCount × episodeRuntime, YouTube duration. 0 for books."`
	TimeUnknown  int64  `json:"timeUnknown" doc:"Rounds left out of timeSec because the length is missing or 0 (not books)."`
	Pages        int64  `json:"pages" doc:"Known book pages, once per round."`
	PagesUnknown int64  `json:"pagesUnknown" doc:"Book rounds left out of pages."`
}

// TrendBucket is one day (month view) or month (year view).
type TrendBucket struct {
	Bucket string `json:"bucket" doc:"YYYY-MM-DD in a month period, YYYY-MM in a year period."`
	Rounds int64  `json:"rounds"`
}

// RatingBucket counts rounds with one rating (1..10 = 0.5..5 stars).
type RatingBucket struct {
	Rating int64 `json:"rating" minimum:"1" maximum:"10"`
	Rounds int64 `json:"rounds"`
}

// PlatformBucket counts rounds with one platform, exactly as stored.
type PlatformBucket struct {
	Platform string `json:"platform"`
	Rounds   int64  `json:"rounds"`
}

// Stats summarizes the rounds finished in one period. Every number is computed in SQL
// from rounds joined to works; entries is not read, so nothing is counted twice.
type Stats struct {
	Period          string           `json:"period" doc:"2026-12 or 2026."`
	Unit            string           `json:"unit" enum:"month,year"`
	From            string           `json:"from" format:"date" doc:"First date in the period."`
	To              string           `json:"to" format:"date" doc:"First date after the period (excluded)."`
	Rounds          int64            `json:"rounds"`
	Works           int64            `json:"works"`
	TimeSec         int64            `json:"timeSec"`
	TimeUnknown     int64            `json:"timeUnknown"`
	Pages           int64            `json:"pages"`
	PagesUnknown    int64            `json:"pagesUnknown"`
	ByType          []TypeStats      `json:"byType" nullable:"false" doc:"Always movie, tv, youtube, book in that order."`
	Trend           []TrendBucket    `json:"trend" nullable:"false" doc:"Every day (month) or month (year) of the period, zeros included."`
	Ratings         []RatingBucket   `json:"ratings" nullable:"false" doc:"Ratings 1..10, zeros included."`
	Unrated         int64            `json:"unrated" doc:"Rounds in the period without a rating (not in ratings)."`
	Platforms       []PlatformBucket `json:"platforms" nullable:"false" doc:"Most rounds first."`
	PlatformUnknown int64            `json:"platformUnknown" doc:"Movie and TV rounds in the period without a platform. YouTube and book rounds without one are not counted."`
	UndatedAllTime  int64            `json:"undatedAllTime" doc:"Rounds without a finish date in the whole library; they belong to no period."`
}

// StatsReader computes statistics from one SQLite database. AI reports reuse it.
type StatsReader struct {
	DB *sql.DB
}

var statsTypes = []string{"movie", "tv", "youtube", "book"}

// Period computes the statistics of p inside one read transaction (one snapshot).
func (s *StatsReader) Period(ctx context.Context, p Period) (Stats, error) {
	if !p.valid() {
		return Stats{}, fmt.Errorf("%w: %+v", ErrInvalidPeriod, p)
	}
	var out Stats
	err := s.snapshot(ctx, func(q *db.Queries) error {
		var err error
		out, err = readStats(ctx, q, p)
		return err
	})
	return out, err
}

// snapshot runs read inside one read transaction, so every query sees the same data.
func (s *StatsReader) snapshot(ctx context.Context, read func(*db.Queries) error) error {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("stats connection: %w", err)
	}
	defer conn.Close()
	// A deferred BEGIN reads one snapshot without taking the writer lock (_txlock=immediate
	// applies to BeginTx only).
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return fmt.Errorf("begin stats: %w", err)
	}
	defer func() {
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil {
			// Never hand an open transaction back to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	return read(db.New(conn))
}

func readStats(ctx context.Context, q *db.Queries, p Period) (Stats, error) {
	from, to := p.From(), p.To()
	out := Stats{Period: p.Label(), Unit: p.Unit, From: from, To: to}

	types, err := q.StatsByType(ctx, db.StatsByTypeParams{FromDate: &from, ToDate: &to})
	if err != nil {
		return Stats{}, fmt.Errorf("stats by type: %w", err)
	}
	byType := make(map[string]db.StatsByTypeRow, len(types))
	for _, row := range types {
		byType[row.Type] = row
	}
	out.ByType = make([]TypeStats, len(statsTypes))
	for i, t := range statsTypes {
		row := byType[t]
		out.ByType[i] = TypeStats{Type: t, Rounds: row.Rounds, Works: row.Works, TimeSec: row.TimeSec,
			TimeUnknown: row.TimeUnknown, Pages: row.Pages, PagesUnknown: row.PagesUnknown}
		out.Rounds += row.Rounds
		out.Works += row.Works // a work has one type, so per-type distinct counts add up
		out.TimeSec += row.TimeSec
		out.TimeUnknown += row.TimeUnknown
		out.Pages += row.Pages
		out.PagesUnknown += row.PagesUnknown
	}

	counts := map[string]int64{}
	if p.Unit == PeriodYear {
		rows, err := q.StatsByMonth(ctx, db.StatsByMonthParams{FromDate: &from, ToDate: &to})
		if err != nil {
			return Stats{}, fmt.Errorf("stats by month: %w", err)
		}
		for _, row := range rows {
			counts[row.Bucket] = row.Rounds
		}
		for d := p.start(); d.Before(p.end()); d = d.AddDate(0, 1, 0) {
			key := d.Format("2006-01")
			out.Trend = append(out.Trend, TrendBucket{Bucket: key, Rounds: counts[key]})
		}
	} else {
		rows, err := q.StatsByDay(ctx, db.StatsByDayParams{FromDate: &from, ToDate: &to})
		if err != nil {
			return Stats{}, fmt.Errorf("stats by day: %w", err)
		}
		for _, row := range rows {
			counts[row.Bucket] = row.Rounds
		}
		for d := p.start(); d.Before(p.end()); d = d.AddDate(0, 0, 1) {
			key := d.Format(time.DateOnly)
			out.Trend = append(out.Trend, TrendBucket{Bucket: key, Rounds: counts[key]})
		}
	}

	ratings, err := q.StatsByRating(ctx, db.StatsByRatingParams{FromDate: &from, ToDate: &to})
	if err != nil {
		return Stats{}, fmt.Errorf("stats by rating: %w", err)
	}
	out.Ratings = make([]RatingBucket, 10)
	for i := range out.Ratings {
		out.Ratings[i].Rating = int64(i + 1)
	}
	for _, row := range ratings {
		switch {
		case row.Rating == nil:
			out.Unrated = row.Rounds
		case *row.Rating >= 1 && *row.Rating <= 10:
			out.Ratings[*row.Rating-1].Rounds = row.Rounds
		}
	}

	platforms, err := q.StatsByPlatform(ctx, db.StatsByPlatformParams{FromDate: &from, ToDate: &to})
	if err != nil {
		return Stats{}, fmt.Errorf("stats by platform: %w", err)
	}
	out.Platforms, out.PlatformUnknown = platformBuckets(platforms)

	if out.UndatedAllTime, err = q.CountUndatedRounds(ctx); err != nil {
		return Stats{}, fmt.Errorf("count undated rounds: %w", err)
	}
	return out, nil
}

// platformBuckets splits comma-joined multi-select values. A single stored name keeps SQL order.
func platformBuckets(rows []db.StatsByPlatformRow) ([]PlatformBucket, int64) {
	var unknown int64
	split := false
	acc := map[string]int64{}
	order := make([]string, 0)
	for _, row := range rows {
		if row.Platform == nil {
			unknown += row.Rounds
			continue
		}
		names := SplitStoredPlatforms(*row.Platform)
		if len(names) != 1 {
			split = true
		}
		for _, name := range names {
			if _, ok := acc[name]; !ok {
				order = append(order, name)
			}
			acc[name] += row.Rounds
		}
	}
	if split {
		sort.Slice(order, func(i, j int) bool {
			if acc[order[i]] != acc[order[j]] {
				return acc[order[i]] > acc[order[j]]
			}
			return order[i] < order[j]
		})
	}
	out := make([]PlatformBucket, 0, len(order))
	for _, name := range order {
		out = append(out, PlatformBucket{Platform: name, Rounds: acc[name]})
	}
	return out, unknown
}
