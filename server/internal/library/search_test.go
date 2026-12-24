package library

import (
	"context"
	"fmt"
	"testing"

	"my-library/server/internal/db"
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

func TestFitWhileTyping(t *testing.T) {
	for _, c := range []struct {
		query, text string
		want        fit
	}{
		{"둠스", "어벤져스: 둠스데이", fitWords},
		{"둠스", "둠스데이: 지구 최후의 날", fitStart},
		{"어벤져스둠스데이", "어벤져스: 둠스데이", fitSame},
		{"어벤져스 둠", "어벤져스: 둠스데이", fitStart},
		{"어벤져스 둠", "닥터 둠 VS 어벤져스", fitWords},
		{"해리 비밀", "해리 포터와 비밀의 방", fitWords},
		{"해리 비", "해리 포터와 비밀의 방", fitWords},
		{"비 해리", "해리 포터와 비밀의 방", noFit},
		{"포터 둠", "해리 포터와 비밀의 방", noFit},
		{"강공", "서울 한강공원 산책", noFit},
		{"듄", "조도로브스키의 듄", fitWords},
		{"듄", "생방송 방과 후 듄듄", noFit},
		{"듄", "", noFit},
		{"!", "듄", noFit},
	} {
		if got := newMatcher(c.query).fit(c.text); got != c.want {
			t.Errorf("fit(%q, %q) = %d, want %d", c.query, c.text, got, c.want)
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
	got, _ := rankType(t.Context(), Providers{}, catalog.Movie, "듄",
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

func known(r catalog.SearchResult, popularity float64, votes int64) catalog.SearchResult {
	r.Popularity, r.Votes = popularity, votes
	return r
}

func TestRankTypePutsWellKnownWorksFirst(t *testing.T) {
	list := results(catalog.Movie, "둠스데이: 지구 최후의 날", "둠스데이 2014", "둠스데이: 최후의 날", "스톰 둠스데이", "어벤져스: 둠스데이")
	list[0], list[4] = known(list[0], 6, 2500), known(list[4], 1390, 1276)
	got, _ := rankType(t.Context(), Providers{}, catalog.Movie, "둠스", list)
	if shown := ids(got, false); fmt.Sprint(shown) != "[5 1 2 3]" {
		t.Fatalf("default = %v (well known first, then by title)", shown)
	}

	// Found by another name: listed when well known, left to more otherwise.
	list = results(catalog.Movie, "얼티메이트 어벤저스", "마블 퓨처 어벤져스", "어벤져스: 인피니티 워")
	list[0], list[1], list[2] = known(list[0], 4, 300), known(list[1], 4, 20), known(list[2], 90, 31000)
	got, _ = rankType(t.Context(), Providers{}, catalog.Movie, "어벤저스", list)
	if shown, more := ids(got, false), ids(got, true); fmt.Sprint(shown, more) != "[3 1] [2]" {
		t.Fatalf("other names = %v, more %v", shown, more)
	}
}

func TestRankTypeKeepsTheTypedTitleInView(t *testing.T) {
	for _, kind := range []string{catalog.Movie, catalog.TV} {
		list := results(kind, "스파이더", "스파이더맨: 노 웨이 홈", "스파이더맨: 홈커밍", "스파이더맨: 파 프롬 홈", "스파이더맨 2")
		for i := range list[1:] {
			list[i+1] = known(list[i+1], 300, 20000)
		}
		got, _ := rankType(t.Context(), Providers{Screen: &rankScreen{seasons: 3}}, kind, "스파이더", list)
		want := "[2 3 1 4]"
		if kind == catalog.TV {
			want = "[2-s2 2-s3 3 1]"
		}
		if shown := ids(got, false); fmt.Sprint(shown) != want {
			t.Fatalf("%s default = %v, want %s", kind, shown, want)
		}
	}
}

// tableScreen answers every query with one list per type.
type tableScreen struct {
	rankScreen
	byType map[string][]catalog.SearchResult
}

func (s *tableScreen) Search(_ context.Context, kind, _ string) ([]catalog.SearchResult, error) {
	return s.byType[kind], nil
}

type bookList []catalog.SearchResult

func (b bookList) Search(context.Context, string) ([]catalog.SearchResult, error) { return b, nil }

func (b bookList) Detail(context.Context, string) (catalog.Metadata, error) {
	return catalog.Metadata{}, catalog.ErrNotFound
}

func TestSearchPutsTheTypeWithTheBetterMatchFirst(t *testing.T) {
	conn, _ := openBannerDB(t)
	screen := &tableScreen{byType: map[string][]catalog.SearchResult{
		catalog.Movie: results(catalog.Movie, "흑백 소동"),
		catalog.TV:    results(catalog.TV, "흑백요리사"),
	}}
	book := results(catalog.Book, "흑백")
	book[0].Source = catalog.Kakao
	p := Providers{Screen: screen, Books: []BookSource{{catalog.Kakao, bookList(book)}}}
	order := func() string {
		res, err := Search(t.Context(), db.New(conn), p, "흑백", nil)
		if err != nil {
			t.Fatal(err)
		}
		var types []string
		for _, it := range res.Items {
			types = append(types, it.Type)
		}
		return fmt.Sprint(types)
	}
	if got := order(); got != "[movie tv book]" {
		t.Fatalf("equal matches = %s", got)
	}
	screen.byType[catalog.TV][0].Popularity = 60
	if got := order(); got != "[tv movie book]" {
		t.Fatalf("better known series = %s", got)
	}
}

func TestRankTypeExpandsOnlyTheMostRelevantSeries(t *testing.T) {
	screen := &rankScreen{seasons: 3}
	got, _ := rankType(t.Context(), Providers{Screen: screen}, catalog.TV, "데블스 플랜",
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
	got, _ = rankType(t.Context(), Providers{Screen: screen}, catalog.TV, "듄", results(catalog.TV, "생방송 방과 후 듄듄"))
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
	got, _ := rankType(t.Context(), Providers{}, catalog.Book, "한강", books)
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
	got, _ = rankType(t.Context(), Providers{}, catalog.Book, "한강", books)
	if shown := ids(got, false); fmt.Sprint(shown) != "[t1 a t2 c]" {
		t.Fatalf("default with exact titles = %v", shown)
	}
}

func TestRankTypeCapsCandidates(t *testing.T) {
	titles := make([]string, 30)
	for i := range titles {
		titles[i] = "듄"
	}
	if got, _ := rankType(t.Context(), Providers{}, catalog.Movie, "듄", results(catalog.Movie, titles...)); len(got) != maxCandidates || len(ids(got, false)) != defaultPerType {
		t.Fatalf("got %d items, %d shown", len(got), len(ids(got, false)))
	}
}
