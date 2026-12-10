package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"my-library/server/internal/llm"
	"my-library/server/internal/llm/llmtest"
)

func TestHomeBannersAuthAndOpenAPI(t *testing.T) {
	resp := httptest.NewRecorder()
	New(fstest.MapFS{}, nil, Options{Auth: testGuard(t)}).ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/home/banners", nil))
	if resp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", resp.Code)
	}
	spec := OpenAPI()
	path := spec.Paths["/api/home/banners"]
	if path == nil || path.Get == nil || path.Get.OperationID != "list-home-banners" || path.Get.Responses["401"] == nil {
		t.Fatalf("unexpected banners operation: %+v", path)
	}
	if spec.Components.Schemas.Map()["HomeBannerSet"] == nil {
		t.Fatal("HomeBannerSet schema missing")
	}
}

func TestHomeBannersAIOffIgnoresStoredSet(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := llm.Config{Enabled: enabled}
		h := newCurateHarness(t, &cfg, Options{}.Providers)
		h.exec(`INSERT INTO works (id, type, source, source_id, title) VALUES ('w1', 'movie', 'manual', 'w1', '영화')`)
		h.exec(`INSERT INTO entries (id, work_id, status) VALUES ('w1', 'w1', 'wishlist')`)
		h.exec(`INSERT INTO home_banners (id, local_date, created_at, items_json)
			VALUES (1, '2026-12-01', '2026-12-01', '[{"kind":"ai_note","workId":"w1","eyebrow":"저장된 한 줄","note":"저장해 둔 설명 문장이에요"}]')`)
		resp := httptest.NewRecorder()
		h.handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/home/banners", nil))
		var out struct {
			Items []struct{ Source string } `json:"items"`
			AI    bool                      `json:"aiSourced"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if resp.Code != http.StatusOK || resp.Header().Get("Cache-Control") != "no-store" || out.AI || len(out.Items) == 0 || h.srv.Count() != 0 {
			t.Fatalf("enabled=%t, response=%s, calls=%d", enabled, resp.Body, h.srv.Count())
		}
		for _, item := range out.Items {
			if item.Source != "rule" {
				t.Fatalf("enabled=%t: non-rule item %+v", enabled, item)
			}
		}
	}
}

func TestHomeBannersHTTPShutdownCancelsBackgroundCall(t *testing.T) {
	h := newCurateHarness(t, nil, Options{}.Providers)
	h.exec(`INSERT INTO works (id, type, source, source_id, title) VALUES ('w1', 'movie', 'manual', 'w1', '영화')`)
	h.exec(`INSERT INTO entries (id, work_id, status) VALUES ('w1', 'w1', 'wishlist')`)
	h.exec(`INSERT INTO works (id, type, source, source_id, title) VALUES ('w2', 'movie', 'manual', 'w2', '영화 둘')`)
	h.exec(`INSERT INTO entries (id, work_id, status) VALUES ('w2', 'w2', 'wishlist')`)
	entered, canceled := make(chan struct{}), make(chan struct{})
	fake := llmtest.New(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-r.Context().Done()
		select {
		case <-canceled:
		default:
			close(canceled)
		}
	})
	hub := NewHub()
	defer hub.Close()
	handler := authed(t, fstest.MapFS{}, h.conn, Options{Hub: hub, LLM: llm.New(fake.Config(), nil)})
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/home/banners", nil))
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
	if h.count("SELECT COUNT(*) FROM home_banners") != 0 {
		t.Fatal("a canceled refresh was saved")
	}
}
