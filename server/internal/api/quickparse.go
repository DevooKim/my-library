package api

import (
	"context"
	"database/sql"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/library"
)

// QuickParseTimeout bounds one quick-parse request: the LLM phase plus the
// provider search. A variable for tests.
var QuickParseTimeout = 15 * time.Second

type quickParseInput struct {
	Body struct {
		Text string `json:"text" minLength:"1" maxLength:"500" pattern:"^[^\\r\\n]*\\S[^\\r\\n]*$" doc:"One line typed in the quick-add palette. Never logged or stored."`
	}
}

type quickParseOutput struct{ Body library.QuickParseResult }

func registerQuickParse(api huma.API, conn *sql.DB, opts Options) {
	p := &library.QuickParser{DB: conn, LLM: opts.LLM, Providers: opts.Providers, Now: opts.Now}
	huma.Post(api, "/api/ai/quick-parse", func(ctx context.Context, in *quickParseInput) (*quickParseOutput, error) {
		ctx, cancel := context.WithTimeout(ctx, QuickParseTimeout)
		defer cancel()
		res, err := p.Parse(ctx, in.Body.Text)
		if err != nil {
			return nil, libraryError(err)
		}
		return &quickParseOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "quick-parse"
		op.Description = "Only when the person picks 'AI로 해석': the fast model extracts up to 3 works (title, type, year, status, rating 1-10, verbatim review, date) from the text; the server then matches each title with the regular provider search. Nothing is stored except llm_calls metadata; save through register-work. Disabled or not configured: state says so and nothing is sent. A failed or timed-out call answers state failed with errorKind."
		op.Errors = []int{413, 415, 422, 500}
		op.MaxBodyBytes = 8 << 10
	})
}
