package db

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"
)

// An existing database at 00007 gains an empty reports table; every other row
// stays as it was. Constraints keep labels, units and JSON well formed.
func TestReportsMigrationFromV7(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v7.db")
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(ON)"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider(t, conn).UpTo(ctx, 7); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO works (id, type, source, source_id, title) VALUES ('m1', 'movie', 'tmdb', '1', '영화')`,
		`INSERT INTO entries (id, work_id, status, rating, review, finished_at) VALUES ('e1', 'm1', 'done', 8, '좋음', '2026-11-01')`,
		`INSERT INTO rounds (id, work_id, number, finished_at, rating) VALUES ('00000000000000000000000000000002', 'm1', 2, '2026-11-20', 10)`,
		`INSERT INTO tags (id, name) VALUES ('g1', '태그')`,
		`INSERT INTO work_tags (work_id, tag_id, source) VALUES ('m1', 'g1', 'user')`,
		`INSERT INTO llm_calls (created_at, prompt_name, prompt_version, profile, model, status, attempts, duration_ms) VALUES ('2026-12-01T00:00:00.000Z', 'p', 1, 'fast', 'm', 'ok', 1, 5)`,
		`INSERT INTO ai_summaries (id, work_id, summary, source, model, prompt_version) VALUES ('s1', 'm1', '["a","b","c"]', 'ytdlp', 'm', 1)`,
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
	if v, err := SchemaVersion(ctx, migrated); err != nil || v < 8 {
		t.Fatalf("schema version = %d, %v", v, err)
	}
	if after := dumpTables(t, migrated); !reflect.DeepEqual(before, after) {
		t.Fatalf("data changed:\nbefore %v\nafter  %v", before, after)
	}

	q := New(migrated)
	good := UpsertReportParams{ID: "r1", Unit: "month", PeriodLabel: "2026-11", StatsJson: `{"rounds":2}`, NarrativeJson: `{"headline":"h"}`,
		Model: "m", PromptVersion: 1, InputHash: "h1", Now: "2026-12-01T00:00:00.000Z"}
	if err := q.UpsertReport(ctx, good); err != nil {
		t.Fatal(err)
	}
	year := good
	year.ID, year.Unit, year.PeriodLabel = "r2", "year", "2026"
	if err := q.UpsertReport(ctx, year); err != nil {
		t.Fatal(err)
	}
	// Regenerating replaces stats and narrative, keeps id and created_at.
	again := good
	again.ID, again.StatsJson, again.Now = "r3", `{"rounds":3}`, "2026-12-02T00:00:00.000Z"
	if err := q.UpsertReport(ctx, again); err != nil {
		t.Fatal(err)
	}
	row, err := q.GetReport(ctx, "2026-11")
	if err != nil || row.ID != "r1" || row.StatsJson != `{"rounds":3}` || row.CreatedAt != good.Now || row.UpdatedAt != again.Now {
		t.Fatalf("after upsert: %+v %v", row, err)
	}
	for name, mutate := range map[string]func(*UpsertReportParams){
		"unit":           func(p *UpsertReportParams) { p.Unit = "week" },
		"month as year":  func(p *UpsertReportParams) { p.Unit = "year" },
		"year as month":  func(p *UpsertReportParams) { p.PeriodLabel = "2025" },
		"month 13":       func(p *UpsertReportParams) { p.PeriodLabel = "2025-13" },
		"month 00":       func(p *UpsertReportParams) { p.PeriodLabel = "2025-00" },
		"bad label":      func(p *UpsertReportParams) { p.PeriodLabel = "25-1" },
		"stats array":    func(p *UpsertReportParams) { p.StatsJson = `[]` },
		"narrative text": func(p *UpsertReportParams) { p.NarrativeJson = `nope` },
		"no model":       func(p *UpsertReportParams) { p.Model = "" },
		"version 0":      func(p *UpsertReportParams) { p.PromptVersion = 0 },
		"no hash":        func(p *UpsertReportParams) { p.InputHash = "" },
	} {
		bad := good
		bad.ID, bad.PeriodLabel = "rx", "2025-01"
		mutate(&bad)
		if err := q.UpsertReport(ctx, bad); err == nil {
			t.Errorf("accepted %s", name)
		}
	}

	// Down refuses instead of dropping the reports.
	if _, err := provider(t, migrated).Down(ctx); err == nil {
		t.Fatal("down succeeded")
	}

	// Reopening is a no-op.
	if err := migrated.Close(); err != nil {
		t.Fatal(err)
	}
	again2, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer again2.Close()
	if rows, err := New(again2).ListReports(ctx, 10); err != nil || len(rows) != 2 || rows[0].PeriodLabel != "2026-11" {
		t.Fatalf("after reopen: %v %v", rows, err)
	}
}
