package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/images"
	"my-library/server/internal/media/youtube"
)

// Screen is the TMDB client contract (kind is movie or tv; ids are remote numbers).
// Search returns TV series unexpanded; Seasons lists one series' seasons.
type Screen interface {
	Search(ctx context.Context, kind, query string) ([]catalog.SearchResult, error)
	Seasons(ctx context.Context, seriesID string) ([]catalog.SearchResult, error)
	Detail(ctx context.Context, kind, sourceID string) (catalog.Metadata, error)
}

// Video is the YouTube client contract.
type Video interface {
	Resolve(ctx context.Context, id string) (catalog.Metadata, error)
}

// BookClient is the Kakao/Naver client contract (ids are ISBNs).
type BookClient interface {
	Search(ctx context.Context, query string) ([]catalog.SearchResult, error)
	Detail(ctx context.Context, isbn string) (catalog.Metadata, error)
}

// BookSource names a book client; Providers.Books is in priority order.
type BookSource struct {
	Source string // catalog.Kakao or catalog.Naver
	Client BookClient
}

// WatchClient is the TMDB watch/providers contract (KR flatrate only).
type WatchClient interface {
	WatchProviders(ctx context.Context, kind, sourceID string) (catalog.Watch, error)
	ProviderCatalog(ctx context.Context) ([]catalog.WatchProvider, error)
}

// Providers holds the external metadata clients. A nil client is treated as not configured.
type Providers struct {
	Screen Screen
	Video  Video
	Books  []BookSource
	Watch  WatchClient
}

func (p Providers) book(source string) BookClient {
	for _, b := range p.Books {
		if b.Source == source {
			return b.Client
		}
	}
	return nil
}

// ProviderTimeout bounds one provider call so a slow API only drops its own
// results. It is a variable for tests.
var ProviderTimeout = 3 * time.Second

// Search result limits. Providers return up to 20 hits per page; that whole
// page is ranked, but only a few relevant items are shown by default.
const (
	maxCandidates   = 20 // provider candidates kept per type (TMDB and book page size)
	maxSeasons      = 30 // seasons kept for the expanded series
	defaultPerType  = 4  // movie, tv and book items shown before 더 보기
	defaultSeasons  = 2  // seasons of the expanded series shown before 더 보기
	maxPreviewRunes = 300
)

// SearchItem is one provider candidate. Register it with its type, source and sourceId.
type SearchItem struct {
	Type           string   `json:"type" enum:"movie,tv,youtube,book"`
	Source         string   `json:"source" enum:"tmdb,youtube,kakao,naver"`
	SourceID       string   `json:"sourceId" doc:"Provider ID: TMDB number (TV seasons as <series>-s<season>), YouTube video ID, or ISBN."`
	Title          string   `json:"title"`
	OriginalTitle  *string  `json:"originalTitle,omitempty"`
	Creators       []string `json:"creators" nullable:"false"`
	ReleaseDate    *string  `json:"releaseDate,omitempty" format:"date"`
	RuntimeMin     *int64   `json:"runtimeMin,omitempty"`
	EpisodeCount   *int64   `json:"episodeCount,omitempty"`
	EpisodeRuntime *int64   `json:"episodeRuntime,omitempty"`
	DurationSec    *int64   `json:"durationSec,omitempty"`
	PageCount      *int64   `json:"pageCount,omitempty"`
	Description    *string  `json:"description,omitempty" doc:"Shortened to 300 characters in search results."`
	PreviewURL     *string  `json:"previewUrl,omitempty" doc:"Remote provider image on an allowlisted HTTPS CDN, for search previews only. Library artwork is served from /api/images after registration."`
	WorkID         *string  `json:"workId,omitempty" doc:"Set when this item is already in the library."`
	More           bool     `json:"more" doc:"Hidden until the user asks for more results: less relevant, over the per-type limit, or an extra season."`
}

// CatalogDetail holds provider metadata only, with no personal record.
type CatalogDetail struct {
	SearchItem
	Genres []string `json:"genres" nullable:"false"`
	Cast   []string `json:"cast" nullable:"false"`
}

// SearchFailure reports a provider that did not contribute results.
type SearchFailure struct {
	Type   string `json:"type" enum:"movie,tv,youtube,book"`
	Source string `json:"source" enum:"tmdb,youtube,kakao,naver"`
	Reason string `json:"reason" enum:"not_configured,timeout,unavailable,not_found"`
}

// SearchResult groups items by type (or holds one YouTube item). Of movie and
// tv, the type with the better match comes first; books come last. Within a
// type, default items come first in rank order, then items with more set.
// People are directors, writers, actors and authors the query may name.
type SearchResult struct {
	Mode        string          `json:"mode" enum:"text,youtube"`
	Items       []SearchItem    `json:"items" nullable:"false"`
	People      []PersonItem    `json:"people" nullable:"false" doc:"Best match first. A failed lookup only leaves people out."`
	PeopleFirst bool            `json:"peopleFirst" doc:"The query is the full name of someone well known: list people before items."`
	Failures    []SearchFailure `json:"failures" nullable:"false"`
}

// SearchTypes are the text-search types of works. Without a match, results keep this order.
var SearchTypes = []string{catalog.Movie, catalog.TV, catalog.Book}

// Search queries the selected types in parallel, by default every type of work
// and people. A YouTube video URL resolves that video instead. Provider
// failures are reported, never returned as errors; only a database failure is.
func Search(ctx context.Context, q *db.Queries, p Providers, query string, types []string) (SearchResult, error) {
	query = strings.TrimSpace(query)
	if id, err := youtube.ParseURL(query); err == nil {
		res := SearchResult{Mode: "youtube", Items: []SearchItem{}, People: []PersonItem{}, Failures: []SearchFailure{}}
		var m catalog.Metadata
		if p.Video == nil {
			err = catalog.ErrNotConfigured
		} else {
			cctx, cancel := context.WithTimeout(ctx, ProviderTimeout)
			m, err = p.Video.Resolve(cctx, id)
			cancel()
		}
		if err != nil {
			res.Failures = append(res.Failures, SearchFailure{catalog.YouTube, catalog.YouTube, failureReason(ctx, err)})
		} else {
			res.Items = append(res.Items, toItem(m))
		}
		return res, markExisting(ctx, q, res.Items)
	}
	if len(types) == 0 {
		types = append(slices.Clone(SearchTypes), personType)
	}
	type group struct {
		items   []SearchItem
		people  []PersonItem
		first   bool
		top     float64
		failure *SearchFailure
	}
	groups := make([]group, len(types))
	var wg sync.WaitGroup
	for i, kind := range types {
		wg.Go(func() {
			if kind == personType {
				groups[i].people, groups[i].first = searchPeople(ctx, p, query)
				return
			}
			items, top, source, err := searchType(ctx, p, kind, query)
			if err != nil {
				groups[i].failure = &SearchFailure{kind, source, failureReason(ctx, err)}
				return
			}
			groups[i].items, groups[i].top = items, top
		})
	}
	wg.Wait()
	res := SearchResult{Mode: "text", Items: []SearchItem{}, People: []PersonItem{}, Failures: []SearchFailure{}}
	for _, g := range groups {
		res.People = append(res.People, g.people...)
		res.PeopleFirst = res.PeopleFirst || g.first
		if g.failure != nil {
			res.Failures = append(res.Failures, *g.failure)
		}
	}
	slices.SortStableFunc(groups, func(a, b group) int { return cmp.Compare(b.top, a.top) })
	for _, g := range groups {
		res.Items = append(res.Items, g.items...)
	}
	return res, markExisting(ctx, q, res.Items)
}

// searchType returns one type's items, the rank of its best match, and the
// provider that answered (or failed).
func searchType(ctx context.Context, p Providers, kind, query string) ([]SearchItem, float64, string, error) {
	var results []catalog.SearchResult
	source, err := catalog.TMDB, error(catalog.ErrNotConfigured)
	switch kind {
	case catalog.Movie, catalog.TV:
		if p.Screen != nil {
			// One budget covers the search and the TV season lookup in rankType.
			cctx, cancel := context.WithTimeout(ctx, ProviderTimeout)
			defer cancel()
			results, err = p.Screen.Search(cctx, kind, query)
			ctx = cctx
		}
	case catalog.Book:
		// Use the first book provider that answers; fall back on failure. If all
		// fail, report the first real failure (a missing fallback key is not one).
		source = catalog.Kakao
		var firstErr error
		firstSource := ""
		for i, b := range p.Books {
			if i == 0 {
				source = b.Source
			}
			if b.Client == nil {
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, ProviderTimeout)
			results, err = b.Client.Search(cctx, query)
			cancel()
			if err == nil {
				source = b.Source
				break
			}
			if firstErr == nil || errors.Is(firstErr, catalog.ErrNotConfigured) && !errors.Is(err, catalog.ErrNotConfigured) {
				firstErr, firstSource = err, b.Source
			}
			if ctx.Err() != nil {
				break
			}
		}
		if err != nil && firstErr != nil {
			err, source = firstErr, firstSource
		}
	default:
		return nil, 0, source, catalog.ErrInvalidInput
	}
	if err != nil {
		return nil, 0, source, err
	}
	items, top := rankType(ctx, p, kind, query, results)
	return items, top, source, nil
}

// fitPoints go on top of fame. The title that is the query beats works far
// better known; one that only starts with it beats works somewhat better known.
// Without a fit, TMDB knows the work by another name ("어벤저스" for 어벤져스):
// that counts for well-known works and is noise for the rest.
var fitPoints = [...]float64{noFit: -4, fitWords: 1, fitStart: 3, fitSame: 8}

const wellKnown = 6 // e.g. popularity 10 and 500 ratings

// fame is how well known a movie or TV series is: one point per doubling of
// what people look at now, and one per tenfold of how many have ever rated it.
func fame(r catalog.SearchResult) float64 {
	return math.Log2(1+max(r.Popularity, 0)) + math.Log10(1+float64(max(r.Votes, 0)))
}

type ranked struct {
	item   SearchItem
	rank   float64 // 0 without a match
	same   bool    // the title is the query
	byName bool    // a book that matched only by its author
}

// rankType orders one type's candidates (stable, so the provider order breaks
// ties), marks everything past the default view as more, and returns the best
// rank. Movies and TV go by title fit and fame; books have no fame, so they go
// by relevance score and return 0. Only the first TV series is expanded into
// seasons.
func rankType(ctx context.Context, p Providers, kind, query string, results []catalog.SearchResult) ([]SearchItem, float64) {
	m := newMatcher(query)
	list := make([]ranked, 0, min(len(results), maxCandidates))
	for _, r := range results {
		if len(list) == maxCandidates {
			break
		}
		if r.Type != kind || r.SourceID == "" || r.Title == "" {
			continue
		}
		e := ranked{item: toItem(r)}
		if kind == catalog.Book {
			score := max(m.score(r.Title), m.score(r.OriginalTitle))
			if score == 0 {
				for _, c := range r.Creators {
					score = max(score, min(m.score(c), 2))
				}
				e.byName = score > 0
			}
			e.rank = float64(score)
		} else if f := max(m.fit(r.Title), m.fit(r.OriginalTitle)); f != noFit || fame(r) >= wellKnown {
			e.rank, e.same = fitPoints[f]+fame(r), f == fitSame
		}
		list = append(list, e)
	}
	slices.SortStableFunc(list, func(a, b ranked) int { return cmp.Compare(b.rank, a.rank) })
	top := 0.0
	if kind == catalog.Book {
		list = interleaveAuthors(list)
	} else if len(list) > 0 {
		top = list[0].rank
		// A title typed in full stays in the default view, however little known.
		if i := slices.IndexFunc(list, func(r ranked) bool { return r.same }); i > 2 {
			same := list[i]
			list = slices.Insert(slices.Delete(list, i, i+1), 2, same)
		}
	}

	var shown, hidden []SearchItem
	start := 0
	if kind == catalog.TV && top > 0 && p.Screen != nil {
		seasons, err := p.Screen.Seasons(ctx, list[0].item.SourceID)
		if err == nil && len(seasons) > 0 {
			start = 1
			if len(seasons) > maxSeasons {
				seasons = seasons[len(seasons)-maxSeasons:]
			}
			// The latest seasons are the likeliest to be recorded; earlier ones go to more.
			cut := max(0, len(seasons)-defaultSeasons)
			for i, s := range seasons {
				it := toItem(s)
				if i < cut {
					it.More = true
					hidden = append(hidden, it)
				} else {
					shown = append(shown, it)
				}
			}
		}
	}
	for _, r := range list[start:] {
		if r.rank > 0 && len(shown) < defaultPerType {
			shown = append(shown, r.item)
			continue
		}
		r.item.More = true
		hidden = append(hidden, r.item)
	}
	return append(shown, hidden...), top
}

// interleaveAuthors alternates title matches with author-only matches so a
// query that is both a title and an author ("한강") shows both kinds by default.
func interleaveAuthors(list []ranked) []ranked {
	var titles, authors, rest []ranked
	for _, r := range list {
		switch {
		case r.rank == 0:
			rest = append(rest, r)
		case r.byName:
			authors = append(authors, r)
		default:
			titles = append(titles, r)
		}
	}
	out := make([]ranked, 0, len(list))
	for len(titles) > 0 || len(authors) > 0 {
		if len(titles) > 0 {
			out, titles = append(out, titles[0]), titles[1:]
		}
		if len(authors) > 0 {
			out, authors = append(out, authors[0]), authors[1:]
		}
	}
	return append(out, rest...)
}

func failureReason(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, catalog.ErrNotConfigured):
		return "not_configured"
	case errors.Is(err, catalog.ErrNotFound), errors.Is(err, catalog.ErrInvalidInput):
		return "not_found"
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return "timeout"
	default:
		return "unavailable"
	}
}

func toItem(m catalog.Metadata) SearchItem {
	it := SearchItem{
		Type: m.Type, Source: m.Source, SourceID: m.SourceID, Title: m.Title, Creators: nonNil(m.Creators),
		OriginalTitle: text(m.OriginalTitle), ReleaseDate: text(m.ReleaseDate),
		RuntimeMin: count(m.RuntimeMin), EpisodeCount: count(m.EpisodeCount), EpisodeRuntime: count(m.EpisodeRuntime),
		DurationSec: count(m.DurationSec), PageCount: count(m.PageCount),
	}
	if d := strings.TrimSpace(m.Description); d != "" {
		if utf8.RuneCountInString(d) > maxPreviewRunes {
			d = strings.TrimSpace(string([]rune(d)[:maxPreviewRunes])) + "…"
		}
		it.Description = &d
	}
	for _, u := range m.PosterURLs {
		if images.ValidCandidate(u) {
			it.PreviewURL = &u
			break
		}
	}
	return it
}

// markExisting fills WorkID for items already registered.
func markExisting(ctx context.Context, q *db.Queries, items []SearchItem) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, storedSourceID(it.Type, it.Source, it.SourceID))
	}
	rows, err := q.FindWorksBySourceIDs(ctx, ids)
	if err != nil {
		return fmt.Errorf("find registered works: %w", err)
	}
	for i := range items {
		it := &items[i]
		want := storedSourceID(it.Type, it.Source, it.SourceID)
		for _, r := range rows {
			if r.SourceID == want && (r.Source == it.Source || it.Type == catalog.Book && (r.Source == catalog.Kakao || r.Source == catalog.Naver)) {
				it.WorkID = &r.ID
				break
			}
		}
	}
	return nil
}

// storedSourceID is works.source_id for a provider item. TMDB movie and TV
// numbers overlap, so they are prefixed with the type.
func storedSourceID(kind, source, id string) string {
	if source == catalog.TMDB {
		return kind + ":" + id
	}
	return id
}

func text(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

func count(n int64) *int64 {
	if n <= 0 {
		return nil
	}
	return &n
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
