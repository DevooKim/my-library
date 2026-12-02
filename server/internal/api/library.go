package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

const workPath = "/api/works/{id}"

type WorkPathInput struct {
	ID string `path:"id" minLength:"1" maxLength:"128"`
}

type workOutput struct{ Body library.Work }

type workList struct{ Body []library.Work }

// patchField preserves explicit null via a non-pointer field's unmarshaler.
type patchField[T any] struct {
	present bool
	value   *T
}

func (f *patchField[T]) UnmarshalJSON(data []byte) error {
	f.present = true
	return json.Unmarshal(data, &f.value)
}

func (patchField[T]) Schema(r huma.Registry) *huma.Schema {
	return huma.SchemaFromType(r, reflect.TypeFor[T]())
}

type EntryPatch struct {
	Status     patchField[string] `json:"status" required:"false" nullable:"true" enum:"wishlist,in_progress,done,dropped"`
	Rating     patchField[int64]  `json:"rating" required:"false" nullable:"true" minimum:"1" maximum:"10"`
	Review     patchField[string] `json:"review" required:"false" nullable:"true" maxLength:"1000" pattern:"^[^\\r\\n]*$"`
	Platform   patchField[string] `json:"platform" required:"false" nullable:"true" minLength:"1" maxLength:"40" pattern:"^[^\\r\\n]*$"`
	StartedAt  patchField[string] `json:"startedAt" required:"false" nullable:"true" format:"date"`
	FinishedAt patchField[string] `json:"finishedAt" required:"false" nullable:"true" format:"date"`
}

type entryInput struct {
	WorkPathInput
	Body EntryPatch
}

func registerLibrary(api huma.API, conn *sql.DB, hub *Hub) {
	queries := db.New(conn)
	huma.Get(api, "/api/works", func(ctx context.Context, _ *struct{}) (*workList, error) {
		rows, err := queries.ListWorks(ctx)
		if err != nil {
			return nil, libraryError(fmt.Errorf("list works: %w", err))
		}
		out := &workList{Body: make([]library.Work, 0, len(rows))}
		for _, row := range rows {
			work, err := library.FromRow(row.Work, row.Entry)
			if err != nil {
				return nil, libraryError(err)
			}
			out.Body = append(out.Body, work)
		}
		return out, nil
	}, func(op *huma.Operation) { op.OperationID = "list-works" })

	huma.Get(api, workPath, func(ctx context.Context, input *WorkPathInput) (*workOutput, error) {
		return getWork(ctx, queries, input.ID)
	}, func(op *huma.Operation) {
		op.OperationID = "get-work"
		op.Errors = []int{404, 500}
	})

	huma.Patch(api, workPath+"/entry", func(ctx context.Context, input *entryInput) (*workOutput, error) {
		p := input.Body
		if !p.Status.present && !p.Rating.present && !p.Review.present && !p.Platform.present && !p.StartedAt.present && !p.FinishedAt.present {
			return getWork(ctx, queries, input.ID)
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return nil, libraryError(fmt.Errorf("begin entry update: %w", err))
		}
		defer tx.Rollback()
		q := queries.WithTx(tx)
		now := time.Now()
		stamp := now.UTC().Format(db.TimestampLayout)
		membershipChanged := false
		if p.Status.present {
			if p.Status.value == nil {
				err := library.RemoveMembership(ctx, q, input.ID, stamp)
				if errors.Is(err, library.ErrWorkNotFound) {
					return nil, huma.Error404NotFound("작품을 찾을 수 없어요.")
				}
				if err != nil {
					return nil, libraryError(err)
				}
				membershipChanged = true
			} else {
				n, err := q.RestoreMembership(ctx, input.ID)
				if err != nil {
					return nil, libraryError(fmt.Errorf("restore library membership: %w", err))
				}
				membershipChanged = n > 0
			}
		}
		err = q.UpdateEntry(ctx, db.UpdateEntryParams{
			WorkID: input.ID, Status: p.Status.value, Today: new(now.Format(time.DateOnly)), UpdatedAt: stamp,
			SetRating: p.Rating.present, Rating: p.Rating.value, SetReview: p.Review.present, Review: p.Review.value, SetPlatform: p.Platform.present, Platform: p.Platform.value,
			SetStartedAt: p.StartedAt.present, StartedAt: p.StartedAt.value, SetFinishedAt: p.FinishedAt.present, FinishedAt: p.FinishedAt.value,
		})
		if err != nil {
			return nil, libraryError(fmt.Errorf("update entry: %w", err))
		}
		out, err := getWork(ctx, q, input.ID)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, libraryError(fmt.Errorf("commit entry update: %w", err))
		}
		if membershipChanged {
			hub.Publish(WorkEvent{WorkID: input.ID, Change: "membership"})
		}
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "patch-entry"
		op.Description = "Omitted fields stay unchanged. A null status removes the work from the library without losing its prior entry; choosing a status restores it. Null clears other nullable fields. On first entry into in_progress or done, an omitted and unset corresponding date defaults to today."
		op.Errors = []int{400, 404, 413, 415, 422, 500}
		op.MaxBodyBytes = 16 << 10
	})
}

func getWork(ctx context.Context, q *db.Queries, id string) (*workOutput, error) {
	row, err := q.GetWork(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, huma.Error404NotFound("작품을 찾을 수 없어요.")
	}
	if err != nil {
		return nil, libraryError(fmt.Errorf("get work: %w", err))
	}
	work, err := library.FromRow(row.Work, row.Entry)
	if err != nil {
		return nil, libraryError(err)
	}
	if err := library.AttachWatch(ctx, q, &work, row.Work.Extra); err != nil {
		return nil, libraryError(err)
	}
	return &workOutput{Body: work}, nil
}

func libraryError(err error) error {
	log.Printf("library: %v", err)
	return huma.Error500InternalServerError("기록을 처리하지 못했어요.")
}
