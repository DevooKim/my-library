package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"my-library/server/internal/library"
	"my-library/server/internal/media/catalog"
)

// personScreen knows one director. Another person has the same name.
type personScreen struct {
	localOnlyTestScreen
	people []catalog.Person
	fail   error
	asked  []string
}

func (f *personScreen) People(_ context.Context, query string) ([]catalog.Person, error) {
	f.asked = append(f.asked, "search "+query)
	if f.fail != nil {
		return nil, f.fail
	}
	return f.people, nil
}

func (f *personScreen) CreditedPerson(_ context.Context, kind, id, name string) (string, error) {
	f.asked = append(f.asked, "credits "+kind+":"+id)
	switch {
	case f.fail != nil:
		return "", f.fail
	case id == "404":
		return "", catalog.ErrNotFound
	case name == "봉준호":
		return "21684", nil
	}
	return "", nil
}

func (f *personScreen) Person(_ context.Context, id string) (catalog.Person, []catalog.Credit, error) {
	f.asked = append(f.asked, "person "+id)
	movie := func(id, title string, popularity float64) catalog.Metadata {
		return catalog.Metadata{Type: catalog.Movie, Source: catalog.TMDB, SourceID: id, Title: title, Popularity: popularity, Description: "줄거리"}
	}
	return catalog.Person{ID: id, Name: "봉준호", Role: catalog.RoleDirector}, []catalog.Credit{
		{Metadata: movie("1", "덜 알려진 영화", 1), Role: catalog.RoleDirector},
		{Metadata: catalog.Metadata{Type: catalog.TV, Source: catalog.TMDB, SourceID: "7", Title: "유명한 예능", Popularity: 60}, Role: catalog.RoleCast, AsSelf: true},
		{Metadata: movie("496243", "기생충", 50), Role: catalog.RoleDirector},
	}, f.fail
}

type authorBooks struct{ fakeBooks }

func (authorBooks) ByAuthor(_ context.Context, name string) ([]catalog.SearchResult, bool, error) {
	book := func(id, title string, creators ...string) catalog.SearchResult {
		return catalog.SearchResult{Type: catalog.Book, Source: catalog.Kakao, SourceID: id, Title: title, Creators: creators}
	}
	switch name {
	case "한강", "한 강":
		return []catalog.SearchResult{
			book("9788936434120", "소년이 온다", "한강"),
			book("9788954682152", "위대한 번역서", "다른 작가"),
			book("9788936434595", "채식주의자", "한강"),
			book("9788936433598", "채식주의자(양장)", "한강", "그린이"),
		}, true, nil
	case "아이언":
		return []catalog.SearchResult{book("9788900000100", "투자 전략", "아이언")}, false, nil
	}
	return nil, false, nil
}

func (h *harness) person(query url.Values) library.PersonWorks {
	h.t.Helper()
	var out library.PersonWorks
	if err := json.Unmarshal(h.do("GET", "/api/catalog/person?"+query.Encode(), "", 200), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func personTitles(w library.PersonWorks) string {
	var out []string
	for _, it := range w.Items {
		title := it.Title + "/" + it.Role
		if it.WorkID != nil {
			title += "*"
		}
		out = append(out, title)
	}
	return fmt.Sprint(out)
}

func TestPersonWorksAPI(t *testing.T) {
	screen := &personScreen{localOnlyTestScreen: localOnlyTestScreen{details: map[string]catalog.Metadata{
		"tv:7-s2": {Type: catalog.TV, Source: catalog.TMDB, SourceID: "7-s2", Title: "유명한 예능 시즌 2"},
	}}, people: []catalog.Person{{ID: "99", Name: "봉준호"}}}
	h := newSeriesHarness(t, library.Providers{Screen: screen, Books: []library.BookSource{{Source: catalog.Kakao, Client: authorBooks{}}}})
	if got := h.register(`{"type":"tv","source":"tmdb","sourceId":"7-s2"}`, 201).Work.SourceID; got != "7-s2" {
		t.Fatalf("sourceId = %q", got)
	}

	// Named on a work: its credits decide who it is, not the name search. The host's show is better
	// known than the film nobody saw, but not than the director's best film; its season is recorded.
	got := h.person(url.Values{"type": {"screen"}, "name": {"봉준호"}, "work": {"movie:496243"}})
	if personTitles(got) != "[기생충/director 유명한 예능/cast* 덜 알려진 영화/director]" || got.Role != "director" || got.More || got.Items[0].Description != nil {
		t.Fatalf("works = %s %+v", personTitles(got), got)
	}
	if fmt.Sprint(screen.asked) != "[credits movie:496243 person 21684]" {
		t.Fatalf("asked %v", screen.asked)
	}

	for query, want := range map[string]string{
		"type=screen&name=%EB%B4%89%EC%A4%80%ED%98%B8&id=5":             "[person 5]",                                   // picked in a search
		"type=screen&name=%EB%B4%89%EC%A4%80%ED%98%B8":                  "[search 봉준호 person 99]",                       // a manual work has no credits
		"type=screen&name=%EB%B4%89%EC%A4%80%ED%98%B8&work=tv:404":      "[credits tv:404 search 봉준호 person 99]",        // gone from TMDB
		"type=screen&name=Bong&work=movie:496243":                       "[credits movie:496243 search Bong person 99]", // listed with another spelling
		"type=screen&name=%EB%B4%89%EC%A4%80%ED%98%B8&work=tv:93405-s2": "[credits tv:93405-s2 person 21684]",
	} {
		screen.asked = nil
		h.do("GET", "/api/catalog/person?"+query, "", 200)
		if fmt.Sprint(screen.asked) != want {
			t.Errorf("%s asked %v, want %s", query, screen.asked, want)
		}
	}

	// Nobody of that name is an empty answer; a failing provider is an error.
	screen.people = nil
	if got := h.person(url.Values{"type": {"screen"}, "name": {"없는 사람"}}); got.Name != "없는 사람" || len(got.Items) != 0 {
		t.Fatalf("unknown = %+v", got)
	}
	screen.fail = catalog.ErrUpstream
	h.do("GET", "/api/catalog/person?type=screen&name=x&id=5", "", 502)
	screen.fail = catalog.ErrNotConfigured
	h.do("GET", "/api/catalog/person?type=screen&name=x&work=movie:1", "", 503)
	h.do("GET", "/api/catalog/person?type=screen&name=x&work=movie:../1", "", 422)
	h.do("GET", "/api/catalog/person?type=youtube&name=x", "", 422)
	h.do("GET", "/api/catalog/person?type=screen", "", 422)

	// Books: only the author's own, one per title, and the edition in the library if there is one.
	h.register(`{"type":"book","source":"kakao","sourceId":"9788936433598"}`, 201)
	got = h.person(url.Values{"type": {"book"}, "name": {"한강"}})
	if personTitles(got) != "[소년이 온다/writer 채식주의자(양장)/writer*]" || !got.More {
		t.Fatalf("books = %s %+v", personTitles(got), got)
	}
}

func TestPersonWithoutClientIsNotConfigured(t *testing.T) {
	h := newHarness(t) // neither fake looks people up
	h.do("GET", "/api/catalog/person?type=screen&name=x", "", 503)
	h.do("GET", "/api/catalog/person?type=book&name=x", "", 503)
}

func TestSearchFindsPeople(t *testing.T) {
	screen := &personScreen{people: []catalog.Person{
		{ID: "1", Name: "한강우", Popularity: 0.3},                             // part of a name, little known
		{ID: "2", Name: "한강", Popularity: 0.16, Role: "writer"},             // the name, little known
		{ID: "3", Name: "한 강", Popularity: 0.01},                            // the name, unknown
		{ID: "4", Name: "Han", Popularity: 9, KnownFor: []string{"유명한 영화"}}, // another name, well known
	}}
	h := newSeriesHarness(t, library.Providers{Screen: screen, Books: []library.BookSource{{Source: catalog.Kakao, Client: authorBooks{}}}})
	search := func(query string) library.SearchResult {
		var out library.SearchResult
		if err := json.Unmarshal(h.do("GET", "/api/search?"+query, "", 200), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	people := func(query string) string {
		var out []string
		for _, p := range search(query).People {
			out = append(out, fmt.Sprint(p.Type, " ", p.Name, " ", p.ID, p.KnownFor))
		}
		return fmt.Sprint(out)
	}
	// An author TMDB has heard of comes first, spelled as in the books, then the best known.
	if got := people("q=" + url.QueryEscape("한 강")); got != "[book 한강 [소년이 온다 채식주의자] screen Han 4[유명한 영화] screen 한강 2[]]" {
		t.Fatalf("people = %s", got)
	}
	if !search("types=person&q=" + url.QueryEscape("한강")).PeopleFirst {
		t.Fatal("a well-known full name must put people first")
	}
	// A pen name is listed, but does not go before the titles that start with the same word.
	screen.people = nil
	if got := search("types=person&q=" + url.QueryEscape("아이언")); len(got.People) != 1 || got.PeopleFirst {
		t.Fatalf("pen name = %+v", got)
	}
	// Asking for works only looks nobody up.
	screen.asked = nil
	if got := search("types=movie,book&q=x"); len(got.People) != 0 || got.People == nil || len(screen.asked) != 0 {
		t.Fatalf("works only = %+v, asked %v", got.People, screen.asked)
	}
	// A failed lookup leaves people out without a failure of its own.
	screen.fail = catalog.ErrUpstream
	if got := search("types=person&q=x"); len(got.People) != 0 || len(got.Failures) != 0 {
		t.Fatalf("failed lookup = %+v", got)
	}
}
