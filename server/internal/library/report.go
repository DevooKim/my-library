package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
)

// Report bounds. Every number in a report is computed by SQL (StatsReader);
// the model only writes sentences about a snapshot it is given.
const (
	reportTopTags  = 8
	reportTopWorks = 6 // background posters; the first three go to the model
	reportLowWorks = 3
	reportReviews  = 20
	reportList     = 200
)

// Report scheduling. Variables for tests.
var (
	// ReportTickEvery is how often the scheduler checks for a missing report.
	ReportTickEvery = time.Hour
	// ReportRetryAfter keeps a failed period from calling the model again on
	// every tick (each call costs money). Kept in memory: a restart retries.
	ReportRetryAfter = 6 * time.Hour
	// ReportTimeout bounds one generation (both attempts and the snapshot).
	ReportTimeout = 4 * time.Minute
)

// ErrReportNotFound means no report is stored for the period.
var ErrReportNotFound = errors.New("report not found")

// ErrReportBusy means another report is being made right now.
var ErrReportBusy = errors.New("report generation already running")

var (
	reportPrompt = llm.MustPrompt("report", 1)
	reportSchema = llm.MustSchema("report", `{
		"type": "object",
		"properties": {
			"headline": {"type": "string", "minLength": 1, "maxLength": 60},
			"persona": {"type": "string", "minLength": 1, "maxLength": 40},
			"summary": {"type": "string", "minLength": 1, "maxLength": 600},
			"highlights": {"type": "array", "minItems": 1, "maxItems": 4, "items": {"type": "string", "minLength": 1, "maxLength": 160}},
			"keywords": {"type": "array", "maxItems": 6, "items": {"type": "string", "minLength": 1, "maxLength": 20}}
		},
		"required": ["headline", "persona", "summary", "highlights", "keywords"],
		"additionalProperties": false
	}`)
)

// ReportWork is one work finished in the period, as the report card shows it.
type ReportWork struct {
	ID          string  `json:"id"`
	Type        string  `json:"type" enum:"movie,tv,youtube,book"`
	Title       string  `json:"title"`
	Year        *int    `json:"year,omitempty"`
	Rating      *int64  `json:"rating,omitempty" minimum:"1" maximum:"10" doc:"Best (topWorks) or lowest (lowWorks) round rating in the period; absent when unrated."`
	PosterURL   *string `json:"posterUrl,omitempty" doc:"Stored artwork only (never a remote URL)."`
	BackdropURL *string `json:"backdropUrl,omitempty"`
	Color       string  `json:"color"`
	ThumbHash   *string `json:"thumbhash,omitempty"`
}

// TagCount is one tag and how many works finished in the period carry it.
type TagCount struct {
	Name  string `json:"name"`
	Works int64  `json:"works"`
}

// ReviewExcerpt is a one-line review of a work finished in the period.
type ReviewExcerpt struct {
	WorkID string `json:"workId"`
	Title  string `json:"title"`
	Type   string `json:"type" enum:"movie,tv,youtube,book"`
	Rating *int64 `json:"rating,omitempty" minimum:"1" maximum:"10"`
	Review string `json:"review" doc:"At most 200 characters."`
}

// ReportStats is the SQL snapshot of a report: the period statistics exactly
// as StatsReader.Period returns them, plus the report extras. Every number on
// the report card is read from here.
type ReportStats struct {
	Stats
	Rated     int64           `json:"rated" doc:"Rounds with a rating."`
	AvgStars  *float64        `json:"avgStars,omitempty" doc:"Average round rating in stars, one decimal (SQL). Absent when no round is rated."`
	HighRated int64           `json:"highRated" doc:"Rounds rated 4.5 stars or higher."`
	TopTags   []TagCount      `json:"topTags" nullable:"false"`
	TopWorks  []ReportWork    `json:"topWorks" nullable:"false" doc:"Best rated first, unrated last."`
	LowWorks  []ReportWork    `json:"lowWorks" nullable:"false" doc:"Lowest rated first; rated works only."`
	Reviews   []ReviewExcerpt `json:"reviews" nullable:"false"`
}

// Report reads the period statistics and the report extras from one snapshot.
func (s *StatsReader) Report(ctx context.Context, p Period) (ReportStats, error) {
	if !p.valid() {
		return ReportStats{}, fmt.Errorf("%w: %+v", ErrInvalidPeriod, p)
	}
	var out ReportStats
	err := s.snapshot(ctx, func(q *db.Queries) error {
		base, err := readStats(ctx, q, p)
		if err != nil {
			return err
		}
		out, err = readReportExtras(ctx, q, p, base)
		return err
	})
	return out, err
}

func readReportExtras(ctx context.Context, q *db.Queries, p Period, base Stats) (ReportStats, error) {
	from, to := p.From(), p.To()
	out := ReportStats{Stats: base, TopTags: []TagCount{}, TopWorks: []ReportWork{}, LowWorks: []ReportWork{}, Reviews: []ReviewExcerpt{}}
	sum, err := q.ReportRatingSummary(ctx, db.ReportRatingSummaryParams{FromDate: &from, ToDate: &to})
	if err != nil {
		return ReportStats{}, fmt.Errorf("report ratings: %w", err)
	}
	out.Rated, out.HighRated = sum.Rated, sum.HighRated
	if sum.Rated > 0 {
		avg := sum.AvgStars
		out.AvgStars = &avg
	}
	tags, err := q.ReportTopTags(ctx, db.ReportTopTagsParams{FromDate: &from, ToDate: &to, Limit: reportTopTags})
	if err != nil {
		return ReportStats{}, fmt.Errorf("report tags: %w", err)
	}
	for _, t := range tags {
		out.TopTags = append(out.TopTags, TagCount{Name: t.Name, Works: t.Works})
	}
	top, err := q.ReportTopWorks(ctx, db.ReportTopWorksParams{FromDate: &from, ToDate: &to, Limit: reportTopWorks})
	if err != nil {
		return ReportStats{}, fmt.Errorf("report top works: %w", err)
	}
	for _, w := range top {
		out.TopWorks = append(out.TopWorks, reportWork(w.ID, w.Type, w.Title, w.ReleaseDate, w.PosterPath, w.BackdropPath, w.DominantColor, w.Thumbhash, w.Extra, w.BestRating))
	}
	low, err := q.ReportLowWorks(ctx, db.ReportLowWorksParams{FromDate: &from, ToDate: &to, Limit: reportLowWorks})
	if err != nil {
		return ReportStats{}, fmt.Errorf("report low works: %w", err)
	}
	for _, w := range low {
		out.LowWorks = append(out.LowWorks, reportWork(w.ID, w.Type, w.Title, w.ReleaseDate, w.PosterPath, w.BackdropPath, w.DominantColor, w.Thumbhash, w.Extra, w.LowRating))
	}
	reviews, err := q.ReportReviews(ctx, db.ReportReviewsParams{FromDate: &from, ToDate: &to, Limit: reportReviews})
	if err != nil {
		return ReportStats{}, fmt.Errorf("report reviews: %w", err)
	}
	for _, r := range reviews {
		out.Reviews = append(out.Reviews, ReviewExcerpt{WorkID: r.ID, Title: r.Title, Type: r.Type, Rating: rated(r.BestRating), Review: r.Review})
	}
	return out, nil
}

func rated(r int64) *int64 {
	if r < 1 || r > 10 {
		return nil
	}
	return &r
}

func reportWork(id, typ, title string, release, poster, backdrop, color, thumb *string, extra string, rating int64) ReportWork {
	w := ReportWork{ID: id, Type: typ, Title: title, Year: yearOf(release), Rating: rated(rating), Color: "#24242d", ThumbHash: thumb,
		PosterURL: ImageURL(poster), BackdropURL: ImageURL(backdrop)}
	if color != nil {
		w.Color = *color
	}
	// Bundled fixture artwork is a local path; a remote URL is never shown (no hotlinks).
	var art Artwork
	if json.Unmarshal([]byte(extra), &art) == nil {
		if w.PosterURL == nil && localPath(art.PosterURL) {
			w.PosterURL = art.PosterURL
		}
		if w.BackdropURL == nil && localPath(art.BackdropURL) {
			w.BackdropURL = art.BackdropURL
		}
	}
	return w
}

func localPath(u *string) bool {
	return u != nil && strings.HasPrefix(*u, "/") && !strings.HasPrefix(*u, "//")
}

// ReportNarrative is everything the model writes. It holds no numbers of its own.
type ReportNarrative struct {
	Headline   string   `json:"headline"`
	Persona    string   `json:"persona"`
	Summary    string   `json:"summary"`
	Highlights []string `json:"highlights" nullable:"false"`
	Keywords   []string `json:"keywords" nullable:"false"`
}

// Report is one stored report.
type Report struct {
	Period        string          `json:"period" doc:"2026-11 or 2026."`
	Unit          string          `json:"unit" enum:"month,year"`
	Stats         ReportStats     `json:"stats" doc:"SQL snapshot taken when the report was made; render every number from here."`
	Narrative     ReportNarrative `json:"narrative" doc:"Sentences written by the model from the snapshot."`
	Model         string          `json:"model"`
	PromptVersion int64           `json:"promptVersion"`
	CreatedAt     string          `json:"createdAt" format:"date-time"`
	UpdatedAt     string          `json:"updatedAt" format:"date-time"`
}

// ReportSummary is one row of the report list.
type ReportSummary struct {
	Period    string `json:"period"`
	Unit      string `json:"unit" enum:"month,year"`
	Headline  string `json:"headline"`
	Rounds    int64  `json:"rounds" doc:"From the stored SQL snapshot."`
	UpdatedAt string `json:"updatedAt" format:"date-time"`
}

// ReportList is the stored reports, newest period first.
type ReportList struct {
	Availability string          `json:"availability" enum:"ready,disabled,not_configured" doc:"Whether a report can be made now."`
	Reports      []ReportSummary `json:"reports" nullable:"false"`
}

// GenerateResult answers a generate request.
type GenerateResult struct {
	State     string  `json:"state" enum:"ok,empty,failed,disabled,not_configured" doc:"empty: no round was finished in the period, so nothing was sent and nothing stored. disabled/not_configured: nothing was sent. failed: see errorKind; a stored report stays as it was."`
	ErrorKind string  `json:"errorKind,omitempty" required:"false" enum:"invalid_output,truncated,refused,canceled,timeout,rate_limited,quota,auth,bad_request,provider,network"`
	Period    string  `json:"period"`
	Report    *Report `json:"report,omitempty" doc:"The stored report after ok."`
}

// Reporter makes, stores and schedules reports. Create one per server and
// share it between the API and the scheduler: it allows one generation at a time.
type Reporter struct {
	DB  *sql.DB
	LLM *llm.Client // nil reads as disabled
	// Now and Loc decide which month and year just ended. Nil: time.Now, time.Local (TZ).
	Now func() time.Time
	Loc *time.Location

	run    sync.Mutex // held while one report is being made
	mu     sync.Mutex
	failed map[string]time.Time // period label -> last scheduled failure
}

func (r *Reporter) now() time.Time {
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	loc := r.Loc
	if loc == nil {
		loc = time.Local
	}
	return now.In(loc)
}

// Availability reports whether the model can be asked now.
func (r *Reporter) Availability() string { return availability(r.LLM) }

// List returns stored reports, newest period first.
func (r *Reporter) List(ctx context.Context) (ReportList, error) {
	out := ReportList{Availability: r.Availability(), Reports: []ReportSummary{}}
	rows, err := db.New(r.DB).ListReports(ctx, reportList)
	if err != nil {
		return ReportList{}, fmt.Errorf("list reports: %w", err)
	}
	for _, row := range rows {
		rep, err := decodeReport(row)
		if err != nil {
			return ReportList{}, err
		}
		out.Reports = append(out.Reports, ReportSummary{
			Period: rep.Period, Unit: rep.Unit, Headline: rep.Narrative.Headline, Rounds: rep.Stats.Rounds, UpdatedAt: rep.UpdatedAt,
		})
	}
	return out, nil
}

// Get returns the stored report of p, or ErrReportNotFound.
func (r *Reporter) Get(ctx context.Context, p Period) (Report, error) {
	row, err := db.New(r.DB).GetReport(ctx, p.Label())
	if errors.Is(err, sql.ErrNoRows) {
		return Report{}, ErrReportNotFound
	}
	if err != nil {
		return Report{}, fmt.Errorf("get report: %w", err)
	}
	return decodeReport(row)
}

func decodeReport(row db.Report) (Report, error) {
	rep := Report{Period: row.PeriodLabel, Unit: row.Unit, Model: row.Model, PromptVersion: row.PromptVersion, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	if err := json.Unmarshal([]byte(row.StatsJson), &rep.Stats); err != nil {
		return Report{}, fmt.Errorf("decode report stats %s: %w", row.PeriodLabel, err)
	}
	if err := json.Unmarshal([]byte(row.NarrativeJson), &rep.Narrative); err != nil {
		return Report{}, fmt.Errorf("decode report narrative %s: %w", row.PeriodLabel, err)
	}
	return rep, nil
}

// Generate makes (or remakes) the report of p: SQL snapshot first, then the
// model writes sentences, then stats and narrative are stored together.
// Nothing in works, entries or rounds is written. ErrReportBusy when another
// generation is running.
func (r *Reporter) Generate(ctx context.Context, p Period) (GenerateResult, error) {
	out := GenerateResult{State: "ok", Period: p.Label()}
	if a := r.Availability(); a != "ready" {
		out.State = a
		return out, nil
	}
	if !r.run.TryLock() {
		return out, ErrReportBusy
	}
	defer r.run.Unlock()
	ctx, cancel := context.WithTimeout(ctx, ReportTimeout)
	defer cancel()

	// The read snapshot is released before the model is called: a slow call
	// must never hold a transaction while records are being saved.
	stats, err := (&StatsReader{DB: r.DB}).Report(ctx, p)
	if err != nil {
		return out, err
	}
	if stats.Rounds == 0 {
		out.State = "empty"
		return out, nil
	}
	input, err := reportInput(stats)
	if err != nil {
		return out, err
	}
	model := r.LLM.Status().ModelBatch
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s\x00%s", reportPrompt.Name, reportPrompt.Version, model, input))
	narrative, res, err := llm.Decode(ctx, r.LLM, llm.Request{
		Prompt: reportPrompt, Profile: llm.Batch, Schema: reportSchema, Input: string(input),
	}, checkNarrative)
	if err != nil {
		var lerr *llm.Error
		if !errors.As(err, &lerr) {
			return out, err
		}
		out.State, out.ErrorKind = "failed", string(lerr.Kind)
		return out, nil
	}
	narrative = cleanNarrative(narrative)
	if res.Model != "" {
		model = res.Model
	}
	if err := r.store(ctx, p, stats, narrative, model, hex.EncodeToString(sum[:])); err != nil {
		return out, err
	}
	rep, err := r.Get(ctx, p)
	if err != nil {
		return out, err
	}
	out.Report = &rep
	return out, nil
}

func (r *Reporter) store(ctx context.Context, p Period, stats ReportStats, n ReportNarrative, model, hash string) error {
	statsJSON, err := json.Marshal(stats)
	if err != nil {
		return fmt.Errorf("encode report stats: %w", err)
	}
	narrativeJSON, err := json.Marshal(n)
	if err != nil {
		return fmt.Errorf("encode report narrative: %w", err)
	}
	id, err := randomID()
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := db.New(r.DB).UpsertReport(wctx, db.UpsertReportParams{
		ID: id, Unit: p.Unit, PeriodLabel: p.Label(), StatsJson: string(statsJSON), NarrativeJson: string(narrativeJSON),
		Model: model, PromptVersion: int64(reportPrompt.Version), InputHash: hash,
		Now: r.now().UTC().Format(db.TimestampLayout),
	}); err != nil {
		return fmt.Errorf("store report %s: %w", p.Label(), err)
	}
	return nil
}

// checkNarrative rejects blank sentences (one retry, then invalid_output).
func checkNarrative(n ReportNarrative) error {
	for _, s := range append([]string{n.Headline, n.Persona, n.Summary}, n.Highlights...) {
		if strings.TrimSpace(s) == "" {
			return errors.New("blank sentence")
		}
	}
	return nil
}

func cleanNarrative(n ReportNarrative) ReportNarrative {
	n.Headline, n.Persona, n.Summary = strings.TrimSpace(n.Headline), strings.TrimSpace(n.Persona), strings.TrimSpace(n.Summary)
	highlights := make([]string, 0, len(n.Highlights))
	for _, h := range n.Highlights {
		if h = strings.TrimSpace(h); h != "" {
			highlights = append(highlights, h)
		}
	}
	n.Highlights = highlights
	keywords := make([]string, 0, len(n.Keywords))
	seen := map[string]bool{}
	for _, k := range n.Keywords {
		k = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(k), "#"))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		keywords = append(keywords, k)
	}
	n.Keywords = keywords
	return n
}

// reportInput is the model's only input: numbers already computed by SQL,
// formatted the way the card shows them, and the period's own words (titles,
// tags, reviews) as data.
func reportInput(s ReportStats) ([]byte, error) {
	type typeRow struct {
		Type   string `json:"type"`
		Rounds int64  `json:"rounds"`
		Works  int64  `json:"works"`
		Time   string `json:"time,omitempty"`
		Pages  int64  `json:"pages,omitempty"`
	}
	type ratingRow struct {
		Stars  string `json:"stars"`
		Rounds int64  `json:"rounds"`
	}
	type work struct {
		Title string  `json:"title"`
		Type  string  `json:"type"`
		Year  *int    `json:"year"`
		Stars *string `json:"stars"`
	}
	type review struct {
		Title  string  `json:"title"`
		Type   string  `json:"type"`
		Stars  *string `json:"stars"`
		Review string  `json:"review"`
	}
	stars := func(r *int64) *string {
		if r == nil {
			return nil
		}
		v := fmt.Sprintf("%.1f", float64(*r)/2)
		return &v
	}
	var types []typeRow
	for _, t := range s.ByType {
		if t.Rounds == 0 {
			continue
		}
		row := typeRow{Type: t.Type, Rounds: t.Rounds, Works: t.Works, Pages: t.Pages}
		if t.Type != "book" {
			row.Time = FormatDuration(t.TimeSec)
		}
		types = append(types, row)
	}
	var ratings []ratingRow
	for i := len(s.Ratings) - 1; i >= 0; i-- {
		if b := s.Ratings[i]; b.Rounds > 0 {
			ratings = append(ratings, ratingRow{Stars: *stars(&b.Rating), Rounds: b.Rounds})
		}
	}
	toWork := func(w ReportWork) work {
		return work{Title: w.Title, Type: w.Type, Year: w.Year, Stars: stars(w.Rating)}
	}
	var best, low []work
	shown := map[string]bool{}
	for _, w := range s.TopWorks {
		if w.Rating != nil && len(best) < 3 {
			best = append(best, toWork(w))
			shown[w.ID] = true
		}
	}
	for _, w := range s.LowWorks {
		if !shown[w.ID] && len(low) < 2 {
			low = append(low, toWork(w))
		}
	}
	var reviews []review
	for _, r := range s.Reviews {
		reviews = append(reviews, review{Title: r.Title, Type: r.Type, Stars: stars(r.Rating), Review: r.Review})
	}
	var avg *string
	if s.AvgStars != nil {
		v := fmt.Sprintf("%.1f", *s.AvgStars)
		avg = &v
	}
	platforms := s.Platforms
	if len(platforms) > 3 {
		platforms = platforms[:3]
	}
	b, err := json.Marshal(map[string]any{
		"period": PeriodTitle(s.Period),
		"unit":   s.Unit,
		"numbers": map[string]any{
			"rounds":    s.Rounds,
			"works":     s.Works,
			"time":      FormatDuration(s.TimeSec),
			"pages":     s.Pages,
			"rated":     s.Rated,
			"avgStars":  avg,
			"highRated": s.HighRated,
		},
		"byType":    nonNilSlice(types),
		"ratings":   nonNilSlice(ratings),
		"platforms": platforms,
		"topTags":   s.TopTags,
		"bestWorks": nonNilSlice(best),
		"lowWorks":  nonNilSlice(low),
		"reviews":   nonNilSlice(reviews),
	})
	if err != nil {
		return nil, fmt.Errorf("encode report input: %w", err)
	}
	return b, nil
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// FormatDuration renders known seconds like the stats screen: "31시간 20분".
func FormatDuration(sec int64) string {
	if sec <= 0 {
		return "0분"
	}
	minutes := (sec + 30) / 60
	if minutes == 0 {
		return "1분 미만"
	}
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d분", m)
	case m == 0:
		return fmt.Sprintf("%d시간", h)
	}
	return fmt.Sprintf("%d시간 %d분", h, m)
}

// PeriodTitle renders "2026-11" as "2026년 11월" and "2026" as "2026년".
func PeriodTitle(label string) string {
	if utf8.RuneCountInString(label) == 4 {
		return label + "년"
	}
	var y, m int
	if _, err := fmt.Sscanf(label, "%04d-%02d", &y, &m); err != nil {
		return label
	}
	return fmt.Sprintf("%d년 %d월", y, m)
}

// Due lists the periods the scheduler owes at now: the month that just ended
// and the year that just ended, in the local time zone.
func (r *Reporter) Due() []Period {
	now := r.now()
	prev := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -1, 0)
	var out []Period
	if p, err := MonthPeriod(prev.Year(), int(prev.Month())); err == nil {
		out = append(out, p)
	}
	if p, err := YearPeriod(now.Year() - 1); err == nil {
		out = append(out, p)
	}
	return out
}

// Tick makes the reports that are due and missing: after the 1st of a month
// the previous month, after January 1 the previous year. It is idempotent: a
// stored report is never remade here, a period without finished rounds makes
// no call, and a failed period waits ReportRetryAfter. Disabled or
// unconfigured AI returns at once without touching the provider.
func (r *Reporter) Tick(ctx context.Context) {
	if r == nil || r.Availability() != "ready" {
		return
	}
	q := db.New(r.DB)
	for _, p := range r.Due() {
		if ctx.Err() != nil {
			return
		}
		label := p.Label()
		n, err := q.CountReport(ctx, label)
		if err != nil {
			log.Printf("report %s: %v", label, err)
			continue
		}
		if n > 0 || r.waiting(label) {
			continue
		}
		res, err := r.Generate(ctx, p)
		switch {
		case errors.Is(err, ErrReportBusy):
			continue // a manual generation is running; the next tick checks again
		case err != nil:
			r.markFailed(label)
			log.Printf("report %s: %v", label, err)
		case res.State == "failed":
			r.markFailed(label)
			log.Printf("report %s: failed (%s)", label, res.ErrorKind)
		case res.State == "ok":
			log.Printf("report %s: made", label)
		}
	}
}

func (r *Reporter) waiting(label string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.failed[label]
	return ok && r.now().Sub(at) < ReportRetryAfter
}

func (r *Reporter) markFailed(label string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed == nil {
		r.failed = map[string]time.Time{}
	}
	r.failed[label] = r.now()
}

// Run ticks now and then every ReportTickEvery until ctx ends.
func (r *Reporter) Run(ctx context.Context) {
	t := time.NewTicker(ReportTickEvery)
	defer t.Stop()
	for {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
