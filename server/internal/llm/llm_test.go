package llm_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
)

type memRecorder struct {
	mu    sync.Mutex
	calls []llm.Call
}

func (m *memRecorder) RecordCall(_ context.Context, c llm.Call) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, c)
	return nil
}

func (m *memRecorder) all() []llm.Call {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]llm.Call(nil), m.calls...)
}

var itemSchema = llm.MustSchema("items", `{
	"type": "object",
	"properties": {
		"title": {"type": "string", "minLength": 1, "maxLength": 20},
		"rating": {"type": ["integer", "null"], "minimum": 1, "maximum": 10},
		"tags": {"type": "array", "items": {"type": "string", "enum": ["a", "b", "c"]}, "minItems": 1, "maxItems": 2}
	},
	"required": ["title", "rating", "tags"],
	"additionalProperties": false
}`)

const goodItem = `{"title":"듄","rating":9,"tags":["a"]}`

func request() llm.Request {
	return llm.Request{Prompt: llm.MustPrompt("connection_test", 1), Profile: llm.Fast, Schema: itemSchema, Input: "synthetic input"}
}

// captureLog collects log output for the test and restores the logger.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return &buf
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }

	// Compose passes empty strings: everything reads as unset, base URL falls back to the default.
	for _, k := range []string{"LLM_ENABLED", "LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL_FAST", "LLM_MODEL_BATCH"} {
		env[k] = ""
	}
	s := llm.ConfigFromEnv(get).Status()
	if s.Enabled || s.Configured || strings.Join(s.Missing, ",") != "LLM_API_KEY,LLM_MODEL_FAST,LLM_MODEL_BATCH" {
		t.Fatalf("empty env status = %+v", s)
	}

	env["LLM_ENABLED"] = "true"
	env["LLM_API_KEY"] = llmtest.Key
	env["LLM_MODEL_FAST"] = "m-fast"
	env["LLM_MODEL_BATCH"] = "m-batch"
	s = llm.ConfigFromEnv(get).Status()
	if !s.Enabled || !s.Configured || len(s.Missing) != 0 || s.ModelFast != "m-fast" || s.ModelBatch != "m-batch" {
		t.Fatalf("full env status = %+v", s)
	}

	// A base URL with credentials, a query or a non-http scheme is reported by name only.
	for _, bad := range []string{"https://user:" + llmtest.Key + "@example.test/v1", "https://example.test/v1?key=" + llmtest.Key, "ftp://example.test", "not a url"} {
		env["LLM_BASE_URL"] = bad
		s = llm.ConfigFromEnv(get).Status()
		raw, _ := json.Marshal(s)
		if s.Configured || s.Missing[0] != "LLM_BASE_URL" || strings.Contains(string(raw), llmtest.Key) || strings.Contains(string(raw), "example") {
			t.Fatalf("bad base %q: %s", bad, raw)
		}
	}
	env["LLM_ENABLED"] = "yes please"
	if llm.ConfigFromEnv(get).Enabled {
		t.Fatal("unparsable LLM_ENABLED must read as false")
	}
}

func TestSchemaRefusesNonStrict(t *testing.T) {
	for name, raw := range map[string]string{
		"root not object":       `{"type":"string"}`,
		"additional allowed":    `{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]}`,
		"optional property":     `{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["a"],"additionalProperties":false}`,
		"unknown keyword":       `{"type":"object","properties":{"a":{"type":"string","pattern":"x"}},"required":["a"],"additionalProperties":false}`,
		"missing type":          `{"type":"object","properties":{"a":{}},"required":["a"],"additionalProperties":false}`,
		"array without items":   `{"type":"object","properties":{"a":{"type":"array"}},"required":["a"],"additionalProperties":false}`,
		"nested object lenient": `{"type":"object","properties":{"a":{"type":"object","properties":{}}},"required":["a"],"additionalProperties":false}`,
		"not json":              `{`,
	} {
		if _, err := llm.NewSchema("s", []byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := llm.NewSchema("bad name!", []byte(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`)); err == nil {
		t.Error("bad name accepted")
	}
}

func TestSchemaValidate(t *testing.T) {
	ok := []string{goodItem, `{"title":"x","rating":null,"tags":["a","c"]}`, `{"title":"x","rating":1.0,"tags":["b"]}`}
	for _, doc := range ok {
		if err := itemSchema.Validate([]byte(doc)); err != nil {
			t.Errorf("%s: %v", doc, err)
		}
	}
	bad := []string{
		``, `not json`, `[]`, `{"title":"x","rating":9}`, // missing tags
		`{"title":"x","rating":9,"tags":["a"],"extra":1}`,
		`{"title":"","rating":9,"tags":["a"]}`,
		`{"title":"123456789012345678901","rating":9,"tags":["a"]}`,
		`{"title":"x","rating":0,"tags":["a"]}`, `{"title":"x","rating":11,"tags":["a"]}`, `{"title":"x","rating":9.5,"tags":["a"]}`,
		`{"title":"x","rating":"9","tags":["a"]}`, `{"title":"x","rating":9,"tags":[]}`, `{"title":"x","rating":9,"tags":["a","b","c"]}`,
		`{"title":"x","rating":9,"tags":["z"]}`, `{"title":"x","rating":9,"tags":["a"]} {}`,
	}
	for _, doc := range bad {
		err := itemSchema.Validate([]byte(doc))
		if err == nil {
			t.Errorf("%q: accepted", doc)
			continue
		}
		if strings.Contains(err.Error(), "123456789") || strings.Contains(err.Error(), `"z"`) {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}

func TestStructuredSuccess(t *testing.T) {
	// Ambient OPENAI_* variables must not change where requests go or what they carry.
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:1/wrong")
	t.Setenv("OPENAI_API_KEY", "ambient-key-must-not-be-used")
	t.Setenv("OPENAI_ORG_ID", "org-ambient")
	t.Setenv("OPENAI_PROJECT_ID", "proj-ambient")
	srv := llmtest.New(t, llmtest.JSON(goodItem))
	rec := &memRecorder{}
	c := llm.New(srv.Config(), rec)

	res, err := c.Structured(t.Context(), request())
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != goodItem || res.Attempts != 1 || res.Model != "fake-fast" || *res.Usage.InputTokens != 11 || *res.Usage.OutputTokens != 3 {
		t.Fatalf("result = %+v", res)
	}
	reqs := srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	r := reqs[0]
	if r.Authorization != "Bearer "+llmtest.Key || r.Header.Get("OpenAI-Organization") != "" || r.Header.Get("OpenAI-Project") != "" {
		t.Fatalf("headers: auth=%q org=%q project=%q", r.Authorization, r.Header.Get("OpenAI-Organization"), r.Header.Get("OpenAI-Project"))
	}
	if r.Body["model"] != "fake-fast" {
		t.Fatalf("model = %v", r.Body["model"])
	}
	rf, _ := r.Body["response_format"].(map[string]any)
	js, _ := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["name"] != "items" || js["strict"] != true || js["schema"] == nil {
		t.Fatalf("response_format = %v", rf)
	}
	msgs, _ := r.Body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[1].(map[string]any)["content"] != "synthetic input" {
		t.Fatalf("messages = %v", msgs)
	}
	calls := rec.all()
	if len(calls) != 1 || calls[0].ErrorKind != "" || calls[0].Attempts != 1 || calls[0].PromptName != "connection_test" || calls[0].PromptVersion != 1 || calls[0].Profile != llm.Fast {
		t.Fatalf("calls = %+v", calls)
	}

	// Batch picks the batch model.
	req := request()
	req.Profile = llm.Batch
	if res, err := c.Structured(t.Context(), req); err != nil || res.Model != "fake-batch" {
		t.Fatalf("batch: %+v %v", res, err)
	}
}

func TestRetriesMalformedOutputExactlyOnce(t *testing.T) {
	cases := []struct {
		name    string
		replies []llmtest.Reply
		check   func(json.RawMessage) error
		wantErr llm.Kind
	}{
		{"bad then good", []llmtest.Reply{llmtest.JSON(`{"title":`), llmtest.JSON(goodItem)}, nil, ""},
		{"schema miss then good", []llmtest.Reply{llmtest.JSON(`{"title":"x"}`), llmtest.JSON(goodItem)}, nil, ""},
		{"empty then good", []llmtest.Reply{llmtest.JSON(``), llmtest.JSON(goodItem)}, nil, ""},
		{"truncated then good", []llmtest.Reply{llmtest.Finish(`{"title":"x`, "length"), llmtest.JSON(goodItem)}, nil, ""},
		{"bad twice", []llmtest.Reply{llmtest.JSON(`nope`)}, nil, llm.KindInvalidOutput},
		{"truncated twice", []llmtest.Reply{llmtest.Finish(`{"title":"x`, "length")}, nil, llm.KindTruncated},
		{"truncated then bad", []llmtest.Reply{llmtest.Finish(`{"title":"x`, "length"), llmtest.JSON(`nope`)}, nil, llm.KindInvalidOutput},
		{"check fails twice", []llmtest.Reply{llmtest.JSON(goodItem)}, func(json.RawMessage) error { return errors.New("not a candidate") }, llm.KindInvalidOutput},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := llmtest.New(t, tc.replies...)
			rec := &memRecorder{}
			req := request()
			req.Validate = tc.check
			res, err := llm.New(srv.Config(), rec).Structured(t.Context(), req)
			if srv.Count() != 2 || res.Attempts != 2 {
				t.Fatalf("requests = %d, attempts = %d", srv.Count(), res.Attempts)
			}
			if tc.wantErr != "" {
				if llm.KindOf(err) != tc.wantErr || res.Output != nil {
					t.Fatalf("err = %v, output = %s", err, res.Output)
				}
			} else if err != nil || string(res.Output) != goodItem {
				t.Fatalf("err = %v, output = %s", err, res.Output)
			}
			calls := rec.all()
			if len(calls) != 1 || calls[0].Attempts != 2 || calls[0].ErrorKind != tc.wantErr || *calls[0].Usage.InputTokens != 22 {
				t.Fatalf("calls = %+v", calls)
			}
		})
	}
}

func TestClassifiedErrorsAreNotRetried(t *testing.T) {
	cases := []struct {
		reply  llmtest.Reply
		kind   llm.Kind
		status int
	}{
		{llmtest.Status(401, "invalid_api_key"), llm.KindAuth, 401},
		{llmtest.Status(403, ""), llm.KindAuth, 403},
		{llmtest.Status(429, "rate_limit_exceeded"), llm.KindRateLimited, 429},
		{llmtest.Status(429, "insufficient_quota"), llm.KindQuota, 429},
		{llmtest.Status(400, "invalid_json_schema"), llm.KindBadRequest, 400},
		{llmtest.Status(404, "model_not_found"), llm.KindBadRequest, 404},
		{llmtest.Status(500, ""), llm.KindProvider, 500},
		{llmtest.Status(503, ""), llm.KindProvider, 503},
		{llmtest.Status(504, ""), llm.KindTimeout, 504},
		{llmtest.Refusal(), llm.KindRefused, 0},
		{llmtest.Finish(goodItem, "content_filter"), llm.KindRefused, 0},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s-%d", tc.kind, tc.status), func(t *testing.T) {
			logs := captureLog(t)
			srv := llmtest.New(t, tc.reply, llmtest.JSON(goodItem))
			rec := &memRecorder{}
			res, err := llm.New(srv.Config(), rec).Structured(t.Context(), request())
			var e *llm.Error
			if !errors.As(err, &e) || e.Kind != tc.kind || e.Status != tc.status {
				t.Fatalf("err = %#v", err)
			}
			if srv.Count() != 1 || res.Attempts != 1 {
				t.Fatalf("requests = %d attempts = %d (SDK or our retry ran)", srv.Count(), res.Attempts)
			}
			calls := rec.all()
			if len(calls) != 1 || calls[0].ErrorKind != tc.kind {
				t.Fatalf("calls = %+v", calls)
			}
			for _, text := range []string{err.Error(), logs.String(), fmt.Sprintf("%+v %#v", calls, err)} {
				if strings.Contains(text, llmtest.Key) || strings.Contains(text, "provider-detail-should-not-leak") || strings.Contains(text, srv.URL) {
					t.Fatalf("leaked: %s", text)
				}
			}
		})
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	logs := captureLog(t)
	srv := llmtest.New(t, llmtest.Slow(10*time.Second, goodItem))
	cfg := srv.Config()
	cfg.FastTimeout = 50 * time.Millisecond
	rec := &memRecorder{}
	c := llm.New(cfg, rec)

	// A background context still gets a deadline.
	start := time.Now()
	_, err := c.Structured(context.Background(), request())
	if llm.KindOf(err) != llm.KindTimeout || time.Since(start) > 3*time.Second || srv.Count() != 1 {
		t.Fatalf("timeout: %v after %s, %d requests", err, time.Since(start), srv.Count())
	}

	// A per-request timeout overrides the profile's.
	req := request()
	req.Timeout = 30 * time.Millisecond
	if _, err := c.Structured(t.Context(), req); llm.KindOf(err) != llm.KindTimeout {
		t.Fatalf("request timeout: %v", err)
	}

	// The caller's deadline is respected and reported as a timeout.
	cfg.FastTimeout = time.Minute
	c = llm.New(cfg, rec)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	_, err = c.Structured(ctx, request())
	cancel()
	if llm.KindOf(err) != llm.KindTimeout {
		t.Fatalf("parent deadline: %v", err)
	}

	// Cancel propagates and is recorded, even though the context is gone.
	ctx, cancel = context.WithCancel(t.Context())
	time.AfterFunc(30*time.Millisecond, cancel)
	_, err = c.Structured(ctx, request())
	if llm.KindOf(err) != llm.KindCanceled {
		t.Fatalf("cancel: %v", err)
	}
	calls := rec.all()
	if len(calls) != 4 || calls[3].ErrorKind != llm.KindCanceled {
		t.Fatalf("calls = %+v", calls)
	}
	if strings.Contains(logs.String(), llmtest.Key) || strings.Contains(logs.String(), srv.URL) {
		t.Fatal("log leaked")
	}
}

func TestNetworkErrorHidesURL(t *testing.T) {
	srv := llmtest.New(t)
	cfg := srv.Config()
	srv.Close()
	_, err := llm.New(cfg, nil).Structured(t.Context(), request())
	if llm.KindOf(err) != llm.KindNetwork || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("err = %v", err)
	}
}

func TestDisabledAndUnconfiguredSendNothing(t *testing.T) {
	srv := llmtest.New(t, llmtest.JSON(goodItem))
	rec := &memRecorder{}
	off := srv.Config()
	off.Enabled = false
	if _, err := llm.New(off, rec).Structured(t.Context(), request()); llm.KindOf(err) != llm.KindDisabled {
		t.Fatalf("disabled: %v", err)
	}
	noKey := srv.Config()
	noKey.APIKey = ""
	if _, err := llm.New(noKey, rec).Structured(t.Context(), request()); llm.KindOf(err) != llm.KindNotConfigured {
		t.Fatalf("no key: %v", err)
	}
	noModel := srv.Config()
	noModel.ModelBatch = ""
	if _, err := llm.New(noModel, rec).TestConnection(t.Context()); llm.KindOf(err) != llm.KindNotConfigured {
		t.Fatalf("no model: %v", err)
	}
	var nilClient *llm.Client
	if _, err := nilClient.Structured(t.Context(), request()); llm.KindOf(err) != llm.KindDisabled {
		t.Fatalf("nil client: %v", err)
	}
	if nilClient.Status().Enabled {
		t.Fatal("nil client enabled")
	}
	if srv.Count() != 0 || len(rec.all()) != 0 {
		t.Fatalf("sent %d requests, recorded %d", srv.Count(), len(rec.all()))
	}
}

func TestDecodeAndConnectionTest(t *testing.T) {
	type item struct {
		Title  string   `json:"title"`
		Rating *int     `json:"rating"`
		Tags   []string `json:"tags"`
	}
	srv := llmtest.New(t, llmtest.JSON(goodItem))
	c := llm.New(srv.Config(), nil)
	got, res, err := llm.Decode(t.Context(), c, request(), func(v item) error {
		if v.Title == "" {
			return errors.New("empty")
		}
		return nil
	})
	if err != nil || got.Title != "듄" || *got.Rating != 9 || res.Attempts != 1 {
		t.Fatalf("decode: %+v %+v %v", got, res, err)
	}

	conn := llmtest.New(t, llmtest.NoUsage(`{"reply":"ok"}`))
	rec := &memRecorder{}
	res, err = llm.New(conn.Config(), rec).TestConnection(t.Context())
	if err != nil || res.Attempts != 1 || res.Usage.InputTokens != nil {
		t.Fatalf("connection test: %+v %v", res, err)
	}
	reqs := conn.Requests()
	msgs := reqs[0].Body["messages"].([]any)
	if len(reqs) != 1 || msgs[1].(map[string]any)["content"] != llm.ConnectionMessage || reqs[0].Body["model"] != "fake-fast" {
		t.Fatalf("connection request = %+v", reqs)
	}
	if calls := rec.all(); len(calls) != 1 || calls[0].PromptName != "connection_test" || calls[0].Usage.InputTokens != nil {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestPrompts(t *testing.T) {
	p, err := llm.LoadPrompt("connection_test", 1)
	if err != nil || p.System == "" || p.Version != 1 {
		t.Fatalf("prompt = %+v %v", p, err)
	}
	for _, bad := range []struct {
		name string
		v    int
	}{{"connection_test", 2}, {"missing", 1}, {"../x", 1}, {"connection_test", 0}} {
		if _, err := llm.LoadPrompt(bad.name, bad.v); err == nil {
			t.Errorf("%+v loaded", bad)
		}
	}
}

func TestDBRecorder(t *testing.T) {
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "llm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	srv := llmtest.New(t, llmtest.JSON(`bad`), llmtest.JSON(goodItem), llmtest.Status(http.StatusTooManyRequests, "rate_limit_exceeded"), llmtest.NoUsage(goodItem))
	at := time.Date(2026, 12, 2, 1, 2, 3, 0, time.UTC)
	c := llm.New(srv.Config(), llm.DBRecorder{DB: conn}, llm.WithNow(func() time.Time { return at }))
	if _, err := c.Structured(t.Context(), request()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Structured(t.Context(), request()); llm.KindOf(err) != llm.KindRateLimited {
		t.Fatal(err)
	}
	if _, err := c.Structured(t.Context(), request()); err != nil {
		t.Fatal(err)
	}
	rows, err := db.New(conn).RecentLLMCalls(t.Context(), 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows = %+v %v", rows, err)
	}
	ok, limited, noUsage := rows[2], rows[1], rows[0]
	if ok.Status != "ok" || ok.ErrorKind != nil || ok.Attempts != 2 || *ok.InputTokens != 22 || *ok.OutputTokens != 6 ||
		ok.Model != "fake-fast" || ok.PromptName != "connection_test" || ok.PromptVersion != 1 || ok.Profile != "fast" || ok.CreatedAt != "2026-12-02T01:02:03.000Z" {
		t.Fatalf("ok row = %+v", ok)
	}
	if limited.Status != "error" || *limited.ErrorKind != "rate_limited" || limited.Attempts != 1 {
		t.Fatalf("limited row = %+v", limited)
	}
	if noUsage.InputTokens != nil || noUsage.OutputTokens != nil {
		t.Fatalf("no-usage row = %+v", noUsage)
	}
	raw := fmt.Sprintf("%+v", rows)
	if strings.Contains(raw, llmtest.Key) || strings.Contains(raw, "synthetic input") || strings.Contains(raw, "듄") {
		t.Fatalf("row holds private data: %s", raw)
	}
}
