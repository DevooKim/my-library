package llm

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	"my-library/server/internal/db"
)

// Call is the metadata kept for one call. It has no room for prompt text,
// input, output or keys on purpose.
type Call struct {
	At            time.Time
	PromptName    string
	PromptVersion int
	Profile       Profile
	Model         string
	ErrorKind     Kind // "" when the call succeeded
	Attempts      int
	Duration      time.Duration
	Usage         Usage
}

// Recorder stores call metadata.
type Recorder interface {
	RecordCall(ctx context.Context, call Call) error
}

// DBRecorder writes llm_calls rows.
type DBRecorder struct{ DB *sql.DB }

// RecordCall inserts one row.
func (r DBRecorder) RecordCall(ctx context.Context, call Call) error {
	status := "ok"
	var kind *string
	if call.ErrorKind != "" {
		status = "error"
		k := string(call.ErrorKind)
		kind = &k
	}
	err := db.New(r.DB).InsertLLMCall(ctx, db.InsertLLMCallParams{
		CreatedAt:     call.At.UTC().Format(db.TimestampLayout),
		PromptName:    call.PromptName,
		PromptVersion: int64(call.PromptVersion),
		Profile:       string(call.Profile),
		Model:         call.Model,
		Status:        status,
		ErrorKind:     kind,
		Attempts:      int64(call.Attempts),
		DurationMs:    call.Duration.Milliseconds(),
		InputTokens:   call.Usage.InputTokens,
		OutputTokens:  call.Usage.OutputTokens,
	})
	if err != nil {
		return fmt.Errorf("insert llm call: %w", err)
	}
	return nil
}

// record keeps a row even when the caller's context was canceled or timed out.
func (c *Client) record(ctx context.Context, req Request, res Result, err error) {
	if c.rec == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	call := Call{
		At: c.now(), PromptName: req.Prompt.Name, PromptVersion: req.Prompt.Version, Profile: req.Profile,
		Model: res.Model, ErrorKind: KindOf(err), Attempts: res.Attempts, Duration: max(res.Duration, 0), Usage: res.Usage,
	}
	if rerr := c.rec.RecordCall(rctx, call); rerr != nil {
		log.Printf("llm: record call %s v%d: %v", req.Prompt.Name, req.Prompt.Version, rerr)
	}
}
