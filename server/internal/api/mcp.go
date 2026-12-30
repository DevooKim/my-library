package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"my-library/server/internal/library"
)

// mcpPath is the MCP endpoint (Streamable HTTP). It is not public: the guard
// asks for the session cookie or the API_TOKEN Bearer header like /api.
const mcpPath = "/mcp"

const mcpInstructions = `my-library is the user's personal record of movies, TV seasons, YouTube videos and books.

- status: wishlist (찜), in_progress (보는 중/읽는 중), done (완료), dropped (중단).
- rating: integer 1-10 where 2 points are one star, so ★4.5 is 9 and ★3 is 6. Say stars to the user.
- review is a one-line note (no line breaks, up to 1000 characters).
- Dates are YYYY-MM-DD. platform is where it was watched; take values from list_platforms and join several with commas.
- To record something new: search_catalog, then add_work with the item's type, source and sourceId. A workId on a search item means it is already in the library: use update_record instead.
- A rewatch or reread is a round: add_round. Round 1 is the record itself (update_record).
- Nothing can be deleted through these tools.`

// trustedKey marks a request a tool made in-process on behalf of an MCP call
// that already passed the guard. Only this package can set it.
type trustedKey struct{}

func trusted(r *http.Request) bool { return r.Context().Value(trustedKey{}) != nil }

// mcpTools turns tool calls into requests to the REST handlers, so a tool
// applies the same validation, defaults and change events as the web app.
type mcpTools struct{ api http.Handler }

// newMCP serves the tools over stateless Streamable HTTP. api is the guarded router.
func newMCP(api http.Handler) http.Handler {
	t := &mcpTools{api: api}
	server := mcp.NewServer(&mcp.Implementation{Name: "my-library", Title: "my-library", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: mcpInstructions})
	t.register(server)
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		// No session state: a redeploy or restart never breaks a connected client.
		Stateless:    true,
		JSONResponse: true,
		// The app sits behind a reverse proxy (e.g. Tailscale Serve), so requests
		// come from localhost with the public Host. Every request must carry the
		// API token or a session cookie, which a rebound page cannot send.
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        64 << 10,
	})
}

type memResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (m *memResponse) Header() http.Header    { return m.header }
func (m *memResponse) WriteHeader(status int) { m.status = cmp.Or(m.status, status) }
func (m *memResponse) Write(b []byte) (int, error) {
	m.WriteHeader(http.StatusOK)
	return m.body.Write(b)
}

// call runs one REST request in-process and returns its JSON body. A 4xx or
// 5xx answer becomes an error carrying the API's own message.
func (t *mcpTools) call(ctx context.Context, method, path string, query url.Values, body any) ([]byte, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("encode request: %w", err)
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	// The tool's context descends from the /mcp request; hide that request's
	// route state so the router matches this path from the start.
	ctx = context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
	req, err := http.NewRequestWithContext(context.WithValue(ctx, trustedKey{}, true), method, path, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "mcp"
	resp := &memResponse{header: http.Header{}}
	t.api.ServeHTTP(resp, req)
	if resp.status >= 400 {
		return nil, problemError(resp.status, resp.body.Bytes())
	}
	return resp.body.Bytes(), nil
}

func problemError(status int, body []byte) error {
	var p struct {
		Detail string `json:"detail"`
		Errors []struct {
			Message  string `json:"message"`
			Location string `json:"location"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(body, &p)
	msg := cmp.Or(p.Detail, http.StatusText(status))
	for _, e := range p.Errors {
		msg += fmt.Sprintf("; %s: %s", strings.TrimPrefix(e.Location, "body."), e.Message)
	}
	return fmt.Errorf("%s (HTTP %d)", msg, status)
}

// object decodes a JSON object, keeping numbers exact.
func object(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return out, nil
}

// trimWork drops what only the web app draws with.
func trimWork(work any) {
	if m, ok := work.(map[string]any); ok {
		for _, k := range []string{"color", "thumbhash", "posterUrl", "backdropUrl"} {
			delete(m, k)
		}
	}
}

type toolSpec struct {
	name, title, description string
	readOnly                 bool // does not change the library
	additive                 bool // only adds; never overwrites a value
	openWorld                bool // asks an external metadata provider
}

func addTool[In any](s *mcp.Server, spec toolSpec, run func(context.Context, In) (any, error)) {
	destructive := !spec.readOnly && !spec.additive
	mcp.AddTool(s, &mcp.Tool{
		Name: spec.name, Title: spec.title, Description: spec.description,
		Annotations: &mcp.ToolAnnotations{Title: spec.title, ReadOnlyHint: spec.readOnly, DestructiveHint: &destructive, OpenWorldHint: &spec.openWorld},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		out, err := run(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		text, err := json.Marshal(out)
		if err != nil {
			return nil, nil, fmt.Errorf("encode result: %w", err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(text)}}}, nil, nil
	})
}

type listWorksInput struct {
	Type         string `json:"type,omitempty" jsonschema:"movie, tv, youtube or book. Omit for every type."`
	Status       string `json:"status,omitempty" jsonschema:"wishlist, in_progress, done or dropped. Omit for every status."`
	Query        string `json:"query,omitempty" jsonschema:"Text to find in the title, original title, creators, cast or genres (case-insensitive)."`
	MinRating    int64  `json:"minRating,omitempty" jsonschema:"Only works rated at least this (1-10; 2 points per star)."`
	FinishedFrom string `json:"finishedFrom,omitempty" jsonschema:"Only works finished on or after this date (YYYY-MM-DD)."`
	FinishedTo   string `json:"finishedTo,omitempty" jsonschema:"Only works finished on or before this date (YYYY-MM-DD)."`
	Sort         string `json:"sort,omitempty" jsonschema:"updated (default; last changed first), finished (latest finish date first), rating (highest first) or title."`
	Limit        int    `json:"limit,omitempty" jsonschema:"How many to return. Default 50, at most 200."`
	Offset       int    `json:"offset,omitempty" jsonschema:"How many to skip, for the next page."`
}

// workLine is one row of list_works: enough to answer most questions without get_work.
type workLine struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	Creators    []string `json:"creators,omitempty"`
	ReleaseDate *string  `json:"releaseDate,omitempty"`
	Genres      []string `json:"genres,omitempty"`
	Status      string   `json:"status"`
	Rating      *int64   `json:"rating,omitempty"`
	Review      *string  `json:"review,omitempty"`
	Platform    *string  `json:"platform,omitempty"`
	StartedAt   *string  `json:"startedAt,omitempty"`
	FinishedAt  *string  `json:"finishedAt,omitempty"`
	UpdatedAt   string   `json:"updatedAt"`
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func oneOf(field, value string, allowed ...string) error {
	if value == "" || slices.Contains(allowed, value) {
		return nil
	}
	return fmt.Errorf("%s must be one of %s", field, strings.Join(allowed, ", "))
}

func matchesQuery(w library.Work, q string) bool {
	hay := append([]string{w.Title, deref(w.OriginalTitle)}, w.Creators...)
	hay = append(append(hay, w.Cast...), w.Genres...)
	return slices.ContainsFunc(hay, func(s string) bool { return strings.Contains(strings.ToLower(s), q) })
}

func (t *mcpTools) listWorks(ctx context.Context, in listWorksInput) (any, error) {
	if err := errors.Join(
		oneOf("type", in.Type, "movie", "tv", "youtube", "book"),
		oneOf("status", in.Status, "wishlist", "in_progress", "done", "dropped"),
		oneOf("sort", in.Sort, "updated", "finished", "rating", "title"),
	); err != nil {
		return nil, err
	}
	if in.Limit < 0 || in.Offset < 0 {
		return nil, errors.New("limit and offset must not be negative")
	}
	data, err := t.call(ctx, http.MethodGet, "/api/works", nil, nil)
	if err != nil {
		return nil, err
	}
	var works []library.Work
	if err := json.Unmarshal(data, &works); err != nil {
		return nil, fmt.Errorf("decode works: %w", err)
	}
	q := strings.ToLower(strings.TrimSpace(in.Query))
	works = slices.DeleteFunc(works, func(w library.Work) bool {
		finished := deref(w.FinishedAt)
		return in.Type != "" && w.Type != in.Type ||
			in.Status != "" && w.Status != in.Status ||
			in.MinRating > 0 && deref(w.Rating) < in.MinRating ||
			in.FinishedFrom != "" && (finished == "" || finished < in.FinishedFrom) ||
			in.FinishedTo != "" && (finished == "" || finished > in.FinishedTo) ||
			q != "" && !matchesQuery(w, q)
	})
	// The API order is last changed first; the other sorts keep it for ties.
	switch in.Sort {
	case "finished":
		slices.SortStableFunc(works, func(a, b library.Work) int { return cmp.Compare(deref(b.FinishedAt), deref(a.FinishedAt)) })
	case "rating":
		slices.SortStableFunc(works, func(a, b library.Work) int { return cmp.Compare(deref(b.Rating), deref(a.Rating)) })
	case "title":
		slices.SortStableFunc(works, func(a, b library.Work) int { return cmp.Compare(a.Title, b.Title) })
	}
	total := len(works)
	limit := min(cmp.Or(in.Limit, 50), 200)
	works = works[min(in.Offset, total):]
	works = works[:min(limit, len(works))]
	lines := make([]workLine, len(works))
	for i, w := range works {
		lines[i] = workLine{
			ID: w.ID, Type: w.Type, Title: w.Title, Creators: w.Creators, ReleaseDate: w.ReleaseDate, Genres: w.Genres,
			Status: w.Status, Rating: w.Rating, Review: w.Review, Platform: w.Platform,
			StartedAt: w.StartedAt, FinishedAt: w.FinishedAt, UpdatedAt: w.UpdatedAt,
		}
	}
	return map[string]any{"total": total, "offset": in.Offset, "works": lines}, nil
}

type workIDInput struct {
	ID string `json:"id" jsonschema:"Work id from list_works, search_catalog (workId) or add_work."`
}

func workURL(id string, rest ...string) string {
	return "/api/works/" + url.PathEscape(id) + strings.Join(rest, "")
}

func (t *mcpTools) getWork(ctx context.Context, in workIDInput) (any, error) {
	data, err := t.call(ctx, http.MethodGet, workURL(in.ID), nil, nil)
	if err != nil {
		return nil, err
	}
	work, err := object(data)
	if err != nil {
		return nil, err
	}
	trimWork(work)
	out := map[string]any{"work": work}
	if data, err = t.call(ctx, http.MethodGet, workURL(in.ID, "/rounds"), nil, nil); err != nil {
		return nil, err
	}
	rounds, err := object(data)
	if err != nil {
		return nil, err
	}
	out["rounds"] = rounds["rounds"]
	if work["type"] == "youtube" {
		// Only a finished summary is worth reading; its absence is not an error.
		if data, err = t.call(ctx, http.MethodGet, workURL(in.ID, "/ai/summary"), nil, nil); err == nil {
			var s library.AISummaryState
			if json.Unmarshal(data, &s) == nil && (len(s.Summary) > 0 || len(s.AITags)+len(s.UserTags) > 0) {
				out["aiSummary"] = map[string]any{"summary": s.Summary, "aiTags": s.AITags, "userTags": s.UserTags, "generatedAt": s.GeneratedAt}
			}
		}
	}
	return out, nil
}

type searchCatalogInput struct {
	Query string   `json:"query" jsonschema:"Title or author to search for, or a YouTube video URL (resolves that one video)."`
	Types []string `json:"types,omitempty" jsonschema:"Limit a text search to some of movie, tv, book. Default all three."`
}

func (t *mcpTools) searchCatalog(ctx context.Context, in searchCatalogInput) (any, error) {
	types := in.Types
	if len(types) == 0 {
		types = library.SearchTypes // works only: no tool lists what a person made
	}
	data, err := t.call(ctx, http.MethodGet, "/api/search", url.Values{"q": {in.Query}, "types": {strings.Join(types, ",")}}, nil)
	if err != nil {
		return nil, err
	}
	out, err := object(data)
	if err != nil {
		return nil, err
	}
	delete(out, "people")
	delete(out, "peopleFirst")
	items, _ := out["items"].([]any)
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			delete(m, "previewUrl")
		}
	}
	return out, nil
}

// recordFields are the personal record values shared by the two add tools.
type recordFields struct {
	Status   *string `json:"status,omitempty" jsonschema:"wishlist, in_progress, done or dropped. Default: done with a rating, wishlist without."`
	Rating   *int64  `json:"rating,omitempty" jsonschema:"1-10; 2 points per star (★4.5 is 9)."`
	Review   *string `json:"review,omitempty" jsonschema:"One-line note, no line breaks."`
	Platform *string `json:"platform,omitempty" jsonschema:"Where it was watched, from list_platforms. Join several with commas."`
}

type addWorkInput struct {
	Type     string              `json:"type" jsonschema:"movie, tv, youtube or book."`
	Source   string              `json:"source" jsonschema:"The search item's source (tmdb, youtube, kakao, naver), or manual for a work no provider has."`
	SourceID string              `json:"sourceId,omitempty" jsonschema:"The search item's sourceId. Omit for manual."`
	Manual   *library.ManualWork `json:"manual,omitempty" jsonschema:"Details of a manual work (title is required). Only with source manual."`
	recordFields
	Date *string `json:"date,omitempty" jsonschema:"Finish date (done) or start date (in_progress) as YYYY-MM-DD. Default today; not in the future."`
}

// registered trims a registration answer. The undo token is left out: these
// tools cannot delete.
func registered(data []byte) (any, error) {
	out, err := object(data)
	if err != nil {
		return nil, err
	}
	delete(out, "undoToken")
	trimWork(out["work"])
	return out, nil
}

func (t *mcpTools) addWork(ctx context.Context, in addWorkInput) (any, error) {
	data, err := t.call(ctx, http.MethodPost, "/api/works", nil, in)
	if err != nil {
		return nil, err
	}
	return registered(data)
}

type addFromLinkInput struct {
	URL   string  `json:"url" jsonschema:"The shared http(s) link: YouTube, themoviedb.org, or a streaming service page (Netflix, TVING, Coupang Play, Wavve, Disney+, Watcha, Apple TV)."`
	Title *string `json:"title,omitempty" jsonschema:"Title to search for instead of reading the page."`
	recordFields
}

func (t *mcpTools) addFromLink(ctx context.Context, in addFromLinkInput) (any, error) {
	data, err := t.call(ctx, http.MethodPost, "/api/works/from-link", nil, in)
	if err != nil {
		return nil, err
	}
	return registered(data)
}

type updateRecordInput struct {
	ID         string   `json:"id" jsonschema:"Work id."`
	Status     *string  `json:"status,omitempty" jsonschema:"wishlist, in_progress, done or dropped. Moving to in_progress or done fills an empty start or finish date with today."`
	Rating     *int64   `json:"rating,omitempty" jsonschema:"1-10; 2 points per star (★4.5 is 9)."`
	Review     *string  `json:"review,omitempty" jsonschema:"One-line note, no line breaks."`
	Platform   *string  `json:"platform,omitempty" jsonschema:"Where it was watched, from list_platforms. Join several with commas."`
	StartedAt  *string  `json:"startedAt,omitempty" jsonschema:"YYYY-MM-DD."`
	FinishedAt *string  `json:"finishedAt,omitempty" jsonschema:"YYYY-MM-DD."`
	Clear      []string `json:"clear,omitempty" jsonschema:"Fields to empty: any of rating, review, platform, startedAt, finishedAt."`
}

// patchBody builds a PATCH body: given fields are set, cleared ones are null,
// the rest are left out so they stay unchanged.
func patchBody(set map[string]any, clear []string, clearable ...string) (map[string]any, error) {
	body := map[string]any{}
	for k, v := range set {
		if v != nil {
			body[k] = v
		}
	}
	for _, k := range clear {
		if !slices.Contains(clearable, k) {
			return nil, fmt.Errorf("clear accepts only %s", strings.Join(clearable, ", "))
		}
		if _, dup := body[k]; dup {
			return nil, fmt.Errorf("%s is both set and cleared", k)
		}
		body[k] = nil
	}
	if len(body) == 0 {
		return nil, errors.New("nothing to change: give at least one field or clear")
	}
	return body, nil
}

// value turns a nil pointer into an untyped nil so patchBody can skip it.
func value[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func (t *mcpTools) updateRecord(ctx context.Context, in updateRecordInput) (any, error) {
	body, err := patchBody(map[string]any{
		"status": value(in.Status), "rating": value(in.Rating), "review": value(in.Review), "platform": value(in.Platform),
		"startedAt": value(in.StartedAt), "finishedAt": value(in.FinishedAt),
	}, in.Clear, "rating", "review", "platform", "startedAt", "finishedAt")
	if err != nil {
		return nil, err
	}
	data, err := t.call(ctx, http.MethodPatch, workURL(in.ID, "/entry"), nil, body)
	if err != nil {
		return nil, err
	}
	work, err := object(data)
	if err != nil {
		return nil, err
	}
	trimWork(work)
	return map[string]any{"work": work}, nil
}

type addRoundInput struct {
	ID         string  `json:"id" jsonschema:"Work id."`
	FinishedAt *string `json:"finishedAt,omitempty" jsonschema:"YYYY-MM-DD. Default today."`
	NoDate     bool    `json:"noDate,omitempty" jsonschema:"True to add the round without a date (when the date is unknown)."`
	Rating     *int64  `json:"rating,omitempty" jsonschema:"1-10; 2 points per star."`
	Platform   *string `json:"platform,omitempty" jsonschema:"Where it was watched, from list_platforms."`
}

func (t *mcpTools) addRound(ctx context.Context, in addRoundInput) (any, error) {
	body := map[string]any{}
	switch {
	case in.NoDate && in.FinishedAt != nil:
		return nil, errors.New("give finishedAt or noDate, not both")
	case in.NoDate:
		body["finishedAt"] = nil
	case in.FinishedAt != nil:
		body["finishedAt"] = *in.FinishedAt
	}
	if in.Rating != nil {
		body["rating"] = *in.Rating
	}
	if in.Platform != nil {
		body["platform"] = *in.Platform
	}
	data, err := t.call(ctx, http.MethodPost, workURL(in.ID, "/rounds"), nil, body)
	if err != nil {
		return nil, err
	}
	return object(data)
}

type updateRoundInput struct {
	ID         string   `json:"id" jsonschema:"Work id."`
	Number     int64    `json:"number" jsonschema:"Round number, 2 or later. Round 1 is changed with update_record."`
	FinishedAt *string  `json:"finishedAt,omitempty" jsonschema:"YYYY-MM-DD."`
	Rating     *int64   `json:"rating,omitempty" jsonschema:"1-10; 2 points per star."`
	Platform   *string  `json:"platform,omitempty" jsonschema:"Where it was watched, from list_platforms."`
	Clear      []string `json:"clear,omitempty" jsonschema:"Fields to empty: any of finishedAt, rating, platform."`
}

func (t *mcpTools) updateRound(ctx context.Context, in updateRoundInput) (any, error) {
	body, err := patchBody(map[string]any{
		"finishedAt": value(in.FinishedAt), "rating": value(in.Rating), "platform": value(in.Platform),
	}, in.Clear, "finishedAt", "rating", "platform")
	if err != nil {
		return nil, err
	}
	data, err := t.call(ctx, http.MethodPatch, workURL(in.ID, "/rounds/", strconv.FormatInt(in.Number, 10)), nil, body)
	if err != nil {
		return nil, err
	}
	return object(data)
}

type periodInput struct {
	Period string `json:"period" jsonschema:"A month as YYYY-MM or a year as YYYY."`
}

func (t *mcpTools) getStats(ctx context.Context, in periodInput) (any, error) {
	data, err := t.call(ctx, http.MethodGet, "/api/stats", url.Values{"period": {in.Period}}, nil)
	if err != nil {
		return nil, err
	}
	return object(data)
}

func (t *mcpTools) listReports(ctx context.Context, _ struct{}) (any, error) {
	data, err := t.call(ctx, http.MethodGet, "/api/ai/reports", nil, nil)
	if err != nil {
		return nil, err
	}
	out, err := object(data)
	if err != nil {
		return nil, err
	}
	// availability is about making a report, which these tools do not do.
	return map[string]any{"reports": out["reports"]}, nil
}

func (t *mcpTools) getReport(ctx context.Context, in periodInput) (any, error) {
	data, err := t.call(ctx, http.MethodGet, "/api/ai/reports/"+url.PathEscape(in.Period), nil, nil)
	if err != nil {
		return nil, err
	}
	return object(data)
}

func (t *mcpTools) listPlatforms(ctx context.Context, _ struct{}) (any, error) {
	data, err := t.call(ctx, http.MethodGet, "/api/platforms", nil, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Platforms []library.Platform `json:"platforms"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("decode platforms: %w", err)
	}
	names := make([]string, len(out.Platforms))
	for i, p := range out.Platforms {
		names[i] = p.Name
	}
	return map[string]any{"platforms": names}, nil
}

func (t *mcpTools) register(s *mcp.Server) {
	addTool(s, toolSpec{name: "list_works", title: "보관함 보기", readOnly: true,
		description: "Lists the works in the library with their record (status, rating, review, platform, dates). Filter and page instead of reading everything; total is the count before paging."}, t.listWorks)
	addTool(s, toolSpec{name: "get_work", title: "작품 상세", readOnly: true,
		description: "One work in full: metadata, description, cast, where it streams in Korea (watchProviders), the record, every round (rewatch or reread) and, for a YouTube video, its stored AI summary and tags."}, t.getWork)
	addTool(s, toolSpec{name: "search_catalog", title: "작품 찾기", readOnly: true, openWorld: true,
		description: "Searches TMDB (movies, TV) and Korean book providers for works to add. Items carry type, source and sourceId for add_work; workId is set when the item is already in the library. A TV series is listed with its seasons, and each season is recorded as its own work. failures lists providers that did not answer."}, t.searchCatalog)
	addTool(s, toolSpec{name: "add_work", title: "작품 등록", additive: true, openWorld: true,
		description: "Adds a work found with search_catalog (or a manual one) together with its record. Returns created=false and leaves the record unchanged when the work is already in the library; use update_record for that."}, t.addWork)
	addTool(s, toolSpec{name: "add_work_from_link", title: "링크로 등록", additive: true, openWorld: true,
		description: "Adds the work a shared link points to. matchedBy tells how it was found; manual means nothing matched and it was saved under the link's title. An existing work is returned unchanged with created=false."}, t.addFromLink)
	addTool(s, toolSpec{name: "update_record", title: "기록 수정",
		description: "Changes the record of a work: status, rating, review, platform, dates. Only the given fields change; name a field in clear to empty it."}, t.updateRecord)
	addTool(s, toolSpec{name: "add_round", title: "회차 추가", additive: true,
		description: "Records another time through a work (rewatch, reread) without touching the record itself. The work needs round 1 first: a rating, finish date or done status. Returns every round."}, t.addRound)
	addTool(s, toolSpec{name: "update_round", title: "회차 수정",
		description: "Changes the date, rating or platform of round 2 or later. Returns every round."}, t.updateRound)
	addTool(s, toolSpec{name: "get_stats", title: "통계", readOnly: true,
		description: "Statistics of what was finished in one month or year: counts by type, time spent, pages, rating spread, platforms and a day-by-day or month-by-month trend. Counts rounds, so a work finished twice counts twice."}, t.getStats)
	addTool(s, toolSpec{name: "list_reports", title: "리포트 목록", readOnly: true,
		description: "The stored monthly and yearly AI reports, newest first, with their headline."}, t.listReports)
	addTool(s, toolSpec{name: "get_report", title: "리포트 읽기", readOnly: true,
		description: "One stored AI report: the statistics it was written from and its headline, persona, summary, highlights and keywords. Fails when no report is stored for the period."}, t.getReport)
	addTool(s, toolSpec{name: "list_platforms", title: "플랫폼 목록", readOnly: true,
		description: "The values to use for platform, in display order."}, t.listPlatforms)
}
