package tmdb

import (
	"errors"
	"slices"
	"testing"

	"my-library/server/internal/media/catalog"
)

func TestPeople(t *testing.T) {
	c := screenClient(t, map[string]string{"/3/search/person": `{"results":[
		{"id":21684,"name":"봉준호","known_for_department":"Directing","profile_path":"/bong.jpg","popularity":3.7,"known_for":[{"title":"기생충"},{"name":"설국열차"},{}]},
		{"id":5,"name":" ","known_for_department":"Acting"},
		{"id":6,"name":"편집자","known_for_department":"Editing"}]}`})
	got, err := c.People(t.Context(), "봉준호")
	if err != nil || len(got) != 2 {
		t.Fatalf("people = %+v, %v", got, err)
	}
	if p := got[0]; p.ID != "21684" || p.Role != catalog.RoleDirector || p.Popularity != 3.7 ||
		!slices.Equal(p.KnownFor, []string{"기생충", "설국열차"}) || !slices.Equal(p.PhotoURLs, []string{"https://image.tmdb.org/t/p/w185/bong.jpg"}) {
		t.Fatalf("director = %+v", p)
	}
	if got[1].Role != "" || got[1].PhotoURLs != nil {
		t.Fatalf("other crew = %+v", got[1])
	}
}

func TestCreditedPersonTellsNamesApart(t *testing.T) {
	c := screenClient(t, map[string]string{
		"/3/movie/10": `{"id":10,"credits":{"crew":[{"id":1,"name":"김민희","job":"Editor"},{"id":2,"name":"감독","job":"Director"}],"cast":[{"id":3,"name":"김민희 "}]}}`,
		"/3/tv/7": `{"id":7,"created_by":[{"id":4,"name":"작가"}],"credits":{"cast":[{"id":5,"name":"시리즈 배우"}]},
			"season/2/credits":{"cast":[{"id":6,"name":"시즌 배우"}]}}`,
	})
	for _, tc := range []struct{ kind, id, name, want string }{
		{catalog.Movie, "10", "감독", "2"},
		{catalog.Movie, "10", "김민희", "3"}, // the actor the page lists, not the editor
		{catalog.Movie, "10", "없는 사람", ""},
		{catalog.TV, "7-s2", "작가", "4"},
		{catalog.TV, "7-s2", "시리즈 배우", "5"},
		{catalog.TV, "7-s2", "시즌 배우", "6"},
		{catalog.TV, "7", "작가", "4"},
	} {
		if got, err := c.CreditedPerson(t.Context(), tc.kind, tc.id, tc.name); err != nil || got != tc.want {
			t.Errorf("%s %s %q = %q, %v; want %q", tc.kind, tc.id, tc.name, got, err, tc.want)
		}
	}
	if _, err := c.CreditedPerson(t.Context(), catalog.Movie, "7-s2", "작가"); !errors.Is(err, catalog.ErrInvalidInput) {
		t.Fatalf("season of a movie: %v", err)
	}
}

func TestPersonListsEachWorkOnce(t *testing.T) {
	c := screenClient(t, map[string]string{"/3/person/9": `{"id":9,"name":"아무개","known_for_department":"Acting","combined_credits":{
		"crew":[
			{"id":1,"media_type":"movie","title":"각본만","job":"Screenplay","department":"Writing"},
			{"id":2,"media_type":"movie","title":"감독작","job":"Writer","department":"Writing"},
			{"id":2,"media_type":"movie","title":"감독작","job":"Director","department":"Directing"},
			{"id":3,"media_type":"tv","name":"만든 쇼","job":"Creator","department":"Creator"},
			{"id":4,"media_type":"movie","title":"제작만","job":"Producer","department":"Production"}],
		"cast":[
			{"id":2,"media_type":"movie","title":"감독작","character":"행인"},
			{"id":5,"media_type":"tv","name":"주연 드라마","character":"주인공","episode_count":16},
			{"id":6,"media_type":"tv","name":"토크쇼 손님","character":"Self","episode_count":1},
			{"id":7,"media_type":"tv","name":"진행하는 쇼","character":"Self - Host","episode_count":80},
			{"id":8,"media_type":"tv","name":"아직 모르는 회차","character":"형사"},
			{"id":9,"media_type":"movie","title":"지나간 역","character":"Cop (uncredited)"},
			{"id":10,"media_type":"movie","title":"성인물","adult":true},
			{"id":11,"media_type":"movie","title":""}]}}`})
	person, credits, err := c.Person(t.Context(), "9")
	if err != nil || person.Name != "아무개" || person.Role != catalog.RoleCast {
		t.Fatalf("person = %+v, %v", person, err)
	}
	var got []string
	for _, cr := range credits {
		line := cr.Type + " " + cr.Title + " " + cr.Role
		if cr.AsSelf {
			line += " self"
		}
		got = append(got, line)
	}
	want := []string{"movie 감독작 director", "tv 만든 쇼 creator", "movie 각본만 writer",
		"tv 주연 드라마 cast", "tv 진행하는 쇼 cast self", "tv 아직 모르는 회차 cast"}
	if !slices.Equal(got, want) {
		t.Fatalf("credits = %q", got)
	}
}
