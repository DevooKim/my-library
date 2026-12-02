package library

import (
	"strings"
	"unicode"
)

// Platform is one fixed choice for "어디서 봤나요". Name is the value stored in
// entries.platform and rounds.platform, so it must never change.
type Platform struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	// LogoURL is the locally stored TMDB logo, once downloaded. Theater has none.
	LogoURL *string `json:"logoUrl,omitempty"`
	Theater bool    `json:"theater,omitempty" doc:"The cinema choice; shown with an icon instead of a logo."`
}

type platformDef struct {
	key, name string
	// aliases are normalized names in preference order; a TMDB provider whose
	// normalized name equals one (or is one plus an ad-tier suffix) is this service.
	aliases []string
}

// platformDefs is the fixed list, in display order.
var platformDefs = []platformDef{
	{"netflix", "넷플릭스", []string{"netflix", "넷플릭스"}},
	{"tving", "티빙", []string{"tving", "티빙"}},
	{"coupangplay", "쿠팡플레이", []string{"coupangplay", "쿠팡플레이"}},
	{"wavve", "웨이브", []string{"wavve", "웨이브"}},
	{"disneyplus", "디즈니+", []string{"disneyplus", "disney+", "디즈니플러스", "디즈니+"}},
	{"watcha", "왓챠", []string{"watcha", "왓챠"}},
	// "Apple TV" alone is also Apple's store (rent/buy); it only counts as Apple
	// TV+ among flatrate results, where the store never appears.
	{"appletvplus", "Apple TV+", []string{"appletvplus", "appletv+", "애플tv+", "appletv"}},
	{"theater", "극장", nil},
}

// TheaterKey is the platform without a provider.
const TheaterKey = "theater"

// normalizeProvider lowercases and drops spaces and punctuation other than '+'.
func normalizeProvider(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '+' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// adTier reports a plan suffix TMDB lists separately, e.g. "basic with Ads".
func adTier(rest string) bool { return strings.HasSuffix(rest, "withads") }

// matchPlatform returns the fixed platform a TMDB provider name belongs to and
// the alias rank (lower is a better match). flatrate allows the bare "Apple TV".
func matchPlatform(providerName string, flatrate bool) (platformDef, int, bool) {
	n := normalizeProvider(providerName)
	for _, p := range platformDefs {
		for rank, alias := range p.aliases {
			if alias == "appletv" && !flatrate {
				continue
			}
			rest, ok := strings.CutPrefix(n, alias)
			if ok && (rest == "" || adTier(rest)) {
				if rest != "" {
					rank += len(p.aliases) // a plain name beats an ad tier
				}
				return p, rank, true
			}
		}
	}
	return platformDef{}, 0, false
}

// SplitStoredPlatforms splits a multi-select value joined in display order.
// A name without a comma stays one value, including older free text.
func SplitStoredPlatforms(stored string) []string {
	if stored == "" {
		return nil
	}
	parts := strings.Split(stored, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// PlatformKey maps a stored entries.platform value to its fixed platform key,
// or "" for a value typed in before the list was fixed.
func PlatformKey(name string) string {
	for _, p := range platformDefs {
		if p.name == name {
			return p.key
		}
	}
	return ""
}
