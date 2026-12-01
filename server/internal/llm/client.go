package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// Client makes structured-output calls. A nil *Client behaves as disabled.
type Client struct {
	cfg  Config
	chat openai.ChatCompletionService
	rec  Recorder
	now  func() time.Time
}

// Option adjusts a Client (tests use these).
type Option func(*Client)

// WithNow replaces the clock used for durations and llm_calls timestamps.
func WithNow(now func() time.Time) Option { return func(c *Client) { c.now = now } }

// New builds a client from cfg. rec may be nil (nothing is recorded).
//
// The SDK client is built from explicit options only: openai.NewClient would
// also read OPENAI_* variables from the environment (organization, project,
// custom headers), which must not leak into requests. SDK retries are off:
// the only retry is ours, for malformed output.
func New(cfg Config, rec Recorder, opts ...Option) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 10 * time.Second
	c := &Client{
		cfg: cfg,
		rec: rec,
		now: time.Now,
		chat: openai.NewChatCompletionService(
			option.WithHTTPClient(&http.Client{Transport: transport}),
			option.WithBaseURL(cfg.baseURL()),
			option.WithAPIKey(cfg.APIKey),
			option.WithMaxRetries(0),
		),
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Status is the secret-free configuration state.
func (c *Client) Status() Status {
	if c == nil {
		return Config{}.Status()
	}
	return c.cfg.Status()
}

// Request is one structured-output call.
type Request struct {
	Prompt  Prompt
	Profile Profile // Fast or Batch
	Schema  Schema
	// Input is the user message. Callers decide what may be sent; this layer
	// never logs or stores it.
	Input string
	// Validate is an extra check after the schema passes (e.g. "IDs must come
	// from the candidates"). An error counts as invalid output and is retried once.
	Validate func(json.RawMessage) error
	// MaxTokens caps the completion when > 0.
	MaxTokens int64
	// Timeout overrides the profile's per-attempt deadline when > 0.
	Timeout time.Duration
}

// Usage is what the provider reported, summed over attempts. Nil fields mean
// the provider did not report them.
type Usage struct {
	InputTokens  *int64
	OutputTokens *int64
}

func (u *Usage) add(in, out int64, ok bool) {
	if !ok {
		return
	}
	if u.InputTokens == nil {
		u.InputTokens, u.OutputTokens = new(int64), new(int64)
	}
	*u.InputTokens += in
	*u.OutputTokens += out
}

// Result is a validated output and the call's metadata.
type Result struct {
	Output   json.RawMessage
	Model    string
	Attempts int
	Duration time.Duration
	Usage    Usage
}

// maxAttempts is the first try plus exactly one retry for malformed output
// (invalid or cut off at the token limit).
const maxAttempts = 2

// Structured sends req and returns output that passed both the schema and
// req.Validate. Errors are *Error. Disabled or unconfigured clients return
// without sending anything and without a log row.
func (c *Client) Structured(ctx context.Context, req Request) (Result, error) {
	if c == nil || !c.cfg.Enabled {
		return Result{}, &Error{Kind: KindDisabled}
	}
	if !c.cfg.Status().Configured {
		return Result{}, &Error{Kind: KindNotConfigured}
	}
	if req.Profile != Fast && req.Profile != Batch {
		req.Profile = Fast
	}
	res := Result{Model: c.cfg.model(req.Profile)}
	start := c.now()
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res.Attempts = attempt
		var out json.RawMessage
		out, err = c.once(ctx, req, res.Model, &res.Usage)
		if err == nil {
			if req.Schema.Validate(out) != nil || (req.Validate != nil && req.Validate(out) != nil) {
				err = &Error{Kind: KindInvalidOutput}
			} else {
				res.Output = out
			}
		}
		if k := KindOf(err); k != KindInvalidOutput && k != KindTruncated {
			break
		}
	}
	res.Duration = c.now().Sub(start)
	c.record(ctx, req, res, err)
	if err != nil {
		log.Printf("llm: %s v%d %s failed: kind=%s attempts=%d", req.Prompt.Name, req.Prompt.Version, req.Profile, KindOf(err), res.Attempts)
		return res, err
	}
	return res, nil
}

func (c *Client) once(ctx context.Context, req Request, model string, usage *Usage) (json.RawMessage, error) {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = c.cfg.timeout(req.Profile)
	}
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	params := openai.ChatCompletionNewParams{
		Model: model,
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(req.Prompt.System),
			openai.UserMessage(req.Input),
		},
		ResponseFormat: openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONSchema: &openai.ResponseFormatJSONSchemaParam{
				JSONSchema: openai.ResponseFormatJSONSchemaJSONSchemaParam{
					Name:   req.Schema.Name(),
					Strict: openai.Bool(true),
					Schema: req.Schema.JSON(),
				},
			},
		},
	}
	if req.MaxTokens > 0 {
		params.MaxCompletionTokens = openai.Int(req.MaxTokens)
	}
	resp, err := c.chat.New(attemptCtx, params)
	if err != nil {
		return nil, classify(ctx, attemptCtx, err)
	}
	usage.add(resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.JSON.Usage.Valid())
	if len(resp.Choices) == 0 {
		return nil, &Error{Kind: KindInvalidOutput}
	}
	choice := resp.Choices[0]
	switch {
	case choice.Message.Refusal != "" || choice.FinishReason == "content_filter":
		return nil, &Error{Kind: KindRefused}
	case choice.FinishReason == "length":
		return nil, &Error{Kind: KindTruncated}
	}
	out := bytes.TrimSpace([]byte(choice.Message.Content))
	if len(out) == 0 {
		return nil, &Error{Kind: KindInvalidOutput}
	}
	return json.RawMessage(out), nil
}

// Decode runs req and unmarshals the validated output into T (unknown fields
// refused). check, when non-nil, is the caller's semantic validation; a
// failure there is retried once like any malformed output.
func Decode[T any](ctx context.Context, c *Client, req Request, check func(T) error) (T, Result, error) {
	var value T
	req.Validate = func(raw json.RawMessage) error {
		var v T
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v); err != nil {
			return errors.New("decode output")
		}
		if check != nil {
			if err := check(v); err != nil {
				return err
			}
		}
		value = v
		return nil
	}
	res, err := c.Structured(ctx, req)
	if err != nil {
		var zero T
		return zero, res, err
	}
	return value, res, nil
}
