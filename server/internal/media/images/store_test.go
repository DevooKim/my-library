package images

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func solidPNG(t testing.TB, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testStore trusts only the test server's host and its self-signed certificate.
func testStore(t *testing.T, srv *httptest.Server) *Store {
	t.Helper()
	host, _ := url.Parse(srv.URL)
	s := New(t.TempDir(), &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server
	}})
	s.allow = func(u *url.URL) bool { return u.Scheme == "https" && u.Host == host.Host }
	return s
}

func TestThumbnailDoesNotStoreArtwork(t *testing.T) {
	body := solidPNG(t, 400, 600, color.White)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
	defer srv.Close()
	s := testStore(t, srv)
	data, err := s.Thumbnail(t.Context(), srv.URL+"/poster")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 185 || cfg.Height > 278 {
		t.Fatalf("thumbnail config = %+v, %v", cfg, err)
	}
	if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
		t.Fatalf("thumbnail unexpectedly used image directory: %v", err)
	}
}

func TestThumbnailKeepsWideImagesLarger(t *testing.T) {
	body := solidPNG(t, 1280, 720, color.White)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
	defer srv.Close()
	data, err := testStore(t, srv).Thumbnail(t.Context(), srv.URL+"/still")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 480 || cfg.Height != 270 {
		t.Fatalf("still config = %+v, %v", cfg, err)
	}
}

func TestSaveSuccess(t *testing.T) {
	body := solidPNG(t, 1200, 1800, color.RGBA{200, 30, 30, 255})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
	defer srv.Close()
	s := testStore(t, srv)
	res, err := s.Save(context.Background(), Poster, []string{srv.URL + "/p.png"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Path, "images/") || !strings.HasSuffix(res.Path, ".jpg") {
		t.Fatalf("path = %q", res.Path)
	}
	if res.Width != 600 || res.Height != 900 {
		t.Fatalf("size = %dx%d", res.Width, res.Height)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(s.dir), filepath.FromSlash(res.Path)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if res.DominantColor[0] != '#' || len(res.DominantColor) != 7 {
		t.Fatalf("color = %q", res.DominantColor)
	}
	var r, g, b int
	for i, p := range []*int{&r, &g, &b} {
		v := res.DominantColor[1+2*i : 3+2*i]
		for _, ch := range v {
			*p = *p*16 + strings.IndexRune("0123456789abcdef", ch)
		}
	}
	if r < 180 || g > 60 || b > 60 {
		t.Fatalf("dominant color %s is not red", res.DominantColor)
	}
	hash, err := base64.StdEncoding.DecodeString(res.ThumbHash)
	if err != nil || len(hash) < 10 {
		t.Fatalf("thumbhash %q: %v", res.ThumbHash, err)
	}
	// Saving the same bytes again is idempotent and leaves no temp files.
	res2, err := s.Save(context.Background(), Poster, []string{srv.URL + "/p.png"})
	if err != nil || res2.Path != res.Path {
		t.Fatalf("second save = %v, %v", res2, err)
	}
	entries, _ := os.ReadDir(s.dir)
	if len(entries) != 1 {
		t.Fatalf("directory has %d entries", len(entries))
	}
}

func TestSaveNeverUpscales(t *testing.T) {
	body := solidPNG(t, 100, 50, color.RGBA{0, 0, 255, 255})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
	defer srv.Close()
	res, err := testStore(t, srv).Save(context.Background(), Backdrop, []string{srv.URL})
	if err != nil || res.Width != 100 || res.Height != 50 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestSaveFallbackOrder(t *testing.T) {
	good := solidPNG(t, 300, 300, color.RGBA{10, 200, 10, 255})
	var hits []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		switch r.URL.Path {
		case "/missing":
			http.NotFound(w, r)
		case "/garbage":
			w.Write([]byte("not an image"))
		default:
			w.Write(good)
		}
	}))
	defer srv.Close()
	s := testStore(t, srv)
	_, err := s.Save(context.Background(), Poster, []string{srv.URL + "/missing", srv.URL + "/garbage", srv.URL + "/ok", srv.URL + "/later"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(hits, ",") != "/missing,/garbage,/ok" {
		t.Fatalf("hits = %v", hits)
	}
}

func TestSaveErrorClassification(t *testing.T) {
	tests := []struct {
		name      string
		handler   http.HandlerFunc
		transient bool
	}{
		{"404", http.NotFound, false},
		{"500", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, true},
		{"429", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }, true},
		{"garbage", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("nope")) }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(tc.handler)
			defer srv.Close()
			_, err := testStore(t, srv).Save(context.Background(), Poster, []string{srv.URL})
			if err == nil || IsTransient(err) != tc.transient {
				t.Fatalf("err = %v, transient = %v", err, IsTransient(err))
			}
			if strings.Contains(err.Error(), srv.URL) {
				t.Fatalf("error leaks the candidate URL: %v", err)
			}
		})
	}
}

func TestSaveLimits(t *testing.T) {
	huge := bytes.Repeat([]byte{0}, maxBytes+10)
	big := solidPNG(t, 6000, 4000, color.White) // 24M pixels, tiny when compressed
	long := solidPNG(t, 10, maxDimension+1, color.White)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bytes":
			w.Write(huge)
		case "/pixels":
			w.Write(big)
		default:
			w.Write(long)
		}
	}))
	defer srv.Close()
	for path, want := range map[string]string{"/bytes": "download limit", "/pixels": "pixel limit", "/long": "pixel limit"} {
		_, err := testStore(t, srv).Save(context.Background(), Poster, []string{srv.URL + path})
		if err == nil || !strings.Contains(err.Error(), want) || IsTransient(err) {
			t.Fatalf("%s: err = %v", path, err)
		}
	}
}

func TestSaveRejectsRedirectToUnapprovedHost(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.invalid/x.png", http.StatusFound)
	}))
	defer srv.Close()
	_, err := testStore(t, srv).Save(context.Background(), Poster, []string{srv.URL})
	if err == nil {
		t.Fatal("redirect was followed")
	}
}

func TestSaveRejectsUnapprovedCandidates(t *testing.T) {
	s := New(t.TempDir(), nil)
	for _, raw := range []string{"http://image.tmdb.org/a.jpg", "https://evil.example/a.jpg", "https://127.0.0.1/a.jpg"} {
		if _, err := s.Save(context.Background(), Poster, []string{raw}); err == nil {
			t.Fatalf("%q accepted", raw)
		}
	}
}

func TestSaveCancel(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := testStore(t, srv).Save(ctx, Poster, []string{srv.URL})
		errc <- err
	}()
	<-started
	cancel()
	select {
	case err := <-errc:
		if err != context.Canceled {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Save ignored cancellation")
	}
}

func TestValidCandidate(t *testing.T) {
	ok := []string{"https://image.tmdb.org/t/p/w500/a.jpg", "https://i.ytimg.com/vi/x/maxresdefault.jpg", "https://image.tmdb.org:443/a.jpg"}
	bad := []string{"http://image.tmdb.org/a.jpg", "https://user@image.tmdb.org/a.jpg", "https://image.tmdb.org:8443/a.jpg",
		"https://image.tmdb.org.evil.com/a.jpg", "https://example.com/a.jpg", "https://image.tmdb.org/a.jpg#x", "", "//image.tmdb.org/a.jpg"}
	for _, raw := range ok {
		if !ValidCandidate(raw) {
			t.Errorf("%q rejected", raw)
		}
	}
	for _, raw := range bad {
		if ValidCandidate(raw) {
			t.Errorf("%q accepted", raw)
		}
	}
}

func TestPublicCDNIP(t *testing.T) {
	for raw, want := range map[string]bool{"8.8.8.8": true, "127.0.0.1": false, "10.0.0.1": false, "192.168.1.1": false,
		"169.254.1.1": false, "100.64.0.1": false, "::1": false, "::ffff:10.0.0.1": false, "2606:4700::1": true} {
		if got := publicCDNIP(mustAddr(raw)); got != want {
			t.Errorf("%s = %v, want %v", raw, got, want)
		}
	}
}

func TestThumbHashSolidColor(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 255, 128, 0, 255
	}
	h := thumbHash(img)
	header := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
	lDC := float64(header&63) / 63
	pDC := float64(header>>6&63)/31.5 - 1
	qDC := float64(header>>12&63)/31.5 - 1
	// Average L = (1+0.5+0)/3, P = (1+0.5)/2 - 0, Q = 1 - 0.5.
	if abs(lDC-0.5) > 0.02 || abs(pDC-0.75) > 0.04 || abs(qDC-0.5) > 0.04 {
		t.Fatalf("dc = %.3f %.3f %.3f", lDC, pDC, qDC)
	}
	if h[4]>>7 != 1 { // landscape flag
		t.Fatalf("landscape flag missing: %x", h)
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }
