package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
	"my-library/server/internal/media/catalog"
)

// Curator bounds. The model only reads data the server chose: wishlist
// candidates filtered by SQL, or titles it suggests that the server then
// looks up in the catalog. Nothing here writes works or entries, and the
// conversation is never stored.
const (
	CuratePromptMaxRunes = 300
	CuratePicks          = 3  // results shown in wishlist and discover modes
	autoPicks            = 5  // results shown in auto mode
	autoFinds            = 2  // new works among those, at most
	autoMax              = 9  // items the model may send in auto mode: 5 wishlist, 4 new (2 spare)
	curateCandidates     = 40 // wishlist candidates sent to the model
	curateMinCandidates  = 3  // fewer than this relaxes the filter
	TasteRecordLimit     = 80 // newest highest-rated records in the taste input
	tasteMinRecords      = 3  // fewer rated ★3.0+ records: no taste summary
	tasteReviewRunes     = 200
	candidateAboutRunes  = 160
	avoidTitles          = 150
	discoverMax          = 6
)

// TasteMinRating is the lowest rating (half stars, 6 = ★3.0) whose record may
// shape the taste summary. Lower and unrated records never reach it.
const TasteMinRating = 6

// Phase budgets. Each LLM phase (both attempts) shares one budget so the
// whole request fits the API timeout. Variables for tests.
var (
	CurateTasteBudget    = 12 * time.Second
	CurateFilterBudget   = 8 * time.Second
	CuratePickBudget     = 15 * time.Second
	CurateDiscoverBudget = 20 * time.Second
)

var (
	tastePrompt    = llm.MustPrompt("curate_taste", 1)
	filterPrompt   = llm.MustPrompt("curate_filter", 1)
	pickPrompt     = llm.MustPrompt("curate_wishlist", 1)
	discoverPrompt = llm.MustPrompt("curate_discover", 1)

	tasteSchema = llm.MustSchema("curate_taste", `{
		"type": "object",
		"properties": {
			"summary": {"type": "string", "minLength": 1, "maxLength": 600},
			"keywords": {"type": "array", "maxItems": 8, "items": {"type": "string", "minLength": 1, "maxLength": 30}}
		},
		"required": ["summary", "keywords"],
		"additionalProperties": false
	}`)
	filterSchema = llm.MustSchema("curate_filter", `{
		"type": "object",
		"properties": {
			"types": {"type": ["array", "null"], "maxItems": 4, "items": {"type": "string", "enum": ["movie", "tv", "youtube", "book"]}},
			"maxRuntimeMin": {"type": ["integer", "null"], "minimum": 1, "maximum": 1000},
			"moodKeywords": {"type": "array", "maxItems": 5, "items": {"type": "string", "minLength": 1, "maxLength": 30}},
			"preferShort": {"type": "boolean"}
		},
		"required": ["types", "maxRuntimeMin", "moodKeywords", "preferShort"],
		"additionalProperties": false
	}`)
	discoverSchema = llm.MustSchema("curate_discover", `{
		"type": "object",
		"properties": {
			"message": {"type": "string", "maxLength": 200},
			"items": {"type": "array", "minItems": 1, "maxItems": 6, "items": {
				"type": "object",
				"properties": {
					"title": {"type": "string", "minLength": 1, "maxLength": 200},
					"originalTitle": {"type": ["string", "null"], "maxLength": 200},
					"type": {"type": "string", "enum": ["movie", "tv"]},
					"year": {"type": ["integer", "null"], "minimum": 1870, "maximum": 2100},
					"reason": {"type": "string", "minLength": 1, "maxLength": 300}
				},
				"required": ["title", "originalTitle", "type", "year", "reason"],
				"additionalProperties": false
			}}
		},
		"required": ["message", "items"],
		"additionalProperties": false
	}`)
)

// pickSchema limits workId to the candidate IDs of this request. The server
// checks the IDs again in the Decode callback; the enum only steers the model.
func pickSchema(ids []string) (llm.Schema, error) {
	enum, err := json.Marshal(ids)
	if err != nil {
		return llm.Schema{}, fmt.Errorf("encode candidate ids: %w", err)
	}
	return llm.NewSchema("curate_wishlist", fmt.Appendf(nil, `{
		"type": "object",
		"properties": {
			"message": {"type": "string", "maxLength": 200},
			"picks": {"type": "array", "maxItems": 3, "items": {
				"type": "object",
				"properties": {
					"workId": {"type": "string", "enum": %s},
					"reason": {"type": "string", "minLength": 1, "maxLength": 300}
				},
				"required": ["workId", "reason"],
				"additionalProperties": false
			}}
		},
		"required": ["message", "picks"],
		"additionalProperties": false
	}`, enum))
}

// CurateFilter is what the wishlist search used, after any relaxing.
type CurateFilter struct {
	Types         []string `json:"types" nullable:"false" doc:"Types asked for; empty means all."`
	MaxRuntimeMin *int64   `json:"maxRuntimeMin,omitempty" doc:"Longest sitting asked for (movie runtime, TV episode, video length)."`
	MoodKeywords  []string `json:"moodKeywords" nullable:"false"`
	PreferShort   bool     `json:"preferShort"`
	Relaxed       []string `json:"relaxed" nullable:"false" doc:"Conditions dropped because too few wishlist works matched: runtime, then type." enum:"runtime,type"`
}

// WishlistPick is one wishlist work and why it was picked.
type WishlistPick struct {
	Work   Work   `json:"work"`
	Reason string `json:"reason"`
	Rank   int    `json:"rank" minimum:"1" doc:"Display order across picks and finds, starting at 1."`
}

// DiscoverPick is a new work the server found in the catalog. Register it
// with its type, source and sourceId to put it on the wishlist.
type DiscoverPick struct {
	Item   SearchItem `json:"item"`
	Reason string     `json:"reason"`
	Rank   int        `json:"rank" minimum:"1" doc:"Display order across picks and finds, starting at 1."`
}

// CurateResult answers one question. The API stores a copy; this type does not.
type CurateResult struct {
	State      string         `json:"state" enum:"ok,empty,failed,disabled,not_configured" doc:"empty: the wishlist has no works (wishlist mode); nothing was sent. disabled/not_configured: nothing was sent. failed: see errorKind."`
	ErrorKind  string         `json:"errorKind,omitempty" required:"false" enum:"invalid_output,truncated,refused,canceled,timeout,rate_limited,quota,auth,bad_request,provider,network"`
	Mode       string         `json:"mode" enum:"auto,wishlist,discover"`
	Message    string         `json:"message" doc:"The model's one-line introduction (Korean); empty when there is none."`
	TasteUsed  bool           `json:"tasteUsed" doc:"A taste summary of records rated ★3.0 or higher was part of the request."`
	Filter     *CurateFilter  `json:"filter,omitempty" doc:"Auto and wishlist modes: the conditions read from the question."`
	Candidates int            `json:"candidates" doc:"Auto and wishlist modes: wishlist works the model could choose from."`
	Picks      []WishlistPick `json:"picks" nullable:"false" doc:"Verified wishlist picks. Picks and finds together contain at most 5 works in auto mode, 3 in the others."`
	Finds      []DiscoverPick `json:"finds" nullable:"false" doc:"Verified new works found in the catalog and not in the library; at most 2 in auto mode."`
	Dropped    int            `json:"dropped" doc:"New suggestions left out after catalog verification and the display limit."`
	// CatalogFailed separates "the catalog could not be asked" from "nothing matched".
	CatalogFailed bool `json:"catalogFailed" doc:"At least one catalog lookup failed. Auto returns only wishlist picks in this case."`
}

// Curator answers "what should I watch?" from the wishlist or with new works.
// Create it once: it keeps the taste summary in memory between requests.
type Curator struct {
	DB        *sql.DB
	LLM       *llm.Client // nil reads as disabled
	Providers Providers

	tasteInit sync.Once
	tasteGate chan struct{}
	taste     tasteEntry
}

// tasteEntry caches one summary under the hash of everything it was made from
// (records, tags, prompt version, model). Any change to a ★3.0+ record, its
// tags, or a rating crossing ★3.0 changes the hash, so the next request makes
// a new summary; an unchanged library reuses it without calling the model.
type tasteEntry struct {
	key     string
	summary string
}

// TasteRecord is one ★3.0+ record as the taste summary sees it.
type TasteRecord struct {
	Title   string   `json:"title"`
	Type    string   `json:"type"`
	Year    *int     `json:"year"`
	Genres  []string `json:"genres"`
	Creator []string `json:"creators"`
	Cast    []string `json:"cast"`
	Stars   string   `json:"stars"`
	Review  *string  `json:"review"`
	Tags    []string `json:"tags"`
}

// TasteInput is the exact taste-summary input: records rated ★3.0 or higher
// only. Exported for tests.
func TasteInput(ctx context.Context, q *db.Queries) ([]TasteRecord, error) {
	rows, err := q.CurateTasteRecords(ctx, TasteRecordLimit)
	if err != nil {
		return nil, fmt.Errorf("load taste records: %w", err)
	}
	out := make([]TasteRecord, 0, len(rows))
	for _, r := range rows {
		if r.Rating < TasteMinRating { // the query already excludes them; never trust one place alone
			continue
		}
		var art Artwork
		_ = json.Unmarshal([]byte(r.Extra), &art)
		var creators []string
		_ = json.Unmarshal([]byte(r.Creators), &creators)
		var tags []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		}
		_ = json.Unmarshal([]byte(r.Tags), &tags)
		names := make([]string, 0, len(tags))
		for _, t := range tags {
			names = append(names, t.Name)
		}
		slices.Sort(names)
		rec := TasteRecord{
			Title: r.Title, Type: r.Type, Year: yearOf(r.ReleaseDate), Genres: nonNil(art.Genres),
			Creator: first(creators, 2), Cast: first(art.Cast, 3), Stars: fmt.Sprintf("%.1f", float64(r.Rating)/2),
			Review: clip(r.Review, tasteReviewRunes), Tags: names,
		}
		out = append(out, rec)
	}
	return out, nil
}

// tasteSummary returns the cached or a new summary, or "" when there are too
// few ★3.0+ records or the model failed (the curator then goes on without it).
func (c *Curator) tasteSummary(ctx context.Context, q *db.Queries) (string, error) {
	records, err := TasteInput(ctx, q)
	if err != nil {
		return "", err
	}
	if len(records) < tasteMinRecords {
		return "", nil
	}
	input, err := json.Marshal(map[string]any{"records": records})
	if err != nil {
		return "", fmt.Errorf("encode taste input: %w", err)
	}
	st := c.LLM.Status()
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s\x00%s", tastePrompt.Name, tastePrompt.Version, st.ModelFast, input))
	key := hex.EncodeToString(sum[:])

	// A canceled caller must not queue behind a taste summary in progress.
	c.tasteInit.Do(func() { c.tasteGate = make(chan struct{}, 1) })
	select {
	case c.tasteGate <- struct{}{}:
		defer func() { <-c.tasteGate }()
	case <-ctx.Done():
		return "", fmt.Errorf("wait for taste summary: %w", ctx.Err())
	}
	if c.taste.key == key {
		return c.taste.summary, nil
	}
	lctx, cancel := context.WithTimeout(ctx, CurateTasteBudget)
	defer cancel()
	got, _, err := llm.Decode[struct {
		Summary  string   `json:"summary"`
		Keywords []string `json:"keywords"`
	}](lctx, c.LLM, llm.Request{
		Prompt: tastePrompt, Profile: llm.Fast, Schema: tasteSchema, Input: string(input), Timeout: CurateTasteBudget,
	}, nil)
	if err != nil {
		return "", nil // a failed summary is not cached; the next request tries again
	}
	summary := strings.TrimSpace(got.Summary)
	if len(got.Keywords) > 0 {
		summary += "\n키워드: " + strings.Join(got.Keywords, ", ")
	}
	c.taste = tasteEntry{key: key, summary: summary}
	return summary, nil
}

// Curate answers a question without logging it. The only rows this method
// writes are llm_calls metadata.
func (c *Curator) Curate(ctx context.Context, prompt, mode string) (CurateResult, error) {
	if mode == "" {
		mode = "auto"
	}
	out := CurateResult{State: "ok", Mode: mode, Picks: []WishlistPick{}, Finds: []DiscoverPick{}}
	switch st := c.LLM.Status(); {
	case !st.Enabled:
		out.State = string(llm.KindDisabled)
		return out, nil
	case !st.Configured:
		out.State = string(llm.KindNotConfigured)
		return out, nil
	}
	q := db.New(c.DB)
	if mode == "discover" {
		return c.discover(ctx, q, prompt, out)
	}
	return c.wishlist(ctx, q, prompt, out)
}

func (c *Curator) fail(out CurateResult, err error) (CurateResult, error) {
	var lerr *llm.Error
	if !errors.As(err, &lerr) {
		return out, err
	}
	out.State, out.ErrorKind = "failed", string(lerr.Kind)
	out.Picks, out.Finds = []WishlistPick{}, []DiscoverPick{}
	return out, nil
}

type filterOut struct {
	Types         []string `json:"types"`
	MaxRuntimeMin *int64   `json:"maxRuntimeMin"`
	MoodKeywords  []string `json:"moodKeywords"`
	PreferShort   bool     `json:"preferShort"`
}

type pickOut struct {
	Message string `json:"message"`
	Picks   []struct {
		WorkID string `json:"workId"`
		Reason string `json:"reason"`
	} `json:"picks"`
}

type candidate struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Type    string   `json:"type"`
	Year    *int     `json:"year"`
	Minutes *int64   `json:"minutes"`
	Genres  []string `json:"genres"`
	Creator []string `json:"creators"`
	About   *string  `json:"about"`
}

func (c *Curator) wishlist(ctx context.Context, q *db.Queries, prompt string, out CurateResult) (CurateResult, error) {
	// An empty wishlist answers before any model call, the taste summary included.
	if out.Mode == "wishlist" {
		if n, err := q.CountWishlist(ctx); err != nil {
			return out, fmt.Errorf("count wishlist: %w", err)
		} else if n == 0 {
			out.State = "empty"
			return out, nil
		}
	}
	taste, err := c.tasteSummary(ctx, q)
	if err != nil {
		return out, err
	}
	out.TasteUsed = taste != ""

	question, err := json.Marshal(map[string]string{"question": prompt})
	if err != nil {
		return out, fmt.Errorf("encode question: %w", err)
	}
	fctx, cancel := context.WithTimeout(ctx, CurateFilterBudget)
	f, _, err := llm.Decode[filterOut](fctx, c.LLM, llm.Request{
		Prompt: filterPrompt, Profile: llm.Fast, Schema: filterSchema, Input: string(question), Timeout: CurateFilterBudget,
	}, nil)
	cancel()
	if err != nil {
		return c.fail(out, err)
	}
	filter := CurateFilter{Types: dedupe(f.Types), MaxRuntimeMin: f.MaxRuntimeMin, MoodKeywords: nonNil(f.MoodKeywords), PreferShort: f.PreferShort, Relaxed: []string{}}
	if len(filter.Types) == 4 {
		filter.Types = []string{} // every type is no limit
	}
	rows, err := wishlistCandidates(ctx, q, &filter)
	if err != nil {
		return out, err
	}
	out.Filter = &filter
	out.Candidates = len(rows)
	if out.Mode == "wishlist" && len(rows) == 0 { // wishlist changed during the request
		out.State = "empty"
		return out, nil
	}

	cands := make([]candidate, 0, len(rows))
	ids := make([]string, 0, len(rows))
	allowed := make(map[string]bool, len(rows))
	for _, r := range rows {
		var art Artwork
		_ = json.Unmarshal([]byte(r.Extra), &art)
		var creators []string
		_ = json.Unmarshal([]byte(r.Creators), &creators)
		cand := candidate{ID: r.ID, Title: r.Title, Type: r.Type, Year: yearOf(r.ReleaseDate), Genres: nonNil(art.Genres),
			Creator: first(creators, 2), About: clip(r.Description, candidateAboutRunes)}
		if r.Minutes > 0 {
			cand.Minutes = &r.Minutes
		}
		cands = append(cands, cand)
		ids = append(ids, r.ID)
		allowed[r.ID] = true
	}
	var tasteValue *string
	if taste != "" {
		tasteValue = &taste
	}
	input := map[string]any{
		"question":   prompt,
		"conditions": map[string]any{"moodKeywords": filter.MoodKeywords, "maxRuntimeMin": filter.MaxRuntimeMin, "preferShort": filter.PreferShort},
		"taste":      tasteValue,
		"candidates": cands,
	}
	if out.Mode == "auto" {
		return c.auto(ctx, q, out, input, ids, allowed)
	}
	schema, err := pickSchema(ids)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return out, fmt.Errorf("encode candidates: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, CuratePickBudget)
	got, _, err := llm.Decode(pctx, c.LLM, llm.Request{
		Prompt: pickPrompt, Profile: llm.Fast, Schema: schema, Input: string(raw), Timeout: CuratePickBudget,
	}, func(v pickOut) error { return checkPicks(v, allowed) })
	cancel()
	if err != nil {
		return c.fail(out, err)
	}
	out.Message = strings.TrimSpace(got.Message)
	for _, p := range got.Picks {
		pick, err := loadWishlistPick(ctx, q, p.WorkID, p.Reason)
		if err != nil {
			return out, err
		}
		if pick != nil {
			pick.Rank = len(out.Picks) + 1
			out.Picks = append(out.Picks, *pick)
		}
	}
	return out, nil
}

func loadWishlistPick(ctx context.Context, q *db.Queries, id, reason string) (*WishlistPick, error) {
	row, err := q.GetWork(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // deleted meanwhile
	}
	if err != nil {
		return nil, fmt.Errorf("load picked work: %w", err)
	}
	if row.Entry.Status != "wishlist" {
		return nil, nil
	}
	view, err := FromRow(row.Work, row.Entry)
	if err != nil {
		return nil, err
	}
	return &WishlistPick{Work: view, Reason: strings.TrimSpace(reason)}, nil
}

// checkPicks rejects any ID outside the candidates the server sent, repeated
// IDs and more than three picks. A failure makes llm.Decode retry once and
// then answer invalid_output, so an invented ID never reaches the response.
func checkPicks(v pickOut, allowed map[string]bool) error {
	if len(v.Picks) > CuratePicks {
		return errors.New("too many picks")
	}
	seen := make(map[string]bool, len(v.Picks))
	for _, p := range v.Picks {
		if !allowed[p.WorkID] {
			return errors.New("pick outside the candidates")
		}
		if seen[p.WorkID] {
			return errors.New("repeated pick")
		}
		if strings.TrimSpace(p.Reason) == "" {
			return errors.New("empty reason")
		}
		seen[p.WorkID] = true
	}
	return nil
}

// wishlistCandidates runs the SQL filter, relaxing it while fewer than three
// works match: first the runtime limit, then the type. Every step stays
// inside the wishlist.
func wishlistCandidates(ctx context.Context, q *db.Queries, f *CurateFilter) ([]db.CurateWishlistRow, error) {
	types, maxMin := f.Types, f.MaxRuntimeMin
	for {
		var typesJSON *string
		if len(types) > 0 {
			raw, err := json.Marshal(types)
			if err != nil {
				return nil, fmt.Errorf("encode types: %w", err)
			}
			s := string(raw)
			typesJSON = &s
		}
		rows, err := q.CurateWishlist(ctx, db.CurateWishlistParams{
			Types: typesJSON, MaxMinutes: maxMin, PreferShort: f.PreferShort || maxMin != nil, Limit: curateCandidates,
		})
		if err != nil {
			return nil, fmt.Errorf("filter wishlist: %w", err)
		}
		switch {
		case len(rows) >= curateMinCandidates:
			return rows, nil
		case maxMin != nil:
			maxMin = nil
			f.Relaxed = append(f.Relaxed, "runtime")
		case len(types) > 0:
			types = nil
			f.Relaxed = append(f.Relaxed, "type")
		default:
			return rows, nil
		}
	}
}

type discoverOut struct {
	Message string       `json:"message"`
	Items   []suggestion `json:"items"`
}

type suggestion struct {
	Title         string  `json:"title"`
	OriginalTitle *string `json:"originalTitle"`
	Type          string  `json:"type"`
	Year          *int64  `json:"year"`
	Reason        string  `json:"reason"`
}

func (c *Curator) discover(ctx context.Context, q *db.Queries, prompt string, out CurateResult) (CurateResult, error) {
	taste, err := c.tasteSummary(ctx, q)
	if err != nil {
		return out, err
	}
	out.TasteUsed = taste != ""
	avoid, err := q.CurateLibraryTitles(ctx, avoidTitles)
	if err != nil {
		return out, fmt.Errorf("load library titles: %w", err)
	}
	var tasteValue *string
	if taste != "" {
		tasteValue = &taste
	}
	input, err := json.Marshal(map[string]any{"question": prompt, "taste": tasteValue, "avoid": nonNil(avoid)})
	if err != nil {
		return out, fmt.Errorf("encode discover input: %w", err)
	}
	dctx, cancel := context.WithTimeout(ctx, CurateDiscoverBudget)
	got, _, err := llm.Decode[discoverOut](dctx, c.LLM, llm.Request{
		Prompt: discoverPrompt, Profile: llm.Fast, Schema: discoverSchema, Input: string(input), Timeout: CurateDiscoverBudget,
	}, nil)
	cancel()
	if err != nil {
		return c.fail(out, err)
	}
	out.Message = strings.TrimSpace(got.Message)
	items := got.Items
	if len(items) > discoverMax {
		items = items[:discoverMax]
	}
	finds, failed, err := c.verifySuggestions(ctx, q, items, false)
	if err != nil {
		return out, err
	}
	out.CatalogFailed = failed
	for _, find := range finds {
		if find != nil && len(out.Finds) < CuratePicks {
			find.Rank = len(out.Finds) + 1
			out.Finds = append(out.Finds, *find)
		}
	}
	out.Dropped = len(items) - len(out.Finds)
	return out, nil
}

// verifySuggestions keeps each surviving match at its original index, so
// auto can merge them with wishlist picks without changing model order.
func (c *Curator) verifySuggestions(ctx context.Context, q *db.Queries, items []suggestion, strict bool) ([]*DiscoverPick, bool, error) {
	// Look every suggestion up in parallel; only catalog matches survive.
	found := make([]*SearchItem, len(items))
	failed := make([]bool, len(items))
	var wg sync.WaitGroup
	for i, s := range items {
		wg.Go(func() {
			orig := ""
			if s.OriginalTitle != nil {
				orig = *s.OriginalTitle
			}
			found[i], failed[i] = c.verify(ctx, s.Type, strings.TrimSpace(s.Title), strings.TrimSpace(orig), s.Year, strict)
		})
	}
	wg.Wait()
	finds := make([]*DiscoverPick, len(items))
	catalogFailed := slices.Contains(failed, true)
	if strict && catalogFailed { // auto falls back to wishlist only
		return finds, true, nil
	}
	var verified []SearchItem
	var indices []int
	for i, it := range found {
		if it != nil {
			verified = append(verified, *it)
			indices = append(indices, i)
		}
	}
	if err := markExisting(ctx, q, verified); err != nil {
		return nil, catalogFailed, err
	}
	seen := map[string]bool{}
	for i, it := range verified {
		key := it.Type + ":" + it.Source + ":" + it.SourceID
		if it.WorkID != nil || seen[key] {
			continue
		}
		seen[key] = true
		idx := indices[i]
		finds[idx] = &DiscoverPick{Item: it, Reason: strings.TrimSpace(items[idx].Reason)}
	}
	return finds, catalogFailed, nil
}

// verify searches the catalog for one suggestion and returns the best match,
// or nil when nothing relevant exists (an invented work). failed reports a
// lookup that could not run (no provider, timeout, provider error), so a nil
// match may only mean "not checked". A TV match is the series itself, never
// an expanded season.
func (c *Curator) verify(ctx context.Context, kind, title, orig string, year *int64, strict bool) (match *SearchItem, failed bool) {
	if title == "" || (kind != catalog.Movie && kind != catalog.TV) {
		return nil, false
	}
	if c.Providers.Screen == nil {
		return nil, true
	}
	queries := []string{title}
	if orig != "" && orig != title {
		queries = append(queries, orig)
	}
	for _, query := range queries {
		cctx, cancel := context.WithTimeout(ctx, ProviderTimeout)
		results, err := c.Providers.Screen.Search(cctx, kind, query)
		cancel()
		if err != nil {
			failed = true
			continue
		}
		if best := bestMatch(results, kind, title, orig, year, strict); best != nil {
			return best, false
		}
	}
	return nil, failed
}

// bestMatch keeps results whose title or original title matches a suggested
// title, preferring the suggested year. Auto requires an exact normalized
// title so a partial search hit cannot stand in for a fabricated suggestion.
func bestMatch(results []catalog.SearchResult, kind, title, orig string, year *int64, strict bool) *SearchItem {
	matchers := []matcher{newMatcher(title)}
	if orig != "" {
		matchers = append(matchers, newMatcher(orig))
	}
	var best *catalog.SearchResult
	bestScore := 0
	for i := range results {
		r := &results[i]
		if r.Type != kind || r.SourceID == "" || r.Title == "" {
			continue
		}
		score := 0
		for _, m := range matchers {
			score = max(score, m.score(r.Title), m.score(r.OriginalTitle))
		}
		if score == 0 || strict && score < 3 {
			continue
		}
		score *= 4
		if year != nil && len(r.ReleaseDate) >= 4 {
			y := atoi(r.ReleaseDate[:4])
			switch {
			case y == int(*year):
				score += 2
			case y == int(*year)-1 || y == int(*year)+1:
				score++
			case strict && y != 0:
				continue
			}
		}
		if score > bestScore {
			best, bestScore = r, score
		}
	}
	if best == nil {
		return nil
	}
	it := toItem(*best)
	return &it
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func yearOf(date *string) *int {
	if date == nil || len(*date) < 4 {
		return nil
	}
	if y := atoi((*date)[:4]); y > 0 {
		return &y
	}
	return nil
}

func first(s []string, n int) []string {
	if len(s) > n {
		s = s[:n]
	}
	return nonNil(s)
}

func clip(s *string, n int) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	if t == "" {
		return nil
	}
	if utf8.RuneCountInString(t) > n {
		t = strings.TrimSpace(string([]rune(t)[:n])) + "…"
	}
	return &t
}

func dedupe(s []string) []string {
	out := []string{}
	for _, v := range s {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
