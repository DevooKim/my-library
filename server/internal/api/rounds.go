package api

import (
	"context"
	"database/sql"
	"errors"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/library"
)

type roundList struct {
	Body struct {
		Rounds []library.Round `json:"rounds" nullable:"false"`
	}
}

// NewRoundBody adds the next round. Round numbers are assigned by the server.
// Omit finishedAt to use today; null stores no date.
type NewRoundBody struct {
	FinishedAt patchField[string] `json:"finishedAt" required:"false" nullable:"true" format:"date"`
	Rating     *int64             `json:"rating,omitempty" minimum:"1" maximum:"10"`
	Platform   *string            `json:"platform,omitempty" minLength:"1" maxLength:"40" pattern:"^[^\\r\\n]*$"`
	RequestID  *string            `json:"requestId,omitempty" minLength:"1" maxLength:"64" pattern:"^[A-Za-z0-9_-]+$" doc:"Client retry key: repeating it never adds a second round."`
}

type newRoundInput struct {
	WorkPathInput
	Body NewRoundBody
}

// RoundPatch edits an added round. Omitted fields stay; null clears.
type RoundPatch struct {
	FinishedAt patchField[string] `json:"finishedAt" required:"false" nullable:"true" format:"date"`
	Rating     patchField[int64]  `json:"rating" required:"false" nullable:"true" minimum:"1" maximum:"10"`
	Platform   patchField[string] `json:"platform" required:"false" nullable:"true" minLength:"1" maxLength:"40" pattern:"^[^\\r\\n]*$"`
}

type roundPatchInput struct {
	ID     string `path:"id" minLength:"1" maxLength:"128"`
	Number int64  `path:"number" minimum:"1" maximum:"100000"`
	Body   RoundPatch
}

type roundNumberInput struct {
	ID     string `path:"id" minLength:"1" maxLength:"128"`
	Number int64  `path:"number" minimum:"1" maximum:"100000"`
}

func registerRounds(api huma.API, conn *sql.DB) {
	rounds := &library.Rounds{DB: conn}
	const path = workPath + "/rounds"
	huma.Get(api, path, func(ctx context.Context, in *WorkPathInput) (*roundList, error) {
		list, err := rounds.List(ctx, in.ID)
		return roundsOutput(list, err)
	}, func(op *huma.Operation) {
		op.OperationID = "list-rounds"
		op.Description = "Rounds of one work, oldest first. Round 1 mirrors the entry's finishedAt, rating and platform."
		op.Errors = []int{404, 500}
	})

	huma.Post(api, path, func(ctx context.Context, in *newRoundInput) (*roundList, error) {
		b := in.Body
		list, err := rounds.Add(ctx, in.ID, library.NewRound{FinishedAt: b.FinishedAt.value, DateSet: b.FinishedAt.present, Rating: b.Rating, Platform: b.Platform, RequestID: b.RequestID})
		return roundsOutput(list, err)
	}, func(op *huma.Operation) {
		op.OperationID = "add-round"
		op.Description = "Adds the next round without changing the entry's status, rating, dates or review. Omit finishedAt to use today; null stores no date. Refused with 409 until round 1 exists (record a rating, finish date or done status first)."
		op.Errors = []int{400, 404, 409, 413, 415, 422, 500}
		op.MaxBodyBytes = 4 << 10
	})

	huma.Patch(api, path+"/{number}", func(ctx context.Context, in *roundPatchInput) (*roundList, error) {
		p := in.Body
		list, err := rounds.Edit(ctx, in.ID, in.Number, library.RoundEdit{
			SetFinishedAt: p.FinishedAt.present, FinishedAt: p.FinishedAt.value,
			SetRating: p.Rating.present, Rating: p.Rating.value,
			SetPlatform: p.Platform.present, Platform: p.Platform.value,
		})
		return roundsOutput(list, err)
	}, func(op *huma.Operation) {
		op.OperationID = "patch-round"
		op.Description = "Edits round 2 or later. Round 1 is edited through patch-entry (422 here)."
		op.Errors = []int{400, 404, 413, 415, 422, 500}
		op.MaxBodyBytes = 4 << 10
	})

	huma.Delete(api, path+"/{number}", func(ctx context.Context, in *roundNumberInput) (*roundList, error) {
		list, err := rounds.Delete(ctx, in.ID, in.Number)
		return roundsOutput(list, err)
	}, func(op *huma.Operation) {
		op.OperationID = "delete-round"
		op.Description = "Deletes round 2 or later and renumbers the ones after it. Round 1 is not deleted (422)."
		op.Errors = []int{404, 422, 500}
	})
}

func roundsOutput(list []library.Round, err error) (*roundList, error) {
	switch {
	case errors.Is(err, library.ErrWorkNotFound):
		return nil, huma.Error404NotFound("작품을 찾을 수 없어요.")
	case errors.Is(err, library.ErrRoundNotFound):
		return nil, huma.Error404NotFound("회차를 찾을 수 없어요.")
	case errors.Is(err, library.ErrNoFirstRound):
		return nil, huma.Error409Conflict("먼저 별점이나 완료일로 1회차를 남겨 주세요.")
	case errors.Is(err, library.ErrFirstRound):
		return nil, huma.Error422UnprocessableEntity("1회차는 위의 별점과 완료일로 고쳐요.")
	case err != nil:
		return nil, libraryError(err)
	}
	out := &roundList{}
	out.Body.Rounds = list
	return out, nil
}
