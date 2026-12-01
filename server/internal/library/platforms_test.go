package library

import "testing"

func TestMatchPlatform(t *testing.T) {
	for _, tc := range []struct {
		name     string
		flatrate bool
		key      string
	}{
		{"Netflix", false, "netflix"}, {"Netflix basic with Ads", true, "netflix"}, {"Netflix Standard with Ads", false, "netflix"},
		{"넷플릭스", false, "netflix"}, {"TVING", true, "tving"}, {"Tving", false, "tving"}, {"Coupang Play", true, "coupangplay"},
		{"wavve", true, "wavve"}, {"Wavve", false, "wavve"}, {"Disney Plus", true, "disneyplus"}, {"Disney+", false, "disneyplus"},
		{"Watcha", true, "watcha"}, {"Apple TV Plus", false, "appletvplus"}, {"Apple TV+", false, "appletvplus"},
		// Apple's store shares the name; only a subscription (flatrate) entry counts.
		{"Apple TV", true, "appletvplus"}, {"Apple TV", false, ""},
		{"Netflix Kids", true, ""}, {"Disney Plus Hotstar", true, ""}, {"Laftel", true, ""}, {"", true, ""},
	} {
		def, _, ok := matchPlatform(tc.name, tc.flatrate)
		if got := map[bool]string{true: def.key}[ok]; got != tc.key {
			t.Errorf("%q flatrate=%v = %q, want %q", tc.name, tc.flatrate, got, tc.key)
		}
	}
	if _, plain, _ := matchPlatform("Netflix", false); true {
		_, tier, _ := matchPlatform("Netflix basic with Ads", false)
		if plain >= tier {
			t.Fatal("the plain service must rank before its ad tier")
		}
	}
	if PlatformKey("넷플릭스") != "netflix" || PlatformKey("동네 비디오") != "" || PlatformKey("극장") != TheaterKey {
		t.Fatal("PlatformKey")
	}
}
