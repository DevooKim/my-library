package db

import (
	"path/filepath"
	"testing"
)

func TestOpenWALAndForeignKeys(t *testing.T) {
	ctx := t.Context()
	conn, err := Open(ctx, filepath.Join(t.TempDir(), "library with # and ?.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var tables int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema
		WHERE type = 'table' AND name IN ('works', 'entries', 'tags', 'work_tags', 'jobs')`).Scan(&tables); err != nil || tables != 5 {
		t.Fatalf("migrated tables = %d, error = %v", tables, err)
	}

	// Hold a connection to force the pool to open another one.
	first, err := conn.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := conn.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var journal string
	if err := second.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("journal mode = %q, error = %v", journal, err)
	}
	var foreignKeys int
	if err := second.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("foreign keys = %d, error = %v", foreignKeys, err)
	}
	if _, err := second.ExecContext(ctx, `INSERT INTO entries (id, work_id, status) VALUES ('entry', 'missing', 'wishlist')`); err == nil {
		t.Fatal("accepted entry for missing work")
	}
}
