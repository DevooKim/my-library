package tmdb

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"my-library/server/internal/media/catalog"
)

func fakeTMDB(t *testing.T, routes map[string]func() (int, string, http.Header)) *Client {
	t.Helper()
	return &Client{token: "mock", http: &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		route, ok := routes[req.URL.Path+"?"+req.URL.Query().Get("watch_region")]
		if !ok {
			t.Fatalf("unexpected path %s", req.URL)
		}
		code, body, header := route()
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{StatusCode: code, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
}

const providersBody = `{"id":10,"results":{
 "US":{"flatrate":[{"provider_id":15,"provider_name":"Hulu","logo_path":"/hulu.jpg"}]},
 "KR":{"link":"https://www.themoviedb.org/movie/10/watch?locale=KR",
  "rent":[{"provider_id":2,"provider_name":"Apple TV","logo_path":"/apple.jpg"}],
  "flatrate":[{"provider_id":356,"provider_name":"wavve","logo_path":"/wavve.jpg","display_priority":3},
   {"provider_id":8,"provider_name":"Netflix","logo_path":"/n.jpg","display_priority":1},
   {"provider_id":8,"provider_name":"Netflix","logo_path":"/n.jpg","display_priority":1},
   {"provider_id":0,"provider_name":"broken"},{"provider_id":77,"provider_name":"Bad Logo","logo_path":"../x","display_priority":9}]}}}`

func TestWatchProvidersKeepsKRFlatrateOnly(t *testing.T) {
	ok := func() (int, string, http.Header) { return 200, providersBody, nil }
	c := fakeTMDB(t, map[string]func() (int, string, http.Header){
		"/3/movie/10/watch/providers?": ok, "/3/tv/77/watch/providers?": ok,
		"/3/tv/5/watch/providers?": func() (int, string, http.Header) { return 200, `{"id":5,"results":{}}`, nil },
	})
	w, err := c.WatchProviders(t.Context(), catalog.Movie, "10")
	if err != nil || w.Region != "KR" || w.Scope != catalog.WatchScopeTitle || len(w.Providers) != 3 {
		t.Fatalf("movie = %+v, %v", w, err)
	}
	if w.Providers[0].Name != "Netflix" || w.Providers[0].LogoURL != "https://image.tmdb.org/t/p/w154/n.jpg" || w.Providers[1].Name != "wavve" || w.Providers[2].LogoURL != "" {
		t.Fatalf("providers = %+v", w.Providers)
	}
	// A season asks its series and says so.
	if w, err := c.WatchProviders(t.Context(), catalog.TV, "77-s2"); err != nil || w.Scope != catalog.WatchScopeSeries || len(w.Providers) != 3 {
		t.Fatalf("season = %+v, %v", w, err)
	}
	// No KR entry is a successful, empty answer.
	if w, err := c.WatchProviders(t.Context(), catalog.TV, "5"); err != nil || w.Providers == nil || len(w.Providers) != 0 {
		t.Fatalf("empty = %+v, %v", w, err)
	}
	if _, err := c.WatchProviders(t.Context(), catalog.Movie, "../1"); !errors.Is(err, catalog.ErrInvalidInput) {
		t.Fatalf("invalid id: %v", err)
	}
}

func TestErrorClassification(t *testing.T) {
	status := 0
	header := http.Header{}
	c := fakeTMDB(t, map[string]func() (int, string, http.Header){
		"/3/movie/1/watch/providers?": func() (int, string, http.Header) { return status, `{}`, header },
	})
	for _, tc := range []struct {
		code int
		want error
	}{{404, catalog.ErrNotFound}, {401, catalog.ErrNotConfigured}, {403, catalog.ErrNotConfigured}, {503, catalog.ErrUpstream}, {429, catalog.ErrRateLimited}} {
		status = tc.code
		_, err := c.WatchProviders(t.Context(), catalog.Movie, "1")
		if !errors.Is(err, tc.want) {
			t.Errorf("HTTP %d: %v", tc.code, err)
		}
	}
	status = 429
	header.Set("Retry-After", "7")
	_, err := c.WatchProviders(t.Context(), catalog.Movie, "1")
	var limited catalog.RateLimitError
	if !errors.As(err, &limited) || limited.RetryAfter != 7*time.Second || !errors.Is(err, catalog.ErrUpstream) {
		t.Fatalf("retry after: %v", err)
	}
	if (&Client{}).Configured() || !c.Configured() {
		t.Fatal("configured")
	}
}

func TestProviderCatalogMergesMovieAndTV(t *testing.T) {
	c := fakeTMDB(t, map[string]func() (int, string, http.Header){
		"/3/watch/providers/movie?KR": func() (int, string, http.Header) {
			return 200, `{"results":[{"provider_id":8,"provider_name":"Netflix","logo_path":"/n.jpg","display_priority":2}]}`, nil
		},
		"/3/watch/providers/tv?KR": func() (int, string, http.Header) {
			return 200, `{"results":[{"provider_id":8,"provider_name":"Netflix","logo_path":"/n.jpg"},{"provider_id":97,"provider_name":"Watcha","logo_path":"/w.jpg","display_priority":1}]}`, nil
		},
	})
	list, err := c.ProviderCatalog(t.Context())
	if err != nil || len(list) != 2 || list[0].Name != "Watcha" || list[1].ID != 8 {
		t.Fatalf("catalog = %+v, %v", list, err)
	}
}
