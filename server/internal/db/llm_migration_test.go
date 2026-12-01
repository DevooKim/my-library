package db

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"
)

// An existing database at 00005 gains an empty llm_calls table; every other row stays as it was.
func TestLLMCallsMigrationFromV5(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v5.db")
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(ON)"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider(t, conn).UpTo(ctx, 5); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO works (id, type, source, source_id, title, extra) VALUES ('m1', 'movie', 'tmdb', '1', '영화', '{"cast":["가"]}')`,
		`INSERT INTO entries (id, work_id, status, rating, review, finished_at, platform) VALUES ('e1', 'm1', 'done', 8, '좋음', '2026-11-01', '넷플릭스')`,
		`INSERT INTO rounds (id, work_id, number, finished_at, rating) VALUES ('00000000000000000000000000000002', 'm1', 2, '2026-11-20', 10)`,
		`INSERT INTO tags (id, name) VALUES ('g1', '태그')`,
		`INSERT INTO work_tags (work_id, tag_id, source) VALUES ('m1', 'g1', 'user')`,
		`INSERT INTO jobs (id, kind, subject_id, status, priority) VALUES ('j1', 'tmdb.watch', 'm1', 'done', 2)`,
		`INSERT INTO settings (id, library_layout, always_titles) VALUES (1, 'b', 1)`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	before := dumpTables(t, conn)
	layout, titles, _ := readSettings(t, conn)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	migrated, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	if v, err := SchemaVersion(ctx, migrated); err != nil || v < 6 {
		t.Fatalf("schema version = %d, %v", v, err)
	}
	if after := dumpTables(t, migrated); !reflect.DeepEqual(before, after) {
		t.Fatalf("data changed:\nbefore %v\nafter  %v", before, after)
	}
	if l, ti, ok := readSettings(t, migrated); !ok || l != layout || ti != titles {
		t.Fatalf("settings changed: %q %d", l, ti)
	}
	q := New(migrated)
	if rows, err := q.RecentLLMCalls(ctx, 10); err != nil || len(rows) != 0 {
		t.Fatalf("llm_calls = %v, %v", rows, err)
	}

	// Constraints: known profile and status, error kind only on errors, 1-2 attempts.
	kind := "timeout"
	good := InsertLLMCallParams{CreatedAt: "2026-12-02T00:00:00.000Z", PromptName: "p", PromptVersion: 1, Profile: "fast", Model: "m", Status: "ok", Attempts: 1}
	if err := q.InsertLLMCall(ctx, good); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]InsertLLMCallParams{
		"profile":        {CreatedAt: good.CreatedAt, PromptName: "p", PromptVersion: 1, Profile: "slow", Model: "m", Status: "ok", Attempts: 1},
		"status":         {CreatedAt: good.CreatedAt, PromptName: "p", PromptVersion: 1, Profile: "fast", Model: "m", Status: "maybe", Attempts: 1},
		"ok with kind":   {CreatedAt: good.CreatedAt, PromptName: "p", PromptVersion: 1, Profile: "fast", Model: "m", Status: "ok", ErrorKind: &kind, Attempts: 1},
		"error no kind":  {CreatedAt: good.CreatedAt, PromptName: "p", PromptVersion: 1, Profile: "fast", Model: "m", Status: "error", Attempts: 1},
		"three attempts": {CreatedAt: good.CreatedAt, PromptName: "p", PromptVersion: 1, Profile: "fast", Model: "m", Status: "ok", Attempts: 3},
		"version 0":      {CreatedAt: good.CreatedAt, PromptName: "p", PromptVersion: 0, Profile: "fast", Model: "m", Status: "ok", Attempts: 1},
	} {
		if err := q.InsertLLMCall(ctx, bad); err == nil {
			t.Errorf("accepted %s", name)
		}
	}

	// Down refuses instead of dropping the log.
	if _, err := provider(t, migrated).Down(ctx); err == nil {
		t.Fatal("down succeeded")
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
	if rows, err := New(again).RecentLLMCalls(ctx, 10); err != nil || len(rows) != 1 {
		t.Fatalf("after reopen: %v %v", rows, err)
	}
}
