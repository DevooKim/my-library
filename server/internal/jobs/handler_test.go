package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"my-library/server/internal/media/images"
)

func runAll(t *testing.T, q *Queue) []Event {
	t.Helper()
	var evs []Event
	if _, err := q.RunReady(context.Background(), func(e Event) { evs = append(evs, e) }); err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestHandlerOutcomes(t *testing.T) {
	conn := openDB(t)
	q := New(conn, &fakeStore{fn: ok})
	q.backoff = func(int64) time.Duration { return 0 }
	results := map[string]error{
		"done": nil, "skip": Skip("nothing to do"), "fail": errors.New("broken"),
		"retry": Retry(errors.New("HTTP 503")), "late": RetryAt(time.Now().Add(time.Hour), false, errors.New("HTTP 429")),
		"paused": RetryAt(time.Now().Add(time.Hour), true, errors.New("paused")),
	}
	q.Register("test.kind", func(_ context.Context, subject string) error { return results[subject] }, HandlerOptions{MaxAttempts: 3})
	for s := range results {
		if added, err := Enqueue(context.Background(), conn, "test.kind", s, PriorityNew); err != nil || !added {
			t.Fatal(added, err)
		}
	}
	for range 5 {
		runAll(t, q)
	}
	rows, err := conn.Query(`SELECT subject_id, status, attempts, COALESCE(error, '') FROM jobs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]jobRow{}
	for rows.Next() {
		var s string
		var r jobRow
		if err := rows.Scan(&s, &r.status, &r.attempts, &r.err); err != nil {
			t.Fatal(err)
		}
		got[s] = r
	}
	want := map[string]jobRow{
		"done": {StatusDone, 1, ""}, "skip": {StatusSkipped, 1, "nothing to do"}, "fail": {StatusFailed, 1, "broken"},
		"retry": {StatusFailed, 3, "HTTP 503"}, "late": {StatusQueued, 1, "HTTP 429"}, "paused": {StatusQueued, 0, "paused"},
	}
	for s, w := range want {
		if got[s] != w {
			t.Errorf("%s = %+v, want %+v", s, got[s], w)
		}
	}
}

func TestEnqueueOncePerSubjectAndReopen(t *testing.T) {
	conn := openDB(t)
	ctx := context.Background()
	if added, _ := Enqueue(ctx, conn, KindTMDBCast, "w1", PriorityBackfill); !added {
		t.Fatal("first enqueue")
	}
	if _, err := conn.Exec(`UPDATE jobs SET status = 'failed'`); err != nil {
		t.Fatal(err)
	}
	// A failed (or done, or skipped) job is the record that it was tried.
	if added, _ := Enqueue(ctx, conn, KindTMDBCast, "w1", PriorityBackfill); added {
		t.Fatal("a tried job was queued again")
	}
	if added, _ := Enqueue(ctx, conn, KindTMDBWatch, "w1", PriorityBackfill); !added {
		t.Fatal("another kind for the same work")
	}
	if _, err := conn.Exec(`UPDATE jobs SET status = 'skipped', error = 'provider not configured', attempts = 1 WHERE kind = 'tmdb.watch'`); err != nil {
		t.Fatal(err)
	}
	if n, err := Reopen(ctx, conn, KindTMDBWatch, "provider not configured"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, _ := Reopen(ctx, conn, KindTMDBCast, "provider not configured"); n != 0 {
		t.Fatal("a failed job was reopened")
	}
	var status string
	var attempts int
	if err := conn.QueryRow(`SELECT status, attempts FROM jobs WHERE kind = 'tmdb.watch'`).Scan(&status, &attempts); err != nil || status != StatusQueued || attempts != 0 {
		t.Fatal(status, attempts, err)
	}
}

func TestArtworkRunsBeforeBackfill(t *testing.T) {
	conn := openDB(t)
	ctx := context.Background()
	var order []string
	q := New(conn, &fakeStore{fn: func(_ int, _ images.Kind) (images.Result, error) {
		order = append(order, "image")
		return ok(0, "poster")
	}})
	q.Register(KindTMDBWatch, func(_ context.Context, s string) error { order = append(order, s); return nil }, HandlerOptions{})
	for _, s := range []string{"old1", "old2"} {
		if _, err := Enqueue(ctx, conn, KindTMDBWatch, s, PriorityBackfill); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Enqueue(ctx, conn, KindTMDBWatch, "new", PriorityNew); err != nil {
		t.Fatal(err)
	}
	addWork(t, conn, "w1")
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1}})
	runAll(t, q)
	if len(order) != 4 || order[0] != "image" || order[1] != "new" {
		t.Fatalf("order = %v", order)
	}
}

func TestRecoverIncludesRegisteredKinds(t *testing.T) {
	conn := openDB(t)
	q := New(conn, &fakeStore{fn: ok})
	calls := 0
	q.Register(KindTMDBCast, func(context.Context, string) error { calls++; return nil }, HandlerOptions{MaxAttempts: 6})
	if _, err := conn.Exec(`INSERT INTO jobs (id, kind, subject_id, status, attempts) VALUES ('a', 'tmdb.cast', 'w', 'running', 5), ('b', 'tmdb.cast', 'x', 'running', 6), ('c', 'other.kind', 'y', 'running', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := q.recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	runAll(t, q)
	var a, b, c string
	if err := conn.QueryRow(`SELECT (SELECT status FROM jobs WHERE id = 'a'), (SELECT status FROM jobs WHERE id = 'b'), (SELECT status FROM jobs WHERE id = 'c')`).Scan(&a, &b, &c); err != nil {
		t.Fatal(err)
	}
	// Interrupted jobs resume (with the kind's own limit of 6, not the default 5); one that already used every attempt fails instead of looping; unknown kinds are left alone.
	if a != StatusDone || b != StatusFailed || c != StatusRunning || calls != 1 {
		t.Fatal(a, b, c, calls)
	}
}

func TestHandlerTimeoutIsBounded(t *testing.T) {
	conn := openDB(t)
	q := New(conn, &fakeStore{fn: ok})
	q.Register(KindTMDBCast, func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }, HandlerOptions{Timeout: 20 * time.Millisecond, MaxAttempts: 1})
	if _, err := Enqueue(context.Background(), conn, KindTMDBCast, "slow", PriorityBackfill); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	runAll(t, q)
	var status string
	if err := conn.QueryRow(`SELECT status FROM jobs`).Scan(&status); err != nil || status != StatusFailed || time.Since(start) > 2*time.Second {
		t.Fatal(status, err, time.Since(start))
	}
}
