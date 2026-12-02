package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

// CurateTimeout bounds one curate request: up to three model calls in
// wishlist mode (taste summary only when it changed, filter, picks) or two
// plus catalog lookups in discover mode. A variable for tests.
var CurateTimeout = 45 * time.Second

type curateInput struct {
	Body struct {
		Prompt string `json:"prompt" minLength:"1" maxLength:"300" pattern:"^[^\\r\\n]*\\S[^\\r\\n]*$" doc:"What the person asked. Stored in ai_messages, never logged."`
		Mode   string `json:"mode" enum:"wishlist,discover" doc:"wishlist: pick from the wishlist. discover: suggest new movies and TV found in TMDB."`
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
		saveAIMessage(ctx, conn, in.Body.Prompt, res)
		return &curateOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "curate"
		op.Description = "AI curator. wishlist: the fast model reads conditions from the question, SQL filters the wishlist (relaxing runtime, then type, when fewer than 3 match), and the model picks at most 3 of those candidates; the server rejects any other ID (one retry, then invalid_output). discover: the model suggests new movies and TV, and only titles found in TMDB and not in the library are returned (at most 3). Both use a cached taste summary of records rated 3.0 stars or higher. The question and this answer are stored in ai_messages (newest 40; reviews and descriptions stripped). llm_calls stays metadata-only. Disabled or not configured: state says so and nothing is sent. An empty wishlist answers state empty without a model call."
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
			out.Messages = append(out.Messages, aiMessage{ID: row.ID, CreatedAt: row.CreatedAt, Prompt: row.Prompt, Result: result})
		}
		return &aiMessageListOutput{Body: out}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "list-ai-messages"
		op.Description = "Newest 40 curator questions and answers. Reviews, descriptions and keys are not in the stored answer."
		op.Errors = []int{500}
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
	q := db.New(conn)
	if _, err := q.InsertAIMessage(sctx, db.InsertAIMessageParams{
		CreatedAt: time.Now().UTC().Format(db.TimestampLayout), Mode: res.Mode, Prompt: prompt,
		State: res.State, ErrorKind: kind, Message: message, ResultJson: string(raw),
	}); err != nil {
		log.Printf("ai: save message: insert")
		return
	}
	if err := q.TrimAIMessages(sctx); err != nil {
		log.Printf("ai: save message: trim")
	}
}
