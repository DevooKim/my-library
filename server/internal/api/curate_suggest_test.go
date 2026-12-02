package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
)

func TestSuggestionsAuthAndOpenAPI(t *testing.T) {
	resp := httptest.NewRecorder()
	New(fstest.MapFS{}, nil, Options{Auth: testGuard(t)}).ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/ai/suggestions", nil))
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", resp.Code)
	}
	spec := OpenAPI()
	path := spec.Paths["/api/ai/suggestions"]
	if path == nil || path.Get == nil || path.Get.OperationID != "list-ai-suggestions" || path.Get.Responses["401"] == nil {
		t.Fatalf("unexpected suggestions operation: %+v", path)
	}
	schema := spec.Components.Schemas.Map()["SuggestionSet"]
	if schema == nil || schema.Properties["suggestions"].MinItems == nil || *schema.Properties["suggestions"].MinItems != 3 ||
		schema.Properties["suggestions"].MaxItems == nil || *schema.Properties["suggestions"].MaxItems != 3 ||
		!slices.Equal(schema.Properties["source"].Enum, []any{"ai", "default"}) {
		t.Fatalf("unexpected suggestions schema: %+v", schema)
	}
}

func TestSuggestionsDisabledAndUnconfiguredIgnoreSavedSet(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := llm.Config{Enabled: enabled}
		h := newCurateHarness(t, &cfg, Options{}.Providers)
		h.exec(`INSERT INTO ai_suggestions (id, local_date, created_at, suggestions_json)
			VALUES (1, '2026-12-01', '2026-12-01', '["짧은 코미디","여운 있는 SF 영화","새로운 드라마"]')`)
		resp := httptest.NewRecorder()
		h.handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/ai/suggestions", nil))
		var out suggestionsResponse
		if err := json.Unmarshal(resp.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		if resp.Code != http.StatusOK || resp.Header().Get("Cache-Control") != "no-store" || out.Body.Source != "default" ||
			!slices.Equal(out.Body.Suggestions, []string{"가볍게 90분 이내", "여운 남는 영화", "인터스텔라 같은 영화 찾아줘"}) || h.srv.Count() != 0 {
			t.Fatalf("enabled=%t, response=%s, calls=%d", enabled, resp.Body, h.srv.Count())
		}
	}
}

func TestSuggestionsHTTPShutdownCancelsBackgroundCall(t *testing.T) {
	h := newCurateHarness(t, nil, Options{}.Providers)
	entered, canceled := make(chan struct{}), make(chan struct{})
	fake := llmtest.New(t, func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(canceled)
	})
	hub := NewHub()
	defer hub.Close()
	handler := authed(t, fstest.MapFS{}, h.conn, Options{Hub: hub, LLM: llm.New(fake.Config(), nil)})
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/ai/suggestions", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d", resp.Code)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("model request not started")
	}
	hub.Close()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("model request not canceled")
	}
	if h.count("SELECT COUNT(*) FROM ai_suggestions") != 0 {
		t.Fatal("a canceled refresh was saved")
	}
}
