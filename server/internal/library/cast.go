package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"my-library/server/internal/db"
	"my-library/server/internal/media/catalog"
)

// ErrCastUnsupported means the work has no TMDB credits (manual, book, YouTube).
var ErrCastUnsupported = errors.New("cast refresh is only for TMDB movies and TV")

// CastRefresh is the outcome. Updated is false when TMDB returned no cast, in
// which case any stored cast is kept.
type CastRefresh struct {
	Work    Work
	Updated bool
}

// RefreshCast fetches the TMDB cast for a registered movie or TV work and
// stores it under works.extra.cast. Only that key changes: json_set keeps every
// other extra key (including image job candidates written concurrently), and
// the work's metadata, entry, rounds and artwork are left as they are. A
// provider failure or empty credits never clears a stored cast.
func (r *Registrar) RefreshCast(ctx context.Context, id string) (CastRefresh, error) {
	q := db.New(r.DB)
	row, err := q.GetWork(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return CastRefresh{}, ErrWorkNotFound
	}
	if err != nil {
		return CastRefresh{}, fmt.Errorf("load work: %w", err)
	}
	w := row.Work
	remote, ok := strings.CutPrefix(w.SourceID, w.Type+":")
	if w.Source != catalog.TMDB || (w.Type != catalog.Movie && w.Type != catalog.TV) || !ok || remote == "" {
		return CastRefresh{}, ErrCastUnsupported
	}
	if r.Providers.Screen == nil {
		return CastRefresh{}, ErrProviderMissing
	}
	pctx, cancel := context.WithTimeout(ctx, RegisterTimeout)
	meta, err := r.Providers.Screen.Detail(pctx, w.Type, remote)
	cancel()
	switch {
	case errors.Is(err, catalog.ErrNotConfigured):
		return CastRefresh{}, ErrProviderMissing
	case errors.Is(err, catalog.ErrNotFound), errors.Is(err, catalog.ErrInvalidInput):
		return CastRefresh{}, ErrProviderNotFound
	case err != nil:
		return CastRefresh{}, fmt.Errorf("%w: %w", ErrProviderFailed, err)
	case meta.SourceID != remote:
		return CastRefresh{}, fmt.Errorf("%w: provider returned a different item", ErrProviderFailed)
	}
	cast := cleanCast(meta.Cast)
	updated := len(cast) > 0
	if updated {
		data, err := json.Marshal(cast)
		if err != nil {
			return CastRefresh{}, fmt.Errorf("encode cast: %w", err)
		}
		if n, err := q.SetWorkCast(ctx, db.SetWorkCastParams{Cast: string(data), ID: id}); err != nil {
			return CastRefresh{}, fmt.Errorf("store cast: %w", err)
		} else if n != 1 {
			return CastRefresh{}, ErrWorkNotFound // deleted meanwhile
		}
	}
	row, err = q.GetWork(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return CastRefresh{}, ErrWorkNotFound
	}
	if err != nil {
		return CastRefresh{}, fmt.Errorf("reload work: %w", err)
	}
	view, err := FromRow(row.Work, row.Entry)
	return CastRefresh{Work: view, Updated: updated}, err
}

// cleanCast drops empty and repeated names and keeps the first five.
func cleanCast(names []string) []string {
	out := make([]string, 0, 5)
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		if out = append(out, n); len(out) == 5 {
			break
		}
	}
	return out
}
