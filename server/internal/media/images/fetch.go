package images

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

const (
	MaxCandidates = 6
	maxBytes      = 8 << 20
	maxPixels     = 20_000_000
	maxDimension  = 10_000
)

// ValidCandidate accepts only HTTPS URLs on the providers' known image CDNs.
// Callers must still obtain candidates server-side, not from registration requests.
func ValidCandidate(raw string) bool {
	if len(raw) > 4096 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && allowedURL(u)
}

func allowedURL(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if authority := strings.ToLower(u.Host); authority != host && authority != host+":443" {
		return false
	}
	switch host {
	case "image.tmdb.org", "i.ytimg.com", "img.youtube.com", "image.aladin.co.kr",
		"search1.kakaocdn.net", "search1.daumcdn.net", "t1.daumcdn.net", "t1.kakaocdn.net",
		"shopping-phinf.pstatic.net", "bookthumb-phinf.pstatic.net", "book-phinf.pstatic.net":
		return true
	}
	return false
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

func publicCDNIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !carrierNAT.Contains(addr)
}

func cdnTransport() *http.Transport {
	dialer := net.Dialer{
		// Control sees the actual resolved IP before dialing, without a second DNS lookup.
		Control: func(_, address string, _ syscall.RawConn) error {
			peer, err := netip.ParseAddrPort(address)
			if err != nil || !publicCDNIP(peer.Addr()) {
				return errors.New("image CDN resolved to a non-public address")
			}
			return nil
		},
	}
	// No environment proxy: the transport must enforce the peer policy itself.
	return &http.Transport{
		DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
		IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10,
	}
}

// transientError marks failures that may succeed on a later attempt.
type transientError struct{ err error }

func (e transientError) Error() string { return e.err.Error() }
func (e transientError) Unwrap() error { return e.err }

// IsTransient reports whether retrying the same candidates later could help.
func IsTransient(err error) bool {
	var t transientError
	return errors.As(err, &t)
}

// MarkTransient flags err as retryable; IsTransient then reports true.
func MarkTransient(err error) error { return transientError{err} }

func transient(msg string) error { return transientError{errors.New(msg)} }

// checkRedirect applies the same host policy to every hop.
func (s *Store) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 3 {
		return errors.New("too many image redirects")
	}
	if !s.allow(req.URL) {
		return errors.New("redirect to unapproved image host")
	}
	return nil
}

func (s *Store) fetch(ctx context.Context, raw string) (image.Image, error) {
	if u, err := url.Parse(raw); err != nil || len(raw) > 4096 || !s.allow(u) {
		return nil, errors.New("unapproved image URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, errors.New("invalid image request")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("request image: %w", context.DeadlineExceeded)
		}
		// net/http errors can contain the complete candidate URL.
		return nil, errors.New("image request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("image CDN returned HTTP %d", resp.StatusCode)
		switch resp.StatusCode {
		case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
			return nil, transientError{err}
		}
		if resp.StatusCode >= 500 {
			return nil, transientError{err}
		}
		return nil, err
	}
	if resp.ContentLength > maxBytes {
		return nil, errors.New("image exceeds download limit")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, transient("could not read image response")
	}
	if len(data) > maxBytes {
		return nil, errors.New("image exceeds download limit")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("unsupported or invalid image header")
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxDimension || cfg.Height > maxDimension ||
		cfg.Width > maxPixels/cfg.Height {
		return nil, errors.New("image exceeds pixel limit")
	}
	// Some missing YouTube maxres thumbnails are tiny placeholders with a 200 response.
	if strings.HasSuffix(resp.Request.URL.Path, "/maxresdefault.jpg") && cfg.Width <= 120 &&
		(resp.Request.URL.Hostname() == "i.ytimg.com" || resp.Request.URL.Hostname() == "img.youtube.com") {
		return nil, errors.New("YouTube maxres thumbnail missing")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("could not decode image")
	}
	return img, nil
}
