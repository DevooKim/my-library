package books

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"my-library/server/internal/media/catalog"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mock(status int, body string, check func(*http.Request)) *http.Client {
	return &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		check(r)
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}

func TestKakao(t *testing.T) {
	body := `{"documents":[{"title":"클린 코드","contents":"설명","url":"http://book.daum.net/x","isbn":"8966260950 9788966260959","datetime":"2013-12-24T00:00:00.000+09:00","authors":["로버트 C. 마틴"],"thumbnail":"https://search1.kakaocdn.net/t.jpg"},{"title":"","isbn":"1"}]}`
	c := &Kakao{key: "mock", http: mock(200, body, func(r *http.Request) {
		if r.URL.Host != "dapi.kakao.com" || r.Header.Get("Authorization") != "KakaoAK mock" {
			t.Fatal("bad request")
		}
	})}
	res, err := c.Search(t.Context(), "클린 코드")
	if err != nil || len(res) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	m := res[0]
	if m.SourceID != "9788966260959" || m.ReleaseDate != "2013-12-24" || m.Creators[0] != "로버트 C. 마틴" ||
		m.URL != "https://book.daum.net/x" || len(m.PosterURLs) != 1 || m.PageCount != 0 || m.Source != catalog.Kakao {
		t.Fatalf("%+v", m)
	}
	if _, err := c.Detail(t.Context(), "9788966260959"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Detail(t.Context(), "9780000000000"); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := c.Detail(t.Context(), "abc"); !errors.Is(err, catalog.ErrInvalidInput) {
		t.Fatal(err)
	}
}

func TestNaver(t *testing.T) {
	body := `{"items":[{"title":"<b>클린</b> 코드","link":"https://book.naver.com/b","image":"https://shopping-phinf.pstatic.net/a.jpg","author":"로버트^켄트","pubdate":"20131224","isbn":"8966260950 9788966260959","description":"a &amp; b"}]}`
	c := &Naver{id: "i", secret: "s", http: mock(200, body, func(r *http.Request) {
		if r.URL.Host != "openapi.naver.com" || r.Header.Get("X-Naver-Client-Id") != "i" || r.Header.Get("X-Naver-Client-Secret") != "s" {
			t.Fatal("bad request")
		}
	})}
	res, err := c.Search(t.Context(), "클린")
	if err != nil || len(res) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	m := res[0]
	if m.Title != "클린 코드" || m.ReleaseDate != "2013-12-24" || len(m.Creators) != 2 || m.Description != "a & b" || m.SourceID != "9788966260959" {
		t.Fatalf("%+v", m)
	}
	if _, err := c.Detail(t.Context(), "9788966260959"); err != nil {
		t.Fatal(err)
	}
}

func TestErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := (&Kakao{}).Search(ctx, "x"); !errors.Is(err, catalog.ErrNotConfigured) {
		t.Fatal(err)
	}
	if _, err := (&Naver{id: "i"}).Search(ctx, "x"); !errors.Is(err, catalog.ErrNotConfigured) {
		t.Fatal(err)
	}
	c := &Kakao{key: "secretkey", http: mock(401, "", func(*http.Request) {})}
	_, err := c.Search(ctx, "x")
	if !errors.Is(err, catalog.ErrUpstream) || strings.Contains(err.Error(), "secretkey") || strings.Contains(err.Error(), "dapi") {
		t.Fatal(err)
	}
	if _, err := c.Search(ctx, "  "); !errors.Is(err, catalog.ErrInvalidInput) {
		t.Fatal(err)
	}
	bad := &Naver{id: "i", secret: "s", http: mock(200, "{", func(*http.Request) {})}
	if _, err := bad.Search(ctx, "x"); !errors.Is(err, catalog.ErrUpstream) {
		t.Fatal(err)
	}
	cc, cancel := context.WithCancel(ctx)
	cancel()
	real := NewKakao()
	real.key = "k"
	if _, err := real.Search(cc, "x"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestKakaoCovers(t *testing.T) {
	got := kakaoCovers("https://search1.kakaocdn.net/thumb/R120x174.q85/?fname=http%3A%2F%2Ft1.daumcdn.net%2Flbook%2Fimage%2F5589697%3Ftimestamp%3D20240613143017")
	want := []string{
		"https://t1.daumcdn.net/lbook/image/5589697?timestamp=20240613143017",
		"https://search1.kakaocdn.net/thumb/R120x174.q85/?fname=http%3A%2F%2Ft1.daumcdn.net%2Flbook%2Fimage%2F5589697%3Ftimestamp%3D20240613143017",
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("covers = %q", got)
	}
	// An original on a host outside the image allowlist is not offered.
	got = kakaoCovers("https://search1.kakaocdn.net/thumb/R120x174/?fname=http%3A%2F%2Fexample.com%2Fa.jpg")
	if len(got) != 1 || got[0] != "https://search1.kakaocdn.net/thumb/R120x174/?fname=http%3A%2F%2Fexample.com%2Fa.jpg" {
		t.Fatalf("covers = %q", got)
	}
	if kakaoCovers("") != nil {
		t.Fatal("empty thumbnail produced covers")
	}
}
