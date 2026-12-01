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

type person struct{ Name, Job string }

// castMember is one credits.cast entry; Order is TMDB's billing order.
type castMember struct {
	Name  string
	Order int64 `json:"order"`
}

type credits struct {
	Crew []person
	Cast []castMember
}

type work struct {
	ID             int64 `json:"id"`
	Title          string
	Name           string
	OriginalTitle  string `json:"original_title"`
	OriginalName   string `json:"original_name"`
	ReleaseDate    string `json:"release_date"`
	FirstAirDate   string `json:"first_air_date"`
	Overview       string
	PosterPath     string `json:"poster_path"`
	BackdropPath   string `json:"backdrop_path"`
	Runtime        int64
	Episodes       int64    `json:"number_of_episodes"`
	EpisodeRuntime []int64  `json:"episode_run_time"`
	CreatedBy      []person `json:"created_by"`
	Genres         []struct{ Name string }
	Credits        credits
	Seasons        []season `json:"seasons"`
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
	if res.StatusCode == http.StatusNotFound {
		return catalog.ErrNotFound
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

func (w work) metadata(kind string) catalog.Metadata {
	id := fmt.Sprint(w.ID)
	m := catalog.Metadata{Type: kind, Source: catalog.TMDB, SourceID: id, Title: w.Title,
		OriginalTitle: w.OriginalTitle, ReleaseDate: catalog.Date(w.ReleaseDate), Description: w.Overview,
		RuntimeMin: w.Runtime, EpisodeCount: w.Episodes, URL: "https://www.themoviedb.org/" + kind + "/" + id}
	if kind == catalog.TV {
		m.Title, m.OriginalTitle, m.ReleaseDate = w.Name, w.OriginalName, catalog.Date(w.FirstAirDate)
		if len(w.EpisodeRuntime) > 0 {
			m.EpisodeRuntime = w.EpisodeRuntime[0]
		}
		for _, p := range w.CreatedBy {
			m.Creators = append(m.Creators, p.Name)
		}
	} else {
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
