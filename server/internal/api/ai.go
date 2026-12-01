package api

import (
	"context"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/llm"
)

// AIStatus is the secret-free AI configuration: names of missing variables, never values.
type AIStatus struct {
	Enabled    bool     `json:"enabled" doc:"LLM_ENABLED is true."`
	Configured bool     `json:"configured" doc:"Every required variable is present and valid."`
	Missing    []string `json:"missing" nullable:"false" doc:"Names of variables that are empty or invalid (LLM_BASE_URL, LLM_API_KEY, LLM_MODEL_FAST, LLM_MODEL_BATCH). Never values."`
	ModelFast  string   `json:"modelFast" doc:"Model for calls a person waits on; empty when unset."`
	ModelBatch string   `json:"modelBatch" doc:"Model for background work; empty when unset."`
}

type aiStatusOutput struct {
	Body AIStatus
}

// AITestResult reports one connection test. Only the kind of a failure is
// returned, never the provider's message, the base URL or the key.
type AITestResult struct {
	State      string `json:"state" enum:"ok,failed,disabled,not_configured" doc:"ok: the fast model answered with valid JSON. disabled/not_configured: nothing was sent."`
	ErrorKind  string `json:"errorKind,omitempty" required:"false" enum:"invalid_output,truncated,refused,canceled,timeout,rate_limited,quota,auth,bad_request,provider,network" doc:"Why a sent test failed."`
	Model      string `json:"model,omitempty" required:"false" doc:"Model the test used (fast)."`
	Attempts   int    `json:"attempts" doc:"Requests sent (0 when nothing was sent, 2 when the first reply was malformed)."`
	DurationMs int64  `json:"durationMs" doc:"Wall time of the test."`
}

type aiTestOutput struct {
	Body AITestResult
}

func registerAI(api huma.API, client *llm.Client) {
	huma.Get(api, "/api/ai/status", func(ctx context.Context, _ *struct{}) (*aiStatusOutput, error) {
		st := client.Status()
		return &aiStatusOutput{Body: AIStatus(st)}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "get-ai-status"
		op.Description = "Secret-free AI configuration: whether LLM_ENABLED is on, which variables are missing (names only) and the model names. Never includes the key or base URL."
	})

	// One test at a time: a second press while one runs gets 409 instead of another paid request.
	var running sync.Mutex
	huma.Post(api, "/api/ai/test", func(ctx context.Context, _ *struct{}) (*aiTestOutput, error) {
		status := client.Status()
		switch {
		case !status.Enabled:
			return &aiTestOutput{Body: AITestResult{State: "disabled"}}, nil
		case !status.Configured:
			return &aiTestOutput{Body: AITestResult{State: "not_configured"}}, nil
		}
		if !running.TryLock() {
			return nil, huma.Error409Conflict("이미 확인하는 중이에요.")
		}
		defer running.Unlock()
		res, err := client.TestConnection(ctx)
		out := AITestResult{State: "ok", Model: res.Model, Attempts: res.Attempts, DurationMs: res.Duration.Milliseconds()}
		if err != nil {
			out.State = "failed"
			out.ErrorKind = string(llm.KindOf(err))
		}
		return &aiTestOutput{Body: out}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "test-ai-connection"
		op.Description = "Sends one fixed synthetic message to the fast model (no works or records) and reports success or the failure kind. Disabled or unconfigured: answers without sending anything. 409 while another test runs."
		op.Errors = []int{409}
	})
}
