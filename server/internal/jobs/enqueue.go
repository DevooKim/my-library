package jobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/media/images"
)

// Reserved works.extra keys holding provider candidates in priority order.
// Code that rewrites works.extra must preserve them until the jobs finish.
const (
	extraPosterKey   = "_imagePoster"
	extraBackdropKey = "_imageBackdrop"
)

// ErrWorkNotFound is returned when enqueueing images for an unknown work.
var ErrWorkNotFound = errors.New("work not found")

// ImageInput lists artwork candidates in priority order. Callers must pass
// URLs obtained server-side from a provider, never URLs typed by a user.
type ImageInput struct {
	Poster   []string
	Backdrop []string
}

// DBTX is satisfied by *sql.Tx, *sql.Conn and *sql.DB.
type DBTX interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// EnqueueImages records the candidates and queues one job per image slot, using
// the caller's transaction so a rolled-back registration leaves nothing behind.
// Candidates outside the approved HTTPS CDN list are dropped. An already-queued
// job for the same work and slot is refreshed instead of duplicated.
func EnqueueImages(ctx context.Context, tx DBTX, workID string, in ImageInput) error {
	slots := []struct {
		key, kind string
		urls      []string
	}{
		{extraPosterKey, KindImagePoster, in.Poster},
		{extraBackdropKey, KindImageBackdrop, in.Backdrop},
	}
	now := time.Now().UTC().Format(db.TimestampLayout)
	for _, s := range slots {
		urls := cleanCandidates(s.urls)
		if len(urls) == 0 {
			continue
		}
		encoded, err := json.Marshal(urls)
		if err != nil {
			return fmt.Errorf("encode image candidates: %w", err)
		}
		r, err := tx.ExecContext(ctx, `UPDATE works SET extra = json_set(extra, '$.'||?, json(?)) WHERE id = ?`,
			s.key, string(encoded), workID)
		if err != nil {
			return fmt.Errorf("store image candidates: %w", err)
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return ErrWorkNotFound
		}
		sum := sha256.Sum256(encoded)
		hash := hex.EncodeToString(sum[:])
		r, err = tx.ExecContext(ctx, `
UPDATE jobs SET input_hash = ?, run_after = ?, updated_at = ?
WHERE kind = ? AND subject_id = ? AND status = 'queued'`, hash, now, now, s.kind, workID)
		if err != nil {
			return fmt.Errorf("refresh image job: %w", err)
		}
		if n, _ := r.RowsAffected(); n > 0 {
			continue
		}
		id, err := newID()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO jobs (id, kind, subject_id, input_hash, run_after, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, s.kind, workID, hash, now, now, now); err != nil {
			return fmt.Errorf("insert image job: %w", err)
		}
	}
	return nil
}

func cleanCandidates(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, raw := range in {
		if len(out) == images.MaxCandidates {
			break
		}
		if seen[raw] || !images.ValidCandidate(raw) {
			continue
		}
		seen[raw] = true
		out = append(out, raw)
	}
	return out
}
