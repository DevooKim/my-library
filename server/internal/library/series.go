package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
	SeriesKey string       `json:"seriesKey,omitempty"`
	Title     string       `json:"title"`
	Grouped   bool         `json:"grouped"`
	Items     []SeriesItem `json:"items" nullable:"false"`
}

// SetSeriesGroupRequest opts one series into card grouping in home and library.
type SetSeriesGroupRequest struct {
	SeriesKey string   `json:"seriesKey" minLength:"1" maxLength:"64" pattern:"^(tv|collection):[0-9]{1,18}$"`
	Title     string   `json:"title,omitempty" maxLength:"200"`
	WorkIDs   []string `json:"workIds,omitempty" maxItems:"50" nullable:"false"`
}

var validSeriesKey = regexp.MustCompile(`^(tv|collection):[0-9]{1,18}$`)

// SetSeriesGroup enables grouping for one series and backfills seriesKey/seriesTitle
// on any listed works that were registered before series metadata was stored.
func SetSeriesGroup(ctx context.Context, conn *sql.DB, req SetSeriesGroupRequest) ([]string, []string, error) {
	if !validSeriesKey.MatchString(req.SeriesKey) {
		return nil, nil, fmt.Errorf("%w: invalid seriesKey", ErrInvalidSetting)
	}
	stamp := time.Now().UTC().Format(db.TimestampLayout)
	title := strings.TrimSpace(req.Title)

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin series group: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := db.New(tx)
	if err := q.UpsertSeriesGroup(ctx, db.UpsertSeriesGroupParams{
		SeriesKey: req.SeriesKey,
		Title:     title,
		CreatedAt: stamp,
	}); err != nil {
		return nil, nil, fmt.Errorf("upsert series group: %w", err)
	}

	var updatedWorkIDs []string
	for _, wid := range req.WorkIDs {
		row, err := q.GetWork(ctx, wid)
		if err != nil {
			continue
		}
		var raw map[string]any
		if err := json.Unmarshal([]byte(row.Work.Extra), &raw); err != nil || raw == nil {
			raw = map[string]any{}
		}
		changed := false
		if cur, _ := raw["seriesKey"].(string); cur != req.SeriesKey {
			raw["seriesKey"] = req.SeriesKey
			changed = true
		}
		if title != "" {
			if cur, _ := raw["seriesTitle"].(string); cur != title {
				raw["seriesTitle"] = title
				changed = true
			}
		}
		if !changed {
			continue
		}
		encoded, err := json.Marshal(raw)
		if err != nil {
			continue
		}
		if err := q.UpdateWorkExtra(ctx, db.UpdateWorkExtraParams{
			Extra:     string(encoded),
			UpdatedAt: stamp,
			ID:        wid,
		}); err != nil {
			return nil, nil, fmt.Errorf("backfill work series metadata: %w", err)
		}
		updatedWorkIDs = append(updatedWorkIDs, wid)
	}

	grouped, err := q.ListSeriesGroups(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list series groups: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit series group: %w", err)
	}
	if grouped == nil {
		grouped = []string{}
	}
	return grouped, updatedWorkIDs, nil
}

// DeleteSeriesGroup disables grouping for one series.
func DeleteSeriesGroup(ctx context.Context, conn *sql.DB, seriesKey string) ([]string, error) {
	if !validSeriesKey.MatchString(seriesKey) {
		return nil, fmt.Errorf("%w: invalid seriesKey", ErrInvalidSetting)
	}
	q := db.New(conn)
	if err := q.DeleteSeriesGroup(ctx, seriesKey); err != nil {
		return nil, fmt.Errorf("delete series group: %w", err)
	}
	grouped, err := q.ListSeriesGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("list series groups: %w", err)
	}
	if grouped == nil {
		grouped = []string{}
	}
	return grouped, nil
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
	grouped, err := q.HasSeriesGroup(ctx, series.ID)
	if err != nil {
		return SeriesResult{}, fmt.Errorf("check series group: %w", err)
	}
	return SeriesResult{SeriesKey: series.ID, Title: series.Title, Grouped: grouped == 1, Items: items}, nil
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
	seriesKey := "tv:" + root
	grouped, err := q.HasSeriesGroup(ctx, seriesKey)
	if err != nil {
		return SeriesResult{}, fmt.Errorf("check local series group: %w", err)
	}
	return SeriesResult{SeriesKey: seriesKey, Title: title, Grouped: grouped == 1, Items: items}, nil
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
