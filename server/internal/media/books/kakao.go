package books

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"

	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/images"
)

// Kakao uses the Daum book search API (KAKAO_REST_API_KEY).
type Kakao struct {
	http *http.Client
	key  string
}

func NewKakao() *Kakao { return &Kakao{key: os.Getenv("KAKAO_REST_API_KEY"), http: newHTTP()} }

type kakaoDoc struct {
	Title, Contents, URL, ISBN, Datetime, Publisher, Thumbnail string
	Authors, Translators                                       []string
}

func (c *Kakao) Search(ctx context.Context, query string) ([]catalog.SearchResult, error) {
	if err := checkQuery(query); err != nil {
		return nil, err
	}
	return c.list(ctx, "title", query)
}

// Detail resolves an ISBN (the SourceID returned by Search).
func (c *Kakao) Detail(ctx context.Context, sourceID string) (catalog.Metadata, error) {
	if !validISBN(sourceID) {
		return catalog.Metadata{}, catalog.ErrInvalidInput
	}
	items, err := c.list(ctx, "isbn", sourceID)
	if err != nil {
		return catalog.Metadata{}, err
	}
	return detailFrom(items, sourceID)
}

func (c *Kakao) list(ctx context.Context, target, query string) ([]catalog.Metadata, error) {
	if c.key == "" {
		return nil, catalog.ErrNotConfigured
	}
	var body struct{ Documents []kakaoDoc }
	err := get(ctx, c.http, "Kakao", "https://dapi.kakao.com/v3/search/book",
		url.Values{"query": {query}, "target": {target}, "size": {"20"}},
		http.Header{"Authorization": {"KakaoAK " + c.key}}, &body)
	if err != nil {
		return nil, err
	}
	out := make([]catalog.Metadata, 0, len(body.Documents))
	for _, d := range body.Documents {
		if m := d.metadata(); m.Title != "" && m.SourceID != "" {
			out = append(out, m)
		}
		if len(out) == maxResult {
			break
		}
	}
	return out, nil
}

func (d kakaoDoc) metadata() catalog.Metadata {
	m := catalog.Metadata{Type: catalog.Book, Source: catalog.Kakao, SourceID: isbn(strings.ReplaceAll(d.ISBN, ",", " ")),
		Title: plain(d.Title), Description: plain(d.Contents), URL: httpsURL(d.URL),
		ReleaseDate: catalog.Date(d.Datetime)}
	for _, a := range d.Authors {
		if a = plain(a); a != "" {
			m.Creators = append(m.Creators, a)
		}
	}
	m.PosterURLs = kakaoCovers(d.Thumbnail)
	return m
}

// kakaoCovers puts the original cover named by the thumbnail's fname first.
// Measured 2026-12: the R120x174 thumbnail is 120×174 while the original on
// t1.daumcdn.net is 458×672 (R640 returns the same original, C variants upscale).
func kakaoCovers(thumbnail string) []string {
	thumb := httpsURL(thumbnail)
	if thumb == "" {
		return nil
	}
	var out []string
	if u, err := url.Parse(thumb); err == nil && strings.HasSuffix(u.Hostname(), "kakaocdn.net") {
		if orig := httpsURL(u.Query().Get("fname")); orig != "" && orig != thumb && images.ValidCandidate(orig) {
			out = append(out, orig)
		}
	}
	return append(out, thumb)
}
