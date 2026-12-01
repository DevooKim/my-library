package db

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"
)

// An existing database at 00006 gains empty transcripts and ai_summaries
// tables; every other row stays as it was. The new rows follow their work.
func TestAIYouTubeMigrationFromV6(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v6.db")
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(ON)"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider(t, conn).UpTo(ctx, 6); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO works (id, type, source, source_id, title, description) VALUES ('y1', 'youtube', 'youtube', 'BMMT97_eSI8', '영상', '설명')`,
		`INSERT INTO entries (id, work_id, status, rating, review) VALUES ('e1', 'y1', 'done', 8, '좋음')`,
		`INSERT INTO tags (id, name) VALUES ('g1', '태그')`,
		`INSERT INTO work_tags (work_id, tag_id, source) VALUES ('y1', 'g1', 'user')`,
		`INSERT INTO jobs (id, kind, subject_id, status) VALUES ('j1', 'image.poster', 'y1', 'done')`,
		`INSERT INTO llm_calls (created_at, prompt_name, prompt_version, profile, model, status, attempts, duration_ms) VALUES ('2026-12-01T00:00:00.000Z', 'p', 1, 'fast', 'm', 'ok', 1, 5)`,
		`INSERT INTO settings (id, library_layout, always_titles) VALUES (1, 'b', 1)`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	before := dumpTables(t, conn)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	migrated, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	if v, err := SchemaVersion(ctx, migrated); err != nil || v < 7 {
		t.Fatalf("schema version = %d, %v", v, err)
	}
	if after := dumpTables(t, migrated); !reflect.DeepEqual(before, after) {
		t.Fatalf("data changed:\nbefore %v\nafter  %v", before, after)
	}

	q := New(migrated)
	if err := q.UpsertTranscript(ctx, UpsertTranscriptParams{ID: "t1", WorkID: "y1", Source: "ytdlp", Content: "자막", Now: "2026-12-02T00:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	hash := "h"
	good := UpsertAISummaryParams{ID: "s1", WorkID: "y1", Summary: `["a","b","c"]`, Source: "ytdlp", Model: "m", PromptVersion: 1, InputHash: &hash, Now: "2026-12-02T00:00:00.000Z"}
	if err := q.UpsertAISummary(ctx, good); err != nil {
		t.Fatal(err)
	}
	// Constraints: exactly three lines, known source, a model, version >= 1, an existing work.
	for name, bad := range map[string]UpsertAISummaryParams{
		"two lines": {ID: "s2", WorkID: "y1", Summary: `["a","b"]`, Source: "ytdlp", Model: "m", PromptVersion: 1, Now: good.Now},
		"not json":  {ID: "s2", WorkID: "y1", Summary: `a`, Source: "ytdlp", Model: "m", PromptVersion: 1, Now: good.Now},
		"source":    {ID: "s2", WorkID: "y1", Summary: good.Summary, Source: "web", Model: "m", PromptVersion: 1, Now: good.Now},
		"no model":  {ID: "s2", WorkID: "y1", Summary: good.Summary, Source: "ytdlp", Model: "", PromptVersion: 1, Now: good.Now},
		"version 0": {ID: "s2", WorkID: "y1", Summary: good.Summary, Source: "ytdlp", Model: "m", PromptVersion: 0, Now: good.Now},
		"no work":   {ID: "s2", WorkID: "nope", Summary: good.Summary, Source: "ytdlp", Model: "m", PromptVersion: 1, Now: good.Now},
	} {
		if err := q.UpsertAISummary(ctx, bad); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if err := q.UpsertTranscript(ctx, UpsertTranscriptParams{ID: "t2", WorkID: "y1", Source: "whisper", Content: "x", Now: good.Now}); err == nil {
		t.Error("accepted transcript source")
	}

	// Down refuses instead of dropping the summaries.
	if _, err := provider(t, migrated).Down(ctx); err == nil {
		t.Fatal("down succeeded")
	}

	// Deleting the work (the app's delete path) removes its transcript and summary.
	for _, del := range []func() error{
		func() error { return q.DeleteWorkTags(ctx, "y1") },
		func() error { return q.DeleteEntry(ctx, "y1") },
		func() error { return q.DeleteWorkJobs(ctx, "y1") },
		func() error { _, err := q.DeleteWork(ctx, "y1"); return err },
	} {
		if err := del(); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := migrated.QueryRow(`SELECT (SELECT COUNT(*) FROM transcripts) + (SELECT COUNT(*) FROM ai_summaries)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows left after delete: %d %v", n, err)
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
	if v, err := SchemaVersion(ctx, again); err != nil || v != 7 {
		t.Fatalf("after reopen: %d %v", v, err)
	}
}
