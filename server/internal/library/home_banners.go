package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
)

const (
	homeBannerMax       = 5
	homeBannerNoteRunes = 80
	homeBannerSlotHours = 6
)

// HomeBannerTickEvery is how often the background scheduler checks whether
// the current time slot's banners have been pre-generated. A variable for tests.
var HomeBannerTickEvery = 30 * time.Minute

var homeBannerPrompt = llm.MustPrompt("home_banner", 2)

// HomeBannerTarget is where a banner leads.
type HomeBannerTarget struct {
	Kind   string  `json:"kind" enum:"work,stats,curator"`
	WorkID *string `json:"workId,omitempty"`
	Period *string `json:"period,omitempty" doc:"YYYY-MM for kind stats."`
}

// HomeBanner is one slide of the home banner.
type HomeBanner struct {
	ID          string           `json:"id"`
	Kind        string           `json:"kind" enum:"recent,in_progress,wishlist,favorite,anniversary,ai_pick,ai_revisit,ai_note"`
	Source      string           `json:"source" enum:"rule,ai"`
	Eyebrow     string           `json:"eyebrow"`
	Title       string           `json:"title"`
	Note        *string          `json:"note,omitempty"`
	Meta        *string          `json:"meta,omitempty"`
	Rating      *int64           `json:"rating,omitempty" minimum:"1" maximum:"10"`
	Color       string           `json:"color"`
	BackdropURL *string          `json:"backdropUrl,omitempty"`
	PosterURL   *string          `json:"posterUrl,omitempty"`
	Target      HomeBannerTarget `json:"target"`
}

// HomeBannerSet is the list of slides for the current time slot.
type HomeBannerSet struct {
	Items     []HomeBanner `json:"items" nullable:"false"`
	Slot      string       `json:"slot" doc:"Local date and six-hour slot, for example 2026-12-07T12."`
	AISourced bool         `json:"aiSourced"`
}

type storedAIBanner struct {
	Kind    string `json:"kind"`
	WorkID  string `json:"workId"`
	Eyebrow string `json:"eyebrow"`
	Note    string `json:"note"`
}

type aiBannerOutput struct {
	Items []storedAIBanner `json:"items"`
}

// HomeBanners builds the home banner: live rule-based slides that rotate with
// each time slot, plus one or two AI captions pre-generated in advance by Run.
type HomeBanners struct {
	curator *Curator
	now     func() time.Time
	loc     *time.Location
	shuffle func(n int, swap func(i, j int))
	ctx     context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	running chan struct{}
	retryAt time.Time
}

func NewHomeBanners(c *Curator, now func() time.Time, loc *time.Location) *HomeBanners {
	if now == nil {
		now = time.Now
	}
	if loc == nil {
		loc = time.Local
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &HomeBanners{curator: c, now: now, loc: loc, shuffle: rand.Shuffle, ctx: ctx, cancel: cancel}
}

func (b *HomeBanners) Close() {
	b.cancel()
	b.mu.Lock()
	done := b.running
	b.mu.Unlock()
	if done != nil {
		<-done
	}
}

func bannerSlotKey(now time.Time) string {
	return fmt.Sprintf("%sT%02d", now.Format(time.DateOnly), now.Hour()/homeBannerSlotHours*homeBannerSlotHours)
}

func bannerSlotIndex(now time.Time) int {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400
	return int(day)*(24/homeBannerSlotHours) + now.Hour()/homeBannerSlotHours
}

func timeOfDay(hour int) string {
	switch hour / homeBannerSlotHours {
	case 0:
		return "새벽"
	case 1:
		return "아침"
	case 2:
		return "오후"
	default:
		return "저녁"
	}
}

// Run pre-generates AI banners on startup and periodically on each time slot
// rollover so home visits serve ready-made banners immediately. Disabled or
// unconfigured AI makes every tick a no-op.
func (b *HomeBanners) Run(ctx context.Context) {
	t := time.NewTicker(HomeBannerTickEvery)
	defer t.Stop()
	for {
		b.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick pre-generates the current slot's AI banners when missing or stale.
func (b *HomeBanners) Tick(ctx context.Context) {
	if b.curator == nil || b.curator.LLM == nil {
		return
	}
	if st := b.curator.LLM.Status(); !st.Enabled || !st.Configured {
		return
	}
	now := b.now().In(b.loc)
	slotKey := bannerSlotKey(now)
	q := db.New(b.curator.DB)

	b.mu.Lock()
	if b.running != nil || now.Before(b.retryAt) || b.ctx.Err() != nil || ctx.Err() != nil {
		b.mu.Unlock()
		return
	}
	if row, err := q.GetHomeBanners(ctx); err == nil && row.LocalDate == slotKey {
		var saved []storedAIBanner
		if json.Unmarshal([]byte(row.ItemsJson), &saved) == nil && checkAIBannerText(saved) == nil {
			b.mu.Unlock()
			return
		}
	}
	b.running = make(chan struct{})
	b.mu.Unlock()

	b.runRefresh(ctx, q, now, slotKey)
}

func pickAt[T any](pool []T, n int) T {
	return pool[((n%len(pool))+len(pool))%len(pool)]
}

func clipLine(text string, max int) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return text
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func bannerMeta(w Work) *string {
	parts := []string{}
	if w.ReleaseDate != nil && len(*w.ReleaseDate) >= 4 {
		parts = append(parts, (*w.ReleaseDate)[:4])
	}
	parts = append(parts, w.Creators...)
	return strPtr(strings.Join(parts, " · "))
}

func bannerFor(kind, source, eyebrow string, w Work, note *string) HomeBanner {
	id := w.ID
	return HomeBanner{
		ID: kind + ":" + w.ID, Kind: kind, Source: source, Eyebrow: eyebrow, Title: w.Title, Note: note, Meta: bannerMeta(w),
		Rating: w.Rating, Color: w.Color, BackdropURL: w.BackdropURL, PosterURL: w.PosterURL,
		Target: HomeBannerTarget{Kind: "work", WorkID: &id},
	}
}

func season(m time.Month) string {
	switch m {
	case time.March, time.April, time.May:
		return "봄"
	case time.June, time.July, time.August:
		return "여름"
	case time.September, time.October, time.November:
		return "가을"
	}
	return "겨울"
}

func (b *HomeBanners) Get(ctx context.Context) (HomeBannerSet, error) {
	now := b.now().In(b.loc)
	slotKey := bannerSlotKey(now)
	slot := bannerSlotIndex(now)
	out := HomeBannerSet{Items: []HomeBanner{}, Slot: slotKey}

	q := db.New(b.curator.DB)
	rows, err := q.ListWorks(ctx)
	if err != nil {
		return out, fmt.Errorf("read home banner works: %w", err)
	}
	works := make([]Work, 0, len(rows))
	byID := make(map[string]Work, len(rows))
	for _, row := range rows {
		w, err := FromRow(row.Work, row.Entry)
		if err != nil {
			return out, fmt.Errorf("decode home banner work: %w", err)
		}
		works = append(works, w)
		byID[w.ID] = w
	}
	if len(works) == 0 {
		return out, nil
	}

	var ai []HomeBanner
	if st := b.curator.LLM.Status(); st.Enabled && st.Configured {
		ai = b.aiSlides(ctx, q, now, slotKey, len(works), byID)
	}
	used := map[string]bool{}
	for _, item := range ai {
		used[*item.Target.WorkID] = true
	}
	hasKind := func(kind string) bool {
		return slices.ContainsFunc(ai, func(item HomeBanner) bool { return item.Kind == kind })
	}
	// unused keeps a work from showing on two slides; a slide with no fresh work is skipped.
	unused := func(pool []Work) []Work {
		fresh := make([]Work, 0, len(pool))
		for _, w := range pool {
			if !used[w.ID] {
				fresh = append(fresh, w)
			}
		}
		return fresh
	}
	filter := func(keep func(Work) bool) []Work {
		var pool []Work
		for _, w := range works {
			if keep(w) {
				pool = append(pool, w)
			}
		}
		return pool
	}

	recent := bannerFor("recent", "rule", "최근 기록", works[0], strPtr(clipLine(derefStr(works[0].Review), homeBannerNoteRunes)))
	used[works[0].ID] = true
	var rest []HomeBanner
	if pool := unused(filter(func(w Work) bool { return w.Status == "in_progress" })); len(pool) > 0 {
		w := pickAt(pool, slot)
		eyebrow := "지금 보는 중"
		if w.Type == "book" {
			eyebrow = "지금 읽는 중"
		}
		var note *string
		if w.StartedAt != nil {
			if t, err := time.Parse(time.DateOnly, *w.StartedAt); err == nil {
				note = strPtr(fmt.Sprintf("%d월 %d일부터", int(t.Month()), t.Day()))
			}
		}
		rest = append(rest, bannerFor("in_progress", "rule", eyebrow, w, note))
		used[w.ID] = true
	}
	if item, ok := b.anniversary(ctx, q, now, byID, used); ok {
		rest = append(rest, item)
		used[*item.Target.WorkID] = true
	}
	if !hasKind("ai_pick") {
		if pool := unused(filter(func(w Work) bool { return w.Status == "wishlist" })); len(pool) > 0 {
			w := pickAt(pool, slot+1)
			parts := []string{}
			if w.RuntimeMin != nil && *w.RuntimeMin > 0 {
				parts = append(parts, fmt.Sprintf("%d분", *w.RuntimeMin))
			}
			if len(w.Genres) > 0 {
				parts = append(parts, strings.Join(w.Genres[:min(2, len(w.Genres))], ", "))
			}
			rest = append(rest, bannerFor("wishlist", "rule", "찜해둔 작품", w, strPtr(strings.Join(parts, " · "))))
			used[w.ID] = true
		}
	}
	if !hasKind("ai_revisit") {
		if pool := unused(filter(func(w Work) bool { return w.Rating != nil && *w.Rating >= 8 && w.Status != "wishlist" })); len(pool) > 0 {
			w := pickAt(pool, slot+2)
			eyebrow := "높게 평가한 작품"
			if *w.Rating >= 9 {
				eyebrow = "다시 꺼내 보는 인생작"
			}
			rest = append(rest, bannerFor("favorite", "rule", eyebrow, w, strPtr(clipLine(derefStr(w.Review), homeBannerNoteRunes))))
			used[w.ID] = true
		}
	}
	slides := append(slices.Clone(ai), recent)
	slides = append(slides, rest...)
	if len(slides) > homeBannerMax {
		slides = slides[:homeBannerMax]
		if !slices.ContainsFunc(slides, func(item HomeBanner) bool { return item.Kind == "recent" }) {
			slides[homeBannerMax-1] = recent
		}
	}
	if len(slides) > 1 {
		shuf := b.shuffle
		if shuf == nil {
			shuf = rand.Shuffle
		}
		shuf(len(slides), func(i, j int) { slides[i], slides[j] = slides[j], slides[i] })
	}
	out.Items = slides
	out.AISourced = len(ai) > 0
	return out, nil
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (b *HomeBanners) anniversary(ctx context.Context, q *db.Queries, now time.Time, byID map[string]Work, used map[string]bool) (HomeBanner, bool) {
	year, month, day := fmt.Sprintf("%04d", now.Year()), fmt.Sprintf("%02d", int(now.Month())), now.Format("01-02")
	rows, err := q.AnniversaryRounds(ctx, db.AnniversaryRoundsParams{MonthDay: &day, CurrentYear: &year, CurrentMonth: &month})
	if err != nil {
		return HomeBanner{}, false
	}
	for pass := 0; pass < 2; pass++ {
		for _, row := range rows {
			w, ok := byID[row.ID]
			if !ok || (pass == 0 && used[row.ID]) {
				continue
			}
			t, err := time.Parse(time.DateOnly, row.FinishedAt[:10])
			if err != nil {
				continue
			}
			ago := now.Year() - t.Year()
			eyebrow := fmt.Sprintf("%d년 전 %d월의 기록", ago, int(t.Month()))
			if row.ExactDay == 1 {
				eyebrow = fmt.Sprintf("%d년 전 오늘의 기록", ago)
			}
			note := clipLine(derefStr(w.Review), homeBannerNoteRunes)
			if note == "" {
				note = fmt.Sprintf("%d년 %d월 %d일에 기록했어요", t.Year(), int(t.Month()), t.Day())
			}
			return bannerFor("anniversary", "rule", eyebrow, w, &note), true
		}
	}
	return HomeBanner{}, false
}

// aiSlides returns the pre-generated AI captions that are still valid and, if
// the current slot has not been generated yet, starts a background refresh.
func (b *HomeBanners) aiSlides(ctx context.Context, q *db.Queries, now time.Time, slotKey string, workCount int, byID map[string]Work) []HomeBanner {
	b.mu.Lock()
	defer b.mu.Unlock()
	row, err := q.GetHomeBanners(ctx)
	var stored []storedAIBanner
	if err == nil {
		if json.Unmarshal([]byte(row.ItemsJson), &stored) != nil || checkAIBannerText(stored) != nil {
			stored, row.LocalDate = nil, ""
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if row.LocalDate != slotKey && b.running == nil && !now.Before(b.retryAt) && b.ctx.Err() == nil && workCount >= 2 {
		b.running = make(chan struct{})
		go b.runRefresh(b.ctx, q, now, slotKey)
	}
	var out []HomeBanner
	seenWork, seenKind := map[string]bool{}, map[string]bool{}
	for _, item := range stored {
		w, ok := byID[item.WorkID]
		if !ok || seenWork[item.WorkID] || seenKind[item.Kind] || (item.Kind == "ai_pick" && w.Status != "wishlist") {
			continue
		}
		seenWork[item.WorkID], seenKind[item.Kind] = true, true
		note := item.Note
		out = append(out, bannerFor(item.Kind, "ai", item.Eyebrow, w, &note))
	}
	return out
}

func (b *HomeBanners) runRefresh(parent context.Context, q *db.Queries, now time.Time, slotKey string) {
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	stop := context.AfterFunc(b.ctx, cancel)
	defer stop()
	generated, err := b.generate(ctx, q, now, slotKey)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.retryAt = b.now().Add(time.Hour)
		if b.ctx.Err() == nil && parent.Err() == nil {
			log.Print("ai: could not refresh home banners")
		}
	} else if generated {
		log.Printf("ai: pre-generated home banners for %s", slotKey)
	}
	close(b.running)
	b.running = nil
}

func (b *HomeBanners) generate(ctx context.Context, q *db.Queries, day time.Time, slotKey string) (bool, error) {
	rows, err := q.ListWorks(ctx)
	if err != nil {
		return false, fmt.Errorf("read banner works: %w", err)
	}
	if len(rows) < 2 {
		return false, nil
	}
	type candidate struct {
		ID         string   `json:"id"`
		Title      string   `json:"title"`
		Type       string   `json:"type"`
		Minutes    *int64   `json:"minutes,omitempty"`
		Stars      *float64 `json:"stars,omitempty"`
		Year       *string  `json:"year,omitempty"`
		Genres     []string `json:"genres"`
		FinishedAt *string  `json:"finishedAt,omitempty"`
		StartedAt  *string  `json:"startedAt,omitempty"`
	}
	type recentWork struct {
		Title  string   `json:"title"`
		Type   string   `json:"type"`
		Status string   `json:"status"`
		Stars  *float64 `json:"stars,omitempty"`
	}
	wishlist, favorites, inProgress, recent := []candidate{}, []candidate{}, []candidate{}, []recentWork{}
	wishIDs, favIDs, allIDs := []string{}, []string{}, []string{}
	for _, row := range rows {
		w, err := FromRow(row.Work, row.Entry)
		if err != nil {
			return false, fmt.Errorf("decode banner work: %w", err)
		}
		var stars *float64
		if w.Rating != nil {
			s := float64(*w.Rating) / 2
			stars = &s
		}
		year := (*string)(nil)
		if w.ReleaseDate != nil && len(*w.ReleaseDate) >= 4 {
			y := (*w.ReleaseDate)[:4]
			year = &y
		}
		c := candidate{ID: w.ID, Title: w.Title, Type: w.Type, Genres: nonNil(w.Genres)}
		if len(recent) < 8 {
			recent = append(recent, recentWork{Title: w.Title, Type: w.Type, Status: w.Status, Stars: stars})
		}
		switch {
		case w.Status == "wishlist" && len(wishlist) < 15:
			if w.RuntimeMin != nil && *w.RuntimeMin > 0 {
				c.Minutes = w.RuntimeMin
			}
			wishlist, wishIDs = append(wishlist, c), append(wishIDs, w.ID)
		case w.Status == "in_progress" && len(inProgress) < 6:
			c.StartedAt = w.StartedAt
			inProgress, allIDs = append(inProgress, c), append(allIDs, w.ID)
		case w.Status != "wishlist" && w.Rating != nil && *w.Rating >= 8 && len(favorites) < 12:
			c.Stars, c.Year, c.FinishedAt = stars, year, w.FinishedAt
			favorites, favIDs = append(favorites, c), append(favIDs, w.ID)
		}
	}
	var previous []string
	if row, err := q.GetHomeBanners(ctx); err == nil {
		var saved []storedAIBanner
		if json.Unmarshal([]byte(row.ItemsJson), &saved) == nil {
			for _, item := range saved {
				previous = append(previous, item.WorkID)
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("read previous banners: %w", err)
	}
	dropPrevious := func(list []candidate) ([]candidate, []string) {
		fresh := make([]candidate, 0, len(list))
		for _, c := range list {
			if !slices.Contains(previous, c.ID) {
				fresh = append(fresh, c)
			}
		}
		if len(fresh) > 0 {
			list = fresh
		}
		ids := make([]string, 0, len(list))
		for _, c := range list {
			ids = append(ids, c.ID)
		}
		return list, ids
	}
	wishlist, wishIDs = dropPrevious(wishlist)
	favorites, favIDs = dropPrevious(favorites)
	var progIDs []string
	inProgress, progIDs = dropPrevious(inProgress)
	allIDs = slices.Concat(progIDs, wishIDs, favIDs)
	if len(allIDs) == 0 {
		return false, nil
	}
	taste, err := b.curator.tasteSummary(ctx, q)
	if err != nil {
		return false, err
	}
	var summary *string
	if taste != "" {
		summary = &taste
	}
	input, err := json.Marshal(map[string]any{
		"taste": summary, "month": day.Month(), "season": season(day.Month()), "timeOfDay": timeOfDay(day.Hour()),
		"weekday": day.Weekday().String(), "weekend": day.Weekday() == time.Saturday || day.Weekday() == time.Sunday,
		"wishlist": wishlist, "favorites": favorites, "inProgress": inProgress, "recentTitles": recent,
		"previousWorkIds": nonNil(previous),
	})
	if err != nil {
		return false, fmt.Errorf("encode banner input: %w", err)
	}
	enum, err := json.Marshal(allIDs)
	if err != nil {
		return false, fmt.Errorf("encode banner ids: %w", err)
	}
	schema, err := llm.NewSchema("home_banner", fmt.Appendf(nil, `{
		"type": "object",
		"properties": {"items": {"type": "array", "minItems": 1, "maxItems": 2, "items": {
			"type": "object",
			"properties": {
				"kind": {"type": "string", "enum": ["ai_pick", "ai_revisit", "ai_note"]},
				"workId": {"type": "string", "enum": %s},
				"eyebrow": {"type": "string", "minLength": 3, "maxLength": 18},
				"note": {"type": "string", "minLength": 8, "maxLength": 70}
			},
			"required": ["kind", "workId", "eyebrow", "note"],
			"additionalProperties": false
		}}},
		"required": ["items"], "additionalProperties": false
	}`, enum))
	if err != nil {
		return false, fmt.Errorf("build banner schema: %w", err)
	}
	got, _, err := llm.Decode(ctx, b.curator.LLM, llm.Request{
		Prompt: homeBannerPrompt, Profile: llm.Fast, Schema: schema, Input: string(input),
	}, func(out aiBannerOutput) error {
		return checkAIBanners(out.Items, wishIDs, favIDs, allIDs, previous)
	})
	if err != nil {
		return false, fmt.Errorf("generate banners: %w", err)
	}
	raw, err := json.Marshal(got.Items)
	if err != nil {
		return false, fmt.Errorf("encode banners: %w", err)
	}
	if err := q.PutHomeBanners(ctx, db.PutHomeBannersParams{
		LocalDate: slotKey, CreatedAt: b.now().UTC().Format(db.TimestampLayout), ItemsJson: string(raw),
	}); err != nil {
		return false, fmt.Errorf("save banners: %w", err)
	}
	return true, nil
}

func bannerText(text string, minRunes, maxRunes int) bool {
	n := utf8.RuneCountInString(text)
	if n < minRunes || n > maxRunes || strings.TrimSpace(text) != text {
		return false
	}
	hangul := false
	for _, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune(" ?!,.-~·:/()…+&—–", r) {
			return false
		}
		hangul = hangul || unicode.Is(unicode.Hangul, r)
	}
	return hangul
}

// checkAIBannerText validates a stored set: kinds, text and shape only.
func checkAIBannerText(items []storedAIBanner) error {
	if len(items) < 1 || len(items) > 2 {
		return errors.New("expected one or two banners")
	}
	kinds := map[string]bool{}
	for _, item := range items {
		if !slices.Contains([]string{"ai_pick", "ai_revisit", "ai_note"}, item.Kind) || kinds[item.Kind] {
			return errors.New("invalid or repeated banner kind")
		}
		kinds[item.Kind] = true
		if !bannerText(item.Eyebrow, 3, 18) || !bannerText(item.Note, 8, 70) {
			return errors.New("invalid banner text")
		}
	}
	return nil
}

// checkAIBanners also checks the picked works against this request's candidates.
func checkAIBanners(items []storedAIBanner, wishIDs, favIDs, allIDs, previous []string) error {
	if err := checkAIBannerText(items); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, item := range items {
		if !slices.Contains(allIDs, item.WorkID) || seen[item.WorkID] {
			return errors.New("unknown or repeated work")
		}
		seen[item.WorkID] = true
		pool := allIDs
		switch item.Kind {
		case "ai_pick":
			pool = wishIDs
		case "ai_revisit":
			pool = favIDs
		}
		if !slices.Contains(pool, item.WorkID) {
			return errors.New("work does not match banner kind")
		}
		if slices.Contains(previous, item.WorkID) {
			for _, id := range pool {
				if !slices.Contains(previous, id) && !seen[id] {
					return errors.New("repeated previous work")
				}
			}
		}
	}
	return nil
}
