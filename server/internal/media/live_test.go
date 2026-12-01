package media_test

import (
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"my-library/server/internal/media/books"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/images"
	"my-library/server/internal/media/tmdb"
	"my-library/server/internal/media/youtube"
)

func TestLiveProviders(t *testing.T) {
	if os.Getenv("MY_LIBRARY_LIVE_MEDIA_TEST") != "1" {
		t.Skip("opt-in live provider check")
	}
	t.Run("TMDB", func(t *testing.T) {
		rows, err := tmdb.New().Search(t.Context(), catalog.Movie, "듄")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Title == "듄" && len(row.PosterURLs) > 0 {
				t.Logf("Korean title %q, poster candidate present", row.Title)
				return
			}
		}
		t.Fatal("no Korean Dune title with a poster candidate")
	})
	t.Run("YouTube", func(t *testing.T) {
		row, err := youtube.New().Resolve(t.Context(), "BMMT97_eSI8")
		if err != nil {
			t.Fatal(err)
		}
		if row.DurationSec <= 0 || row.Description == "" {
			t.Fatal("sample video did not include duration and description")
		}
		t.Logf("duration %ds, description %d bytes", row.DurationSec, len(row.Description))
	})
	t.Run("Kakao", func(t *testing.T) {
		client := books.NewKakao()
		for _, title := range []string{"클린 코드", "소년이 온다", "아몬드"} {
			rows, err := client.Search(t.Context(), title)
			if err != nil || len(rows) == 0 {
				t.Fatalf("%s: missing results: %v", title, err)
			}
			row, err := client.Detail(t.Context(), rows[0].SourceID)
			if err != nil || len(row.PosterURLs) == 0 || !images.ValidCandidate(row.PosterURLs[0]) {
				t.Fatalf("%s: no allowed cover candidate: %v", title, err)
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, row.PosterURLs[0], nil)
			if err != nil {
				t.Fatalf("%s: cannot make cover request", title)
			}
			httpClient := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			res, err := httpClient.Do(req)
			if err != nil {
				t.Fatalf("%s: cover request failed", title)
			}
			config, _, decodeErr := image.DecodeConfig(io.LimitReader(res.Body, 512<<10))
			res.Body.Close()
			if res.StatusCode != http.StatusOK || decodeErr != nil {
				t.Fatalf("%s: cover decode failed (HTTP %d)", title, res.StatusCode)
			}
			t.Logf("%s: %dx%d, pages=%d (0 means not provided)", title, config.Width, config.Height, row.PageCount)
		}
	})
}
