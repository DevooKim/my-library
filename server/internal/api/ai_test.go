package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
)

// newAIHarness builds the real handler with a fresh database; client may be nil.
func newAIHarness(t *testing.T, client func(*sql.DB) *llm.Client) (http.Handler, *db.Queries) {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var c *llm.Client
	if client != nil {
		c = client(conn)
	}
	return authed(t, fstest.MapFS{}, conn, Options{LLM: c}), db.New(conn)
}

func call(t *testing.T, h http.Handler, method, path string, want int) []byte {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	if resp.Code != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.Code, want, resp.Body)
	}
	return resp.Body.Bytes()
}

func TestAIStatusAndTestWhenOff(t *testing.T) {
	// No client at all (as in OpenAPI generation) reads as disabled.
	h, q := newAIHarness(t, nil)
	var st llm.Status
	if err := json.Unmarshal(call(t, h, "GET", "/api/ai/status", 200), &st); err != nil || st.Enabled || st.Configured {
		t.Fatalf("nil status = %+v %v", st, err)
	}
	var res AITestResult
	if err := json.Unmarshal(call(t, h, "POST", "/api/ai/test", 200), &res); err != nil || res.State != "disabled" || res.Attempts != 0 {
		t.Fatalf("nil test = %+v %v", res, err)
	}

	srv := llmtest.New(t, llmtest.JSON(`{"reply":"ok"}`))
	// Disabled with a key present: nothing is sent, the key is not shown.
	cfg := srv.Config()
	cfg.Enabled = false
	h, q = newAIHarness(t, func(conn *sql.DB) *llm.Client { return llm.New(cfg, nil) })
	raw := call(t, h, "GET", "/api/ai/status", 200)
	if strings.Contains(string(raw), llmtest.Key) || strings.Contains(string(raw), srv.URL) {
		t.Fatalf("status leaked: %s", raw)
	}
	_ = json.Unmarshal(raw, &st)
	if st.Enabled || !st.Configured || st.ModelFast != "fake-fast" {
		t.Fatalf("disabled status = %+v", st)
	}
	_ = json.Unmarshal(call(t, h, "POST", "/api/ai/test", 200), &res)
	if res.State != "disabled" {
		t.Fatalf("disabled test = %+v", res)
	}

	// Enabled but missing models: the reason comes back without a request.
	cfg = srv.Config()
	cfg.ModelFast, cfg.ModelBatch = "", ""
	h, q = newAIHarness(t, func(conn *sql.DB) *llm.Client { return llm.New(cfg, nil) })
	_ = json.Unmarshal(call(t, h, "GET", "/api/ai/status", 200), &st)
	if !st.Enabled || st.Configured || strings.Join(st.Missing, ",") != "LLM_MODEL_FAST,LLM_MODEL_BATCH" {
		t.Fatalf("unconfigured status = %+v", st)
	}
	_ = json.Unmarshal(call(t, h, "POST", "/api/ai/test", 200), &res)
	if res.State != "not_configured" || res.Attempts != 0 {
		t.Fatalf("unconfigured test = %+v", res)
	}
	if srv.Count() != 0 {
		t.Fatalf("sent %d requests while off", srv.Count())
	}
	if rows, _ := q.RecentLLMCalls(t.Context(), 10); len(rows) != 0 {
		t.Fatalf("recorded %d rows while off", len(rows))
	}
}

func TestAIConnectionTest(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	srv := llmtest.New(t, llmtest.JSON(`{"reply":"ok"}`), llmtest.JSON(`{"reply":"nope"}`), llmtest.JSON(`{"reply":"nope"}`), llmtest.Status(401, "invalid_api_key"))
	h, q := newAIHarness(t, func(conn *sql.DB) *llm.Client { return llm.New(srv.Config(), llm.DBRecorder{DB: conn}) })
	var res AITestResult
	if err := json.Unmarshal(call(t, h, "POST", "/api/ai/test", 200), &res); err != nil || res.State != "ok" || res.Model != "fake-fast" || res.Attempts != 1 || res.ErrorKind != "" {
		t.Fatalf("ok test = %+v %v", res, err)
	}
	// The only content sent is the fixed synthetic message.
	body := srv.Requests()[0].Body
	msgs := body["messages"].([]any)
	if msgs[1].(map[string]any)["content"] != llm.ConnectionMessage {
		t.Fatalf("sent %v", msgs)
	}
	// Wrong reply twice (retried once), then the provider rejects the key.
	_ = json.Unmarshal(call(t, h, "POST", "/api/ai/test", 200), &res)
	if res.State != "failed" || res.ErrorKind != "invalid_output" || res.Attempts != 2 {
		t.Fatalf("invalid test = %+v", res)
	}
	raw := call(t, h, "POST", "/api/ai/test", 200)
	_ = json.Unmarshal(raw, &res)
	if res.State != "failed" || res.ErrorKind != "auth" || res.Attempts != 1 {
		t.Fatalf("auth test = %+v", res)
	}
	if srv.Count() != 4 {
		t.Fatalf("requests = %d", srv.Count())
	}
	rows, err := q.RecentLLMCalls(t.Context(), 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows = %v %v", rows, err)
	}
	if *rows[0].ErrorKind != "auth" || *rows[1].ErrorKind != "invalid_output" || rows[2].Status != "ok" {
		t.Fatalf("rows = %+v", rows)
	}
	for _, text := range []string{string(raw), logs.String(), string(mustJSON(t, rows))} {
		if strings.Contains(text, llmtest.Key) || strings.Contains(text, "provider-detail-should-not-leak") || strings.Contains(text, srv.URL) {
			t.Fatalf("leaked: %s", text)
		}
	}
}

func TestAIConnectionTestOneAtATime(t *testing.T) {
	srv := llmtest.New(t, llmtest.Slow(300*time.Millisecond, `{"reply":"ok"}`))
	h, _ := newAIHarness(t, func(conn *sql.DB) *llm.Client { return llm.New(srv.Config(), nil) })
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		req := httptest.NewRequest("POST", "/api/ai/test", nil)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for srv.Count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	call(t, h, "POST", "/api/ai/test", 409)
	wg.Wait()
	if srv.Count() != 1 {
		t.Fatalf("requests = %d", srv.Count())
	}
}

func TestAIRoutesNeedLogin(t *testing.T) {
	srv := llmtest.New(t, llmtest.JSON(`{"reply":"ok"}`))
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	anon := New(fstest.MapFS{}, conn, Options{Auth: testGuard(t), LLM: llm.New(srv.Config(), nil)})
	for _, method := range []string{"GET", "POST"} {
		path := map[string]string{"GET": "/api/ai/status", "POST": "/api/ai/test"}[method]
		resp := httptest.NewRecorder()
		anon.ServeHTTP(resp, httptest.NewRequest(method, path, nil))
		if resp.Code != http.StatusUnauthorized || strings.Contains(resp.Body.String(), "fake-fast") {
			t.Fatalf("anonymous %s %s = %d %s", method, path, resp.Code, resp.Body)
		}
	}
	if srv.Count() != 0 {
		t.Fatal("anonymous test reached the provider")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
