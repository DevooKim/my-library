package db

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
)

func TestHomeBannersMigrationFromV11(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v11.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := provider(t, old).UpTo(ctx, 11); err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, `INSERT INTO works (id, type, source, source_id, title) VALUES ('m1', 'movie', 'manual', 'm1', '영화')`); err != nil {
		t.Fatal(err)
	}
	before := dumpTables(t, old)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if after := dumpTables(t, conn); !reflect.DeepEqual(before, after) {
		t.Fatal("migration changed existing data")
	}
	q := New(conn)
	set := PutHomeBannersParams{LocalDate: "2026-12-05", CreatedAt: "2026-12-04T15:01:00.000Z", ItemsJson: `[]`}
	if err := q.PutHomeBanners(ctx, set); err != nil {
		t.Fatal(err)
	}
	set.LocalDate = "2026-12-06"
	if err := q.PutHomeBanners(ctx, set); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO home_banners SELECT 2, local_date, created_at, items_json FROM home_banners WHERE id = 1`); err == nil {
		t.Fatal("second row accepted")
	}
	if _, err := provider(t, conn).Down(ctx); err == nil {
		t.Fatal("down succeeded")
	}
	if got, err := q.GetHomeBanners(ctx); err != nil || got.LocalDate != set.LocalDate || got.ItemsJson != set.ItemsJson {
		t.Fatalf("stored banners = %+v, %v", got, err)
	}
}
