package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

func TestSeedPreservesExistingRecords(t *testing.T) {
	ctx := t.Context()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "seed.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	data, err := os.ReadFile("../../../web/src/fixtures/works.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture []library.Work
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture) == 0 {
		t.Fatal("empty development fixture")
	}
	if count, err := seed(ctx, conn, fixture); count != int64(len(fixture)) || err != nil {
		t.Fatalf("first seed: added %d, error = %v", count, err)
	}
	q := db.New(conn)
	row, err := q.GetWork(ctx, "dune-2")
	if err != nil {
		t.Fatal(err)
	}
	work, err := library.FromRow(row.Work, row.Entry)
	if err != nil || work.BackdropURL == nil || *work.BackdropURL != "/art/dune.svg" || work.Rating == nil || *work.Rating != 9 {
		t.Fatalf("initial fixture did not round-trip: %+v, error = %v", work, err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE entries SET rating = 1 WHERE work_id = 'dune-2'`); err != nil {
		t.Fatal(err)
	}
	if count, err := seed(ctx, conn, fixture); count != 0 || err != nil {
		t.Fatalf("repeat seed: added %d, error = %v", count, err)
	}
	row, err = q.GetWork(ctx, "dune-2")
	if err != nil || row.Entry.Rating == nil || *row.Entry.Rating != 1 {
		t.Fatalf("reseed overwrote the user's update: %+v, error = %v", row.Entry, err)
	}
}
