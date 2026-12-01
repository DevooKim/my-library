// Package books provides Kakao and Naver book metadata adapters. Neither
// provider reports page counts, so PageCount stays zero.
package books

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"my-library/server/internal/media/catalog"
)

const (
	maxBody   = 2 << 20
	maxResult = 20
)

var tags = regexp.MustCompile(`<[^>]*>`)

func newHTTP() *http.Client {
	return &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// get calls a fixed provider endpoint. Errors never include the request URL.
func get(ctx context.Context, hc *http.Client, name, endpoint string, q url.Values, header http.Header, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("build %s request: %w", name, catalog.ErrUpstream)
	}
	req.Header = header
	res, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s request canceled: %w", name, ctx.Err())
		}
		return fmt.Errorf("send %s request: %w", name, catalog.ErrUpstream)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s HTTP %d: %w", name, res.StatusCode, catalog.ErrUpstream)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(data) > maxBody || json.Unmarshal(data, out) != nil {
		return fmt.Errorf("read %s metadata: %w", name, catalog.ErrUpstream)
	}
	return nil
}

// isbn picks ISBN-13 (else ISBN-10) from a space-separated "isbn10 isbn13" value.
func isbn(raw string) string {
	best := ""
	for _, f := range strings.Fields(raw) {
		if validISBN(f) && len(f) >= len(best) {
			best = f
		}
	}
	return best
}

func validISBN(s string) bool {
	if len(s) != 10 && len(s) != 13 {
		return false
	}
	for i, r := range s {
		if (r < '0' || r > '9') && !(i == 9 && len(s) == 10 && r == 'X') {
			return false
		}
	}
	return true
}

func plain(s string) string {
	return strings.TrimSpace(html.UnescapeString(tags.ReplaceAllString(s, "")))
}

func httpsURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	if u.Scheme == "http" {
		u.Scheme = "https"
	}
	if u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return u.String()
}

func split(s, sep string) []string {
	var out []string
	for _, p := range strings.Split(s, sep) {
		if p = plain(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func checkQuery(q string) error {
	if strings.TrimSpace(q) == "" || len(q) > 200 {
		return catalog.ErrInvalidInput
	}
	return nil
}

func detailFrom(items []catalog.Metadata, id string) (catalog.Metadata, error) {
	for _, m := range items {
		if m.SourceID == id {
			return m, nil
		}
	}
	return catalog.Metadata{}, catalog.ErrNotFound
}
