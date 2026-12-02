package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

func (h *curateHarness) deleteMessage(path string, hdr map[string]string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, req)
	return resp
}

func (h *curateHarness) messagePrompts() []string {
	h.t.Helper()
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/ai/messages", nil))
	if resp.Code != http.StatusOK {
		h.t.Fatalf("list = %d %s", resp.Code, resp.Body)
	}
	var list aiMessageList
	if err := json.Unmarshal(resp.Body.Bytes(), &list); err != nil {
		h.t.Fatal(err)
	}
	out := make([]string, 0, len(list.Messages))
	for _, m := range list.Messages {
		out = append(out, m.Prompt)
	}
	return out
}

func TestDeleteAIMessage(t *testing.T) {
	h := newCurateHarness(t, nil, library.Providers{})
	q := db.New(h.conn)
	var ids []int64
	// Legacy rows and an answer with no pictures are deletable like any other.
	for _, row := range []struct{ mode, prompt, result string }{
		{"wishlist", "옛 찜 질문", `{"mode":"wishlist","state":"ok","picks":[{"work":{"id":"w1"},"reason":"one"}]}`},
		{"discover", "옛 새 작품 질문", `{"mode":"discover","state":"ok","finds":[{"item":{"sourceId":"d1"},"reason":"one"}]}`},
		{"discover", "실패한 질문", `{"mode":"auto","state":"failed","errorKind":"timeout"}`},
	} {
		id, err := q.InsertAIMessage(t.Context(), db.InsertAIMessageParams{
			CreatedAt: "2026-12-01T00:00:00.000Z", Mode: row.mode, Prompt: row.prompt, State: "ok", ResultJson: row.result,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	path := func(id int64) string { return "/api/ai/messages/" + itoa(id) }

	if r := h.deleteMessage(path(ids[1]), nil); r.Code != http.StatusNoContent || r.Body.Len() != 0 {
		t.Fatalf("delete = %d %q", r.Code, r.Body)
	}
	got := h.messagePrompts()
	if len(got) != 2 || got[0] != "실패한 질문" || got[1] != "옛 찜 질문" {
		t.Fatalf("after delete = %v", got)
	}
	// Pressing again, or deleting an id that never existed, ends the same way.
	for _, id := range []string{itoa(ids[1]), "999999", "0", "-3"} {
		if r := h.deleteMessage("/api/ai/messages/"+id, nil); r.Code != http.StatusNoContent {
			t.Fatalf("repeat %s = %d %s", id, r.Code, r.Body)
		}
	}
	if got := h.messagePrompts(); len(got) != 2 {
		t.Fatalf("other answers changed: %v", got)
	}
	for _, id := range []int64{ids[0], ids[2]} {
		if r := h.deleteMessage(path(id), nil); r.Code != http.StatusNoContent {
			t.Fatalf("delete %d = %d", id, r.Code)
		}
	}
	if got := h.messagePrompts(); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

func TestDeleteAIMessageRejectsBadID(t *testing.T) {
	h := newCurateHarness(t, nil, library.Providers{})
	for _, id := range []string{"abc", "1.5", "99999999999999999999"} {
		if r := h.deleteMessage("/api/ai/messages/"+id, nil); r.Code != http.StatusUnprocessableEntity {
			t.Fatalf("id %q = %d %s", id, r.Code, r.Body)
		}
	}
}

func TestDeleteAIMessageNeedsLoginAndSameSite(t *testing.T) {
	h := newCurateHarness(t, nil, library.Providers{})
	id, err := db.New(h.conn).InsertAIMessage(t.Context(), db.InsertAIMessageParams{
		CreatedAt: "2026-12-01T00:00:00.000Z", Mode: "discover", Prompt: "지키는 질문", State: "ok", ResultJson: `{"state":"ok"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	target := "/api/ai/messages/" + itoa(id)

	// No session: 401, and the row stays.
	bare := New(fstest.MapFS{}, h.conn, Options{Auth: testGuard(t)})
	resp := httptest.NewRecorder()
	bare.ServeHTTP(resp, httptest.NewRequest(http.MethodDelete, target, nil))
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", resp.Code)
	}
	// A cross-site page cannot delete with the session cookie.
	if r := h.deleteMessage(target, map[string]string{"Sec-Fetch-Site": "cross-site"}); r.Code != http.StatusForbidden {
		t.Fatalf("cross-site = %d %s", r.Code, r.Body)
	}
	if got := h.messagePrompts(); len(got) != 1 {
		t.Fatalf("rows after refused deletes = %v", got)
	}
	if r := h.deleteMessage(target, map[string]string{"Sec-Fetch-Site": "same-origin"}); r.Code != http.StatusNoContent {
		t.Fatalf("same-origin = %d", r.Code)
	}
}

func TestDeleteAIMessageContract(t *testing.T) {
	// The operation id is what the web client calls through the generated client.
	raw, err := json.Marshal(OpenAPI())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"operationId":"delete-ai-message"`) {
		t.Fatal("delete-ai-message missing from the contract")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
