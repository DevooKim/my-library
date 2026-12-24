package tmdb

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"my-library/server/internal/media/catalog"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestMovieSearchAndDetail(t *testing.T) {
	c := Client{token: "mock", http: &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "api.themoviedb.org" || req.URL.Query().Get("language") != "ko-KR" || req.Header.Get("Authorization") != "Bearer mock" {
			t.Fatal("invalid provider request")
		}
		var body string
		switch req.URL.Path {
		case "/3/search/movie":
			if req.URL.Query().Get("query") != "듄" || req.URL.Query().Get("region") != "KR" {
				t.Fatal("wrong search parameters")
			}
			body = `{"results":[{"id":10,"title":"듄","poster_path":"/dune.jpg","popularity":87.5,"vote_count":14000}]}`
		case "/3/movie/10":
			body = `{"id":10,"title":"듄","runtime":155,"credits":{"crew":[{"job":"Director","name":"드니 빌뇌브"}]}}`
		default:
			t.Fatal("unexpected provider path")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	results, err := c.Search(t.Context(), catalog.Movie, "듄")
	if err != nil || len(results) != 1 || len(results[0].PosterURLs) != 1 || results[0].Title != "듄" {
		t.Fatalf("search: %+v, %v", results, err)
	}
	if results[0].Popularity != 87.5 || results[0].Votes != 14000 {
		t.Fatalf("fame: %+v", results[0])
	}
	item, err := c.Detail(t.Context(), catalog.Movie, "10")
	if err != nil || item.RuntimeMin != 155 || len(item.Creators) != 1 || item.Creators[0] != "드니 빌뇌브" {
		t.Fatalf("detail: %+v, %v", item, err)
	}
	if _, err := (&Client{}).Search(t.Context(), catalog.TV, "드라마"); !errors.Is(err, catalog.ErrNotConfigured) {
		t.Fatalf("missing key: %v", err)
	}
}
