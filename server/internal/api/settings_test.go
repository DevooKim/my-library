package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"my-library/server/internal/library"
)

func (h *harness) settings(method, body string, want int) library.Settings {
	h.t.Helper()
	var out library.Settings
	raw := h.do(method, "/api/settings", body, want)
	if want != 200 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestSettingsAPI(t *testing.T) {
	h := newHarness(t)
	events, stop := h.hub.subscribe()
	defer stop()

	// A database nobody has changed reads the defaults.
	if got := h.settings("GET", "", 200); !reflect.DeepEqual(got, library.DefaultSettings()) || got.LibraryLayout != "a" || got.AlwaysTitles {
		t.Fatalf("defaults = %+v", got)
	}

	// Only the sent field changes.
	if got := h.settings("PATCH", `{"libraryLayout":"b"}`, 200); !reflect.DeepEqual(got, library.Settings{LibraryLayout: "b", GroupedSeries: []string{}}) {
		t.Fatalf("patch layout = %+v", got)
	}
	if got := h.settings("PATCH", `{"alwaysTitles":true}`, 200); !reflect.DeepEqual(got, library.Settings{LibraryLayout: "b", AlwaysTitles: true, GroupedSeries: []string{}}) {
		t.Fatalf("patch titles = %+v", got)
	}
	if got := h.settings("PATCH", `{"groupSeries":true}`, 200); !reflect.DeepEqual(got, library.Settings{LibraryLayout: "b", AlwaysTitles: true, GroupSeries: true, GroupedSeries: []string{}}) {
		t.Fatalf("patch groupSeries = %+v", got)
	}
	if got := h.settings("PATCH", `{"groupSeries":false}`, 200); !reflect.DeepEqual(got, library.Settings{LibraryLayout: "b", AlwaysTitles: true, GroupSeries: false, GroupedSeries: []string{}}) {
		t.Fatalf("patch groupSeries off = %+v", got)
	}
	if got := h.settings("PATCH", `{}`, 200); !reflect.DeepEqual(got, library.Settings{LibraryLayout: "b", AlwaysTitles: true, GroupedSeries: []string{}}) {
		t.Fatalf("empty patch = %+v", got)
	}
	select {
	case ev := <-events:
		if ev.Change != "settings" || ev.WorkID != "" {
			t.Fatalf("event = %+v", ev)
		}
	default:
		t.Fatal("no settings event")
	}

	// Invalid values, null, wrong types and unknown keys are refused without changing anything.
	for _, body := range []string{
		`{"libraryLayout":"c"}`, `{"libraryLayout":"A"}`, `{"libraryLayout":""}`, `{"libraryLayout":null}`, `{"libraryLayout":1}`,
		`{"alwaysTitles":null}`, `{"alwaysTitles":"true"}`, `{"alwaysTitles":1}`, `{"groupSeries":null}`, `{"groupSeries":"true"}`, `{"layout":"b"}`, `[]`, `"b"`,
	} {
		h.do("PATCH", "/api/settings", body, 422)
	}
	h.do("PATCH", "/api/settings", `{"libraryLayout":`, 400)
	if got := h.settings("GET", "", 200); !reflect.DeepEqual(got, library.Settings{LibraryLayout: "b", AlwaysTitles: true, GroupedSeries: []string{}}) {
		t.Fatalf("after refused patches = %+v", got)
	}

	// A new client (another login, as from another device) reads the saved values.
	other := authed(t, fstest.MapFS{}, h.conn, Options{DataDir: h.dataDir, Hub: h.hub})
	req := httptest.NewRequest("GET", "/api/settings", nil)
	resp := httptest.NewRecorder()
	other.ServeHTTP(resp, req)
	var seen library.Settings
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &seen) != nil || !reflect.DeepEqual(seen, library.Settings{LibraryLayout: "b", AlwaysTitles: true, GroupedSeries: []string{}}) {
		t.Fatalf("other client: %d %s", resp.Code, resp.Body)
	}

	// Back to A keeps the titles setting.
	if got := h.settings("PATCH", `{"libraryLayout":"a"}`, 200); !reflect.DeepEqual(got, library.Settings{LibraryLayout: "a", AlwaysTitles: true, GroupedSeries: []string{}}) {
		t.Fatalf("back to a = %+v", got)
	}

	// Signed out: both methods answer 401 and nothing changes.
	anon := New(fstest.MapFS{}, h.conn, Options{Auth: testGuard(t)})
	for _, method := range []string{"GET", "PATCH"} {
		req := httptest.NewRequest(method, "/api/settings", strings.NewReader(`{"libraryLayout":"b"}`))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		anon.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s = %d", method, resp.Code)
		}
	}
	if got := h.settings("GET", "", 200); got.LibraryLayout != "a" {
		t.Fatalf("anonymous patch changed settings: %+v", got)
	}

	// Work records are untouched by settings writes.
	if list := h.do("GET", "/api/works", "", 200); string(list) != "[]\n" && string(list) != "[]" {
		t.Fatalf("works = %s", list)
	}
}

// A stored value the code does not know (written by hand or a future version) reads as A.
func TestUnknownLayoutReadsAsA(t *testing.T) {
	h := newHarness(t)
	c, err := h.conn.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`PRAGMA ignore_check_constraints = ON`,
		`INSERT INTO settings (id, library_layout, always_titles) VALUES (1, 'gallery', 7)`,
		`PRAGMA ignore_check_constraints = OFF`,
	} {
		if _, err := c.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if got := h.settings("GET", "", 200); !reflect.DeepEqual(got, library.DefaultSettings()) {
		t.Fatalf("unknown stored values = %+v", got)
	}
}
