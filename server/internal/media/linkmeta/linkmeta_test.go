package linkmeta

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestBlockedIP(t *testing.T) {
	for ip, want := range map[string]bool{
		"127.0.0.1": true, "127.8.9.10": true, "10.0.0.5": true, "172.16.0.1": true, "192.168.1.10": true,
		"169.254.169.254": true, "100.64.0.1": true, "100.100.100.100": true, "100.127.255.254": true,
		"0.0.0.0": true, "224.0.0.1": true, "255.255.255.255": true, "::1": true, "::": true, "fc00::1": true,
		"fd7a:115c:a1e0::1": true, "fe80::1": true, "ff02::1": true, "::ffff:127.0.0.1": true, "::ffff:10.1.2.3": true,
		"8.8.8.8": false, "203.0.113.10": false, "100.63.255.255": false, "100.128.0.1": false, "2606:4700::1111": false,
	} {
		if got := BlockedIP(netip.MustParseAddr(ip)); got != want {
			t.Errorf("BlockedIP(%s) = %v, want %v", ip, got, want)
		}
	}
}

func TestAllowed(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://www.netflix.com/title/81040344":          true,
		"https://netflix.com/kr/title/1":                  true,
		"https://pedia.watcha.com/ko-KR/contents/m5ZlrYg": true,
		"https://tv.apple.com/kr/show/x":                  true,
		"https://m.imdb.com/title/tt1":                    true,
		"https://www.themoviedb.org/movie/1":              true,
		"https://WWW.NETFLIX.COM./title/1":                true,
		"http://www.netflix.com/title/1":                  false,
		"https://evil.example/":                           false,
		"https://netflix.com.evil.example/":               false,
		"https://evilnetflix.com/":                        false,
		"https://apple.com/":                              false,
		"https://www.netflix.com:8443/title/1":            false,
		"https://user@www.netflix.com/title/1":            false,
		"https://127.0.0.1/":                              false,
		"ftp://www.netflix.com/":                          false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := Allowed(u); got != want {
			t.Errorf("Allowed(%s) = %v, want %v", raw, got, want)
		}
	}
}

// testNet is a fake internet: DNS answers from a table, and the public test
// address 203.0.113.10 is routed to a local TLS server.
type testNet struct {
	mu      sync.Mutex
	lookups []string
	dns     map[string]string
	srv     *httptest.Server
	hits    atomic.Int32
}

const publicTestIP = "203.0.113.10"

func newTestNet(t *testing.T, handler http.HandlerFunc) (*testNet, *Fetcher) {
	t.Helper()
	n := &testNet{dns: map[string]string{}}
	n.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(n.srv.Close)
	local := strings.TrimPrefix(n.srv.URL, "https://")
	f := newFetcher(fetcherOptions{
		resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			n.lookups = append(n.lookups, host)
			ip, ok := n.dns[host]
			if !ok {
				return nil, errors.New("no such host")
			}
			return []netip.Addr{netip.MustParseAddr(ip)}, nil
		},
		dialAddr: func(addr string) string {
			if addr == publicTestIP+":443" {
				return local
			}
			return "192.0.2.1:9" // anything else must never be reached in tests
		},
		tls: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // local test server only
	})
	return n, f
}

func (n *testNet) lookupCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.lookups)
}

func TestFetchReadsAllowedPage(t *testing.T) {
	page := `<html><head><title>오징어 게임 | 넷플릭스 공식 사이트</title>
<meta content="Watch Squid Game | Netflix Official Site" property="og:title">
<meta property='og:description' content='456명이 &quot;게임&quot;에 참가한다.'>
<meta property="og:type" content="video.tv_show"></head><body>` + strings.Repeat("x", 300<<10) + `</body></html>`
	n, f := newTestNet(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	})
	n.dns["www.netflix.com"] = publicTestIP
	m, err := f.Fetch(t.Context(), "https://www.netflix.com/title/81040344")
	if err != nil {
		t.Fatal(err)
	}
	want := Metadata{Title: "오징어 게임 | 넷플릭스 공식 사이트", OGTitle: "Watch Squid Game | Netflix Official Site",
		OGDescription: `456명이 "게임"에 참가한다.`, OGType: "video.tv_show"}
	if m != want {
		t.Fatalf("metadata = %+v", m)
	}
}

func TestFetchRefusesUnsafeTargets(t *testing.T) {
	n, f := newTestNet(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<title>secret</title>"))
	})
	// Not allowlisted or not https: no DNS lookup, no connection.
	for _, raw := range []string{"https://evil.example/", "http://www.netflix.com/title/1", "https://127.0.0.1/", "https://169.254.169.254/latest/meta-data"} {
		if _, err := f.Fetch(t.Context(), raw); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	if n.lookupCount() != 0 {
		t.Fatalf("looked up %v", n.lookups)
	}
	// Allowlisted names that resolve to private, loopback, link-local or CGNAT addresses.
	for host, ip := range map[string]string{
		"www.netflix.com": "127.0.0.1", "www.tving.com": "10.0.0.5", "www.wavve.com": "192.168.0.10",
		"www.imdb.com": "169.254.169.254", "www.coupangplay.com": "100.64.0.1", "www.disneyplus.com": "::1",
	} {
		n.dns[host] = ip
		if _, err := f.Fetch(t.Context(), "https://"+host+"/x"); !errors.Is(err, ErrBlockedIP) {
			t.Fatalf("%s -> %s: %v", host, ip, err)
		}
	}
	if n.hits.Load() != 0 {
		t.Fatalf("server was reached %d times", n.hits.Load())
	}
}

func TestFetchChecksEveryRedirect(t *testing.T) {
	var target atomic.Value
	n, f := newTestNet(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, target.Load().(string), http.StatusFound)
			return
		}
		if r.URL.Path == "/loop" {
			http.Redirect(w, r, "https://www.netflix.com/loop", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<title>ok</title>"))
	})
	n.dns["www.netflix.com"] = publicTestIP
	n.dns["www.tving.com"] = "10.0.0.5"
	n.dns["evil.example"] = publicTestIP

	for to, want := range map[string]error{
		"https://www.tving.com/private": ErrBlockedIP,  // allowed host, private address
		"https://evil.example/":         ErrNotAllowed, // host not allowed
		"http://www.netflix.com/end":    ErrNotAllowed, // downgrade to http
		"https://www.netflix.com/end":   nil,
		"https://www.netflix.com:444/x": ErrNotAllowed,
	} {
		target.Store(to)
		before := n.hits.Load()
		m, err := f.Fetch(t.Context(), "https://www.netflix.com/start")
		if want == nil {
			if err != nil || m.Title != "ok" {
				t.Fatalf("%s: %+v %v", to, m, err)
			}
			continue
		}
		if !errors.Is(err, want) {
			t.Fatalf("%s: err = %v, want %v", to, err, want)
		}
		if got := n.hits.Load() - before; got != 1 {
			t.Fatalf("%s: server hit %d times, want only the first hop", to, got)
		}
	}
	before := n.hits.Load()
	if _, err := f.Fetch(t.Context(), "https://www.netflix.com/loop"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("redirect loop: %v", err)
	}
	if got := n.hits.Load() - before; got != MaxRedirects+1 {
		t.Fatalf("redirect loop hit %d times", got)
	}
}

func TestFetchErrorsHideURL(t *testing.T) {
	n, f := newTestNet(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	n.dns["www.netflix.com"] = publicTestIP
	for _, raw := range []string{"https://www.netflix.com/title/SECRET-PATH", "https://www.imdb.com/title/SECRET-PATH"} {
		_, err := f.Fetch(t.Context(), raw)
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	n2, f2 := newTestNet(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"x"}`))
	})
	n2.dns["www.netflix.com"] = publicTestIP
	if _, err := f2.Fetch(t.Context(), "https://www.netflix.com/x"); !errors.Is(err, ErrFetch) {
		t.Fatalf("non-html: %v", err)
	}
}

func TestParse(t *testing.T) {
	m := Parse(`<TITLE>
  Dune: Part Two (2024) - IMDb </TITLE><meta name="og:title" content="<b>Dune</b> &amp; more"/>`)
	if m.Title != "Dune: Part Two (2024) - IMDb" || m.OGTitle != "Dune & more" {
		t.Fatalf("%+v", m)
	}
	if m := Parse(`no tags`); m != (Metadata{}) {
		t.Fatalf("%+v", m)
	}
}
