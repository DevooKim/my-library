package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"my-library/server/internal/auth"
	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(r)
}

type mcpHarness struct {
	t       *testing.T
	url     string
	hub     *Hub
	session *mcp.ClientSession
}

func newMCPHarness(t *testing.T) *mcpHarness {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	guard, err := auth.New(auth.Config{Password: testPassword, Secret: testSecret, APIToken: shareToken})
	if err != nil {
		t.Fatal(err)
	}
	h := &mcpHarness{t: t, hub: NewHub()}
	srv := httptest.NewServer(New(fstest.MapFS{}, conn, Options{
		Auth: guard, Hub: h.hub, Providers: library.Providers{Screen: &fakeScreen{}, Video: fakeVideo{}},
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL + mcpPath
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	h.session, err = client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: h.url, HTTPClient: &http.Client{Transport: bearerTransport{shareToken}}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.session.Close() })
	return h
}

// call runs a tool and returns its text; wantErr expects a tool error instead.
func (h *mcpHarness) call(name string, args any, wantErr bool) string {
	h.t.Helper()
	res, err := h.session.CallTool(h.t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		h.t.Fatalf("%s: %v", name, err)
	}
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].(*mcp.TextContent).Text
	}
	if res.IsError != wantErr {
		h.t.Fatalf("%s %v: isError=%v: %s", name, args, res.IsError, text)
	}
	return text
}

func (h *mcpHarness) decode(name string, args, out any) {
	h.t.Helper()
	if err := json.Unmarshal([]byte(h.call(name, args, false)), out); err != nil {
		h.t.Fatal(err)
	}
}

type mcpWork struct {
	Work struct {
		ID         string  `json:"id"`
		Status     string  `json:"status"`
		Rating     *int64  `json:"rating"`
		Review     *string `json:"review"`
		FinishedAt *string `json:"finishedAt"`
		Color      string  `json:"color"`
	} `json:"work"`
	Created   bool            `json:"created"`
	UndoToken string          `json:"undoToken"`
	Rounds    []library.Round `json:"rounds"`
}

func TestMCPNeedsToken(t *testing.T) {
	h := newMCPHarness(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, token := range []string{"", "wrong-token-0123456789abcdef-0123456789"} {
		req, _ := http.NewRequest("POST", h.url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := (&http.Client{Transport: bearerTransport{token}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("token %q: %d", token, resp.StatusCode)
		}
	}
}

func TestMCPToolList(t *testing.T) {
	h := newMCPHarness(t)
	res, err := h.session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		if tool.Name == "add_work" {
			schema, _ := json.Marshal(tool.InputSchema)
			for _, field := range []string{`"rating"`, `"platform"`, `"sourceId"`, `"manual"`} {
				if !strings.Contains(string(schema), field) {
					t.Fatalf("add_work schema lacks %s: %s", field, schema)
				}
			}
		}
		if strings.Contains(tool.Name, "delete") || strings.Contains(tool.Name, "generate") {
			t.Fatalf("unexpected tool %s", tool.Name)
		}
		if ro := strings.HasPrefix(tool.Name, "list_") || strings.HasPrefix(tool.Name, "get_") || tool.Name == "search_catalog"; tool.Annotations.ReadOnlyHint != ro {
			t.Fatalf("%s readOnly = %v", tool.Name, tool.Annotations.ReadOnlyHint)
		}
	}
	slices.Sort(names)
	want := "add_round add_work add_work_from_link get_report get_stats get_work list_platforms list_reports list_works search_catalog update_record update_round"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("tools = %s", got)
	}
}

func TestMCPRecordFlow(t *testing.T) {
	old := library.ProviderTimeout
	library.ProviderTimeout = 50 * 1e6 // the fake TV search hangs until its deadline
	t.Cleanup(func() { library.ProviderTimeout = old })
	h := newMCPHarness(t)
	events, stop := h.hub.subscribe()
	defer stop()

	var found library.SearchResult
	h.decode("search_catalog", map[string]any{"query": "듄", "types": []string{"movie"}}, &found)
	if len(found.Items) != 1 || found.Items[0].SourceID != "1" || found.Items[0].PreviewURL != nil {
		t.Fatalf("search = %+v", found)
	}

	var added mcpWork
	item := found.Items[0]
	h.decode("add_work", map[string]any{"type": item.Type, "source": item.Source, "sourceId": item.SourceID, "rating": 9, "review": "모래"}, &added)
	if !added.Created || added.Work.Status != "done" || *added.Work.Rating != 9 || added.UndoToken != "" || added.Work.Color != "" {
		t.Fatalf("added = %+v", added)
	}
	if ev := <-events; ev.Change != "created" || ev.WorkID != added.Work.ID {
		t.Fatalf("event = %+v", ev)
	}
	id := added.Work.ID

	var again mcpWork
	h.decode("add_work", map[string]any{"type": "movie", "source": "tmdb", "sourceId": "1", "rating": 2}, &again)
	if again.Created || *again.Work.Rating != 9 {
		t.Fatalf("duplicate = %+v", again)
	}
	var wish mcpWork
	h.decode("add_work", map[string]any{"type": "movie", "source": "manual", "manual": map[string]any{"title": "나중에 볼 영화"}}, &wish)
	if !wish.Created || wish.Work.Status != "wishlist" {
		t.Fatalf("manual = %+v", wish)
	}

	var list struct {
		Total int        `json:"total"`
		Works []workLine `json:"works"`
	}
	h.decode("list_works", map[string]any{}, &list)
	if list.Total != 2 {
		t.Fatalf("all = %+v", list)
	}
	h.decode("list_works", map[string]any{"status": "done", "query": "빌뇌브", "minRating": 9}, &list)
	if list.Total != 1 || list.Works[0].ID != id || *list.Works[0].Review != "모래" {
		t.Fatalf("filtered = %+v", list)
	}
	h.decode("list_works", map[string]any{"limit": 1, "offset": 1, "sort": "title"}, &list)
	if list.Total != 2 || len(list.Works) != 1 || list.Works[0].ID != id {
		t.Fatalf("paged = %+v", list)
	}
	if msg := h.call("list_works", map[string]any{"status": "seen"}, true); !strings.Contains(msg, "status must be one of") {
		t.Fatalf("bad status = %s", msg)
	}

	var updated mcpWork
	h.decode("update_record", map[string]any{"id": id, "rating": 10, "finishedAt": "2025-03-01", "clear": []string{"review"}}, &updated)
	if *updated.Work.Rating != 10 || updated.Work.Review != nil || *updated.Work.FinishedAt != "2025-03-01" {
		t.Fatalf("updated = %+v", updated)
	}
	for args, want := range map[string]string{
		`{"id":"` + id + `"}`:                               "nothing to change",
		`{"id":"` + id + `","clear":["status"]}`:            "clear accepts only",
		`{"id":"` + id + `","rating":3,"clear":["rating"]}`: "both set and cleared",
		`{"id":"` + id + `","rating":11}`:                   "HTTP 422",
		`{"id":"missing","rating":3}`:                       "작품을 찾을 수 없어요",
	} {
		if msg := h.call("update_record", json.RawMessage(args), true); !strings.Contains(msg, want) {
			t.Fatalf("%s = %s, want %s", args, msg, want)
		}
	}

	var rounds mcpWork
	h.decode("add_round", map[string]any{"id": id, "noDate": true, "rating": 8, "platform": "극장"}, &rounds)
	if got := roundsText(rounds.Rounds); len(got) != 2 || got[1] != "2 - 8 극장" {
		t.Fatalf("rounds = %v", got)
	}
	h.decode("update_round", map[string]any{"id": id, "number": 2, "finishedAt": "2025-04-05", "clear": []string{"platform"}}, &rounds)
	if got := roundsText(rounds.Rounds); got[1] != "2 2025-04-05 8 -" {
		t.Fatalf("edited rounds = %v", got)
	}
	if msg := h.call("update_round", map[string]any{"id": id, "number": 1, "rating": 4}, true); !strings.Contains(msg, "HTTP 422") {
		t.Fatalf("round 1 = %s", msg)
	}
	if msg := h.call("add_round", map[string]any{"id": wish.Work.ID}, true); !strings.Contains(msg, "HTTP 409") {
		t.Fatalf("round without first = %s", msg)
	}

	var detail mcpWork
	h.decode("get_work", map[string]any{"id": id}, &detail)
	if detail.Work.ID != id || len(detail.Rounds) != 2 || detail.Work.Color != "" {
		t.Fatalf("detail = %+v", detail)
	}

	var stats library.Stats
	h.decode("get_stats", map[string]any{"period": "2025"}, &stats)
	if stats.Rounds != 2 || stats.Works != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if msg := h.call("get_report", map[string]any{"period": "2025-03"}, true); !strings.Contains(msg, "HTTP 404") {
		t.Fatalf("report = %s", msg)
	}
	var reports struct {
		Reports []library.ReportSummary `json:"reports"`
	}
	h.decode("list_reports", map[string]any{}, &reports)
	var platforms struct {
		Platforms []string `json:"platforms"`
	}
	h.decode("list_platforms", map[string]any{}, &platforms)
	if len(reports.Reports) != 0 || !slices.Contains(platforms.Platforms, "극장") {
		t.Fatalf("reports = %+v, platforms = %v", reports, platforms)
	}
}

func TestMCPAddFromLink(t *testing.T) {
	h := newMCPHarness(t)
	var out struct {
		mcpWork
		MatchedBy string `json:"matchedBy"`
	}
	h.decode("add_work_from_link", map[string]any{"url": "https://www.themoviedb.org/movie/438631", "rating": 8}, &out)
	if !out.Created || out.MatchedBy != "tmdb_url" || *out.Work.Rating != 8 || out.UndoToken != "" {
		t.Fatalf("from link = %+v", out)
	}
}
