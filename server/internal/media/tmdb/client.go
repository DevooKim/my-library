// Package tmdb provides Korean movie and TV metadata.
package tmdb

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"my-library/server/internal/media/catalog"
)

type Client struct {
	http       *http.Client
	key, token string
}

func New() *Client {
	return &Client{key: os.Getenv("TMDB_API_KEY"), token: os.Getenv("TMDB_READ_TOKEN"), http: &http.Client{
		Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type person struct {
	ID        int64
	Name, Job string
}

// castMember is one credits.cast entry; Order is TMDB's billing order.
type castMember struct {
	ID    int64
	Name  string
	Order int64 `json:"order"`
}

type credits struct {
	Crew []person
	Cast []castMember
}

type work struct {
	ID                  int64 `json:"id"`
	Title               string
	Name                string
	OriginalTitle       string `json:"original_title"`
	OriginalName        string `json:"original_name"`
	ReleaseDate         string `json:"release_date"`
	FirstAirDate        string `json:"first_air_date"`
	Overview            string
	Popularity          float64
	Votes               int64  `json:"vote_count"`
	PosterPath          string `json:"poster_path"`
	BackdropPath        string `json:"backdrop_path"`
	Runtime             int64
	Episodes            int64    `json:"number_of_episodes"`
	EpisodeRuntime      []int64  `json:"episode_run_time"`
	CreatedBy           []person `json:"created_by"`
	Genres              []struct{ Name string }
	Credits             credits
	Seasons             []season `json:"seasons"`
	BelongsToCollection *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"belongs_to_collection"`
}

// season is one entry of a TV series' seasons list (season 0 is specials).
type season struct {
	Number       int64 `json:"season_number"`
	Name         string
	Overview     string
	AirDate      string `json:"air_date"`
	EpisodeCount int64  `json:"episode_count"`
	PosterPath   string `json:"poster_path"`
}

func (c *Client) Search(ctx context.Context, kind, query string) ([]catalog.SearchResult, error) {
	if !validKind(kind) || strings.TrimSpace(query) == "" {
		return nil, catalog.ErrInvalidInput
	}
	var body struct{ Results []work }
	if err := c.get(ctx, "/search/"+kind, url.Values{"query": {query}, "region": {"KR"}, "include_adult": {"false"}}, &body); err != nil {
		return nil, err
	}
	results := make([]catalog.SearchResult, 0, len(body.Results))
	for _, w := range body.Results {
		if item := w.metadata(kind); item.Title != "" && w.ID > 0 {
			results = append(results, item)
		}
	}
	return results, nil
}

// Seasons lists one result per regular season of a TV series so it can be
// recorded season by season. Specials are skipped.
func (c *Client) Seasons(ctx context.Context, seriesID string) ([]catalog.SearchResult, error) {
	if !numericID(seriesID) {
		return nil, catalog.ErrInvalidInput
	}
	var w work
	if err := c.get(ctx, "/tv/"+seriesID, url.Values{}, &w); err != nil {
		return nil, err
	}
	return w.seasonList(), nil
}

// Series returns the ordered parts of a TV show (regular seasons) or a movie
// collection. Returns an empty Series when the work is standalone (<= 1 part).
func (c *Client) Series(ctx context.Context, kind, sourceID string) (catalog.Series, error) {
	switch kind {
	case catalog.TV:
		seriesID := sourceID
		if s, _, ok := parseSeasonID(sourceID); ok {
			seriesID = s
		}
		if !numericID(seriesID) {
			return catalog.Series{}, catalog.ErrInvalidInput
		}
		var w work
		if err := c.get(ctx, "/tv/"+seriesID, url.Values{}, &w); err != nil {
			return catalog.Series{}, err
		}
		seasons := w.seasonList()
		if len(seasons) <= 1 {
			return catalog.Series{}, nil
		}
		return catalog.Series{ID: "tv:" + seriesID, Title: w.Name, Items: seasons}, nil
	case catalog.Movie:
		if !numericID(sourceID) {
			return catalog.Series{}, catalog.ErrInvalidInput
		}
		var w work
		if err := c.get(ctx, "/movie/"+sourceID, url.Values{}, &w); err != nil {
			return catalog.Series{}, err
		}
		if w.BelongsToCollection == nil || w.BelongsToCollection.ID <= 0 {
			return catalog.Series{}, nil
		}
		var col struct {
			ID    int64  `json:"id"`
			Name  string `json:"name"`
			Parts []work `json:"parts"`
		}
		if err := c.get(ctx, fmt.Sprintf("/collection/%d", w.BelongsToCollection.ID), url.Values{}, &col); err != nil {
			return catalog.Series{}, err
		}
		parts := make([]work, 0, len(col.Parts))
		for _, p := range col.Parts {
			if p.ID > 0 && strings.TrimSpace(p.Title) != "" {
				parts = append(parts, p)
			}
		}
		if len(parts) <= 1 {
			return catalog.Series{}, nil
		}
		slices.SortStableFunc(parts, func(a, b work) int {
			da, db := catalog.Date(a.ReleaseDate), catalog.Date(b.ReleaseDate)
			if da == "" && db != "" {
				return 1
			}
			if da != "" && db == "" {
				return -1
			}
			if c := cmp.Compare(da, db); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
		items := make([]catalog.Metadata, 0, len(parts))
		for _, p := range parts {
			items = append(items, p.metadata(catalog.Movie))
		}
		return catalog.Series{ID: fmt.Sprintf("collection:%d", col.ID), Title: col.Name, Items: items}, nil
	default:
		return catalog.Series{}, catalog.ErrInvalidInput
	}
}

// SeasonCreditsTimeout bounds the extra season credits call during Detail. A
// slow or failed call falls back to the series cast instead of failing.
var SeasonCreditsTimeout = 2 * time.Second

func (c *Client) Detail(ctx context.Context, kind, sourceID string) (catalog.Metadata, error) {
	if series, number, ok := parseSeasonID(sourceID); ok && kind == catalog.TV {
		var w work
		var seasonCast []string
		var wg sync.WaitGroup
		wg.Go(func() {
			sctx, cancel := context.WithTimeout(ctx, SeasonCreditsTimeout)
			defer cancel()
			var sc credits
			if c.get(sctx, fmt.Sprintf("/tv/%s/season/%d/credits", series, number), url.Values{}, &sc) == nil {
				seasonCast = topCast(sc.Cast)
			}
		})
		err := c.get(ctx, "/tv/"+series, url.Values{"append_to_response": {"credits"}}, &w)
		wg.Wait()
		if err != nil {
			return catalog.Metadata{}, err
		}
		for _, m := range w.seasonList() {
			if m.SourceID == sourceID {
				if len(seasonCast) > 0 {
					m.Cast = seasonCast
				}
				return m, nil
			}
		}
		return catalog.Metadata{}, catalog.ErrNotFound
	}
	if !validKind(kind) || !numericID(sourceID) {
		return catalog.Metadata{}, catalog.ErrInvalidInput
	}
	var w work
	if err := c.get(ctx, "/"+kind+"/"+sourceID, url.Values{"append_to_response": {"credits"}}, &w); err != nil {
		return catalog.Metadata{}, err
	}
	if item := w.metadata(kind); item.Title != "" && item.SourceID == sourceID {
		return item, nil
	}
	return catalog.Metadata{}, catalog.ErrUpstream
}

func validKind(kind string) bool { return kind == catalog.Movie || kind == catalog.TV }

func numericID(id string) bool {
	return id != "" && len(id) <= 18 && strings.Trim(id, "0123456789") == ""
}

// CastLimit is how many billed cast names are kept.
const CastLimit = 5

// topCast keeps the first CastLimit distinct, non-empty names in billing order.
func topCast(cast []castMember) []string {
	sorted := slices.Clone(cast)
	slices.SortStableFunc(sorted, func(a, b castMember) int { return cmp.Compare(a.Order, b.Order) })
	out := make([]string, 0, CastLimit)
	for _, m := range sorted {
		name := strings.TrimSpace(m.Name)
		if name == "" || slices.Contains(out, name) {
			continue
		}
		if out = append(out, name); len(out) == CastLimit {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	if c.key == "" && c.token == "" {
		return catalog.ErrNotConfigured
	}
	q.Set("language", "ko-KR")
	if c.token == "" {
		q.Set("api_key", c.key)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.themoviedb.org/3"+path+"?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("build TMDB request: %w", catalog.ErrUpstream)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("TMDB request canceled: %w", ctx.Err())
		}
		return fmt.Errorf("send TMDB request: %w", catalog.ErrUpstream)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return catalog.ErrNotFound
	case res.StatusCode == http.StatusTooManyRequests:
		return catalog.RateLimitError{RetryAfter: retryAfter(res.Header.Get("Retry-After"))}
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		// A rejected key behaves like a missing one: retrying will not help.
		return fmt.Errorf("TMDB HTTP %d: %w", res.StatusCode, catalog.ErrNotConfigured)
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("TMDB HTTP %d: %w", res.StatusCode, catalog.ErrUpstream)
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, out) != nil {
		return fmt.Errorf("read TMDB metadata: %w", catalog.ErrUpstream)
	}
	return nil
}

// retryAfter reads a Retry-After seconds value, capped at 15 minutes.
func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n)*time.Second, 15*time.Minute)
}

// Configured reports whether a TMDB key or token is set.
func (c *Client) Configured() bool { return c.key != "" || c.token != "" }

// WatchRegion is the only region whose providers are stored.
const WatchRegion = "KR"

type watchEntry struct {
	ID       int64  `json:"provider_id"`
	Name     string `json:"provider_name"`
	LogoPath string `json:"logo_path"`
	Priority int64  `json:"display_priority"`
}

// WatchProviders returns the KR subscription (flatrate) providers of a movie,
// a series, or, for a season source ID, its series. Rent and buy are ignored.
// An empty list means TMDB has no KR flatrate entry.
func (c *Client) WatchProviders(ctx context.Context, kind, sourceID string) (catalog.Watch, error) {
	out := catalog.Watch{Region: WatchRegion, Scope: catalog.WatchScopeTitle}
	path := ""
	if series, _, ok := parseSeasonID(sourceID); ok && kind == catalog.TV {
		path, out.Scope = "/tv/"+series+"/watch/providers", catalog.WatchScopeSeries
	} else if validKind(kind) && numericID(sourceID) {
		path = "/" + kind + "/" + sourceID + "/watch/providers"
	} else {
		return catalog.Watch{}, catalog.ErrInvalidInput
	}
	var body struct {
		Results map[string]struct {
			Flatrate []watchEntry `json:"flatrate"`
		} `json:"results"`
	}
	if err := c.get(ctx, path, url.Values{}, &body); err != nil {
		return catalog.Watch{}, err
	}
	out.Providers = cleanProviders(body.Results[WatchRegion].Flatrate)
	return out, nil
}

// ProviderCatalog lists every KR watch provider TMDB knows for movies and TV
// (all monetization types), merged by provider ID.
func (c *Client) ProviderCatalog(ctx context.Context) ([]catalog.WatchProvider, error) {
	var all []watchEntry
	for _, kind := range []string{catalog.Movie, catalog.TV} {
		var body struct{ Results []watchEntry }
		if err := c.get(ctx, "/watch/providers/"+kind, url.Values{"watch_region": {WatchRegion}}, &body); err != nil {
			return nil, err
		}
		all = append(all, body.Results...)
	}
	return cleanProviders(all), nil
}

// cleanProviders drops invalid and repeated IDs and sorts by display priority.
func cleanProviders(in []watchEntry) []catalog.WatchProvider {
	out := make([]catalog.WatchProvider, 0, len(in))
	seen := map[int64]bool{}
	for _, p := range in {
		name := strings.TrimSpace(p.Name)
		if p.ID <= 0 || name == "" || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		out = append(out, catalog.WatchProvider{ID: p.ID, Name: name, LogoURL: LogoURL(p.LogoPath), Priority: p.Priority})
	}
	slices.SortStableFunc(out, func(a, b catalog.WatchProvider) int { return cmp.Compare(a.Priority, b.Priority) })
	return out
}

// LogoURL is the TMDB CDN URL of a provider logo path, or "".
func LogoURL(path string) string {
	if u := artwork("w154", path); len(u) == 1 {
		return u[0]
	}
	return ""
}

func (w work) metadata(kind string) catalog.Metadata {
	id := fmt.Sprint(w.ID)
	m := catalog.Metadata{Type: kind, Source: catalog.TMDB, SourceID: id, Title: w.Title,
		OriginalTitle: w.OriginalTitle, ReleaseDate: catalog.Date(w.ReleaseDate), Description: w.Overview,
		RuntimeMin: w.Runtime, EpisodeCount: w.Episodes, URL: "https://www.themoviedb.org/" + kind + "/" + id,
		Popularity: w.Popularity, Votes: w.Votes}
	if kind == catalog.TV {
		m.Title, m.OriginalTitle, m.ReleaseDate = w.Name, w.OriginalName, catalog.Date(w.FirstAirDate)
		m.SeriesKey = "tv:" + id
		m.SeriesTitle = strings.TrimSpace(w.Name)
		if len(w.EpisodeRuntime) > 0 {
			m.EpisodeRuntime = w.EpisodeRuntime[0]
		}
		for _, p := range w.CreatedBy {
			m.Creators = append(m.Creators, p.Name)
		}
	} else {
		if w.BelongsToCollection != nil && w.BelongsToCollection.ID > 0 {
			m.SeriesKey = fmt.Sprintf("collection:%d", w.BelongsToCollection.ID)
			m.SeriesTitle = strings.TrimSpace(w.BelongsToCollection.Name)
		}
		for _, p := range w.Credits.Crew {
			if p.Job == "Director" {
				m.Creators = append(m.Creators, p.Name)
			}
		}
	}
	m.Cast = topCast(w.Credits.Cast)
	for _, g := range w.Genres {
		m.Genres = append(m.Genres, g.Name)
	}
	m.PosterURLs, m.BackdropURLs = artwork("w780", w.PosterPath), artwork("w1280", w.BackdropPath)
	return m
}

func artwork(size, path string) []string {
	name := strings.TrimPrefix(path, "/")
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\?#%") {
		return nil
	}
	return []string{"https://image.tmdb.org/t/p/" + size + "/" + url.PathEscape(name)}
}

// parseSeasonID splits a season source ID "<series>-s<number>".
func parseSeasonID(id string) (series string, number int64, ok bool) {
	series, num, found := strings.Cut(id, "-s")
	if !found || series == "" || len(series) > 18 || strings.Trim(series, "0123456789") != "" {
		return "", 0, false
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n < 1 || n > 1000 {
		return "", 0, false
	}
	return series, n, true
}

// seasonList is one metadata per regular season (specials skipped). Titles get
// " 시즌 N" only when the series has more than one season.
func (w work) seasonList() []catalog.Metadata {
	var regular []season
	for _, s := range w.Seasons {
		if s.Number >= 1 {
			regular = append(regular, s)
		}
	}
	base := w.metadata(catalog.TV)
	out := make([]catalog.Metadata, 0, len(regular))
	for _, s := range regular {
		m := base
		m.SourceID = fmt.Sprintf("%d-s%d", w.ID, s.Number)
		if len(regular) > 1 {
			m.Title = fmt.Sprintf("%s 시즌 %d", base.Title, s.Number)
		}
		if d := catalog.Date(s.AirDate); d != "" {
			m.ReleaseDate = d
		}
		if s.EpisodeCount > 0 {
			m.EpisodeCount = s.EpisodeCount
		}
		if strings.TrimSpace(s.Overview) != "" {
			m.Description = s.Overview
		}
		m.PosterURLs = append(artwork("w780", s.PosterPath), base.PosterURLs...)
		m.URL = fmt.Sprintf("https://www.themoviedb.org/tv/%d/season/%d", w.ID, s.Number)
		out = append(out, m)
	}
	return out
}
