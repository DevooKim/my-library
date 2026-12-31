package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"my-library/server/internal/llm/llmtest"
)

func autoReply(items ...map[string]any) llmtest.Reply {
	if items == nil {
		items = []map[string]any{}
	}
	raw, _ := json.Marshal(map[string]any{"message": "이렇게 골랐어요.", "items": items})
	return llmtest.JSON(string(raw))
}

func autoPick(id string) map[string]any {
	return map[string]any{"workId": id, "title": nil, "originalTitle": nil, "type": nil, "year": nil, "reason": "찜에서 골랐어요."}
}

func autoFind(title string) map[string]any {
	return map[string]any{"workId": nil, "title": title, "originalTitle": nil, "type": "movie", "year": nil, "reason": "질문에 맞는 영화예요."}
}

func TestCurateAutoMixedOrderAndHistory(t *testing.T) {
	h := newCurateHarness(t, nil, discoverProviders())
	h.seed(highRated()...)
	h.seed(lightWishlist()...)
	h.on("curate_taste", tasteReply())
	h.on("curate_filter", filterReply(nil, nil, false))
	// Five works at most, two of them new: the third new one and the sixth work stay out,
	// and the works after a skipped one move up.
	h.on("curate_auto", autoReply(autoFind("인터스텔라"), autoPick("w-movie85"), autoFind("헤어질 결심"), autoFind("듄"),
		autoPick("w-tv45"), autoPick("w-yt20"), autoPick("w-yt30")))

	out := h.curate("오늘 볼 작품을 골라줘 "+curateQuestionMarker, "", 200)
	if out.Mode != "auto" || out.State != "ok" || out.Filter == nil || out.Candidates != 6 || !out.TasteUsed || out.CatalogFailed || out.Dropped != 1 {
		t.Fatalf("auto result = %+v", out)
	}
	if len(out.Picks) != 3 || out.Picks[0].Rank != 2 || out.Picks[0].Work.ID != "w-movie85" ||
		out.Picks[1].Rank != 4 || out.Picks[1].Work.ID != "w-tv45" || out.Picks[2].Rank != 5 || out.Picks[2].Work.ID != "w-yt20" {
		t.Fatalf("wishlist = %+v", out.Picks)
	}
	if len(out.Finds) != 2 || out.Finds[0].Rank != 1 || out.Finds[0].Item.SourceID != "157336" || out.Finds[1].Rank != 3 || out.Finds[1].Item.SourceID != "705996" {
		t.Fatalf("new works = %+v", out.Finds)
	}
	var stages []string
	for _, r := range h.srv.Requests() {
		stages = append(stages, schemaName(r))
	}
	if !slices.Equal(stages, []string{"curate_taste", "curate_filter", "curate_auto"}) {
		t.Fatalf("Model calls = %v", stages)
	}
	msg := userMessage(t, h.sent("curate_auto")[0])
	raw, _ := json.Marshal(msg)
	for _, leak := range []string{lowReviewMarker, unratedReviewMarker, "HIGH-REVIEW", `"rating"`, `"review"`} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("auto input includes %s", leak)
		}
	}
	if !strings.Contains(dumpLLMCalls(t, h.conn), "curate_auto") || strings.Contains(dumpLLMCalls(t, h.conn), curateQuestionMarker) {
		t.Fatal("auto call metadata missing or contains question")
	}

	for _, sql := range []string{
		`INSERT INTO ai_messages (created_at, mode, prompt, state, result_json)
		VALUES ('2026-12-01', 'wishlist', 'old wishlist', 'ok', '{"mode":"wishlist","state":"ok","picks":[{"work":{"id":"w1"},"reason":"one"},{"work":{"id":"w2"},"reason":"two"}]}')`,
		`INSERT INTO ai_messages (created_at, mode, prompt, state, result_json)
		VALUES ('2026-12-01', 'discover', 'old discover', 'ok', '{"mode":"discover","state":"ok","finds":[{"item":{"sourceId":"d1"},"reason":"one"}]}')`,
	} {
		h.exec(sql)
	}
	resp := httptest.NewRecorder()
	h.handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/api/ai/messages", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("list = %d %s", resp.Code, resp.Body)
	}
	var list aiMessageList
	if err := json.Unmarshal(resp.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Messages) != 3 {
		t.Fatalf("history count = %d", len(list.Messages))
	}
	d, w, a := list.Messages[0].Result, list.Messages[1].Result, list.Messages[2].Result
	if d.Mode != "discover" || d.Picks == nil || len(d.Finds) != 1 || d.Finds[0].Rank != 1 || d.Finds[0].Item.SourceID != "d1" {
		t.Fatalf("legacy discover = %+v", d)
	}
	if w.Mode != "wishlist" || w.Finds == nil || len(w.Picks) != 2 || w.Picks[0].Rank != 1 || w.Picks[1].Rank != 2 || w.Picks[1].Work.ID != "w2" {
		t.Fatalf("legacy wishlist = %+v", w)
	}
	if a.Mode != "auto" || len(a.Picks) != 3 || len(a.Finds) != 2 || a.Picks[0].Rank != 2 || a.Finds[0].Rank != 1 || a.Finds[1].Rank != 3 || a.Picks[0].Work.Description != nil {
		t.Fatalf("stored auto = %+v", a)
	}
}

func TestCurateAutoAvoidExcludesOnlyCandidates(t *testing.T) {
	h := newCurateHarness(t, nil, discoverProviders())
	h.seed(lightWishlist()...)
	h.on("curate_filter", filterReply([]string{"movie", "youtube"}, ptr(90), false))
	h.on("curate_auto", autoReply())
	out := h.curate("90분 안쪽 영화나 유튜브", "auto", 200)
	if out.State != "ok" || out.Candidates != 3 {
		t.Fatalf("filtered auto result = %+v", out)
	}

	msg := userMessage(t, h.sent("curate_auto")[0])
	candidates := msg["candidates"].([]any)
	avoid := msg["avoid"].([]any)
	for _, c := range candidates {
		if title := c.(map[string]any)["title"]; slices.Contains(avoid, title) {
			t.Errorf("candidate title %q in avoid list: %v", title, avoid)
		}
	}
	for _, title := range []string{"긴 서사 영화", "45분 드라마", "찜한 책", "이미 본 짧은 영화"} {
		if !slices.Contains(avoid, any(title)) {
			t.Errorf("missing non-candidate title %q in avoid list: %v", title, avoid)
		}
	}
}

func TestCurateAutoNewOnly(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wishlist   []seedWork
		candidates int
	}{
		{"explicit new works", lightWishlist(), 6},
		{"empty wishlist", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCurateHarness(t, nil, discoverProviders())
			h.seed(tc.wishlist...)
			h.on("curate_filter", filterReply(nil, nil, false))
			h.on("curate_auto", autoReply(autoFind("인터스텔라")), autoReply())
			out := h.curate("처음 보는 SF 영화 찾아줘", "auto", 200)
			if out.Mode != "auto" || out.State != "ok" || out.Candidates != tc.candidates || len(out.Picks) != 0 || len(out.Finds) != 1 || out.Finds[0].Rank != 1 || h.srv.Count() != 2 {
				t.Fatalf("new only = %+v, calls = %d", out, h.srv.Count())
			}
			out = h.curate("조건에 맞는 작품 찾기", "auto", 200)
			if out.State != "ok" || out.Picks == nil || out.Finds == nil || len(out.Picks)+len(out.Finds) != 0 || out.CatalogFailed {
				t.Fatalf("no matches = %+v", out)
			}
		})
	}
}

func TestCurateAutoRejectsAndFills(t *testing.T) {
	providers := discoverProviders()
	// A merely partial TMDB title match is not proof of the suggested work.
	p := providers.Screen.(*catalogScreen)
	p.results["movie:인터스"] = p.results["movie:인터스텔라"]
	h := newCurateHarness(t, nil, providers)
	h.seed(lightWishlist()...)
	h.seed(seedWork{id: "manual-dupe", typ: "movie", title: "헤어질 결심", status: "done"})
	h.exec(`INSERT INTO works (id, type, source, source_id, title, creators) VALUES ('owned', 'movie', 'tmdb', 'movie:438631', '듄', '[]')`)
	h.exec(`INSERT INTO entries (id, work_id, status) VALUES ('e-owned', 'owned', 'done')`)
	h.on("curate_filter", filterReply(nil, nil, false))
	dune := autoFind("듄")
	dune["year"] = 2021
	h.on("curate_auto", autoReply(autoPick("invented-id")), autoReply(
		autoFind("인터스"), dune, autoFind("인터스텔라"), autoFind("인터스텔라"), autoFind("헤어질 결심"), autoPick("w-movie85"),
	), autoReply(autoPick("w-movie85"), autoPick("w-movie85")))
	out := h.curate("추천해 줘", "auto", 200)
	if out.State != "ok" || len(out.Picks) != 1 || out.Picks[0].Rank != 2 || len(out.Finds) != 1 || out.Finds[0].Rank != 1 || out.Finds[0].Item.SourceID != "157336" || out.Dropped != 4 || len(h.sent("curate_auto")) != 2 {
		t.Fatalf("retry and fill = %+v; calls = %d", out, len(h.sent("curate_auto")))
	}
	out = h.curate("추천해 줘", "auto", 200)
	if out.State != "failed" || out.ErrorKind != "invalid_output" || len(h.sent("curate_auto")) != 4 || len(out.Picks)+len(out.Finds) != 0 {
		t.Fatalf("repeated id = %+v; calls = %d", out, len(h.sent("curate_auto")))
	}
}

func TestCurateAutoCatalogFailureKeepsOnlyWishlist(t *testing.T) {
	p := discoverProviders()
	p.Screen = &flakyScreen{catalogScreen: p.Screen.(*catalogScreen), fail: "movie:듄"}
	h := newCurateHarness(t, nil, p)
	h.seed(lightWishlist()...)
	h.on("curate_filter", filterReply(nil, nil, false))
	h.on("curate_auto", autoReply(autoFind("듄"), autoFind("인터스텔라"), autoPick("w-movie85")))
	out := h.curate("SF 추천", "auto", 200)
	if out.State != "ok" || !out.CatalogFailed || len(out.Finds) != 0 || out.Dropped != 2 || len(out.Picks) != 1 || out.Picks[0].Rank != 1 {
		t.Fatalf("catalog fallback = %+v", out)
	}
}

func TestCurateAutoCatalogFailureWithEmptyWishlist(t *testing.T) {
	p := discoverProviders()
	p.Screen = &flakyScreen{catalogScreen: p.Screen.(*catalogScreen), fail: "movie:듄"}
	h := newCurateHarness(t, nil, p)
	h.on("curate_filter", filterReply(nil, nil, false))
	h.on("curate_auto", autoReply(autoFind("듄")))
	out := h.curate("SF 추천", "auto", 200)
	if out.State != "ok" || out.Candidates != 0 || !out.CatalogFailed || out.Message != "" ||
		out.Picks == nil || out.Finds == nil || len(out.Picks) != 0 || len(out.Finds) != 0 {
		t.Fatalf("empty wishlist catalog fallback = %+v", out)
	}
}

func TestCurateAutoRejectsMixedItemFields(t *testing.T) {
	h := newCurateHarness(t, nil, discoverProviders())
	h.seed(lightWishlist()...)
	h.on("curate_filter", filterReply(nil, nil, false))
	mixed := autoPick("w-movie85")
	mixed["title"], mixed["type"] = "인터스텔라", "movie"
	h.on("curate_auto", autoReply(mixed))
	out := h.curate("SF 추천", "auto", 200)
	if out.State != "failed" || out.ErrorKind != "invalid_output" || len(out.Picks)+len(out.Finds) != 0 || len(h.sent("curate_auto")) != 2 {
		t.Fatalf("mixed fields = %+v; calls = %d", out, len(h.sent("curate_auto")))
	}
}

func TestCurateAutoKeepsRemakeWithYearOnlyReleaseDate(t *testing.T) {
	p := discoverProviders()
	p.Screen.(*catalogScreen).results["movie:듄"][1].ReleaseDate = "2021"
	h := newCurateHarness(t, nil, p)
	h.seed(seedWork{id: "old-dune", typ: "movie", title: "듄", status: "done"})
	h.exec(`UPDATE works SET release_date = '1984-12-14' WHERE id = 'old-dune'`)
	h.on("curate_filter", filterReply(nil, nil, false))
	dune := autoFind("듄")
	dune["year"] = 2021
	h.on("curate_auto", autoReply(dune))
	out := h.curate("SF 추천", "auto", 200)
	if out.State != "ok" || len(out.Finds) != 1 || out.Finds[0].Item.SourceID != "438631" {
		t.Fatalf("remake = %+v", out)
	}
}
