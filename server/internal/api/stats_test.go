package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"my-library/server/internal/library"
)

func (h *harness) stats(period string) library.Stats {
	h.t.Helper()
	var out library.Stats
	if err := json.Unmarshal(h.do("GET", "/api/stats?period="+period, "", 200), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestStatsAPI(t *testing.T) {
	h := newHarness(t)

	// Input: the period is required and must be a calendar month or year in range.
	for _, q := range []string{"", "?period=", "?period=2026-13", "?period=2026-00", "?period=2026-1", "?period=26-12",
		"?period=2026-12-01", "?period=9999", "?period=9999-01", "?period=0999-12", "?period=abcd"} {
		h.do("GET", "/api/stats"+q, "", 422)
	}

	// Registrations go through the real API: a rated quick add makes round 1 today.
	rated := h.register(`{"type":"movie","source":"tmdb","sourceId":"7","rating":8}`, 201).Work
	h.do("PATCH", "/api/works/"+rated.ID+"/entry", `{"finishedAt":"2026-12-31","platform":"극장"}`, 200)
	h.do("POST", "/api/works/"+rated.ID+"/rounds", `{"finishedAt":"2027-01-01","rating":10}`, 200)
	h.do("POST", "/api/works/"+rated.ID+"/rounds", `{"finishedAt":"2026-12-01"}`, 200)
	wish := h.register(`{"type":"movie","source":"tmdb","sourceId":"8"}`, 201).Work
	h.do("PATCH", "/api/works/"+wish.ID+"/entry", `{"review":"아직"}`, 200) // no round

	dec := h.stats("2026-12")
	if dec.Period != "2026-12" || dec.Unit != "month" || dec.From != "2026-12-01" || dec.To != "2027-01-01" {
		t.Fatalf("period = %+v", dec)
	}
	if dec.Rounds != 2 || dec.Works != 1 || dec.ByType[0].Rounds != 2 || dec.Unrated != 1 || dec.Ratings[7].Rounds != 1 ||
		len(dec.Platforms) != 1 || dec.Platforms[0] != (library.PlatformBucket{Platform: "극장", Rounds: 1}) || dec.PlatformUnknown != 1 {
		t.Fatalf("2026-12 = %+v", dec)
	}
	if jan := h.stats("2027-01"); jan.Rounds != 1 || jan.Ratings[9].Rounds != 1 || len(jan.Trend) != 31 {
		t.Fatalf("2027-01 = %+v", jan)
	}
	if y := h.stats("2026"); y.Unit != "year" || y.Rounds != 2 || len(y.Trend) != 12 || y.Trend[11].Rounds != 2 {
		t.Fatalf("2026 = %+v", y)
	}

	// Clearing round 1's date moves it out of every period into undatedAllTime.
	h.do("PATCH", "/api/works/"+rated.ID+"/entry", `{"finishedAt":null}`, 200)
	if dec := h.stats("2026-12"); dec.Rounds != 1 || dec.UndatedAllTime != 1 {
		t.Fatalf("after clearing date = %+v", dec)
	}
	if y := h.stats("2026"); y.Rounds != 1 || y.UndatedAllTime != 1 {
		t.Fatalf("2026 after clearing date = %+v", y)
	}
	// Adding a round without a watched date keeps it out of monthly/yearly stats.
	h.do("POST", "/api/works/"+rated.ID+"/rounds", `{"finishedAt":null,"rating":9}`, 200)
	if dec := h.stats("2026-12"); dec.Rounds != 1 || dec.UndatedAllTime != 2 {
		t.Fatalf("after dateless round = %+v", dec)
	}

	// Empty period: arrays are present, never null.
	body := string(h.do("GET", "/api/stats?period=2030-02", "", 200))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"byType", "trend", "ratings", "platforms"} {
		if string(raw[k]) == "null" || len(raw[k]) == 0 {
			t.Fatalf("%s = %s", k, raw[k])
		}
	}
	if string(raw["platforms"]) != "[]" {
		t.Fatalf("empty platforms = %s", raw["platforms"])
	}
}

func TestStatsRequiresSession(t *testing.T) {
	h := New(fstest.MapFS{}, newHarness(t).conn, Options{Auth: testGuard(t)})
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest("GET", "/api/stats?period=2026-12", nil))
	if r.Code != 401 {
		t.Fatalf("anonymous stats: %d", r.Code)
	}
}
