package books

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"time"

	"my-library/server/internal/media/catalog"
)

// Naver uses the Naver book search API (NAVER_CLIENT_ID, NAVER_CLIENT_SECRET).
type Naver struct {
	http       *http.Client
	id, secret string
}

func NewNaver() *Naver {
	return &Naver{id: os.Getenv("NAVER_CLIENT_ID"), secret: os.Getenv("NAVER_CLIENT_SECRET"), http: newHTTP()}
}

type naverItem struct{ Title, Link, Image, Author, Publisher, Pubdate, ISBN, Description string }

func (c *Naver) Search(ctx context.Context, query string) ([]catalog.SearchResult, error) {
	if err := checkQuery(query); err != nil {
		return nil, err
	}
	return c.list(ctx, "https://openapi.naver.com/v1/search/book.json", url.Values{"query": {query}, "display": {"20"}})
}

// Detail resolves an ISBN (the SourceID returned by Search).
func (c *Naver) Detail(ctx context.Context, sourceID string) (catalog.Metadata, error) {
	if !validISBN(sourceID) {
		return catalog.Metadata{}, catalog.ErrInvalidInput
	}
	items, err := c.list(ctx, "https://openapi.naver.com/v1/search/book_adv.json", url.Values{"d_isbn": {sourceID}, "display": {"5"}})
	if err != nil {
		return catalog.Metadata{}, err
	}
	return detailFrom(items, sourceID)
}

func (c *Naver) list(ctx context.Context, endpoint string, q url.Values) ([]catalog.Metadata, error) {
	if c.id == "" || c.secret == "" {
		return nil, catalog.ErrNotConfigured
	}
	var body struct{ Items []naverItem }
	err := get(ctx, c.http, "Naver", endpoint, q,
		http.Header{"X-Naver-Client-Id": {c.id}, "X-Naver-Client-Secret": {c.secret}}, &body)
	if err != nil {
		return nil, err
	}
	out := make([]catalog.Metadata, 0, len(body.Items))
	for _, it := range body.Items {
		if m := it.metadata(); m.Title != "" && m.SourceID != "" {
			out = append(out, m)
		}
		if len(out) == maxResult {
			break
		}
	}
	return out, nil
}

func (it naverItem) metadata() catalog.Metadata {
	m := catalog.Metadata{Type: catalog.Book, Source: catalog.Naver, SourceID: isbn(it.ISBN), Title: plain(it.Title),
		Creators: split(it.Author, "^"), Description: plain(it.Description), URL: httpsURL(it.Link)}
	if t, err := time.Parse("20060102", it.Pubdate); err == nil {
		m.ReleaseDate = t.Format(time.DateOnly)
	}
	if img := httpsURL(it.Image); img != "" {
		m.PosterURLs = []string{img}
	}
	return m
}
