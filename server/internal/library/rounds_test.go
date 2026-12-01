package library

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"my-library/server/internal/db"
)

// Registration and the added round share one millisecond, so entries.updated_at
// cannot tell them apart; undo must still refuse and keep both rounds.
func TestUndoRefusedAfterRoundInSameMillisecond(t *testing.T) {
	ctx := t.Context()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 123_000_000, time.UTC)
	clock := func() time.Time { return fixed }
	reg := &Registrar{DB: conn, Now: clock}
	rating := int64(8)
	out, err := reg.Register(ctx, RegisterRequest{Type: "movie", Source: "manual", Manual: &ManualWork{Title: "같은 순간"}, Rating: &rating})
	if err != nil {
		t.Fatal(err)
	}
	id := out.Work.ID
	rounds := &Rounds{DB: conn, Now: clock}
	if _, err := rounds.Add(ctx, id, NewRound{}); err != nil {
		t.Fatal(err)
	}
	var created, updated string
	if err := conn.QueryRowContext(ctx, `SELECT created_at, updated_at FROM entries WHERE work_id = ?`, id).Scan(&created, &updated); err != nil || created != updated {
		t.Fatalf("precondition: timestamps %q %q, %v", created, updated, err)
	}
	if err := reg.Undo(ctx, id, func(string) bool { return true }); !errors.Is(err, ErrUndoRefused) {
		t.Fatalf("undo = %v; want ErrUndoRefused", err)
	}
	list, err := rounds.List(ctx, id)
	if err != nil || len(list) != 2 {
		t.Fatalf("rounds after refused undo = %v, %v", list, err)
	}

	// Without an added round, undo in the same millisecond still works and removes round 1.
	other, err := reg.Register(ctx, RegisterRequest{Type: "movie", Source: "manual", Manual: &ManualWork{Title: "다른 작품"}, Rating: &rating})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Undo(ctx, other.Work.ID, func(string) bool { return true }); err != nil {
		t.Fatalf("plain undo = %v", err)
	}
	var left int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM rounds WHERE work_id = ?`, other.Work.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rounds left = %d, %v", left, err)
	}
}
