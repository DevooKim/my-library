package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"my-library/server/internal/db"
)

// Metadata job kinds. tmdb.* jobs are about one work (subject = works.id);
// watch.* jobs are about providers shared by many works.
const (
	KindTMDBCast     = "tmdb.cast"     // fill an empty cast
	KindTMDBWatch    = "tmdb.watch"    // KR flatrate providers of a work
	KindWatchCatalog = "watch.catalog" // KR provider list, for the fixed platform logos (subject = region)
	KindWatchLogo    = "watch.logo"    // store one provider logo locally (subject = provider id)

	// KindAIYouTubeSummary summarizes and tags one YouTube work. It is only
	// queued when the user asks for it on the detail page, never automatically.
	KindAIYouTubeSummary = "ai.youtube_summary"
)

// Priorities: lower runs first among ready jobs.
const (
	PriorityArtwork  = 0
	PriorityNew      = 1 // follow-up of a registration the user is looking at
	PriorityBackfill = 2 // existing works filled after an upgrade
)

// Handler runs one job. A nil error marks it done. Use Skip, Retry and
// RetryAt to choose another outcome; any other error fails the job for good.
// Handlers must not hold a write transaction across an external call.
type Handler func(ctx context.Context, subject string) error

// HandlerOptions bound one kind. Zero values use the queue defaults.
type HandlerOptions struct {
	Timeout     time.Duration
	MaxAttempts int64
}

type handler struct {
	run  Handler
	opts HandlerOptions
}

type outcome struct {
	skip      bool
	transient bool
	at        time.Time
	refund    bool
	err       error
}

func (o *outcome) Error() string {
	if o.err == nil {
		return "job outcome"
	}
	return o.err.Error()
}

func (o *outcome) Unwrap() error { return o.err }

// Skip ends the job as skipped: there is nothing (more) to do.
func Skip(reason string) error { return &outcome{skip: true, err: errors.New(reason)} }

// Retry requeues with backoff and counts the attempt; after the kind's last
// attempt the job fails.
func Retry(err error) error { return &outcome{transient: true, err: err} }

// RetryAt requeues to run no earlier than at. With refund the attempt is not
// counted (the job never reached the provider); without, it is, and the last
// attempt fails the job.
func RetryAt(at time.Time, refund bool, err error) error {
	return &outcome{transient: true, at: at, refund: refund, err: err}
}

// Register adds a job kind. Call before Run.
func (q *Queue) Register(kind string, run Handler, opts HandlerOptions) {
	if q.running.Load() {
		panic("jobs: Register after Run")
	}
	q.handlers[kind] = handler{run: run, opts: opts}
}

// Kinds the worker claims, recovers and runs.
func (q *Queue) kinds() []string {
	out := []string{KindImagePoster, KindImageBackdrop}
	for k := range q.handlers {
		out = append(out, k)
	}
	return out
}

func (q *Queue) runHandler(ctx context.Context, j claimed, h handler, notify func(Event)) error {
	timeout := h.opts.Timeout
	if timeout <= 0 {
		timeout = jobTimeout
	}
	maxAttempts := h.opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = q.maxAttempts
	}
	jctx, cancel := context.WithTimeout(ctx, timeout)
	err := h.run(jctx, j.subject)
	cancel()
	var o *outcome
	switch {
	case err == nil:
		return q.finish(ctx, j, StatusDone, "", notify)
	case ctx.Err() != nil:
		return q.requeueAt(ctx, j, q.now(), true, "") // shutdown is not the job's fault
	case errors.As(err, &o) && o.skip:
		return q.finish(ctx, j, StatusSkipped, err.Error(), notify)
	case errors.As(err, &o) && o.transient, errors.Is(err, context.DeadlineExceeded):
		refund := o != nil && o.refund
		if !refund && j.attempts >= maxAttempts {
			return q.finish(ctx, j, StatusFailed, err.Error(), notify)
		}
		at := q.now().Add(q.backoff(j.attempts))
		if o != nil && !o.at.IsZero() {
			at = o.at
		}
		return q.requeueAt(ctx, j, at, refund, err.Error())
	default:
		return q.finish(ctx, j, StatusFailed, err.Error(), notify)
	}
}

// Enqueue adds one job for (kind, subject) unless any job for that pair
// exists, in any status: a finished, failed or skipped row is the record that
// it was already tried, so re-running Enqueue (e.g. on every start) never
// repeats a call. It reports whether a job was added.
func Enqueue(ctx context.Context, tx DBTX, kind, subject string, priority int) (bool, error) {
	id, err := newID()
	if err != nil {
		return false, err
	}
	now := time.Now().UTC().Format(db.TimestampLayout)
	sum := sha256.Sum256([]byte(kind + "\n" + subject))
	r, err := tx.ExecContext(ctx, `
INSERT INTO jobs (id, kind, subject_id, input_hash, priority, run_after, created_at, updated_at)
SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?6, ?6
WHERE NOT EXISTS (SELECT 1 FROM jobs WHERE kind = ?2 AND subject_id = ?3)`,
		id, kind, subject, hex.EncodeToString(sum[:]), priority, now)
	if err != nil {
		return false, fmt.Errorf("enqueue %s job: %w", kind, err)
	}
	n, _ := r.RowsAffected()
	return n == 1, nil
}

// Reopen puts back skipped jobs of kind whose reason was exactly reason (e.g.
// the provider was not configured), so a later start can try them once more.
func Reopen(ctx context.Context, tx DBTX, kind, reason string) (int64, error) {
	now := time.Now().UTC().Format(db.TimestampLayout)
	r, err := tx.ExecContext(ctx, `
UPDATE jobs SET status = 'queued', attempts = 0, error = NULL, run_after = ?, updated_at = ?
WHERE kind = ? AND status = 'skipped' AND error = ?`, now, now, kind, reason)
	if err != nil {
		return 0, fmt.Errorf("reopen %s jobs: %w", kind, err)
	}
	return r.RowsAffected()
}

// RunReady processes the jobs that are ready now, one at a time, and returns
// how many ran. Run is the worker; this is for tests and one-off tools and
// must not run alongside Run on the same database.
func (q *Queue) RunReady(ctx context.Context, notify func(Event)) (int, error) {
	n := 0
	for ctx.Err() == nil {
		worked, err := q.runOne(ctx, notify)
		if err != nil || !worked {
			return n, err
		}
		n++
	}
	return n, ctx.Err()
}
