// Package llmtest runs a local fake OpenAI-compatible server for tests. No
// test in this repository talks to a real provider.
package llmtest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"my-library/server/internal/llm"
)

// Key is a fake API key for tests only.
const Key = "test-llm-key-not-a-real-secret-0123456789"

// Reply writes one response for the n-th request (1-based).
type Reply func(w http.ResponseWriter, r *http.Request)

// Request is what the fake server saw (body decoded, auth header kept for checks).
type Request struct {
	Path          string
	Authorization string
	Body          map[string]any
	Header        http.Header
}

// Server is a fake /chat/completions endpoint. Replies are used in order and
// the last one repeats.
type Server struct {
	*httptest.Server
	mu       sync.Mutex
	replies  []Reply
	requests []Request
}

// New starts a server and closes it at test end.
func New(t testing.TB, replies ...Reply) *Server {
	t.Helper()
	s := &Server{replies: replies}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	s.mu.Lock()
	s.requests = append(s.requests, Request{Path: r.URL.Path, Authorization: r.Header.Get("Authorization"), Body: body, Header: r.Header.Clone()})
	n := len(s.requests)
	var reply Reply
	if len(s.replies) > 0 {
		reply = s.replies[min(n, len(s.replies))-1]
	}
	s.mu.Unlock()
	if r.URL.Path != "/v1/chat/completions" || reply == nil {
		http.NotFound(w, r)
		return
	}
	reply(w, r)
}

// Requests returns a copy of what the server received.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Count is the number of requests received.
func (s *Server) Count() int { return len(s.Requests()) }

// BaseURL is the OpenAI-style base (".../v1").
func (s *Server) BaseURL() string { return s.URL + "/v1" }

// Config is an enabled, fully configured llm.Config pointing at this server.
func (s *Server) Config() llm.Config {
	return llm.Config{Enabled: true, BaseURL: s.BaseURL(), APIKey: Key, ModelFast: "fake-fast", ModelBatch: "fake-batch"}
}

// Completion is the chat completion envelope with one choice.
func Completion(content, finishReason, refusal string, usage bool) map[string]any {
	msg := map[string]any{"role": "assistant", "content": content}
	if refusal != "" {
		msg["content"] = nil
		msg["refusal"] = refusal
	}
	out := map[string]any{
		"id": "chatcmpl-test", "object": "chat.completion", "created": 1, "model": "fake",
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finishReason}},
	}
	if usage {
		out["usage"] = map[string]any{"prompt_tokens": 11, "completion_tokens": 3, "total_tokens": 14}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// JSON replies with content as the assistant message (with usage).
func JSON(content string) Reply {
	return func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, Completion(content, "stop", "", true)) }
}

// NoUsage replies like JSON but without a usage block.
func NoUsage(content string) Reply {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, Completion(content, "stop", "", false))
	}
}

// Refusal replies with a model refusal.
func Refusal() Reply {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, Completion("", "stop", "I can't help with that.", true))
	}
}

// Finish replies with content and the given finish_reason (e.g. "length").
func Finish(content, reason string) Reply {
	return func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, Completion(content, reason, "", true)) }
}

// Status replies with an OpenAI-style error body. The body includes a marker
// string so tests can check it never leaks.
func Status(code int, errCode string) Reply {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, code, map[string]any{"error": map[string]any{
			"message": "provider-detail-should-not-leak", "type": "error", "code": errCode, "param": nil,
		}})
	}
}

// Slow waits d (or until the client gives up) before replying with content.
func Slow(d time.Duration, content string) Reply {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(d):
			JSON(content)(w, r)
		case <-r.Context().Done():
		}
	}
}
