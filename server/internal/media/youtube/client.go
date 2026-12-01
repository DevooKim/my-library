package youtube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"time"

	"my-library/server/internal/media/catalog"
)

type Client struct {
	http *http.Client
	key  string
}

func New() *Client {
	return &Client{key: os.Getenv("YOUTUBE_API_KEY"), http: &http.Client{
		Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Client) Resolve(ctx context.Context, id string) (catalog.Metadata, error) {
	if !validID(id) {
		return catalog.Metadata{}, catalog.ErrInvalidInput
	}
	item := catalog.Metadata{
		Type: catalog.YouTube, Source: catalog.YouTube, SourceID: id,
		URL:        "https://www.youtube.com/watch?v=" + id,
		PosterURLs: []string{"https://i.ytimg.com/vi/" + id + "/maxresdefault.jpg", "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg"},
	}
	var title, channel string
	if c.key == "" {
		var body struct {
			Title  string `json:"title"`
			Author string `json:"author_name"`
		}
		if err := c.get(ctx, "https://www.youtube.com/oembed", url.Values{"url": {item.URL}, "format": {"json"}}, &body); err != nil {
			return catalog.Metadata{}, err
		}
		title, channel = body.Title, body.Author
	} else {
		var body struct {
			Items []struct {
				Snippet struct {
					Title, ChannelTitle, Description, PublishedAt string
				}
				ContentDetails struct{ Duration string }
			}
		}
		if err := c.get(ctx, "https://www.googleapis.com/youtube/v3/videos", url.Values{"part": {"snippet,contentDetails"}, "id": {id}, "key": {c.key}}, &body); err != nil {
			return catalog.Metadata{}, err
		}
		if len(body.Items) == 0 {
			return catalog.Metadata{}, catalog.ErrNotFound
		}
		video := body.Items[0]
		title, channel = video.Snippet.Title, video.Snippet.ChannelTitle
		item.Description = video.Snippet.Description
		item.ReleaseDate = catalog.Date(video.Snippet.PublishedAt)
		item.DurationSec = durationSeconds(video.ContentDetails.Duration)
	}
	if title == "" {
		return catalog.Metadata{}, fmt.Errorf("YouTube metadata has no title: %w", catalog.ErrUpstream)
	}
	item.Title = title
	if channel != "" {
		item.Creators = []string{channel}
	}
	return item, nil
}

func (c *Client) get(ctx context.Context, endpoint string, query url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("build YouTube request: %w", catalog.ErrUpstream)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("YouTube request canceled: %w", ctx.Err())
		}
		return fmt.Errorf("send YouTube request: %w", catalog.ErrUpstream)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return catalog.ErrNotFound
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("YouTube HTTP %d: %w", res.StatusCode, catalog.ErrUpstream)
	}
	const maxBody = 1 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(data) > maxBody || json.Unmarshal(data, out) != nil {
		return fmt.Errorf("read YouTube metadata: %w", catalog.ErrUpstream)
	}
	return nil
}

var videoDuration = regexp.MustCompile(`^P(?:(\d{1,6})D)?(?:T(?:(\d{1,6})H)?(?:(\d{1,6})M)?(?:(\d{1,6})S)?)?$`)

func durationSeconds(s string) int64 {
	parts := videoDuration.FindStringSubmatch(s)
	if parts == nil {
		return 0
	}
	var seconds int64
	for i, unit := range []int64{86400, 3600, 60, 1} {
		n, _ := strconv.ParseInt(parts[i+1], 10, 64)
		seconds += n * unit
	}
	return seconds
}
