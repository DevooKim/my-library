package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/jobs"
	"my-library/server/internal/media/catalog"
)

// ErrRefreshUnsupported means the work has no provider to ask again (manual
// works, or a provider this server no longer has, such as Aladin).
var ErrRefreshUnsupported = errors.New("work cannot be refreshed")

// RefreshTimeout bounds the provider lookup, like a registration. A variable for tests.
var RefreshTimeout = RegisterTimeout

// Refreshable reports whether a work's stored source can be looked up again.
func Refreshable(kind, source string) bool {
	switch source {
	case catalog.TMDB:
		return kind == catalog.Movie || kind == catalog.TV
	case catalog.YouTube:
		return kind == catalog.YouTube
	case catalog.Kakao, catalog.Naver:
		return kind == catalog.Book
	}
	return false
}

// RefreshResult lists the works columns or extra keys that changed.
type RefreshResult struct {
	Work          Work
	Changed       []string
	ArtworkQueued bool
}

// Refresher fetches provider metadata again for one work.
type Refresher struct {
	DB        *sql.DB
	Providers Providers
	Now       func() time.Time
}

// Refresh asks the work's own provider again, by its stored source and
// source ID only, and merges the answer into works. A field the provider
// leaves empty keeps its stored value, so a partial answer never clears
// anything. entries, rounds, tags, image paths, color, extra.watch and image
// candidates of queued jobs are never written. Artwork is queued only for a
// slot that has no stored image and no queued or running job. A work deleted
// meanwhile is reported as ErrWorkNotFound and never recreated.
func (r *Refresher) Refresh(ctx context.Context, id string) (RefreshResult, error) {
	q := db.New(r.DB)
	src, err := q.GetWorkSource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return RefreshResult{}, ErrWorkNotFound
	}
	if err != nil {
		return RefreshResult{}, fmt.Errorf("load work source: %w", err)
	}
	meta, err := r.fetch(ctx, src.Type, src.Source, src.SourceID)
	if err != nil {
		return RefreshResult{}, err
	}
	return r.store(ctx, id, src, meta)
}

func (r *Refresher) fetch(ctx context.Context, kind, source, stored string) (catalog.Metadata, error) {
	if !Refreshable(kind, source) {
		return catalog.Metadata{}, ErrRefreshUnsupported
	}
	remote := stored
	if source == catalog.TMDB {
		var ok bool
		if remote, ok = strings.CutPrefix(stored, kind+":"); !ok || remote == "" {
			return catalog.Metadata{}, ErrRefreshUnsupported
		}
	}
	ctx, cancel := context.WithTimeout(ctx, RefreshTimeout)
	defer cancel()
	var meta catalog.Metadata
	err := catalog.ErrNotConfigured
	switch source {
	case catalog.TMDB:
		if configured(r.Providers.Screen) {
			meta, err = r.Providers.Screen.Detail(ctx, kind, remote)
		}
	case catalog.YouTube:
		if configured(r.Providers.Video) {
			meta, err = r.Providers.Video.Resolve(ctx, remote)
		}
	default:
		if b := r.Providers.book(source); configured(b) {
			meta, err = b.Detail(ctx, remote)
		}
	}
	switch {
	case err == nil && meta.SourceID == remote && strings.TrimSpace(meta.Title) != "":
		return meta, nil
	case err == nil:
		return meta, fmt.Errorf("%w: provider returned a different item", ErrProviderFailed)
	case errors.Is(err, catalog.ErrNotConfigured):
		return meta, ErrProviderMissing
	case errors.Is(err, catalog.ErrNotFound), errors.Is(err, catalog.ErrInvalidInput):
		return meta, ErrProviderNotFound
	default:
		return meta, fmt.Errorf("%w: %w", ErrProviderFailed, err)
	}
}

func pick[T comparable](old *T, fresh *T, name string, changed *[]string) *T {
	if fresh == nil {
		return old
	}
	if old == nil || *old != *fresh {
		*changed = append(*changed, name)
	}
	return fresh
}

func (r *Refresher) store(ctx context.Context, id string, src db.GetWorkSourceRow, meta catalog.Metadata) (RefreshResult, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	// The provider call is over; the write transaction is short (_txlock=immediate).
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return RefreshResult{}, fmt.Errorf("begin refresh: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	q := db.New(tx)
	row, err := q.GetWork(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return RefreshResult{}, ErrWorkNotFound
	}
	if err != nil {
		return RefreshResult{}, fmt.Errorf("load work: %w", err)
	}
	w := row.Work
	if w.Source != src.Source || w.SourceID != src.SourceID || w.Type != src.Type {
		// Deleted and something else registered under the same ID: never write it.
		return RefreshResult{}, ErrWorkNotFound
	}
	var changed []string
	title := *pick(&w.Title, text(meta.Title), "title", &changed)
	original := pick(w.OriginalTitle, text(meta.OriginalTitle), "originalTitle", &changed)
	release := pick(w.ReleaseDate, text(catalog.Date(meta.ReleaseDate)), "releaseDate", &changed)
	runtime := pick(w.RuntimeMin, count(meta.RuntimeMin), "runtimeMin", &changed)
	episodes := pick(w.EpisodeCount, count(meta.EpisodeCount), "episodeCount", &changed)
	episodeRuntime := pick(w.EpisodeRuntime, count(meta.EpisodeRuntime), "episodeRuntime", &changed)
	duration := pick(w.DurationSec, count(meta.DurationSec), "durationSec", &changed)
	pages := pick(w.PageCount, count(meta.PageCount), "pageCount", &changed)
	description := pick(w.Description, text(meta.Description), "description", &changed)
	link := pick(w.Url, text(meta.URL), "url", &changed)
	creators := w.Creators
	if names := cleanNames(meta.Creators); len(names) > 0 {
		data, err := json.Marshal(names)
		if err != nil {
			return RefreshResult{}, fmt.Errorf("encode creators: %w", err)
		}
		var old []string
		if json.Unmarshal([]byte(w.Creators), &old) != nil || !slices.Equal(old, names) {
			changed = append(changed, "creators")
		}
		creators = string(data)
	}
	var current Artwork
	if err := json.Unmarshal([]byte(w.Extra), &current); err != nil {
		return RefreshResult{}, fmt.Errorf("decode extra: %w", err)
	}
	// Only these keys of extra are provider metadata; everything else stays.
	set := []any{}
	if genres := cleanNames(meta.Genres); len(genres) > 0 && !slices.Equal(genres, current.Genres) {
		data, _ := json.Marshal(genres)
		set = append(set, "$.genres", string(data))
		changed = append(changed, "genres")
	}
	if w.Source == catalog.TMDB {
		if cast := cleanCast(meta.Cast); len(cast) > 0 && !slices.Equal(cast, current.Cast) {
			data, _ := json.Marshal(cast)
			set = append(set, "$.cast", string(data))
			changed = append(changed, "cast")
		}
	}
	if len(changed) > 0 {
		extraExpr, args := "extra", []any{}
		for i := 0; i < len(set); i += 2 {
			extraExpr = "json_set(" + extraExpr + ", ?, json(?))"
			args = append(args, set[i], set[i+1])
		}
		args = append([]any{title, original, creators, release, runtime, episodes, episodeRuntime, duration, pages, description, link}, args...)
		args = append(args, now().UTC().Format(db.TimestampLayout), id)
		res, err := tx.ExecContext(ctx, `
UPDATE works SET title = ?, original_title = ?, creators = ?, release_date = ?, runtime_min = ?, episode_count = ?,
  episode_runtime = ?, duration_sec = ?, page_count = ?, description = ?, url = ?, extra = `+extraExpr+`, updated_at = ?
WHERE id = ?`, args...)
		if err != nil {
			return RefreshResult{}, fmt.Errorf("update work metadata: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return RefreshResult{}, ErrWorkNotFound
		}
	}
	queued, err := queueMissingArtwork(ctx, tx, w, meta)
	if err != nil {
		return RefreshResult{}, err
	}
	row, err = q.GetWork(ctx, id)
	if err != nil {
		return RefreshResult{}, fmt.Errorf("reload work: %w", err)
	}
	view, err := FromRow(row.Work, row.Entry)
	if err != nil {
		return RefreshResult{}, err
	}
	if err := AttachWatch(ctx, q, &view, row.Work.Extra); err != nil {
		return RefreshResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RefreshResult{}, fmt.Errorf("commit refresh: %w", err)
	}
	if changed == nil {
		changed = []string{}
	}
	return RefreshResult{Work: view, Changed: changed, ArtworkQueued: queued}, nil
}

// queueMissingArtwork queues a download only for a slot with no stored image
// and no queued or running job, so existing artwork and jobs in flight (and
// their candidates) stay as they are. Image jobs never overwrite a stored path.
func queueMissingArtwork(ctx context.Context, tx *sql.Tx, w db.Work, meta catalog.Metadata) (bool, error) {
	busy := func(kind string) (bool, error) {
		var n int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE subject_id = ? AND kind = ? AND status IN ('queued', 'running')`, w.ID, kind).Scan(&n)
		if err != nil {
			return false, fmt.Errorf("check image jobs: %w", err)
		}
		return n > 0, nil
	}
	var in jobs.ImageInput
	if (w.PosterPath == nil || *w.PosterPath == "") && len(meta.PosterURLs) > 0 {
		b, err := busy(jobs.KindImagePoster)
		if err != nil {
			return false, err
		}
		if !b {
			in.Poster = meta.PosterURLs
		}
	}
	if (w.BackdropPath == nil || *w.BackdropPath == "") && len(meta.BackdropURLs) > 0 {
		b, err := busy(jobs.KindImageBackdrop)
		if err != nil {
			return false, err
		}
		if !b {
			in.Backdrop = meta.BackdropURLs
		}
	}
	if len(in.Poster) == 0 && len(in.Backdrop) == 0 {
		return false, nil
	}
	var before int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE subject_id = ?`, w.ID).Scan(&before); err != nil {
		return false, fmt.Errorf("count jobs: %w", err)
	}
	if err := jobs.EnqueueImages(ctx, tx, w.ID, in); err != nil {
		return false, fmt.Errorf("queue artwork: %w", err)
	}
	var after int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE subject_id = ?`, w.ID).Scan(&after); err != nil {
		return false, fmt.Errorf("count jobs: %w", err)
	}
	return after > before, nil
}

func cleanNames(in []string) []string {
	out := []string{}
	for _, n := range in {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
