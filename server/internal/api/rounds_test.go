package api

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"my-library/server/internal/library"
)

func (h *harness) rounds(method, path, body string, want int) []library.Round {
	h.t.Helper()
	var out struct {
		Rounds []library.Round `json:"rounds"`
	}
	if err := json.Unmarshal(h.do(method, path, body, want), &out); err != nil {
		h.t.Fatal(err)
	}
	return out.Rounds
}

func roundText(r library.Round) string {
	s := func(p *string) string {
		if p == nil {
			return "-"
		}
		return *p
	}
	rating := "-"
	if r.Rating != nil {
		rating = fmt.Sprint(*r.Rating)
	}
	return fmt.Sprintf("%d %s %s %s", r.Number, s(r.FinishedAt), rating, s(r.Platform))
}

func roundsText(rs []library.Round) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = roundText(r)
	}
	return out
}

func TestRoundWithoutDateAndDelete(t *testing.T) {
	h := newHarness(t)
	rated := h.register(`{"type":"movie","source":"tmdb","sourceId":"55","rating":8}`, 201).Work
	base := "/api/works/" + rated.ID + "/rounds"
	got := roundsText(h.rounds("POST", base, `{"finishedAt":null,"rating":9,"platform":"극장"}`, 200))
	if len(got) != 2 || got[1] != "2 - 9 극장" {
		t.Fatalf("undated = %v", got)
	}
	got = roundsText(h.rounds("POST", base, `{"finishedAt":"2025-01-02","rating":10}`, 200))
	if len(got) != 3 || got[2] != "3 2025-01-02 10 -" {
		t.Fatalf("third = %v", got)
	}
	got = roundsText(h.rounds("DELETE", base+"/2", "", 200))
	if len(got) != 2 || got[1] != "2 2025-01-02 10 -" {
		t.Fatalf("after delete = %v", got)
	}
	h.do("DELETE", base+"/1", "", 422)
	h.do("DELETE", base+"/9", "", 404)
	h.do("DELETE", "/api/works/missing/rounds/2", "", 404)
}

func TestRoundsAPI(t *testing.T) {
	h := newHarness(t)
	today := time.Now().Format(time.DateOnly)

	// Quick add with a rating: round 1 is created with the entry.
	rated := h.register(`{"type":"movie","source":"tmdb","sourceId":"7","rating":8}`, 201).Work
	base := "/api/works/" + rated.ID + "/rounds"
	if got := roundsText(h.rounds("GET", base, "", 200)); len(got) != 1 || got[0] != "1 "+today+" 8 -" {
		t.Fatalf("rated registration rounds = %v", got)
	}

	// Wishlist registration has no round, and adding one is refused until round 1 exists.
	wish := h.register(`{"type":"movie","source":"tmdb","sourceId":"8"}`, 201).Work
	wishRounds := "/api/works/" + wish.ID + "/rounds"
	if got := h.rounds("GET", wishRounds, "", 200); got == nil || len(got) != 0 {
		t.Fatalf("wishlist rounds = %#v; want []", got)
	}
	h.do("POST", wishRounds, `{}`, 409)
	h.do("PATCH", "/api/works/"+wish.ID+"/entry", `{"status":"in_progress","review":"메모"}`, 200)
	if got := h.rounds("GET", wishRounds, "", 200); len(got) != 0 {
		t.Fatalf("in_progress/review created a round: %v", got)
	}
	// First done fills finishedAt and round 1 together.
	h.do("PATCH", "/api/works/"+wish.ID+"/entry", `{"status":"done","platform":"넷플릭스"}`, 200)
	if got := roundsText(h.rounds("GET", wishRounds, "", 200)); len(got) != 1 || got[0] != "1 "+today+" - 넷플릭스" {
		t.Fatalf("first done rounds = %v", got)
	}

	// Entry edits follow round 1; clearing keeps the round.
	h.do("PATCH", "/api/works/"+rated.ID+"/entry", `{"rating":9,"finishedAt":"2024-03-01","platform":"극장"}`, 200)
	h.do("PATCH", "/api/works/"+rated.ID+"/entry", `{"rating":null}`, 200)
	if got := roundsText(h.rounds("GET", base, "", 200)); len(got) != 1 || got[0] != "1 2024-03-01 - 극장" {
		t.Fatalf("round 1 after entry edits = %v", got)
	}

	// Adding a round leaves the entry's status, rating, dates and review alone.
	h.do("PATCH", "/api/works/"+rated.ID+"/entry", `{"rating":7,"review":"한 줄"}`, 200)
	before := h.do("GET", "/api/works/"+rated.ID, "", 200)
	time.Sleep(2 * time.Millisecond) // updated_at has millisecond precision
	got := roundsText(h.rounds("POST", base, `{"rating":10,"platform":"왓챠","requestId":"req-1"}`, 200))
	if len(got) != 2 || got[1] != "2 "+today+" 10 왓챠" {
		t.Fatalf("added round = %v", got)
	}
	var b, a library.Work
	_ = json.Unmarshal(before, &b)
	_ = json.Unmarshal(h.do("GET", "/api/works/"+rated.ID, "", 200), &a)
	if *a.Rating != 7 || *a.Review != "한 줄" || *a.FinishedAt != "2024-03-01" || a.Status != "done" || *a.Platform != "극장" {
		t.Fatalf("adding a round changed the entry: %+v", a)
	}
	if a.UpdatedAt == b.UpdatedAt {
		t.Fatal("adding a round should move the work up in recent order")
	}
	// A retry with the same requestId does not add another round.
	if got := h.rounds("POST", base, `{"rating":3,"requestId":"req-1"}`, 200); len(got) != 2 {
		t.Fatalf("retry added a round: %v", roundsText(got))
	}
	got = roundsText(h.rounds("POST", base, `{"finishedAt":"2025-01-02"}`, 200))
	if len(got) != 3 || got[2] != "3 2025-01-02 - -" {
		t.Fatalf("third round = %v", got)
	}

	// Concurrent adds get distinct numbers.
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() { h.do("POST", base, fmt.Sprintf(`{"requestId":"c-%d"}`, i), 200) })
	}
	wg.Wait()
	all := h.rounds("GET", base, "", 200)
	for i, r := range all {
		if r.Number != int64(i+1) {
			t.Fatalf("round numbers = %v", roundsText(all))
		}
	}
	if len(all) != 7 {
		t.Fatalf("rounds after concurrent adds = %d", len(all))
	}

	// Editing an added round: omitted fields stay, null clears.
	got = roundsText(h.rounds("PATCH", base+"/2", `{"rating":null,"finishedAt":"2024-12-31"}`, 200))
	if got[1] != "2 2024-12-31 - 왓챠" || got[0] != "1 2024-03-01 7 극장" {
		t.Fatalf("edited round = %v", got)
	}
	h.do("PATCH", base+"/1", `{"rating":2}`, 422)
	h.do("PATCH", base+"/99", `{"rating":2}`, 404)
	h.do("PATCH", base+"/99", `{}`, 404)
	h.do("PATCH", base+"/0", `{}`, 422)
	for _, invalid := range []string{
		`{"rating":0}`, `{"rating":11}`, `{"rating":7.5}`, `{"finishedAt":"2026-02-30"}`, `{"platform":""}`,
		`{"platform":"a\nb"}`, `{"requestId":"a b"}`, `{"number":5}`,
	} {
		h.do("POST", base, invalid, 422)
	}
	h.do("PATCH", base+"/2", `{"rating":11}`, 422)
	h.do("GET", "/api/works/missing/rounds", "", 404)
	h.do("POST", "/api/works/missing/rounds", `{}`, 404)
	h.do("PATCH", "/api/works/missing/rounds/2", `{}`, 404)

	// The list stays without rounds.
	var list []map[string]any
	_ = json.Unmarshal(h.do("GET", "/api/works", "", 200), &list)
	for _, w := range list {
		if _, ok := w["rounds"]; ok {
			t.Fatal("list works should not carry rounds")
		}
	}

	// Removing a work hides its rounds but keeps them for restoration.
	h.do("DELETE", "/api/works/"+rated.ID, "", 204)
	h.do("GET", base, "", 404)
	var retained int
	if err := h.conn.QueryRow(`SELECT count(*) FROM rounds WHERE work_id = ?`, rated.ID).Scan(&retained); err != nil || retained != len(all) {
		t.Fatalf("retained rounds = %d, %v", retained, err)
	}
	if got := h.rounds("GET", wishRounds, "", 200); len(got) != 1 {
		t.Fatalf("other work lost rounds: %v", got)
	}
}

func TestUndoRatedRegistrationRemovesRound(t *testing.T) {
	h := newHarness(t)
	reg := h.register(`{"type":"movie","source":"tmdb","sourceId":"9","rating":6}`, 201)
	h.do("POST", "/api/works/"+reg.Work.ID+"/undo-registration", `{"undoToken":"`+reg.UndoToken+`"}`, 204)
	var n int
	if err := h.conn.QueryRow(`SELECT count(*) FROM rounds`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rounds after undo = %d, %v", n, err)
	}
	// Adding a round counts as an edit: undo is refused afterwards.
	// No wait: the refusal must not depend on timestamps differing.
	again := h.register(`{"type":"movie","source":"tmdb","sourceId":"9","rating":6}`, 201)
	h.rounds("POST", "/api/works/"+again.Work.ID+"/rounds", `{}`, 200)
	h.do("POST", "/api/works/"+again.Work.ID+"/undo-registration", `{"undoToken":"`+again.UndoToken+`"}`, 409)
}
