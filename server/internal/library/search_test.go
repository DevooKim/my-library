package library

import (
	"context"
	"fmt"
	"testing"

	"my-library/server/internal/media/catalog"
)

func TestRelevanceScore(t *testing.T) {
	for _, c := range []struct {
		query, text string
		want        int
	}{
		{"듄", "듄", 3},
		{"듄", "듄: 파트 2", 2},
		{"듄", "듄 1", 2},
		{"듄", "생방송 방과 후 듄듄", 0},
		{"듄", "Dune", 0},
		{"dune", "Dune: Part Two", 2},
		{"해리포터", "해리 포터와 마법사의 돌", 2},
		{"해리 포터 비밀의 방", "해리 포터와 비밀의 방", 1},
		{"데블스 플랜", "데블스 플랜", 3},
		{"데블스플랜", "데블스 플랜: 데스룸", 2},
		{"한강", "한강", 3},
		{"한강", "한강의 기적", 2},
		{"한강", "한강블루스", 2},
		{"한강", "서울 한강공원 산책", 0},
		{"한강", "채식주의자", 0},
		{"", "듄", 0},
	} {
		if got := newMatcher(c.query).score(c.text); got != c.want {
			t.Errorf("score(%q, %q) = %d, want %d", c.query, c.text, got, c.want)
		}
	}
}

type rankScreen struct {
	seasons int
	asked   []string
}

func (s *rankScreen) Search(context.Context, string, string) ([]catalog.SearchResult, error) {
	return nil, nil
}

func (s *rankScreen) Seasons(_ context.Context, id string) ([]catalog.SearchResult, error) {
	s.asked = append(s.asked, id)
	out := make([]catalog.SearchResult, s.seasons)
	for i := range out {
		out[i] = catalog.SearchResult{Type: catalog.TV, Source: catalog.TMDB, SourceID: fmt.Sprintf("%s-s%d", id, i+1), Title: fmt.Sprintf("시즌 %d", i+1)}
	}
	return out, nil
}

func (s *rankScreen) Detail(context.Context, string, string) (catalog.Metadata, error) {
	return catalog.Metadata{}, catalog.ErrNotFound
}

func results(kind string, titles ...string) []catalog.SearchResult {
	out := make([]catalog.SearchResult, len(titles))
	for i, title := range titles {
		out[i] = catalog.SearchResult{Type: kind, Source: catalog.TMDB, SourceID: fmt.Sprint(i + 1), Title: title}
	}
	return out
}

func ids(items []SearchItem, more bool) []string {
	var out []string
	for _, it := range items {
		if it.More == more {
			out = append(out, it.SourceID)
		}
	}
	return out
}

func TestRankTypeLimitsAndRelevance(t *testing.T) {
	got := rankType(t.Context(), Providers{}, catalog.Movie, "듄",
		results(catalog.Movie, "듄듄", "듄: 파트 2", "듄", "Dune Drifter", "듄: 파트 3", "듄 메시아", "듄의 아이들"))
	if shown := ids(got, false); fmt.Sprint(shown) != "[3 2 5 6]" {
		t.Fatalf("default = %v (exact first, then provider order, max 4)", shown)
	}
	if more := ids(got, true); fmt.Sprint(more) != "[7 1 4]" {
		t.Fatalf("more = %v (relevant overflow first, unrelated last)", more)
	}
	if got[0].More || !got[len(got)-1].More {
		t.Fatal("default items must come before more items")
	}
}

func TestRankTypeExpandsOnlyTheMostRelevantSeries(t *testing.T) {
	screen := &rankScreen{seasons: 3}
	got := rankType(t.Context(), Providers{Screen: screen}, catalog.TV, "데블스 플랜",
		results(catalog.TV, "데블스 플랜", "데블스 플랜 비하인드", "악마의 계획"))
	if fmt.Sprint(screen.asked) != "[1]" {
		t.Fatalf("expanded %v, want only the top series", screen.asked)
	}
	if shown := ids(got, false); fmt.Sprint(shown) != "[1-s2 1-s3 2]" {
		t.Fatalf("default = %v (latest two seasons, then other relevant series)", shown)
	}
	if more := ids(got, true); fmt.Sprint(more) != "[1-s1 3]" {
		t.Fatalf("more = %v", more)
	}
	// Nothing relevant: no series is expanded and everything waits behind 더 보기.
	screen.asked = nil
	got = rankType(t.Context(), Providers{Screen: screen}, catalog.TV, "듄", results(catalog.TV, "생방송 방과 후 듄듄"))
	if len(screen.asked) != 0 || len(ids(got, false)) != 0 || len(ids(got, true)) != 1 {
		t.Fatalf("unrelated = %+v, asked %v", got, screen.asked)
	}
}

func TestRankTypeUsesBookAuthors(t *testing.T) {
	books := []catalog.SearchResult{
		{Type: catalog.Book, Source: catalog.Kakao, SourceID: "a", Title: "채식주의자", Creators: []string{"한강"}},
		{Type: catalog.Book, Source: catalog.Kakao, SourceID: "b", Title: "한강의 기적"},
		{Type: catalog.Book, Source: catalog.Kakao, SourceID: "c", Title: "흰", Creators: []string{"한강"}},
		{Type: catalog.Book, Source: catalog.Kakao, SourceID: "d", Title: "여행 안내", Creators: []string{"김한강물"}},
	}
	got := rankType(t.Context(), Providers{}, catalog.Book, "한강", books)
	if shown := ids(got, false); fmt.Sprint(shown) != "[b a c]" {
		t.Fatalf("default = %v (author matches kept)", shown)
	}
	if more := ids(got, true); fmt.Sprint(more) != "[d]" {
		t.Fatalf("more = %v", more)
	}
	// Exact titles do not crowd out the author's books: the two kinds alternate.
	for i, id := range []string{"t1", "t2", "t3", "t4"} {
		books = append(books, catalog.SearchResult{Type: catalog.Book, Source: catalog.Kakao, SourceID: id, Title: "한강", Creators: []string{fmt.Sprint("저자", i)}})
	}
	got = rankType(t.Context(), Providers{}, catalog.Book, "한강", books)
	if shown := ids(got, false); fmt.Sprint(shown) != "[t1 a t2 c]" {
		t.Fatalf("default with exact titles = %v", shown)
	}
}

func TestRankTypeCapsCandidates(t *testing.T) {
	titles := make([]string, 30)
	for i := range titles {
		titles[i] = "듄"
	}
	if got := rankType(t.Context(), Providers{}, catalog.Movie, "듄", results(catalog.Movie, titles...)); len(got) != maxCandidates || len(ids(got, false)) != defaultPerType {
		t.Fatalf("got %d items, %d shown", len(got), len(ids(got, false)))
	}
}
