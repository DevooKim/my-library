// Package linkmeta reads the title of a shared streaming or catalog page with
// SSRF guards: only allowlisted HTTPS hosts, only public IP addresses (checked
// on the connected address, after DNS), at most 3 redirects that are checked
// again, a 5s limit and a 128KB body. Nothing else is ever requested.
package linkmeta

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Limits for one fetch.
const (
	Timeout      = 5 * time.Second
	MaxBodyBytes = 128 << 10
	MaxRedirects = 3
	maxTextRunes = 500
)

// Errors. Their text never contains the requested URL.
var (
	ErrNotAllowed = errors.New("link host or scheme not allowed")
	ErrBlockedIP  = errors.New("link resolves to a non-public address")
	ErrFetch      = errors.New("link page unavailable")
)

// AllowedHosts are the only hosts (and their subdomains) ever requested.
var AllowedHosts = []string{
	"netflix.com", "tving.com", "coupangplay.com", "wavve.com", "disneyplus.com",
	"watcha.com", "pedia.watcha.com", "tv.apple.com", "imdb.com", "themoviedb.org",
}

// Metadata is the text read from a page. Empty fields were not found.
type Metadata struct {
	Title         string // <title>
	OGTitle       string
	OGDescription string
	OGType        string
}

// NormalizeHost lowercases a host and drops a trailing dot.
func NormalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// HostMatches reports whether host equals domain or is a subdomain of it.
func HostMatches(host, domain string) bool {
	host = NormalizeHost(host)
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// Allowed reports whether u may be requested: https, an allowlisted host, no
// user info and the default port.
func Allowed(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	host := NormalizeHost(u.Hostname())
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	for _, d := range AllowedHosts {
		if HostMatches(host, d) {
			return true
		}
	}
	return false
}

var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8",           // "this network", unspecified
		"10.0.0.0/8",          // RFC1918
		"100.64.0.0/10",       // CGNAT, Tailscale
		"127.0.0.0/8",         // loopback
		"169.254.0.0/16",      // link local
		"172.16.0.0/12",       // RFC1918
		"192.0.0.0/24",        // IETF protocol assignments
		"192.168.0.0/16",      // RFC1918
		"198.18.0.0/15",       // benchmarking
		"224.0.0.0/4",         // multicast
		"240.0.0.0/4",         // reserved, broadcast
		"::/128",              // unspecified
		"::1/128",             // loopback
		"64:ff9b::/96",        // NAT64 can reach IPv4 private space
		"fc00::/7",            // ULA
		"fe80::/10",           // link local
		"ff00::/8",            // multicast
		"2001:db8::/32",       // documentation
		"fd7a:115c:a1e0::/48", // Tailscale (inside ULA, listed for clarity)
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// BlockedIP reports addresses that must never be dialed: loopback, private
// (RFC1918/ULA), link local, CGNAT (Tailscale), unspecified and multicast.
func BlockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Fetcher reads page metadata. The zero value is not usable; call New.
type Fetcher struct {
	client *http.Client
}

// New builds the production fetcher.
func New() *Fetcher { return newFetcher(fetcherOptions{}) }

// fetcherOptions are test seams. Production leaves them zero.
type fetcherOptions struct {
	// dialAddr rewrites the address dialed after the IP check (tests point a
	// public test address at a local server).
	dialAddr func(addr string) string
	// resolve replaces DNS.
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	tls     *tls.Config
}

func newFetcher(o fetcherOptions) *Fetcher {
	resolve := o.resolve
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	dialer := &net.Dialer{
		Timeout: Timeout,
		// The connected address is checked again right before connect, so no
		// resolver path (or DNS rebinding) can reach a private address.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || (o.dialAddr == nil && BlockedIP(ap.Addr())) {
				return ErrBlockedIP
			}
			return nil
		},
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || port != "443" {
			return nil, ErrNotAllowed
		}
		ips, err := resolve(ctx, host)
		if err != nil || len(ips) == 0 {
			return nil, ErrFetch
		}
		var target netip.Addr
		for _, ip := range ips {
			if BlockedIP(ip) {
				return nil, ErrBlockedIP // any private answer makes the whole name suspect
			}
			if !target.IsValid() {
				target = ip.Unmap()
			}
		}
		dst := netip.AddrPortFrom(target, 443).String()
		if o.dialAddr != nil {
			dst = o.dialAddr(dst)
		}
		return dialer.DialContext(ctx, network, dst)
	}
	transport := &http.Transport{
		Proxy:                 nil, // a proxy would hide the real target from the IP check
		DialContext:           dial,
		TLSClientConfig:       o.tls,
		TLSHandshakeTimeout:   Timeout,
		ResponseHeaderTimeout: Timeout,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		DisableCompression:    false,
		ForceAttemptHTTP2:     true,
	}
	return &Fetcher{client: &http.Client{
		Transport: transport,
		Timeout:   Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > MaxRedirects {
				return ErrNotAllowed
			}
			if !Allowed(req.URL) {
				return ErrNotAllowed
			}
			return nil
		},
	}}
}

// Fetch reads the page at raw. It refuses anything Allowed rejects before
// any DNS lookup or connection.
func (f *Fetcher) Fetch(ctx context.Context, raw string) (Metadata, error) {
	u, err := url.Parse(raw)
	if err != nil || !Allowed(u) {
		return Metadata{}, ErrNotAllowed
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Metadata{}, ErrNotAllowed
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("Accept-Language", "ko-KR,ko;q=0.9,en;q=0.5")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; my-library link preview)")
	resp, err := f.client.Do(req)
	if err != nil {
		// *url.Error carries the URL; only the cause class is returned.
		switch {
		case errors.Is(err, ErrBlockedIP):
			return Metadata{}, ErrBlockedIP
		case errors.Is(err, ErrNotAllowed):
			return Metadata{}, ErrNotAllowed
		}
		return Metadata{}, ErrFetch
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Metadata{}, fmt.Errorf("%w: status %d", ErrFetch, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || (mt != "text/html" && mt != "application/xhtml+xml") {
			return Metadata{}, fmt.Errorf("%w: not html", ErrFetch)
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBodyBytes))
	if err != nil && len(body) == 0 {
		return Metadata{}, ErrFetch
	}
	return Parse(string(body)), nil
}

var (
	titleTag = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	metaTag  = regexp.MustCompile(`(?is)<meta\s(?:[^>"']|"[^"]*"|'[^']*')*>`)
	attr     = regexp.MustCompile(`(?is)([a-z:_-]+)\s*=\s*("([^"]*)"|'([^']*)')`)
	tags     = regexp.MustCompile(`(?s)<[^>]*>`)
)

// Parse extracts <title> and the og:title, og:description and og:type meta
// tags (either attribute order), as plain one-line text.
func Parse(page string) Metadata {
	var m Metadata
	if t := titleTag.FindStringSubmatch(page); t != nil {
		m.Title = clean(t[1])
	}
	for _, tag := range metaTag.FindAllString(page, -1) {
		var key, content string
		for _, a := range attr.FindAllStringSubmatch(tag, -1) {
			v := a[3] + a[4]
			switch strings.ToLower(a[1]) {
			case "property", "name":
				key = strings.ToLower(strings.TrimSpace(v))
			case "content":
				content = v
			}
		}
		dst := map[string]*string{"og:title": &m.OGTitle, "og:description": &m.OGDescription, "og:type": &m.OGType}[key]
		if dst != nil && *dst == "" {
			*dst = clean(content)
		}
	}
	return m
}

func clean(s string) string {
	s = html.UnescapeString(tags.ReplaceAllString(s, " "))
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxTextRunes {
		s = string(r[:maxTextRunes])
	}
	return s
}
