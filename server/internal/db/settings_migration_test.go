package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// dumpTables renders every row of every table except the goose log and settings.
func dumpTables(t *testing.T, conn *sql.DB) map[string][]string {
	t.Helper()
	ctx := context.Background()
	rows, err := conn.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT IN ('goose_db_version', 'settings') AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	out := map[string][]string{}
	for _, table := range tables {
		r, err := conn.QueryContext(ctx, `SELECT * FROM "`+table+`" ORDER BY rowid`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := r.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for r.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			parts := make([]string, 0, len(cols))
			for i, v := range values {
				// Old schemas did not have this column; NULL keeps those works active.
				if table == "works" && cols[i] == "removed_at" && v == nil {
					continue
				}
				if b, ok := v.([]byte); ok {
					v = string(b)
				}
				parts = append(parts, fmt.Sprintf("%s=%v", cols[i], v))
			}
			out[table] = append(out[table], strings.Join(parts, "|"))
		}
		r.Close()
	}
	return out
}

func readSettings(t *testing.T, conn *sql.DB) (layout string, titles int64, ok bool) {
	t.Helper()
	err := conn.QueryRowContext(t.Context(), `SELECT library_layout, always_titles FROM settings WHERE id = 1`).Scan(&layout, &titles)
	if err == sql.ErrNoRows {
		return "", 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return layout, titles, true
}

// An existing database at 00004 gains an empty settings table; every other row stays as it was.
func TestSettingsMigrationFromV4(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v4.db")
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(ON)"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider(t, conn).UpTo(ctx, 4); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO works (id, type, source, source_id, title, extra) VALUES ('m1', 'movie', 'tmdb', '1', '영화', '{"cast":["가"],"watch":{"region":"KR","providers":[{"id":8,"name":"Netflix"}]}}')`,
		`INSERT INTO works (id, type, source, source_id, title) VALUES ('t1', 'tv', 'tmdb', '2-s1', '시즌')`,
		`INSERT INTO works (id, type, source, source_id, title) VALUES ('b1', 'book', 'manual', 'b1', '책')`,
		`INSERT INTO entries (id, work_id, status, rating, review, finished_at, platform) VALUES ('e1', 'm1', 'done', 8, '좋음', '2026-11-01', '넷플릭스')`,
		`INSERT INTO entries (id, work_id, status, platform) VALUES ('e2', 't1', 'in_progress', '예전 직접 입력')`,
		`INSERT INTO entries (id, work_id, status) VALUES ('e3', 'b1', 'wishlist')`,
		`INSERT INTO rounds (id, work_id, number, finished_at, rating, platform) VALUES ('00000000000000000000000000000002', 'm1', 2, '2026-11-20', 10, '극장')`,
		`INSERT INTO tags (id, name) VALUES ('g1', '태그')`,
		`INSERT INTO work_tags (work_id, tag_id, source) VALUES ('m1', 'g1', 'user')`,
		`INSERT INTO watch_providers (id, name, logo_source, logo_path) VALUES (8, 'Netflix', '/n.jpg', 'images/abc.jpg')`,
		`INSERT INTO jobs (id, kind, subject_id, status, priority) VALUES ('j1', 'tmdb.watch', 'm1', 'done', 2)`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	before := dumpTables(t, conn)
	if len(before["rounds"]) != 2 || len(before["entries"]) != 3 || len(before["jobs"]) != 1 {
		t.Fatalf("seed = %v", before)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	migrated, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	latest, err := LatestVersion()
	if err != nil {
		t.Fatal(err)
	}
	if v, err := SchemaVersion(ctx, migrated); err != nil || v != latest || v < 5 {
		t.Fatalf("schema version = %d (latest %d), %v", v, latest, err)
	}
	if after := dumpTables(t, migrated); !reflect.DeepEqual(before, after) {
		t.Fatalf("data changed:\nbefore %v\nafter  %v", before, after)
	}
	if _, _, ok := readSettings(t, migrated); ok {
		t.Fatal("migration wrote a settings row; defaults must come from the code")
	}

	// The table only takes known values and a single row.
	for _, q := range []string{
		`INSERT INTO settings (id, library_layout) VALUES (1, 'c')`,
		`INSERT INTO settings (id, always_titles) VALUES (1, 2)`,
		`INSERT INTO settings (id) VALUES (2)`,
	} {
		if _, err := migrated.ExecContext(ctx, q); err == nil {
			t.Fatalf("accepted %s", q)
		}
	}

	// Down refuses instead of dropping saved settings.
	if _, err := provider(t, migrated).Down(ctx); err == nil {
		t.Fatal("down succeeded")
	}
	if v, err := SchemaVersion(ctx, migrated); err != nil || v != latest {
		t.Fatalf("schema version after refused down = %d, %v", v, err)
	}

	// Reopening is a no-op.
	if err := migrated.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if after := dumpTables(t, again); !reflect.DeepEqual(before, after) {
		t.Fatal("data changed on reopen")
	}
}

// A brand-new database starts with the settings table and no row (defaults apply).
func TestSettingsOnNewDatabase(t *testing.T) {
	conn, err := Open(t.Context(), filepath.Join(t.TempDir(), "new.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, _, ok := readSettings(t, conn); ok {
		t.Fatal("new database has a settings row")
	}
	q := New(conn)
	if err := q.EnsureSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if layout, titles, ok := readSettings(t, conn); !ok || layout != "a" || titles != 0 {
		t.Fatalf("defaults = %q %d %v", layout, titles, ok)
	}
}
