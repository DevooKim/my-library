package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
)

var suggestPrompt = llm.MustPrompt("curate_suggest", 1)
var suggestSchema = llm.MustSchema("curate_suggest", `{
	"type": "object",
	"properties": {"suggestions": {
		"type": "array", "minItems": 3, "maxItems": 3,
		"description": "Three distinct Korean work recommendation requests: time or effort, mood, and similar or new works. Never copy a recent question or a review.",
		"items": {"type": "string", "minLength": 4, "maxLength": 22,
			"description": "A short single line without quotes, emoji or periods."}
	}},
	"required": ["suggestions"], "additionalProperties": false
}`)

type SuggestionSet struct {
	Suggestions []string `json:"suggestions" minItems:"3" maxItems:"3"`
	Source      string   `json:"source" enum:"ai,default"`
}

type suggestionOutput struct {
	Suggestions []string `json:"suggestions"`
}

// DailySuggestions shares the curator's taste cache but has its own refresh and retry state.
type DailySuggestions struct {
	curator *Curator
	now     func() time.Time
	loc     *time.Location
	ctx     context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	running chan struct{}
	retryAt time.Time
}

func NewDailySuggestions(c *Curator, now func() time.Time, loc *time.Location) *DailySuggestions {
	if now == nil {
		now = time.Now
	}
	if loc == nil {
		loc = time.Local
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &DailySuggestions{curator: c, now: now, loc: loc, ctx: ctx, cancel: cancel}
}

func (s *DailySuggestions) Close() {
	s.cancel()
	s.mu.Lock()
	done := s.running
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (s *DailySuggestions) Get(ctx context.Context) (SuggestionSet, error) {
	out := SuggestionSet{Suggestions: []string{"가볍게 90분 이내", "여운 남는 영화", "인터스텔라 같은 영화 찾아줘"}, Source: "default"}
	if st := s.curator.LLM.Status(); !st.Enabled || !st.Configured {
		return out, nil
	}
	// Check the stored date and claim the refresh together so a request cannot
	// start a second job using a date read before the previous job committed.
	s.mu.Lock()
	defer s.mu.Unlock()
	q := db.New(s.curator.DB)
	row, err := q.GetAISuggestions(ctx)
	if err == nil {
		var saved []string
		if json.Unmarshal([]byte(row.SuggestionsJson), &saved) == nil && checkSuggestions(saved, nil) == nil {
			out.Suggestions, out.Source = saved, "ai"
		} else {
			row.LocalDate = "" // Ignore an invalid stored set and refresh it.
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return out, fmt.Errorf("read AI suggestions: %w", err)
	}
	now := s.now().In(s.loc)
	if row.LocalDate != now.Format(time.DateOnly) && s.running == nil && !now.Before(s.retryAt) && s.ctx.Err() == nil {
		s.running = make(chan struct{})
		go s.refresh(q, now)
	}
	return out, nil
}

func (s *DailySuggestions) refresh(q *db.Queries, day time.Time) {
	// Up to two structured calls may each record metadata with a separate 5s budget.
	ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
	defer cancel()
	err := s.generate(ctx, q, day)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.retryAt = s.now().Add(time.Hour)
		if s.ctx.Err() == nil {
			log.Print("ai: could not refresh example questions")
		}
	}
	close(s.running)
	s.running = nil
}

func (s *DailySuggestions) generate(ctx context.Context, q *db.Queries, day time.Time) error {
	rows, err := q.CurateWishlist(ctx, db.CurateWishlistParams{Limit: 20})
	if err != nil {
		return fmt.Errorf("read suggestion wishlist: %w", err)
	}
	type wish struct {
		Title   string   `json:"title"`
		Type    string   `json:"type"`
		Minutes *int64   `json:"minutes"`
		Genres  []string `json:"genres"`
	}
	wishlist := make([]wish, 0, len(rows))
	for _, row := range rows {
		var art Artwork
		_ = json.Unmarshal([]byte(row.Extra), &art)
		item := wish{Title: row.Title, Type: row.Type, Genres: nonNil(art.Genres)}
		if row.Minutes > 0 {
			item.Minutes = &row.Minutes
		}
		wishlist = append(wishlist, item)
	}
	recent, err := q.RecentSuggestionPrompts(ctx)
	if err != nil {
		return fmt.Errorf("read recent questions: %w", err)
	}
	likedRows, err := q.LikedSuggestionWorks(ctx)
	if err != nil {
		return fmt.Errorf("read liked works: %w", err)
	}
	type likedWork struct {
		Title string `json:"title"`
		Type  string `json:"type"`
	}
	liked := make([]likedWork, 0, len(likedRows))
	for _, row := range likedRows {
		liked = append(liked, likedWork{Title: row.Title, Type: row.Type})
	}
	// The set stored now is yesterday's: the model must not repeat it.
	var previous []string
	if row, err := q.GetAISuggestions(ctx); err == nil {
		var saved []string
		if json.Unmarshal([]byte(row.SuggestionsJson), &saved) == nil && checkSuggestions(saved, nil) == nil {
			previous = saved
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read previous suggestions: %w", err)
	}
	taste, err := s.curator.tasteSummary(ctx, q)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("prepare suggestion input: %w", err)
	}
	var summary *string
	if taste != "" {
		summary = &taste
	}
	input, err := json.Marshal(map[string]any{
		"taste": summary, "wishlist": wishlist, "liked": liked, "previous": nonNil(previous),
		"recentQuestions": nonNil(recent), "month": day.Month(),
		"weekday": day.Weekday().String(), "weekend": day.Weekday() == time.Saturday || day.Weekday() == time.Sunday,
	})
	if err != nil {
		return fmt.Errorf("encode suggestion input: %w", err)
	}
	got, _, err := llm.Decode(ctx, s.curator.LLM, llm.Request{
		Prompt: suggestPrompt, Profile: llm.Fast, Schema: suggestSchema, Input: string(input),
	}, func(out suggestionOutput) error {
		return checkSuggestions(out.Suggestions, slices.Concat(recent, previous))
	})
	if err != nil {
		return fmt.Errorf("generate suggestions: %w", err)
	}
	raw, err := json.Marshal(got.Suggestions)
	if err != nil {
		return fmt.Errorf("encode suggestions: %w", err)
	}
	if err := q.PutAISuggestions(ctx, db.PutAISuggestionsParams{
		LocalDate: day.Format(time.DateOnly), CreatedAt: s.now().UTC().Format(db.TimestampLayout), SuggestionsJson: string(raw),
	}); err != nil {
		return fmt.Errorf("save suggestions: %w", err)
	}
	return nil
}

// checkSuggestions rejects a set that is malformed or repeats any text in used
// (recent questions and the previous set), ignoring spaces and case.
func checkSuggestions(items, used []string) error {
	if len(items) != 3 {
		return errors.New("expected three suggestions")
	}
	key := func(text string) string { return strings.ToLower(strings.Join(strings.Fields(text), "")) }
	seen := make(map[string]bool, len(used)+len(items))
	for _, text := range used {
		seen[key(text)] = true
	}
	for _, text := range items {
		if n := utf8.RuneCountInString(text); n < 4 || n > 22 || strings.TrimSpace(text) != text {
			return errors.New("invalid suggestion length or padding")
		}
		hangul := false
		for _, r := range text {
			if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune(" ?!,-~·:/", r) {
				return errors.New("invalid suggestion character")
			}
			hangul = hangul || unicode.Is(unicode.Hangul, r)
		}
		k := key(text)
		if !hangul || seen[k] {
			return errors.New("non-Korean or repeated suggestion")
		}
		seen[k] = true
	}
	return nil
}
