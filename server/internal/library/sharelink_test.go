package library

import (
	"net/url"
	"testing"
)

func TestCleanShareTitle(t *testing.T) {
	for in, want := range map[string]struct {
		title        string
		year, season int64
	}{
		"오징어 게임 | 넷플릭스 공식 사이트":                           {title: "오징어 게임"},
		"Watch Squid Game | Netflix Official Site":       {title: "Squid Game"},
		"넷플릭스에서 「오징어 게임」 시청하기 https://www.netflix.com/x": {title: "오징어 게임"},
		"넷플릭스에서 오징어 게임 시즌 2 시청하기":                        {title: "오징어 게임", season: 2},
		"Dune: Part Two (2024) - IMDb":                   {title: "Dune: Part Two", year: 2024},
		"Mission: Impossible - Dead Reckoning | Netflix": {title: "Mission: Impossible - Dead Reckoning"},
		"티빙에서 환승연애 보기":                                   {title: "환승연애"},
		"Check out \"The Bear\" on Disney+":              {title: "The Bear"},
		"Severance — Apple TV+":                          {title: "Severance"},
		"왓챠피디아 - 영화, 책, TV 프로그램 추천 및 평가 서비스":             {title: "왓챠피디아 - 영화, 책, TV 프로그램 추천 및 평가 서비스"},
		"Netflix":                         {},
		"넷플릭스 공식 사이트":                     {},
		"https://www.netflix.com/title/1": {},
	} {
		h := shareHint{}
		got := cleanShareTitle(in, &h)
		if got != want.title || val(h.year) != want.year || val(h.season) != want.season {
			t.Errorf("%q -> %q (year %d, season %d), want %+v", in, got, val(h.year), val(h.season), want)
		}
	}
}

func val(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func TestParseTMDBURL(t *testing.T) {
	for raw, want := range map[string][2]string{
		"https://www.themoviedb.org/movie/438631-dune":             {"movie", "438631"},
		"https://themoviedb.org/movie/438631?language=ko":          {"movie", "438631"},
		"https://www.themoviedb.org/tv/1399-game-of-thrones":       {"tv", "1399"},
		"https://www.themoviedb.org/tv/1399/season/2":              {"tv", "1399-s2"},
		"https://www.themoviedb.org/tv/1399-x/season/02/episode/3": {"tv", "1399-s2"},
		"https://www.themoviedb.org/person/1":                      {},
		"https://www.themoviedb.org/movie/abc":                     {},
		"https://www.imdb.com/title/tt1/":                          {},
		"https://evil.example/movie/1":                             {},
	} {
		u, _ := url.Parse(raw)
		kind, id, ok := parseTMDBURL(u)
		if ok != (want[0] != "") || kind != want[0] || id != want[1] {
			t.Errorf("%s -> %s %s %v", raw, kind, id, ok)
		}
	}
}

func TestSplitShareAndSourceID(t *testing.T) {
	link, shared, err := splitShare("", "넷플릭스에서 오징어 게임 시청하기\nhttps://www.netflix.com/title/81040344?s=i&trkid=13747225&vlang=ko.")
	if err != nil || link == nil || link.String() != "https://www.netflix.com/title/81040344?s=i&trkid=13747225&vlang=ko" || shared != "넷플릭스에서 오징어 게임 시청하기" {
		t.Fatalf("%v %q %v", link, shared, err)
	}
	again, _, _ := splitShare("https://NETFLIX.com/title/81040344/?trkid=999&utm_source=x", "")
	if shareSourceID(link, "a") != shareSourceID(again, "b") {
		t.Fatal("tracking parameters changed the source id")
	}
	w1, _, _ := splitShare("https://www.wavve.com/player/vod?programid=A&contentid=1", "")
	w2, _, _ := splitShare("https://www.wavve.com/player/vod?contentid=2&programid=A", "")
	if shareSourceID(w1, "") == shareSourceID(w2, "") {
		t.Fatal("content ids in the query were dropped")
	}
	if id := shareSourceID(nil, "  제목   하나 "); id != shareSourceID(nil, "제목 하나") || len(id) != len("share-")+24 {
		t.Fatalf("text id %q", id)
	}
	if _, _, err := splitShare("not a link", ""); err == nil {
		t.Fatal("url field without a link accepted")
	}
	if link, shared, err := splitShare("", "그냥 제목"); link != nil || shared != "그냥 제목" || err != nil {
		t.Fatalf("text only: %v %q %v", link, shared, err)
	}
}
