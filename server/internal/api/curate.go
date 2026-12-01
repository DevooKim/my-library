package api

import (
	"context"
	"database/sql"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/library"
)

// CurateTimeout bounds one curate request: up to three model calls in
// wishlist mode (taste summary only when it changed, filter, picks) or two
// plus catalog lookups in discover mode. A variable for tests.
var CurateTimeout = 45 * time.Second

type curateInput struct {
	Body struct {
		Prompt string `json:"prompt" minLength:"1" maxLength:"300" pattern:"^[^\\r\\n]*\\S[^\\r\\n]*$" doc:"What the person asked. Never logged or stored."`
		Mode   string `json:"mode" enum:"wishlist,discover" doc:"wishlist: pick from the wishlist. discover: suggest new movies and TV found in TMDB."`
	}
}

type curateOutput struct{ Body library.CurateResult }

func registerCurate(api huma.API, conn *sql.DB, opts Options) {
	// One curator per server so the taste summary cache lives across requests.
	c := &library.Curator{DB: conn, LLM: opts.LLM, Providers: opts.Providers}
	huma.Post(api, "/api/ai/curate", func(ctx context.Context, in *curateInput) (*curateOutput, error) {
		ctx, cancel := context.WithTimeout(ctx, CurateTimeout)
		defer cancel()
		res, err := c.Curate(ctx, in.Body.Prompt, in.Body.Mode)
		if err != nil {
			return nil, libraryError(err)
		}
		return &curateOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "curate"
		op.Description = "AI curator. wishlist: the fast model reads conditions from the question, SQL filters the wishlist (relaxing runtime, then type, when fewer than 3 match), and the model picks at most 3 of those candidates; the server rejects any other ID (one retry, then invalid_output). discover: the model suggests new movies and TV, and only titles found in TMDB and not in the library are returned (at most 3). Both use a cached taste summary of records rated 3.0 stars or higher. Nothing is stored except llm_calls metadata. Disabled or not configured: state says so and nothing is sent. An empty wishlist answers state empty without a model call."
		op.Errors = []int{413, 415, 422, 500}
		op.MaxBodyBytes = 8 << 10
	})
}
