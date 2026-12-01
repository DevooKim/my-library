package tmdb

import "testing"

func TestParseSeasonID(t *testing.T) {
	for id, want := range map[string]bool{"123-s2": true, "123-s0": false, "123": false, "a1-s2": false, "123-sx": false, "-s1": false} {
		if _, _, ok := parseSeasonID(id); ok != want {
			t.Errorf("parseSeasonID(%q) ok=%v, want %v", id, ok, want)
		}
	}
}

func TestSeasonList(t *testing.T) {
	w := work{ID: 7, Name: "데블스 플랜", PosterPath: "/series.jpg", Seasons: []season{
		{Number: 0, Name: "스페셜", EpisodeCount: 2},
		{Number: 1, AirDate: "2023-09-26", EpisodeCount: 10, PosterPath: "/s1.jpg"},
		{Number: 2, AirDate: "2025-05-06", EpisodeCount: 8},
	}}
	got := w.seasonList()
	if len(got) != 2 {
		t.Fatalf("got %d seasons, want 2 (specials skipped)", len(got))
	}
	if got[1].SourceID != "7-s2" || got[1].Title != "데블스 플랜 시즌 2" || got[1].EpisodeCount != 8 || got[1].ReleaseDate != "2025-05-06" {
		t.Errorf("season 2 = %+v", got[1])
	}
	if len(got[0].PosterURLs) != 2 || got[0].PosterURLs[0] != "https://image.tmdb.org/t/p/w780/s1.jpg" {
		t.Errorf("season 1 posters = %v", got[0].PosterURLs)
	}
	single := work{ID: 8, Name: "단막극", Seasons: []season{{Number: 1, EpisodeCount: 1}}}
	if s := single.seasonList(); len(s) != 1 || s[0].Title != "단막극" || s[0].SourceID != "8-s1" {
		t.Errorf("single season = %+v", s)
	}
}
