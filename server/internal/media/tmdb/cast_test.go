package tmdb

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"my-library/server/internal/media/catalog"
)

func TestTopCast(t *testing.T) {
	got := topCast([]castMember{
		{Name: "다섯", Order: 4}, {Name: "하나", Order: 0}, {Name: " ", Order: 1}, {Name: "둘", Order: 2},
		{Name: "하나", Order: 3}, {Name: "셋", Order: 5}, {Name: "넷", Order: 6}, {Name: "여섯", Order: 7}, {Name: "일곱", Order: 8},
	})
	if want := []string{"하나", "둘", "다섯", "셋", "넷"}; !slices.Equal(got, want) {
		t.Fatalf("topCast = %v, want %v", got, want)
	}
	if topCast(nil) != nil {
		t.Fatal("empty cast must be nil")
	}
}

func screenClient(t *testing.T, routes map[string]string) *Client {
	return &Client{token: "mock", http: &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		body, ok := routes[req.URL.Path]
		if !ok {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		if body == "hang" {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
}

const seriesBody = `{"id":7,"name":"데블스 플랜","seasons":[{"season_number":1},{"season_number":2}],
	"credits":{"cast":[{"name":"시리즈 배우","order":0}]}}`

func TestSeasonDetailCast(t *testing.T) {
	c := screenClient(t, map[string]string{
		"/3/tv/7": seriesBody, "/3/tv/7/season/2/credits": `{"cast":[{"name":"나","order":1},{"name":"가","order":0}]}`,
	})
	m, err := c.Detail(t.Context(), catalog.TV, "7-s2")
	if err != nil || !slices.Equal(m.Cast, []string{"가", "나"}) {
		t.Fatalf("season cast = %v, %v", m.Cast, err)
	}
	// No season credits: the series cast is used and the detail still succeeds.
	m, err = c.Detail(t.Context(), catalog.TV, "7-s1")
	if err != nil || !slices.Equal(m.Cast, []string{"시리즈 배우"}) {
		t.Fatalf("fallback cast = %v, %v", m.Cast, err)
	}
	// Season credits with an empty cast also fall back.
	c = screenClient(t, map[string]string{"/3/tv/7": seriesBody, "/3/tv/7/season/1/credits": `{"cast":[]}`})
	if m, err = c.Detail(t.Context(), catalog.TV, "7-s1"); err != nil || !slices.Equal(m.Cast, []string{"시리즈 배우"}) {
		t.Fatalf("empty season cast = %v, %v", m.Cast, err)
	}
}

func TestSeasonCreditsTimeoutDoesNotFailDetail(t *testing.T) {
	old := SeasonCreditsTimeout
	SeasonCreditsTimeout = 30 * time.Millisecond
	t.Cleanup(func() { SeasonCreditsTimeout = old })
	c := screenClient(t, map[string]string{"/3/tv/7": seriesBody, "/3/tv/7/season/2/credits": "hang"})
	m, err := c.Detail(t.Context(), catalog.TV, "7-s2")
	if err != nil || m.SourceID != "7-s2" || !slices.Equal(m.Cast, []string{"시리즈 배우"}) {
		t.Fatalf("detail = %+v, %v", m, err)
	}
}

func TestMovieDetailCastAndSeasons(t *testing.T) {
	c := screenClient(t, map[string]string{
		"/3/movie/10": `{"id":10,"title":"듄","credits":{"cast":[{"name":"티모시 샬라메","order":0},{"name":"젠데이아","order":1}]}}`,
		"/3/tv/7":     seriesBody,
	})
	m, err := c.Detail(t.Context(), catalog.Movie, "10")
	if err != nil || !slices.Equal(m.Cast, []string{"티모시 샬라메", "젠데이아"}) {
		t.Fatalf("movie cast = %v, %v", m.Cast, err)
	}
	seasons, err := c.Seasons(t.Context(), "7")
	if err != nil || len(seasons) != 2 || seasons[1].SourceID != "7-s2" {
		t.Fatalf("seasons = %+v, %v", seasons, err)
	}
	if _, err := c.Seasons(t.Context(), "7-s1"); err == nil {
		t.Fatal("season id accepted as series id")
	}
}
