package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/pressly/goose/v3"
)

func provider(t *testing.T, conn *sql.DB) *goose.Provider {
	t.Helper()
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, conn, files)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func dumpEntries(t *testing.T, conn *sql.DB) []string {
	t.Helper()
	rows, err := conn.Query(`SELECT quote(id) || '|' || quote(work_id) || '|' || quote(status) || '|' || quote(rating) || '|' || quote(review) || '|' ||
		quote(started_at) || '|' || quote(finished_at) || '|' || seen_in_progress || '|' || seen_done || '|' || quote(created_at) || '|' ||
		quote(updated_at) || '|' || quote(platform) FROM entries ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func dumpRounds(t *testing.T, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) map[string]string {
	t.Helper()
	rows, err := q.QueryContext(context.Background(), `SELECT work_id, number, quote(finished_at), quote(rating), quote(platform), length(id) FROM rounds ORDER BY work_id, number`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var work, finished, rating, platform string
		var number, idLen int64
		if err := rows.Scan(&work, &number, &finished, &rating, &platform, &idLen); err != nil {
			t.Fatal(err)
		}
		if idLen != 32 {
			t.Fatalf("round id length = %d", idLen)
		}
		out[fmt.Sprintf("%s#%d", work, number)] = finished + " " + rating + " " + platform
	}
	return out
}

// An existing database at 00002 gains round 1 for finished, rated or done records only;
// entries keep every column and value.
func TestRoundsMigrationFromV2(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v2.db")
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(ON)"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	p := provider(t, conn)
	if _, err := p.UpTo(ctx, 2); err != nil {
		t.Fatal(err)
	}
	works := []string{"done-full", "done-bare", "wish-rated", "reading", "wish-empty", "dropped-dated", "platform-only", "done-platform"}
	for _, w := range works {
		if _, err := conn.ExecContext(ctx, `INSERT INTO works (id, type, source, source_id, title) VALUES (?, 'movie', 'manual', ?, ?)`, w, w, w); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.ExecContext(ctx, `
INSERT INTO entries (id, work_id, status, rating, review, started_at, finished_at, seen_in_progress, seen_done, created_at, updated_at, platform) VALUES
 ('e1', 'done-full', 'done', 9, '좋음', '2024-01-01', '2024-01-05', 1, 1, '2024-01-01T00:00:00.000Z', '2024-01-05T00:00:00.000Z', NULL),
 ('e2', 'done-bare', 'done', NULL, NULL, NULL, NULL, 0, 1, '2024-02-01T00:00:00.000Z', '2024-02-02T00:00:00.000Z', NULL),
 ('e3', 'wish-rated', 'wishlist', 4, NULL, NULL, NULL, 0, 0, '2024-03-01T00:00:00.000Z', '2024-03-01T00:00:00.000Z', NULL),
 ('e4', 'reading', 'in_progress', NULL, NULL, '2024-04-01', NULL, 1, 0, '2024-04-01T00:00:00.000Z', '2024-04-01T00:00:00.000Z', NULL),
 ('e5', 'wish-empty', 'wishlist', NULL, NULL, NULL, NULL, 0, 0, '2024-05-01T00:00:00.000Z', '2024-05-01T00:00:00.000Z', NULL),
 ('e6', 'dropped-dated', 'dropped', NULL, '그만', NULL, '2024-06-03', 0, 0, '2024-06-01T00:00:00.000Z', '2024-06-03T00:00:00.000Z', NULL),
 ('e7', 'platform-only', 'wishlist', NULL, NULL, NULL, NULL, 0, 0, '2024-07-01T00:00:00.000Z', '2024-07-01T00:00:00.000Z', '넷플릭스'),
 ('e8', 'done-platform', 'done', 10, NULL, NULL, '2024-08-08', 0, 1, '2024-08-01T00:00:00.000Z', '2024-08-08T00:00:00.000Z', '극장')`); err != nil {
		t.Fatal(err)
	}
	before := dumpEntries(t, conn)
	var worksBefore int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM works`).Scan(&worksBefore); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	// The real startup path applies 00003 and later.
	migrated, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	if v, err := SchemaVersion(ctx, migrated); err != nil || v < 3 {
		t.Fatalf("schema version = %d, %v", v, err)
	}
	if after := dumpEntries(t, migrated); !reflect.DeepEqual(before, after) {
		t.Fatalf("entries changed:\nbefore %v\nafter  %v", before, after)
	}
	var worksAfter int
	if err := migrated.QueryRowContext(ctx, `SELECT count(*) FROM works`).Scan(&worksAfter); err != nil || worksAfter != worksBefore {
		t.Fatalf("works = %d, %v", worksAfter, err)
	}
	want := map[string]string{
		"done-full#1":     "'2024-01-05' 9 NULL",
		"done-bare#1":     "NULL NULL NULL",
		"wish-rated#1":    "NULL 4 NULL",
		"dropped-dated#1": "'2024-06-03' NULL NULL",
		"done-platform#1": "'2024-08-08' 10 '극장'",
	}
	if got := dumpRounds(t, migrated); !reflect.DeepEqual(got, want) {
		t.Fatalf("rounds = %v\nwant %v", got, want)
	}

	// Down fails (as in 00001 and 00002) instead of dropping recorded rounds.
	if _, err := provider(t, migrated).Down(ctx); err == nil {
		t.Fatal("down succeeded")
	}
	if got := dumpRounds(t, migrated); len(got) != len(want) {
		t.Fatalf("rounds after refused down = %v", got)
	}
	if v, err := SchemaVersion(ctx, migrated); err != nil || v < 3 {
		t.Fatalf("schema version after refused down = %d, %v", v, err)
	}
}

// Every entry writer keeps round 1 in step; a cleared entry keeps its round.
func TestRoundOneFollowsEntry(t *testing.T) {
	ctx := t.Context()
	conn, err := Open(ctx, filepath.Join(t.TempDir(), "new.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range []string{"a", "b"} {
		exec(`INSERT INTO works (id, type, source, source_id, title) VALUES (?, 'movie', 'manual', ?, ?)`, w, w, w)
	}
	exec(`INSERT INTO entries (id, work_id, status) VALUES ('ea', 'a', 'wishlist')`)
	exec(`INSERT INTO entries (id, work_id, status, rating) VALUES ('eb', 'b', 'wishlist', 6)`)
	if got := dumpRounds(t, conn); !reflect.DeepEqual(got, map[string]string{"b#1": "NULL 6 NULL"}) {
		t.Fatalf("insert rounds = %v", got)
	}
	exec(`UPDATE entries SET review = '메모', started_at = '2024-01-01' WHERE work_id = 'a'`)
	if got := dumpRounds(t, conn); len(got) != 1 {
		t.Fatalf("review/start date created a round: %v", got)
	}
	exec(`UPDATE entries SET status = 'done', finished_at = '2024-02-02', platform = '왓챠' WHERE work_id = 'a'`)
	exec(`UPDATE entries SET rating = NULL WHERE work_id = 'b'`)
	want := map[string]string{"a#1": "'2024-02-02' NULL '왓챠'", "b#1": "NULL NULL NULL"}
	if got := dumpRounds(t, conn); !reflect.DeepEqual(got, want) {
		t.Fatalf("rounds = %v\nwant %v", got, want)
	}
	// Deleting the work cascades instead of failing on the reference.
	exec(`DELETE FROM entries WHERE work_id = 'a'`)
	exec(`DELETE FROM works WHERE id = 'a'`)
	if got := dumpRounds(t, conn); !reflect.DeepEqual(got, map[string]string{"b#1": "NULL NULL NULL"}) {
		t.Fatalf("after delete = %v", got)
	}
}
