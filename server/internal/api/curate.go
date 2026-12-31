package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

// CurateTimeout bounds the model phases (taste, filter and selection) and
// catalog lookups. A variable for tests.
var CurateTimeout = 45 * time.Second

type curateInput struct {
	Body struct {
		Prompt string `json:"prompt" minLength:"1" maxLength:"300" pattern:"^[^\\r\\n]*\\S[^\\r\\n]*$" doc:"What the person asked. Stored in ai_messages, never logged."`
		Mode   string `json:"mode,omitempty" enum:"auto,wishlist,discover" doc:"Defaults to auto. auto: choose from the wishlist and new works. wishlist: only wishlist works. discover: only new movies and TV found in TMDB."`
	}
}

type curateOutput struct{ Body library.CurateResult }

type aiMessage struct {
	ID        int64                `json:"id"`
	CreatedAt string               `json:"createdAt"`
	Prompt    string               `json:"prompt"`
	Result    library.CurateResult `json:"result"`
}

type aiMessageList struct {
	Messages []aiMessage `json:"messages" nullable:"false"`
}

type aiMessageListOutput struct{ Body aiMessageList }

type aiMessagePathInput struct {
	ID int64 `path:"id" doc:"Stored answer id from list-ai-messages."`
}

func registerCurate(api huma.API, conn *sql.DB, opts Options) {
	// One curator per server so the taste summary cache lives across requests.
	c := opts.Curator
	if c == nil {
		c = &library.Curator{DB: conn, LLM: opts.LLM, Providers: opts.Providers}
	}
	registerSuggestions(api, c, opts)
	registerHomeBanners(api, c, opts)
	huma.Post(api, "/api/ai/curate", func(ctx context.Context, in *curateInput) (*curateOutput, error) {
		ctx, cancel := context.WithTimeout(ctx, CurateTimeout)
		defer cancel()
		res, err := c.Curate(ctx, in.Body.Prompt, in.Body.Mode)
		if err != nil {
			return nil, libraryError(err)
		}
		saveAIMessage(ctx, conn, in.Body.Prompt, res)
		return &curateOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "curate"
		op.Description = "AI curator. auto (default) chooses from filtered wishlist candidates and new movies or TV verified in TMDB, up to 5 works ranked across picks and finds, at most 2 of them new. wishlist and discover restrict results to one source, up to 3 works; only wishlist returns state empty for an empty wishlist. Candidate IDs are validated with one retry. A cached taste summary uses records rated 3.0 stars or higher. ai_messages keeps the newest 40 questions and answers with reviews and descriptions stripped; llm_calls stays metadata-only."
		op.Errors = []int{413, 415, 422, 500}
		op.MaxBodyBytes = 8 << 10
	})
	huma.Get(api, "/api/ai/messages", func(ctx context.Context, _ *struct{}) (*aiMessageListOutput, error) {
		rows, err := db.New(conn).ListAIMessages(ctx)
		if err != nil {
			return nil, libraryError(err)
		}
		out := aiMessageList{Messages: make([]aiMessage, 0, len(rows))}
		for _, row := range rows {
			var result library.CurateResult
			if err := json.Unmarshal([]byte(row.ResultJson), &result); err != nil {
				log.Printf("ai: read message %d", row.ID)
				return nil, huma.Error500InternalServerError("대화를 불러오지 못했어요.")
			}
			if result.Picks == nil {
				result.Picks = []library.WishlistPick{}
			}
			if result.Finds == nil {
				result.Finds = []library.DiscoverPick{}
			}
			if result.Mode != "auto" {
				// Older answers have no ranks. Legacy modes use wishlist-then-discover order.
				for i := range result.Picks {
					result.Picks[i].Rank = i + 1
				}
				for i := range result.Finds {
					result.Finds[i].Rank = len(result.Picks) + i + 1
				}
			}
			out.Messages = append(out.Messages, aiMessage{ID: row.ID, CreatedAt: row.CreatedAt, Prompt: row.Prompt, Result: result})
		}
		return &aiMessageListOutput{Body: out}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "list-ai-messages"
		op.Description = "Newest 40 curator questions and answers. Reviews, descriptions and keys are not in the stored answer."
		op.Errors = []int{500}
	})
	huma.Delete(api, "/api/ai/messages/{id}", func(ctx context.Context, in *aiMessagePathInput) (*struct{}, error) {
		if err := db.New(conn).DeleteAIMessage(ctx, in.ID); err != nil {
			return nil, libraryError(err)
		}
		return nil, nil
	}, func(op *huma.Operation) {
		op.OperationID = "delete-ai-message"
		op.DefaultStatus = http.StatusNoContent
		op.Description = "Deletes one stored curator question and answer. 204 even when it is already gone, so a repeated press ends the same way. Other answers stay."
		op.Errors = []int{422, 500}
	})
}

// saveAIMessage keeps the question and answer. A failed insert still returns the answer.
func saveAIMessage(ctx context.Context, conn *sql.DB, prompt string, res library.CurateResult) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	stored := res
	stored.Picks = slices.Clone(res.Picks)
	for i := range stored.Picks {
		stored.Picks[i].Work.Review = nil
		stored.Picks[i].Work.Description = nil
	}
	stored.Finds = slices.Clone(res.Finds)
	for i := range stored.Finds {
		stored.Finds[i].Item.Description = nil
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		log.Printf("ai: save message: encode")
		return
	}
	var kind *string
	if res.ErrorKind != "" {
		kind = &res.ErrorKind
	}
	message := res.Message
	if runes := []rune(message); len(runes) > 200 {
		message = string(runes[:200])
	}
	mode := res.Mode
	if mode == "auto" {
		// The legacy column only accepts wishlist/discover. History reads the
		// actual mode from result_json, so auto needs no schema migration.
		mode = "discover"
	}
	q := db.New(conn)
	if _, err := q.InsertAIMessage(sctx, db.InsertAIMessageParams{
		CreatedAt: time.Now().UTC().Format(db.TimestampLayout), Mode: mode, Prompt: prompt,
		State: res.State, ErrorKind: kind, Message: message, ResultJson: string(raw),
	}); err != nil {
		log.Printf("ai: save message: insert")
		return
	}
	if err := q.TrimAIMessages(sctx); err != nil {
		log.Printf("ai: save message: trim")
	}
}
