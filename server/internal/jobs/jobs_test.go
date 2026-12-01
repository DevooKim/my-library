package jobs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/media/images"
)

const (
	poster1   = "https://image.tmdb.org/t/p/original/p1.jpg"
	poster2   = "https://image.tmdb.org/t/p/w500/p2.jpg"
	backdrop1 = "https://image.tmdb.org/t/p/original/b1.jpg"
)

type fakeStore struct {
	mu    sync.Mutex
	calls []images.Kind
	got   [][]string
	fn    func(call int, kind images.Kind) (images.Result, error)
}

func (f *fakeStore) Save(ctx context.Context, kind images.Kind, c []string) (images.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, kind)
	f.got = append(f.got, append([]string(nil), c...))
	n := len(f.calls)
	f.mu.Unlock()
	return f.fn(n, kind)
}

func ok(_ int, kind images.Kind) (images.Result, error) {
	return images.Result{Path: "images/" + string(kind) + ".jpg", ThumbHash: "hash-" + string(kind), DominantColor: "#112233"}, nil
}

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := db.Open(context.Background(), t.TempDir()+"/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func addWork(t *testing.T, conn *sql.DB, id string) {
	t.Helper()
	_, err := conn.Exec(`INSERT INTO works (id, type, source, source_id, title) VALUES (?, 'movie', 'tmdb', ?, 't')`, id, "movie:"+id)
	if err != nil {
		t.Fatal(err)
	}
}

func enqueue(t *testing.T, conn *sql.DB, work string, in ImageInput) {
	t.Helper()
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := EnqueueImages(context.Background(), tx, work, in); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

type jobRow struct {
	status   string
	attempts int
	err      string
}

func jobsOf(t *testing.T, conn *sql.DB) map[string]jobRow {
	t.Helper()
	rows, err := conn.Query(`SELECT kind, status, attempts, COALESCE(error, '') FROM jobs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]jobRow{}
	for rows.Next() {
		var k string
		var r jobRow
		if err := rows.Scan(&k, &r.status, &r.attempts, &r.err); err != nil {
			t.Fatal(err)
		}
		out[k] = r
	}
	return out
}

// start runs the queue and returns a stop function plus the event channel.
func start(t *testing.T, q *Queue) (stop func(), events chan Event) {
	t.Helper()
	if q.poll == defaultPoll {
		q.poll = 5 * time.Millisecond
	}
	events = make(chan Event, 32)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- q.Run(ctx, func(e Event) { events <- e }) }()
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}, events
}

func waitEvents(t *testing.T, ch chan Event, n int) []Event {
	t.Helper()
	var out []Event
	for len(out) < n {
		select {
		case e := <-ch:
			out = append(out, e)
		case <-time.After(5 * time.Second):
			t.Fatalf("got %d of %d events: %v", len(out), n, out)
		}
	}
	return out
}

func TestSuccess(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1, poster2}, Backdrop: []string{backdrop1}})
	store := &fakeStore{fn: ok}
	q := New(conn, store)
	stop, events := start(t, q)
	defer stop()
	evs := waitEvents(t, events, 2)
	for _, e := range evs {
		if e.Status != StatusDone || e.SubjectID != "w1" || e.ID == "" {
			t.Fatalf("event %+v", e)
		}
	}
	var poster, backdrop, hash, color string
	if err := conn.QueryRow(`SELECT poster_path, backdrop_path, thumbhash, dominant_color FROM works WHERE id='w1'`).
		Scan(&poster, &backdrop, &hash, &color); err != nil {
		t.Fatal(err)
	}
	// Poster is the primary image: its hash and colour win over the backdrop's.
	if poster != "images/poster.jpg" || backdrop != "images/backdrop.jpg" || hash != "hash-poster" || color != "#112233" {
		t.Fatalf("work = %q %q %q %q", poster, backdrop, hash, color)
	}
	if strings.Join(store.got[0], ",") != poster1+","+poster2 && strings.Join(store.got[1], ",") != poster1+","+poster2 {
		t.Fatalf("candidates = %v", store.got)
	}
	for k, j := range jobsOf(t, conn) {
		if j.status != StatusDone || j.attempts != 1 {
			t.Fatalf("%s = %+v", k, j)
		}
	}
}

func TestPermanentFailureIsNotRetried(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1}})
	store := &fakeStore{fn: func(int, images.Kind) (images.Result, error) {
		return images.Result{}, errors.New("no usable image: candidate 1: image CDN returned HTTP 404")
	}}
	stop, events := start(t, New(conn, store))
	defer stop()
	if e := waitEvents(t, events, 1)[0]; e.Status != StatusFailed {
		t.Fatalf("event %+v", e)
	}
	j := jobsOf(t, conn)[KindImagePoster]
	if j.status != StatusFailed || j.attempts != 1 || !strings.Contains(j.err, "404") {
		t.Fatalf("job = %+v", j)
	}
	var path sql.NullString
	conn.QueryRow(`SELECT poster_path FROM works WHERE id='w1'`).Scan(&path)
	if path.Valid {
		t.Fatalf("poster_path = %q", path.String)
	}
}

func TestTransientFailureRetriesThenSucceeds(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1}})
	store := &fakeStore{fn: func(n int, k images.Kind) (images.Result, error) {
		if n < 3 {
			return images.Result{}, errors.Join(errors.New("candidate 1"), transientForTest())
		}
		return ok(n, k)
	}}
	q := New(conn, store)
	q.backoff = func(int64) time.Duration { return 0 }
	stop, events := start(t, q)
	defer stop()
	if e := waitEvents(t, events, 1)[0]; e.Status != StatusDone {
		t.Fatalf("event %+v", e)
	}
	if j := jobsOf(t, conn)[KindImagePoster]; j.attempts != 3 || j.status != StatusDone {
		t.Fatalf("job = %+v", j)
	}
}

func TestTransientFailureIsBounded(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1}})
	store := &fakeStore{fn: func(int, images.Kind) (images.Result, error) { return images.Result{}, transientForTest() }}
	q := New(conn, store)
	q.maxAttempts = 3
	q.backoff = func(int64) time.Duration { return 0 }
	stop, events := start(t, q)
	defer stop()
	if e := waitEvents(t, events, 1)[0]; e.Status != StatusFailed {
		t.Fatalf("event %+v", e)
	}
	if j := jobsOf(t, conn)[KindImagePoster]; j.attempts != 3 || j.status != StatusFailed {
		t.Fatalf("job = %+v", j)
	}
	if len(store.calls) != 3 {
		t.Fatalf("calls = %d", len(store.calls))
	}
}

func TestBackoffDelaysRetry(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1}})
	store := &fakeStore{fn: func(int, images.Kind) (images.Result, error) { return images.Result{}, transientForTest() }}
	q := New(conn, store) // default backoff: at least 30s
	stop, _ := start(t, q)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j := jobsOf(t, conn)[KindImagePoster]; j.status == StatusQueued && j.attempts == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	stop()
	if j := jobsOf(t, conn)[KindImagePoster]; j.status != StatusQueued || j.attempts != 1 || len(store.calls) != 1 {
		t.Fatalf("job = %+v, calls = %d", j, len(store.calls))
	}
}

func TestRestartRecoversRunningJobs(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	addWork(t, conn, "w2")
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1}})
	enqueue(t, conn, "w2", ImageInput{Poster: []string{poster1}})
	// Simulate a crash: w1 was mid-download, w2 had crashed the process 5 times.
	if _, err := conn.Exec(`UPDATE jobs SET status='running', attempts=1 WHERE subject_id='w1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`UPDATE jobs SET status='running', attempts=5 WHERE subject_id='w2'`); err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{fn: ok}
	stop, events := start(t, New(conn, store))
	defer stop()
	if e := waitEvents(t, events, 1)[0]; e.SubjectID != "w1" || e.Status != StatusDone {
		t.Fatalf("event %+v", e)
	}
	var status, msg string
	conn.QueryRow(`SELECT status, error FROM jobs WHERE subject_id='w2'`).Scan(&status, &msg)
	if status != StatusFailed || msg == "" || len(store.calls) != 1 {
		t.Fatalf("w2 = %s %q, calls %d", status, msg, len(store.calls))
	}
}

func TestShutdownRequeuesWithoutPenalty(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1}})
	entered := make(chan struct{})
	q := New(conn, blockingStore{entered: entered})
	stop, _ := start(t, q)
	<-entered
	stop()
	if j := jobsOf(t, conn)[KindImagePoster]; j.status != StatusQueued || j.attempts != 0 {
		t.Fatalf("job = %+v", j)
	}
	// A new queue picks it up again.
	stop2, events := start(t, New(conn, &fakeStore{fn: ok}))
	defer stop2()
	if e := waitEvents(t, events, 1)[0]; e.Status != StatusDone {
		t.Fatalf("event %+v", e)
	}
}

type blockingStore struct{ entered chan struct{} }

func (b blockingStore) Save(ctx context.Context, _ images.Kind, _ []string) (images.Result, error) {
	close(b.entered)
	<-ctx.Done()
	return images.Result{}, ctx.Err()
}

func TestSkips(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "has")
	addWork(t, conn, "gone")
	if _, err := conn.Exec(`UPDATE works SET poster_path='images/existing.jpg' WHERE id='has'`); err != nil {
		t.Fatal(err)
	}
	enqueue(t, conn, "has", ImageInput{Poster: []string{poster1}})
	enqueue(t, conn, "gone", ImageInput{Poster: []string{poster1}})
	if _, err := conn.Exec(`DELETE FROM works WHERE id='gone'`); err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{fn: ok}
	stop, events := start(t, New(conn, store))
	defer stop()
	for _, e := range waitEvents(t, events, 2) {
		if e.Status != StatusSkipped {
			t.Fatalf("event %+v", e)
		}
	}
	if len(store.calls) != 0 {
		t.Fatalf("store called %d times", len(store.calls))
	}
	var path string
	conn.QueryRow(`SELECT poster_path FROM works WHERE id='has'`).Scan(&path)
	if path != "images/existing.jpg" {
		t.Fatalf("existing poster replaced: %q", path)
	}
}

func TestEnqueueTransactional(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	ctx := context.Background()
	tx, _ := conn.Begin()
	if err := EnqueueImages(ctx, tx, "w1", ImageInput{Poster: []string{poster1}}); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if n := len(jobsOf(t, conn)); n != 0 {
		t.Fatalf("%d jobs survived rollback", n)
	}
	var extra string
	conn.QueryRow(`SELECT extra FROM works WHERE id='w1'`).Scan(&extra)
	if extra != "{}" {
		t.Fatalf("extra = %s", extra)
	}

	tx, _ = conn.Begin()
	defer tx.Rollback()
	if err := EnqueueImages(ctx, tx, "missing", ImageInput{Poster: []string{poster1}}); !errors.Is(err, ErrWorkNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestEnqueueFiltersAndDedupes(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	enqueue(t, conn, "w1", ImageInput{
		Poster:   []string{"http://image.tmdb.org/a.jpg", "https://evil.example/a.jpg", poster1, poster1},
		Backdrop: []string{"https://evil.example/b.jpg"},
	})
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster2, poster1}}) // refreshes the queued job
	js := jobsOf(t, conn)
	if len(js) != 1 || js[KindImagePoster].status != StatusQueued {
		t.Fatalf("jobs = %+v", js)
	}
	var n int
	conn.QueryRow(`SELECT count(*) FROM jobs`).Scan(&n)
	var extra string
	conn.QueryRow(`SELECT extra FROM works WHERE id='w1'`).Scan(&extra)
	if n != 1 || extra != `{"_imagePoster":["`+poster2+`","`+poster1+`"]}` {
		t.Fatalf("jobs = %d, extra = %s", n, extra)
	}
}

func TestRunRejectsSecondWorker(t *testing.T) {
	conn := openDB(t)
	q := New(conn, &fakeStore{fn: ok})
	stop, _ := start(t, q)
	defer stop()
	time.Sleep(20 * time.Millisecond)
	if err := q.Run(context.Background(), nil); err == nil {
		t.Fatal("second Run accepted")
	}
}

func TestWakeSkipsPollingDelay(t *testing.T) {
	conn := openDB(t)
	addWork(t, conn, "w1")
	q := New(conn, &fakeStore{fn: ok})
	q.poll = time.Hour
	stop, events := start(t, q)
	defer stop()
	time.Sleep(30 * time.Millisecond)
	enqueue(t, conn, "w1", ImageInput{Poster: []string{poster1}})
	q.Wake()
	waitEvents(t, events, 1)
}

func transientForTest() error { return images.MarkTransient(errors.New("image CDN returned HTTP 503")) }
