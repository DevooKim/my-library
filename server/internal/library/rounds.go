package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"my-library/server/internal/db"
)

// Round errors.
var (
	ErrNoFirstRound  = errors.New("round 1 is not recorded yet")
	ErrRoundNotFound = errors.New("round not found")
	ErrFirstRound    = errors.New("round 1 follows the entry")
)

// Round is one viewing or reading of a work. Round 1 mirrors the entry's
// finishedAt, rating and platform; later rounds are independent.
type Round struct {
	Number     int64   `json:"number" minimum:"1"`
	FinishedAt *string `json:"finishedAt" format:"date"`
	Rating     *int64  `json:"rating" minimum:"1" maximum:"10"`
	Platform   *string `json:"platform"`
	CreatedAt  string  `json:"createdAt" format:"date-time"`
	UpdatedAt  string  `json:"updatedAt" format:"date-time"`
}

// NewRound adds a round after round 1. DateSet distinguishes an omitted
// date (defaults to today) from an explicit null (stored empty).
type NewRound struct {
	FinishedAt *string
	DateSet    bool
	Rating     *int64
	Platform   *string
	RequestID  *string
}

// RoundEdit changes an added round. Set* false keeps the stored value; nil clears it.
type RoundEdit struct {
	SetFinishedAt, SetRating, SetPlatform bool
	FinishedAt                            *string
	Rating                                *int64
	Platform                              *string
}

// Rounds reads and writes rounds in one SQLite database.
type Rounds struct {
	DB  *sql.DB
	Now func() time.Time
}

func (r *Rounds) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// List returns the rounds of a work, oldest first.
func (r *Rounds) List(ctx context.Context, workID string) ([]Round, error) {
	return listRounds(ctx, db.New(r.DB), workID)
}

func listRounds(ctx context.Context, q *db.Queries, workID string) ([]Round, error) {
	exists, err := q.EntryExists(ctx, workID)
	if err != nil {
		return nil, fmt.Errorf("find entry: %w", err)
	}
	if exists == 0 {
		return nil, ErrWorkNotFound
	}
	rows, err := q.ListRounds(ctx, workID)
	if err != nil {
		return nil, fmt.Errorf("list rounds: %w", err)
	}
	out := make([]Round, len(rows))
	for i, row := range rows {
		out[i] = Round{Number: row.Number, FinishedAt: row.FinishedAt, Rating: row.Rating, Platform: row.Platform, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	}
	return out, nil
}

// Add appends the next round. The number is allocated inside the write
// transaction; a repeated RequestID returns the rounds without adding one.
// An omitted FinishedAt defaults to today; DateSet with a nil date stores none.
// The entry itself is left as is, except updated_at so the work moves up in recent order.
func (r *Rounds) Add(ctx context.Context, workID string, in NewRound) ([]Round, error) {
	t := r.now()
	stamp := t.UTC().Format(db.TimestampLayout)
	finished := in.FinishedAt
	if !in.DateSet && finished == nil {
		today := t.Format(time.DateOnly)
		finished = &today
	}
	id, err := randomID()
	if err != nil {
		return nil, err
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin round: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	q := db.New(tx)
	if exists, err := q.EntryExists(ctx, workID); err != nil {
		return nil, fmt.Errorf("find entry: %w", err)
	} else if exists == 0 {
		return nil, ErrWorkNotFound
	}
	if in.RequestID != nil {
		_, err := q.FindRoundByRequest(ctx, db.FindRoundByRequestParams{WorkID: workID, RequestID: in.RequestID})
		if err == nil {
			return listRounds(ctx, q, workID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("find round request: %w", err)
		}
	}
	next, err := q.NextRoundNumber(ctx, workID)
	if err != nil {
		return nil, fmt.Errorf("next round: %w", err)
	}
	if next.HasFirst == 0 {
		return nil, ErrNoFirstRound
	}
	if err := q.InsertRound(ctx, db.InsertRoundParams{
		ID: id, WorkID: workID, Number: next.Next, FinishedAt: finished, Rating: in.Rating, Platform: in.Platform,
		RequestID: in.RequestID, CreatedAt: stamp, UpdatedAt: stamp,
	}); err != nil {
		return nil, fmt.Errorf("insert round: %w", err)
	}
	if err := q.TouchEntry(ctx, db.TouchEntryParams{UpdatedAt: stamp, WorkID: workID}); err != nil {
		return nil, fmt.Errorf("touch entry: %w", err)
	}
	out, err := listRounds(ctx, q, workID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit round: %w", err)
	}
	return out, nil
}

// Edit changes an added round (number 2 or later). Round 1 is edited through the entry.
func (r *Rounds) Edit(ctx context.Context, workID string, number int64, in RoundEdit) ([]Round, error) {
	if number == 1 {
		return nil, ErrFirstRound
	}
	stamp := r.now().UTC().Format(db.TimestampLayout)
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin round edit: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	q := db.New(tx)
	if exists, err := q.EntryExists(ctx, workID); err != nil {
		return nil, fmt.Errorf("find entry: %w", err)
	} else if exists == 0 {
		return nil, ErrWorkNotFound
	}
	if in.SetFinishedAt || in.SetRating || in.SetPlatform {
		n, err := q.UpdateRound(ctx, db.UpdateRoundParams{
			SetFinishedAt: in.SetFinishedAt, FinishedAt: in.FinishedAt, SetRating: in.SetRating, Rating: in.Rating,
			SetPlatform: in.SetPlatform, Platform: in.Platform, UpdatedAt: stamp, WorkID: workID, Number: number,
		})
		if err != nil {
			return nil, fmt.Errorf("update round: %w", err)
		}
		if n == 0 {
			return nil, ErrRoundNotFound
		}
		if err := q.TouchEntry(ctx, db.TouchEntryParams{UpdatedAt: stamp, WorkID: workID}); err != nil {
			return nil, fmt.Errorf("touch entry: %w", err)
		}
	}
	out, err := listRounds(ctx, q, workID)
	if err != nil {
		return nil, err
	}
	if !in.SetFinishedAt && !in.SetRating && !in.SetPlatform && !hasRound(out, number) {
		return nil, ErrRoundNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit round edit: %w", err)
	}
	return out, nil
}

// Delete removes an added round and closes the number gap. Round 1 stays with the entry.
func (r *Rounds) Delete(ctx context.Context, workID string, number int64) ([]Round, error) {
	if number <= 1 {
		return nil, ErrFirstRound
	}
	stamp := r.now().UTC().Format(db.TimestampLayout)
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin round delete: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	q := db.New(tx)
	if exists, err := q.EntryExists(ctx, workID); err != nil {
		return nil, fmt.Errorf("find entry: %w", err)
	} else if exists == 0 {
		return nil, ErrWorkNotFound
	}
	n, err := q.DeleteRound(ctx, db.DeleteRoundParams{WorkID: workID, Number: number})
	if err != nil {
		return nil, fmt.Errorf("delete round: %w", err)
	}
	if n == 0 {
		return nil, ErrRoundNotFound
	}
	rows, err := q.ListRounds(ctx, workID)
	if err != nil {
		return nil, fmt.Errorf("list rounds: %w", err)
	}
	for _, row := range rows {
		if row.Number <= number {
			continue
		}
		if err := q.ShiftRoundNumber(ctx, db.ShiftRoundNumberParams{Next: row.Number - 1, UpdatedAt: stamp, WorkID: workID, Number: row.Number}); err != nil {
			return nil, fmt.Errorf("renumber round: %w", err)
		}
	}
	if err := q.TouchEntry(ctx, db.TouchEntryParams{UpdatedAt: stamp, WorkID: workID}); err != nil {
		return nil, fmt.Errorf("touch entry: %w", err)
	}
	out, err := listRounds(ctx, q, workID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit round delete: %w", err)
	}
	return out, nil
}

func hasRound(rounds []Round, number int64) bool {
	for _, r := range rounds {
		if r.Number == number {
			return true
		}
	}
	return false
}
