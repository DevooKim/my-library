package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/jobs"
	"my-library/server/internal/library"
)

type aiSummaryOutput struct {
	Status int
	Body   library.AISummaryState
}

type aiSummaryRequestInput struct {
	WorkPathInput
	Body *struct {
		Regenerate bool `json:"regenerate,omitempty" required:"false" doc:"Make a new summary even when the input is unchanged (다시 요약)."`
	} `required:"false"`
}

func aiSummaryError(err error) error {
	switch {
	case errors.Is(err, library.ErrWorkNotFound):
		return huma.Error404NotFound("작품을 찾을 수 없어요.")
	case errors.Is(err, library.ErrNotYouTube):
		return huma.Error422UnprocessableEntity("유튜브 영상만 요약할 수 있어요.")
	default:
		return libraryError(err)
	}
}

func registerAISummary(api huma.API, conn *sql.DB, opts Options) {
	s := opts.AISummaries
	if s == nil {
		s = &library.AISummaries{DB: conn} // no LLM: reads as disabled
	}
	huma.Get(api, "/api/works/{id}/ai/summary", func(ctx context.Context, in *WorkPathInput) (*aiSummaryOutput, error) {
		state, err := s.State(ctx, in.ID)
		if err != nil {
			return nil, aiSummaryError(err)
		}
		return &aiSummaryOutput{Status: http.StatusOK, Body: state}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "get-ai-summary"
		op.Description = "AI summary of a YouTube work: the latest request's state (and reason code when it failed or was skipped), the stored 3-line summary, AI and user tags. 404 for an unknown work, 422 for a work that is not a YouTube video."
		op.Errors = []int{404, 422}
	})

	huma.Post(api, "/api/works/{id}/ai/summary", func(ctx context.Context, in *aiSummaryRequestInput) (*aiSummaryOutput, error) {
		regenerate := in.Body != nil && in.Body.Regenerate
		state, added, err := s.Request(ctx, in.ID, regenerate)
		if err != nil {
			return nil, aiSummaryError(err)
		}
		if state.Availability != "ready" {
			// Nothing was queued; the body says why.
			return &aiSummaryOutput{Status: http.StatusOK, Body: state}, nil
		}
		if added {
			opts.Hub.AIEvent(in.ID, jobs.StatusQueued)
			if opts.Wake != nil {
				opts.Wake()
			}
		}
		return &aiSummaryOutput{Status: http.StatusAccepted, Body: state}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "request-ai-summary"
		op.Description = "Queues a summary of a YouTube work (only this call ever queues one). 202 with the state; when a request is already queued or running that job is returned instead of a new one. regenerate makes a new summary even for unchanged input. When AI is disabled or not configured nothing is queued: 200 with availability set to the reason. 404 for an unknown work, 422 for a work that is not a YouTube video."
		op.DefaultStatus = http.StatusAccepted
		op.Errors = []int{404, 422}
		// The unavailable case answers 200 with the same body.
		schema := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[library.AISummaryState](), true, "")
		op.Responses = map[string]*huma.Response{"200": {
			Description: "AI is disabled or not configured: nothing was queued; availability says why.",
			Content:     map[string]*huma.MediaType{"application/json": {Schema: schema}},
		}}
	})
}
