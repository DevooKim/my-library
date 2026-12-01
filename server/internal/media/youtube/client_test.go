package youtube

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"my-library/server/internal/media/catalog"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestResolve(t *testing.T) {
	const id = "BMMT97_eSI8"
	for _, tc := range []struct {
		name, key, host, body string
		length                int64
	}{
		{"oEmbed", "", "www.youtube.com", `{"title":"영상","author_name":"채널"}`, 0},
		{"Data API", "mock", "www.googleapis.com", `{"items":[{"snippet":{"title":"영상","channelTitle":"채널","publishedAt":"2024-05-12T00:00:00Z"},"contentDetails":{"duration":"PT1H2M3S"}}]}`, 3723},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{key: tc.key, http: &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != tc.host {
					t.Fatal("unexpected provider host")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}}
			work, err := c.Resolve(t.Context(), id)
			if err != nil || work.Title != "영상" || work.DurationSec != tc.length || len(work.Creators) != 1 || len(work.PosterURLs) != 2 {
				t.Fatalf("unexpected result: %+v, %v", work, err)
			}
		})
	}
}

func TestResolveRedactsTransportError(t *testing.T) {
	secret := "mock-only-secret"
	c := Client{key: secret, http: &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New(req.URL.String())
	})}}
	_, err := c.Resolve(context.Background(), "BMMT97_eSI8")
	if !errors.Is(err, catalog.ErrUpstream) || strings.Contains(err.Error(), secret) {
		t.Fatal("expected redacted provider error")
	}
}
