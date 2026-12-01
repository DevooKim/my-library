package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
	"my-library/server/internal/media/catalog"
)

// Quick parse bounds. The LLM only extracts fields; works are matched here
// with the regular provider search, and nothing is written until the person
// saves the preview through the normal registration API.
const (
	QuickParseMaxRunes = 500
	QuickParseMaxItems = 3
	quickTitleRunes    = 200
	quickReviewRunes   = 1000
	quickCandidates    = 4 // matched plus up to 3 alternatives
)

// QuickParseLLMBudget bounds the LLM phase (both attempts share it), so the
// provider search that follows still fits the client's wait. Variables for tests.
var QuickParseLLMBudget = 11 * time.Second

var (
	quickPrompt = llm.MustPrompt("quick_parse", 1)
	quickSchema = llm.MustSchema("quick_parse", `{
		"type": "object",
		"properties": {
			"items": {"type": "array", "minItems": 0, "maxItems": 3, "items": {
				"type": "object",
				"properties": {
					"title": {"type": "string", "minLength": 1, "maxLength": 200},
					"type": {"type": ["string", "null"], "enum": ["movie", "tv", "youtube", "book", null]},
					"year": {"type": ["integer", "null"], "minimum": 1870, "maximum": 2100},
					"status": {"type": ["string", "null"], "enum": ["wishlist", "in_progress", "done", "dropped", null]},
					"rating": {"type": ["integer", "null"], "minimum": 1, "maximum": 10},
					"review": {"type": ["string", "null"], "maxLength": 1000},
					"date": {"type": ["string", "null"], "maxLength": 10}
				},
				"required": ["title", "type", "year", "status", "rating", "review", "date"],
				"additionalProperties": false
			}}
		},
		"required": ["items"],
		"additionalProperties": false
	}`)
)

// QuickParseItem is one work found in the text, with the server's catalog match.
type QuickParseItem struct {
	Title      string       `json:"title" doc:"Title as extracted; used for manual registration when nothing matched."`
	Type       *string      `json:"type,omitempty" enum:"movie,tv,youtube,book" doc:"Type hint from the text."`
	Year       *int64       `json:"year,omitempty"`
	Status     *string      `json:"status,omitempty" enum:"wishlist,in_progress,done,dropped"`
	Rating     *int64       `json:"rating,omitempty" minimum:"1" maximum:"10" doc:"Half stars (9 = 4.5)."`
	Review     *string      `json:"review,omitempty" doc:"Cut verbatim from the input text; dropped when the model's text was not in it."`
	Date       *string      `json:"date,omitempty" format:"date" doc:"Finish (done) or start (in_progress) date; never after today."`
	Matched    *SearchItem  `json:"matched,omitempty" doc:"Best catalog match by the server's search. Absent when nothing matched: register manually with title and type."`
	Candidates []SearchItem `json:"candidates" nullable:"false" doc:"Other catalog results to switch to (excluding matched)."`
}

// QuickParseResult is the preview of a typed note. Nothing is stored.
type QuickParseResult struct {
	State     string           `json:"state" enum:"ok,failed,disabled,not_configured" doc:"disabled/not_configured: nothing was sent. failed: see errorKind; fall back to normal search."`
	ErrorKind string           `json:"errorKind,omitempty" required:"false" enum:"invalid_output,truncated,refused,canceled,timeout,rate_limited,quota,auth,bad_request,provider,network"`
	Today     string           `json:"today" format:"date" doc:"The server's date the text was read against."`
	Items     []QuickParseItem `json:"items" nullable:"false" doc:"At most 3, in the order the text mentions them."`
}

// QuickParser turns one typed sentence into a registration preview.
type QuickParser struct {
	DB        *sql.DB
	LLM       *llm.Client // nil reads as disabled
	Providers Providers
	Now       func() time.Time
}

type quickExtract struct {
	Items []quickField `json:"items"`
}

type quickField struct {
	Title  string  `json:"title"`
	Type   *string `json:"type"`
	Year   *int64  `json:"year"`
	Status *string `json:"status"`
	Rating *int64  `json:"rating"`
	Review *string `json:"review"`
	Date   *string `json:"date"`
}

var weekdays = [...]string{"일요일", "월요일", "화요일", "수요일", "목요일", "금요일", "토요일"}

// Parse extracts up to three works from text and matches each one with the
// provider search. It never writes works or entries; the only row it adds is
// the llm_calls metadata of the call. text is never logged.
func (p *QuickParser) Parse(ctx context.Context, text string) (QuickParseResult, error) {
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	today := now.Format(time.DateOnly)
	out := QuickParseResult{State: "ok", Today: today, Items: []QuickParseItem{}}
	switch st := p.LLM.Status(); {
	case !st.Enabled:
		out.State = string(llm.KindDisabled)
		return out, nil
	case !st.Configured:
		out.State = string(llm.KindNotConfigured)
		return out, nil
	}
	input, err := json.Marshal(map[string]string{"today": today, "weekday": weekdays[now.Weekday()], "text": text})
	if err != nil {
		return out, fmt.Errorf("encode quick parse input: %w", err)
	}
	lctx, cancel := context.WithTimeout(ctx, QuickParseLLMBudget)
	got, _, err := llm.Decode[quickExtract](lctx, p.LLM, llm.Request{
		Prompt: quickPrompt, Profile: llm.Fast, Schema: quickSchema, Input: string(input),
		Timeout: QuickParseLLMBudget,
	}, nil)
	cancel()
	if err != nil {
		out.State, out.ErrorKind = "failed", string(llm.KindOf(err))
		return out, nil
	}
	for _, f := range got.Items {
		if it, ok := cleanField(f, text, today); ok {
			out.Items = append(out.Items, it)
		}
	}
	if err := p.match(ctx, out.Items); err != nil {
		return out, err
	}
	return out, nil
}

// cleanField applies the server's rules on top of the schema: a review must be
// a verbatim part of the text (the returned value is cut from the text
// itself), and a date must be a real day no later than today.
func cleanField(f quickField, text, today string) (QuickParseItem, bool) {
	title := strings.Join(strings.Fields(f.Title), " ")
	if title == "" || len([]rune(title)) > quickTitleRunes {
		return QuickParseItem{}, false
	}
	it := QuickParseItem{Title: title, Type: f.Type, Year: f.Year, Status: f.Status, Rating: f.Rating, Candidates: []SearchItem{}}
	it.Review = verbatim(f.Review, text)
	if f.Date != nil {
		if d, err := time.Parse(time.DateOnly, *f.Date); err == nil && *f.Date <= today && d.Year() >= 1900 {
			it.Date = f.Date
		}
	}
	return it, true
}

// reviewQuotes may wrap a review the model copied; they are trimmed before the lookup.
const reviewQuotes = "\"'“”‘’「」『』"

// verbatim returns the review cut from text, or nil when the model's review
// is not one continuous part of it (rewritten, summarized or invented).
func verbatim(review *string, text string) *string {
	if review == nil {
		return nil
	}
	r := strings.TrimSpace(strings.Trim(strings.TrimSpace(*review), reviewQuotes))
	if r == "" || len([]rune(r)) > quickReviewRunes || strings.ContainsAny(r, "\r\n") {
		return nil
	}
	i := strings.Index(text, r)
	if i < 0 {
		return nil
	}
	cut := text[i : i+len(r)]
	return &cut
}

// match finds catalog candidates for each item with the regular search
// (relevance ranking, TV seasons, existing works marked). A YouTube hint has
// no text search, so it stays unmatched for manual registration.
func (p *QuickParser) match(ctx context.Context, items []QuickParseItem) error {
	q := db.New(p.DB)
	errs := make([]error, len(items))
	var wg sync.WaitGroup
	for i := range items {
		it := &items[i]
		types := SearchTypes
		if it.Type != nil {
			if *it.Type == catalog.YouTube {
				continue
			}
			types = []string{*it.Type}
		}
		wg.Go(func() {
			res, err := Search(ctx, q, p.Providers, it.Title, types)
			if err != nil {
				errs[i] = err
				return
			}
			pickMatch(it, res.Items)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return fmt.Errorf("quick parse match: %w", err)
		}
	}
	return nil
}

// pickMatch orders results by title relevance, then by the stated year, then
// by search order. Only relevant (not "more") results can be the match;
// without one, a few results are still offered as candidates.
func pickMatch(it *QuickParseItem, results []SearchItem) {
	m := newMatcher(it.Title)
	type scored struct {
		item  SearchItem
		score int
		year  bool
	}
	list := make([]scored, 0, len(results))
	for _, r := range results {
		s := scored{item: r, score: max(m.score(r.Title), m.score(deref(r.OriginalTitle)))}
		if r.More {
			s.score = -1
		}
		s.year = it.Year != nil && r.ReleaseDate != nil && strings.HasPrefix(*r.ReleaseDate, fmt.Sprintf("%04d-", *it.Year))
		list = append(list, s)
	}
	slices.SortStableFunc(list, func(a, b scored) int {
		if a.score != b.score {
			return b.score - a.score
		}
		switch {
		case a.year && !b.year:
			return -1
		case b.year && !a.year:
			return 1
		}
		return 0
	})
	start := 0
	if len(list) > 0 && list[0].score > 0 {
		match := list[0].item
		it.Matched = &match
		start = 1
	}
	for _, s := range list[start:] {
		if len(it.Candidates) == quickCandidates-1 {
			break
		}
		it.Candidates = append(it.Candidates, s.item)
	}
}
