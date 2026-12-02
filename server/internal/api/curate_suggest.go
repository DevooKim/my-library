package api

import (
	"context"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/library"
)

type suggestionsResponse struct {
	CacheControl string `header:"Cache-Control"`
	Body         library.SuggestionSet
}

func registerSuggestions(api huma.API, curator *library.Curator, opts Options) {
	suggestions := library.NewDailySuggestions(curator, opts.Now, opts.SuggestionsLoc)
	if hub := opts.Hub; hub != nil {
		// The HTTP server already calls Hub.Close during shutdown.
		hub.mu.Lock()
		if hub.closed {
			suggestions.Close()
		} else {
			hub.stopSuggestions = suggestions.Close
		}
		hub.mu.Unlock()
	}
	huma.Get(api, "/api/ai/suggestions", func(ctx context.Context, _ *struct{}) (*suggestionsResponse, error) {
		out, err := suggestions.Get(ctx)
		if err != nil {
			return nil, libraryError(err)
		}
		return &suggestionsResponse{CacheControl: "no-store", Body: out}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "list-ai-suggestions"
		op.Description = "Three example questions from the last saved set or defaults. When AI is ready, the first stale read starts a background refresh for later visits."
		op.Errors = []int{401, 500}
	})
}
