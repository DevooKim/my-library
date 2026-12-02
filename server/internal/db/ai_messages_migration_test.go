package db

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAIMessagesMigrationFromV8(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v8.db")
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(ON)"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider(t, conn).UpTo(ctx, 8); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO works (id, type, source, source_id, title) VALUES ('m1', 'movie', 'tmdb', '1', '영화')`); err != nil {
		t.Fatal(err)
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
	if v, err := SchemaVersion(ctx, migrated); err != nil || v < 9 {
		t.Fatalf("schema version = %d, %v", v, err)
	}
	if after := dumpTables(t, migrated); !reflect.DeepEqual(before, after) {
		t.Fatalf("data changed:\nbefore %v\nafter  %v", before, after)
	}

	q := New(migrated)
	kind := "timeout"
	good := InsertAIMessageParams{CreatedAt: "2026-12-02T00:00:00.000Z", Mode: "wishlist", Prompt: "뭐 볼까", State: "ok", Message: "골랐어요", ResultJson: `{"state":"ok"}`}
	if _, err := q.InsertAIMessage(ctx, good); err != nil {
		t.Fatal(err)
	}
	failed := good
	failed.State, failed.ErrorKind, failed.Prompt = "failed", &kind, "또 물어봄"
	if _, err := q.InsertAIMessage(ctx, failed); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]InsertAIMessageParams{
		"mode":           {CreatedAt: good.CreatedAt, Mode: "chat", Prompt: "x", State: "ok", ResultJson: `{}`},
		"empty prompt":   {CreatedAt: good.CreatedAt, Mode: "wishlist", Prompt: "", State: "ok", ResultJson: `{}`},
		"ok with kind":   {CreatedAt: good.CreatedAt, Mode: "wishlist", Prompt: "x", State: "ok", ErrorKind: &kind, ResultJson: `{}`},
		"failed no kind": {CreatedAt: good.CreatedAt, Mode: "discover", Prompt: "x", State: "failed", ResultJson: `{}`},
		"bad json":       {CreatedAt: good.CreatedAt, Mode: "wishlist", Prompt: "x", State: "empty", ResultJson: `[]`},
	} {
		if _, err := q.InsertAIMessage(ctx, bad); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if _, err := provider(t, migrated).Down(ctx); err == nil {
		t.Fatal("down succeeded")
	}
}
