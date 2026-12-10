package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"my-library/server/internal/db"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/images"
)

// SeriesClient is an optional extension of Screen for series/collection lookup.
type SeriesClient interface {
	Series(ctx context.Context, kind, sourceID string) (catalog.Series, error)
}

// SeriesItem is one part (season or collection movie) of a series.
type SeriesItem struct {
	Type        string  `json:"type" enum:"movie,tv,youtube,book"`
	Source      string  `json:"source" enum:"tmdb,youtube,kakao,naver"`
	SourceID    string  `json:"sourceId"`
	Title       string  `json:"title"`
	ReleaseDate *string `json:"releaseDate,omitempty" format:"date"`
	PreviewURL  *string `json:"previewUrl,omitempty"`
	WorkID      *string `json:"workId,omitempty"`
	Status      *string `json:"status,omitempty" enum:"wishlist,in_progress,done,dropped"`
	Rating      *int64  `json:"rating,omitempty"`
	Current     bool    `json:"current"`
}

// SeriesResult lists the parts of a series when there are at least two.
type SeriesResult struct {
	Title string       `json:"title"`
	Items []SeriesItem `json:"items" nullable:"false"`
}

// BatchRegisterItem identifies one provider work to register in a batch.
type BatchRegisterItem struct {
	Type     string `json:"type" enum:"movie,tv,youtube,book"`
	Source   string `json:"source" enum:"tmdb,youtube,kakao,naver"`
	SourceID string `json:"sourceId" minLength:"1" maxLength:"64" pattern:"^[A-Za-z0-9_-]+$"`
}

// BatchRegisterRequest registers up to 30 provider items at once.
type BatchRegisterRequest struct {
	Items  []BatchRegisterItem `json:"items" minItems:"1" maxItems:"30"`
	Status *string             `json:"status,omitempty" enum:"wishlist,in_progress,done,dropped"`
}

// BatchRegistration is the internal result of a batch registration.
type BatchRegistration struct {
	Registrations []Registration
	CreatedCount  int
	SkippedCount  int
	FailedCount   int
}

func providerSourceID(kind, source, storedID string) string {
	if source == catalog.TMDB {
		return strings.TrimPrefix(storedID, kind+":")
	}
	return storedID
}

// SeriesForWork resolves the series for a stored work ID.
func SeriesForWork(ctx context.Context, q *db.Queries, p Providers, workID string) (SeriesResult, error) {
	row, err := q.GetWork(ctx, workID)
	if errors.Is(err, sql.ErrNoRows) {
		return SeriesResult{}, ErrWorkNotFound
	}
	if err != nil {
		return SeriesResult{}, fmt.Errorf("load work for series: %w", err)
	}
	if row.Work.SourceID == "" {
		return SeriesResult{Items: []SeriesItem{}}, nil
	}
	return SeriesForCatalog(ctx, q, p, row.Work.Type, row.Work.Source, providerSourceID(row.Work.Type, row.Work.Source, row.Work.SourceID))
}

// SeriesForCatalog resolves the series for a provider item (TV seasons or TMDB movie collection).
// Falls back to local TV season rows when TMDB is unavailable or unconfigured.
func SeriesForCatalog(ctx context.Context, q *db.Queries, p Providers, kind, source, sourceID string) (SeriesResult, error) {
	empty := SeriesResult{Items: []SeriesItem{}}
	if source != catalog.TMDB || (kind != catalog.TV && kind != catalog.Movie) || strings.TrimSpace(sourceID) == "" {
		return empty, nil
	}

	if sc, ok := p.Screen.(SeriesClient); ok {
		cctx, cancel := context.WithTimeout(ctx, ProviderTimeout)
		series, err := sc.Series(cctx, kind, sourceID)
		cancel()
		if err == nil {
			if len(series.Items) <= 1 {
				return empty, nil
			}
			return enrichSeries(ctx, q, series, sourceID)
		}
	}

	if kind == catalog.TV {
		return localTVSeries(ctx, q, sourceID)
	}
	return empty, nil
}

func enrichSeries(ctx context.Context, q *db.Queries, series catalog.Series, currentSourceID string) (SeriesResult, error) {
	ids := make([]string, 0, len(series.Items))
	for _, m := range series.Items {
		if m.SourceID != "" {
			ids = append(ids, storedSourceID(m.Type, m.Source, m.SourceID))
		}
	}
	stored := map[string]db.FindWorksWithEntriesBySourceIDsRow{}
	if len(ids) > 0 {
		rows, err := q.FindWorksWithEntriesBySourceIDs(ctx, db.FindWorksWithEntriesBySourceIDsParams{
			Source:    catalog.TMDB,
			SourceIds: ids,
		})
		if err != nil {
			return SeriesResult{}, fmt.Errorf("lookup series works: %w", err)
		}
		for _, r := range rows {
			stored[r.SourceID] = r
		}
	}

	items := make([]SeriesItem, 0, len(series.Items))
	for _, m := range series.Items {
		item := SeriesItem{
			Type:        m.Type,
			Source:      m.Source,
			SourceID:    m.SourceID,
			Title:       m.Title,
			ReleaseDate: text(m.ReleaseDate),
			PreviewURL:  previewURL(m.PosterURLs),
			Current:     m.SourceID == currentSourceID,
		}
		want := storedSourceID(m.Type, m.Source, m.SourceID)
		if row, ok := stored[want]; ok {
			id := row.ID
			st := row.Status
			item.WorkID = &id
			item.Status = &st
			item.Rating = row.Rating
			if u := ImageURL(row.PosterPath); u != nil {
				item.PreviewURL = u
			}
		}
		items = append(items, item)
	}
	return SeriesResult{Title: series.Title, Items: items}, nil
}

func previewURL(urls []string) *string {
	for _, u := range urls {
		if images.ValidCandidate(u) {
			v := u
			return &v
		}
	}
	return nil
}

func tvSeriesRoot(sourceID string) (string, bool) {
	series, _, ok := strings.Cut(sourceID, "-s")
	if !ok {
		series = sourceID
	}
	if series == "" || len(series) > 18 || strings.Trim(series, "0123456789") != "" {
		return "", false
	}
	return series, true
}

func seasonOrder(sourceID string) int {
	_, suffix, ok := strings.Cut(sourceID, "-s")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(suffix)
	if err != nil || n < 0 {
		return 999999
	}
	return n
}

func localTVSeries(ctx context.Context, q *db.Queries, sourceID string) (SeriesResult, error) {
	empty := SeriesResult{Items: []SeriesItem{}}
	root, ok := tvSeriesRoot(sourceID)
	if !ok {
		return empty, nil
	}
	storedRoot := storedSourceID(catalog.TV, catalog.TMDB, root)
	rows, err := q.FindTVSeriesWorks(ctx, db.FindTVSeriesWorksParams{
		SeriesID:     storedRoot,
		SeasonPrefix: storedRoot + "-s",
	})
	if err != nil {
		return SeriesResult{}, fmt.Errorf("lookup local tv series: %w", err)
	}
	if len(rows) <= 1 {
		return empty, nil
	}
	slices.SortStableFunc(rows, func(a, b db.FindTVSeriesWorksRow) int {
		pa, pb := providerSourceID(a.Type, a.Source, a.SourceID), providerSourceID(b.Type, b.Source, b.SourceID)
		oa, ob := seasonOrder(pa), seasonOrder(pb)
		if oa != ob {
			return oa - ob
		}
		return strings.Compare(pa, pb)
	})
	items := make([]SeriesItem, 0, len(rows))
	for _, r := range rows {
		id := r.ID
		st := r.Status
		pid := providerSourceID(r.Type, r.Source, r.SourceID)
		items = append(items, SeriesItem{
			Type:        r.Type,
			Source:      r.Source,
			SourceID:    pid,
			Title:       r.Title,
			ReleaseDate: r.ReleaseDate,
			PreviewURL:  ImageURL(r.PosterPath),
			WorkID:      &id,
			Status:      &st,
			Rating:      r.Rating,
			Current:     pid == sourceID,
		})
	}
	title := rows[0].Title
	if idx := strings.LastIndex(title, " 시즌 "); idx > 0 {
		title = title[:idx]
	}
	return SeriesResult{Title: title, Items: items}, nil
}

// BatchRegister registers multiple provider works sequentially, skipping already-active duplicates.
func (r *Registrar) BatchRegister(ctx context.Context, req BatchRegisterRequest) (BatchRegistration, error) {
	if len(req.Items) == 0 || len(req.Items) > 30 {
		return BatchRegistration{}, fmt.Errorf("%w: items must have 1..30 entries", ErrInvalidRegistration)
	}
	seen := make(map[string]bool, len(req.Items))
	out := BatchRegistration{Registrations: make([]Registration, 0, len(req.Items))}
	for _, item := range req.Items {
		key := item.Type + ":" + item.Source + ":" + item.SourceID
		if seen[key] {
			continue
		}
		seen[key] = true
		reg, err := r.Register(ctx, RegisterRequest{
			Type:     item.Type,
			Source:   item.Source,
			SourceID: item.SourceID,
			Status:   req.Status,
		})
		if err != nil {
			out.FailedCount++
			continue
		}
		out.Registrations = append(out.Registrations, reg)
		if reg.Created || reg.Restored {
			out.CreatedCount++
		} else {
			out.SkippedCount++
		}
	}
	return out, nil
}
