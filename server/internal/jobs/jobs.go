// Package jobs is a small SQLite-backed background queue. Step 3 uses it for
// artwork downloads; later steps can add kinds without changing the schema.
package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/media/images"
)

// Job kinds and statuses (statuses match the jobs.status CHECK constraint).
const (
	KindImagePoster   = "image.poster"
	KindImageBackdrop = "image.backdrop"

	StatusQueued  = "queued"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)

const (
	defaultMaxAttempts = 5
	defaultPoll        = time.Second
	jobTimeout         = 2 * time.Minute
	maxErrorRunes      = 300
)

// Event is published when a job reaches a terminal status. The work's image
// fields in the database are already updated when a done event is delivered.
type Event struct {
	ID        string
	Kind      string
	SubjectID string // works.id for image jobs
	Status    string // done | failed | skipped
}

// ImageStore is the part of images.Store the queue needs.
type ImageStore interface {
	Save(ctx context.Context, kind images.Kind, candidates []string) (images.Result, error)
}

// Queue runs jobs for one database. Run it from exactly one goroutine per DB:
// startup treats every "running" row as left over from a crashed process.
type Queue struct {
	db          *sql.DB
	images      ImageStore
	now         func() time.Time
	poll        time.Duration
	maxAttempts int64
	backoff     func(attempt int64) time.Duration
	wake        chan struct{}
	running     atomic.Bool
	handlers    map[string]handler
}

// New returns a Queue that stores images with store.
func New(conn *sql.DB, store ImageStore) *Queue {
	return &Queue{
		db: conn, images: store, now: time.Now, poll: defaultPoll, maxAttempts: defaultMaxAttempts,
		backoff: defaultBackoff, wake: make(chan struct{}, 1), handlers: map[string]handler{},
	}
}

// defaultBackoff is 30s, 1m, 2m, 4m... capped at 15 minutes.
func defaultBackoff(attempt int64) time.Duration {
	d := 30 * time.Second << min(max(attempt-1, 0), 6)
	return min(d, 15*time.Minute)
}

// Wake asks the worker to look for work now, e.g. after a registration commits.
func (q *Queue) Wake() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Run recovers interrupted jobs, then processes jobs until ctx ends. notify is
// called synchronously from the worker and must not block; it may be nil.
// Run returns nil on cancellation.
func (q *Queue) Run(ctx context.Context, notify func(Event)) error {
	if !q.running.CompareAndSwap(false, true) {
		return errors.New("job queue is already running")
	}
	defer q.running.Store(false)
	if err := q.recover(ctx); err != nil {
		return fmt.Errorf("recover jobs: %w", err)
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		worked, err := q.runOne(ctx, notify)
		if err != nil && ctx.Err() == nil {
			slog.Warn("job queue step failed", "error", err)
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-q.wake:
		case <-time.After(q.poll):
		}
	}
}

func (q *Queue) stamp(t time.Time) string { return t.UTC().Format(db.TimestampLayout) }

// recover returns jobs left running by a crash to the queue. Attempts are
// counted at claim time, so a job that keeps crashing the process still ends up
// failed instead of looping forever.
func (q *Queue) recover(ctx context.Context) error {
	kinds, err := json.Marshal(q.kinds())
	if err != nil {
		return fmt.Errorf("encode job kinds: %w", err)
	}
	// Each kind keeps its own attempt limit, the same one a live run uses.
	limits := map[string]int64{}
	for k, h := range q.handlers {
		if h.opts.MaxAttempts > 0 {
			limits[k] = h.opts.MaxAttempts
		}
	}
	perKind, err := json.Marshal(limits)
	if err != nil {
		return fmt.Errorf("encode job limits: %w", err)
	}
	_, err = q.db.ExecContext(ctx, `
UPDATE jobs SET
  status = CASE WHEN attempts >= COALESCE((SELECT value FROM json_each(?4) WHERE key = jobs.kind), ?1) THEN 'failed' ELSE 'queued' END,
  error = CASE WHEN attempts >= COALESCE((SELECT value FROM json_each(?4) WHERE key = jobs.kind), ?1) THEN 'interrupted too many times' ELSE error END,
  updated_at = ?2
WHERE status = 'running' AND kind IN (SELECT value FROM json_each(?3))`, q.maxAttempts, q.stamp(q.now()), string(kinds), string(perKind))
	return err
}

type claimed struct {
	id, kind, subject string
	attempts          int64
}

func (q *Queue) claim(ctx context.Context) (claimed, bool, error) {
	var c claimed
	now := q.stamp(q.now())
	kinds, err := json.Marshal(q.kinds())
	if err != nil {
		return c, false, fmt.Errorf("encode job kinds: %w", err)
	}
	// Artwork first, then new registrations, then backfill, so a large backfill
	// never delays the poster of a work the user just added.
	err = q.db.QueryRowContext(ctx, `
UPDATE jobs SET status = 'running', attempts = attempts + 1, updated_at = ?1
WHERE id = (
  SELECT id FROM jobs
  WHERE status = 'queued' AND kind IN (SELECT value FROM json_each(?2)) AND run_after <= ?1
  ORDER BY priority, run_after, created_at, id LIMIT 1)
RETURNING id, kind, subject_id, attempts`, now, string(kinds)).Scan(&c.id, &c.kind, &c.subject, &c.attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

func (q *Queue) runOne(ctx context.Context, notify func(Event)) (bool, error) {
	j, ok, err := q.claim(ctx)
	if err != nil || !ok {
		return false, err
	}
	return true, q.process(ctx, j, notify)
}

func (q *Queue) emit(notify func(Event), j claimed, status string) {
	if notify == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("job event callback panicked", "panic", r)
		}
	}()
	notify(Event{ID: j.id, Kind: j.kind, SubjectID: j.subject, Status: status})
}

// writeCtx outlives cancellation so shutdown can still record job state.
func writeCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

func (q *Queue) process(ctx context.Context, j claimed, notify func(Event)) error {
	if h, ok := q.handlers[j.kind]; ok {
		return q.runHandler(ctx, j, h, notify)
	}
	kind := images.Poster
	if j.kind == KindImageBackdrop {
		kind = images.Backdrop
	}
	var path, extra sql.NullString
	column := "poster_path"
	if kind == images.Backdrop {
		column = "backdrop_path"
	}
	err := q.db.QueryRowContext(ctx, `SELECT `+column+`, extra FROM works WHERE id = ?`, j.subject).Scan(&path, &extra)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return q.finish(ctx, j, StatusSkipped, "work not found", notify)
	case err != nil:
		return q.requeue(ctx, j, false, err.Error())
	case path.String != "":
		return q.finish(ctx, j, StatusSkipped, "image already stored", notify)
	}
	candidates := candidatesFrom(extra.String, kind)
	if len(candidates) == 0 {
		return q.finish(ctx, j, StatusSkipped, "no image candidates", notify)
	}

	jctx, cancel := context.WithTimeout(ctx, jobTimeout)
	res, err := q.images.Save(jctx, kind, candidates)
	cancel()
	switch {
	case err == nil:
		return q.complete(ctx, j, kind, res, notify)
	case ctx.Err() != nil:
		return q.requeue(ctx, j, true, "") // shutdown is not the job's fault
	case images.IsTransient(err) || errors.Is(err, context.DeadlineExceeded):
		if j.attempts >= q.maxAttempts {
			return q.finish(ctx, j, StatusFailed, err.Error(), notify)
		}
		return q.requeue(ctx, j, false, err.Error())
	default:
		return q.finish(ctx, j, StatusFailed, err.Error(), notify)
	}
}

func candidatesFrom(extra string, kind images.Kind) []string {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(extra), &m) != nil {
		return nil
	}
	key := extraPosterKey
	if kind == images.Backdrop {
		key = extraBackdropKey
	}
	var list []string
	if json.Unmarshal(m[key], &list) != nil {
		return nil
	}
	valid := list[:0]
	for _, raw := range list {
		if images.ValidCandidate(raw) {
			valid = append(valid, raw)
		}
	}
	return valid
}

// complete stores the image fields and marks the job done in one transaction.
// Existing artwork is never overwritten.
func (q *Queue) complete(ctx context.Context, j claimed, kind images.Kind, res images.Result, notify func(Event)) error {
	wctx, cancel := writeCtx(ctx)
	defer cancel()
	now := q.stamp(q.now())
	tx, err := q.db.BeginTx(wctx, nil)
	if err != nil {
		return fmt.Errorf("begin job completion: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	var r sql.Result
	if kind == images.Poster {
		r, err = tx.ExecContext(wctx, `
UPDATE works SET poster_path = ?, thumbhash = ?, dominant_color = ?, updated_at = ?
WHERE id = ? AND COALESCE(poster_path, '') = ''`, res.Path, res.ThumbHash, res.DominantColor, now, j.subject)
	} else {
		r, err = tx.ExecContext(wctx, `
UPDATE works SET backdrop_path = ?,
  thumbhash = COALESCE(NULLIF(thumbhash, ''), ?), dominant_color = COALESCE(NULLIF(dominant_color, ''), ?), updated_at = ?
WHERE id = ? AND COALESCE(backdrop_path, '') = ''`, res.Path, res.ThumbHash, res.DominantColor, now, j.subject)
	}
	if err != nil {
		return fmt.Errorf("store image fields: %w", err)
	}
	status, msg := StatusDone, ""
	if n, _ := r.RowsAffected(); n == 0 {
		status, msg = StatusSkipped, "work changed while downloading"
	}
	if err := setStatus(wctx, tx, j.id, status, msg, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit job completion: %w", err)
	}
	q.emit(notify, j, status)
	return nil
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func setStatus(ctx context.Context, e execer, id, status, msg, now string) error {
	var errText any
	if msg != "" {
		errText = truncate(msg)
	}
	_, err := e.ExecContext(ctx, `UPDATE jobs SET status = ?, error = ?, updated_at = ? WHERE id = ?`, status, errText, now, id)
	if err != nil {
		return fmt.Errorf("update job status: %w", err)
	}
	return nil
}

func (q *Queue) finish(ctx context.Context, j claimed, status, msg string, notify func(Event)) error {
	wctx, cancel := writeCtx(ctx)
	defer cancel()
	if err := setStatus(wctx, q.db, j.id, status, msg, q.stamp(q.now())); err != nil {
		return err
	}
	q.emit(notify, j, status)
	return nil
}

// requeue puts the job back. refund gives the attempt back (used on shutdown).
func (q *Queue) requeue(ctx context.Context, j claimed, refund bool, msg string) error {
	at := q.now().Add(q.backoff(j.attempts))
	if refund {
		at = q.now()
	}
	return q.requeueAt(ctx, j, at, refund, msg)
}

func (q *Queue) requeueAt(ctx context.Context, j claimed, runAfter time.Time, refund bool, msg string) error {
	wctx, cancel := writeCtx(ctx)
	defer cancel()
	now := q.now()
	attempts := j.attempts
	if refund {
		attempts = j.attempts - 1
	}
	var errText any
	if msg != "" {
		errText = truncate(msg)
	}
	_, err := q.db.ExecContext(wctx, `
UPDATE jobs SET status = 'queued', attempts = ?, run_after = ?, error = COALESCE(?, error), updated_at = ? WHERE id = ?`,
		attempts, q.stamp(runAfter), errText, q.stamp(now), j.id)
	if err != nil {
		return fmt.Errorf("requeue job: %w", err)
	}
	return nil
}

func truncate(s string) string {
	if utf8.RuneCountInString(s) <= maxErrorRunes {
		return s
	}
	r := []rune(s)
	return string(r[:maxErrorRunes])
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate job id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
