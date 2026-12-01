package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/linkmeta"
	"my-library/server/internal/media/youtube"
)

// Share link limits.
const (
	ShareLinkMaxRunes = 2000
	shareTitleRunes   = 200
	shareTextRunes    = 1000
	sharePageRunes    = 500
)

// ShareLinkLLMBudget bounds the optional title normalization (both attempts).
// A variable for tests.
var ShareLinkLLMBudget = 8 * time.Second

// ErrShareLinkUnresolved means neither a title nor a usable link was found.
var ErrShareLinkUnresolved = fmt.Errorf("%w: no title or link in the shared text", ErrInvalidRegistration)

// How a shared link was resolved.
const (
	MatchedYouTube       = "youtube"
	MatchedTMDBURL       = "tmdb_url"
	MatchedMetadataFetch = "metadata_fetch"
	MatchedLLMSearch     = "llm_search"
	MatchedTextSearch    = "text_search"
	MatchedManual        = "manual"
)

// LinkFetcher reads a shared page's title. The production implementation is
// linkmeta.Fetcher (allowlisted HTTPS hosts and public IPs only).
type LinkFetcher interface {
	Fetch(ctx context.Context, rawURL string) (linkmeta.Metadata, error)
}

// ShareLinkRequest registers a work from a share sheet: a link, the text
// around it, or both. The record fields follow RegisterRequest.
type ShareLinkRequest struct {
	Input    *string `json:"input,omitempty" maxLength:"2000" doc:"Share sheet text with a link, as sent. Never logged or stored."`
	URL      *string `json:"url,omitempty" maxLength:"2000" doc:"The shared http(s) link. One of url or input is required."`
	Title    *string `json:"title,omitempty" maxLength:"300" pattern:"^[^\\r\\n]*$" doc:"Title to use instead of reading the page."`
	Rating   *int64  `json:"rating,omitempty" minimum:"1" maximum:"10"`
	Review   *string `json:"review,omitempty" maxLength:"1000" pattern:"^[^\\r\\n]*$"`
	Status   *string `json:"status,omitempty" enum:"wishlist,in_progress,done,dropped" doc:"Defaults to done with a rating, wishlist without."`
	Platform *string `json:"platform,omitempty" maxLength:"40" pattern:"^[^\\r\\n]*$" doc:"Where it was watched. Empty uses the platform detected from the link."`
}

// ShareLinkResult is the registration and how the link was resolved.
type ShareLinkResult struct {
	Registration
	MatchedBy        string
	DetectedPlatform *string
}

// ShareLinks resolves shared links into registrations.
type ShareLinks struct {
	Registrar *Registrar
	Providers Providers
	Fetcher   LinkFetcher // nil skips page reads
	LLM       *llm.Client // nil reads as disabled
}

// shareHint is what is known about the shared work before matching.
type shareHint struct {
	title, originalTitle string
	kind                 string // movie, tv or ""
	year, season         *int64
	platform             string
	by                   string
}

var (
	sharePrompt = llm.MustPrompt("share_link", 1)
	shareSchema = llm.MustSchema("share_link", `{
		"type": "object",
		"properties": {
			"title": {"type": ["string", "null"], "maxLength": 200},
			"originalTitle": {"type": ["string", "null"], "maxLength": 200},
			"type": {"type": ["string", "null"], "enum": ["movie", "tv", null]},
			"year": {"type": ["integer", "null"], "minimum": 1870, "maximum": 2100},
			"season": {"type": ["integer", "null"], "minimum": 0, "maximum": 999},
			"platform": {"type": ["string", "null"], "enum": ["넷플릭스", "티빙", "쿠팡플레이", "웨이브", "디즈니+", "왓챠", "Apple TV+", null]}
		},
		"required": ["title", "originalTitle", "type", "year", "season", "platform"],
		"additionalProperties": false
	}`)
)

type shareExtract struct {
	Title         *string `json:"title"`
	OriginalTitle *string `json:"originalTitle"`
	Type          *string `json:"type"`
	Year          *int64  `json:"year"`
	Season        *int64  `json:"season"`
	Platform      *string `json:"platform"`
}

// Register resolves the link and registers its work. A work already in the
// library is returned unchanged (Created false). Shared text, reviews and page
// text are never logged.
func (s *ShareLinks) Register(ctx context.Context, req ShareLinkRequest) (ShareLinkResult, error) {
	input, rawURL := strings.TrimSpace(deref(req.Input)), strings.TrimSpace(deref(req.URL))
	if input == "" && rawURL == "" {
		return ShareLinkResult{}, ErrShareLinkUnresolved
	}
	if utf8.RuneCountInString(input) > ShareLinkMaxRunes || utf8.RuneCountInString(rawURL) > ShareLinkMaxRunes {
		return ShareLinkResult{}, fmt.Errorf("%w: shared text too long", ErrInvalidRegistration)
	}
	link, shared, err := splitShare(rawURL, input)
	if err != nil {
		return ShareLinkResult{}, err
	}
	callerPlatform, err := CleanPlatform(req.Platform)
	if err != nil {
		return ShareLinkResult{}, err
	}
	base := RegisterRequest{Rating: req.Rating, Review: req.Review, Status: req.Status, Platform: callerPlatform}

	if link != nil {
		if id, err := youtube.ParseURL(link.String()); err == nil {
			r := base
			r.Type, r.Source, r.SourceID = catalog.YouTube, catalog.YouTube, id
			reg, err := s.Registrar.Register(ctx, r)
			return ShareLinkResult{Registration: reg, MatchedBy: MatchedYouTube}, err
		}
		if kind, id, ok := parseTMDBURL(link); ok {
			r := base
			r.Type, r.Source, r.SourceID = kind, catalog.TMDB, id
			reg, err := s.Registrar.Register(ctx, r)
			return ShareLinkResult{Registration: reg, MatchedBy: MatchedTMDBURL}, err
		}
	}

	hint := s.hint(ctx, link, shared, strings.TrimSpace(deref(req.Title)))
	out := ShareLinkResult{}
	if hint.platform != "" {
		p := hint.platform
		out.DetectedPlatform = &p
	}
	if base.Platform == nil {
		base.Platform = out.DetectedPlatform
	}
	if hint.title == "" {
		return out, ErrShareLinkUnresolved
	}

	if item, err := s.match(ctx, hint); err != nil {
		return out, err
	} else if item != nil {
		r := base
		r.Type, r.Source, r.SourceID = item.Type, item.Source, item.SourceID
		reg, err := s.Registrar.Register(ctx, r)
		switch {
		case err == nil:
			out.Registration, out.MatchedBy = reg, hint.by
			return out, nil
		case !errors.Is(err, ErrProviderMissing) && !errors.Is(err, ErrProviderNotFound) && !errors.Is(err, ErrProviderFailed):
			return out, err
		}
		// The provider failed after matching: keep the record as a manual work.
	}

	r := base
	r.Type, r.Source = hint.kind, "manual"
	if r.Type == "" {
		r.Type = catalog.Movie
	}
	r.SourceID = shareSourceID(link, input)
	r.Manual = &ManualWork{Title: hint.title}
	if hint.originalTitle != "" && hint.originalTitle != hint.title {
		ot := hint.originalTitle
		r.Manual.OriginalTitle = &ot
	}
	reg, err := s.Registrar.Register(ctx, r)
	out.Registration, out.MatchedBy = reg, MatchedManual
	return out, err
}

// hint gathers the title from the caller, the page and the optional LLM, in
// that order of trust, plus the platform the link's host belongs to.
func (s *ShareLinks) hint(ctx context.Context, link *url.URL, shared, title string) shareHint {
	h := shareHint{}
	if link != nil {
		h.platform = ottPlatform(link.Hostname())
	}
	if title != "" {
		h.title, h.by = cleanShareTitle(title, &h), MatchedTextSearch
		if h.title == "" {
			h.title = shareClip(strings.Join(strings.Fields(title), " "), shareTitleRunes)
		}
		return h
	}
	var page linkmeta.Metadata
	if link != nil && s.Fetcher != nil && linkmeta.Allowed(link) {
		if m, err := s.Fetcher.Fetch(ctx, link.String()); err == nil {
			page = m
		} // a failed read is not fatal: the text and link still count
	}
	switch strings.ToLower(page.OGType) {
	case "video.movie":
		h.kind = catalog.Movie
	case "video.tv_show", "video.episode", "video.tv":
		h.kind = catalog.TV
	}

	if got, ok := s.normalize(ctx, link, shared, page); ok {
		h.title, h.by = got.title, MatchedLLMSearch
		h.originalTitle, h.year, h.season = got.originalTitle, got.year, got.season
		if got.kind != "" {
			h.kind = got.kind
		}
		if h.platform == "" {
			h.platform = got.platform
		}
		return h
	}
	for _, c := range []string{page.OGTitle, page.Title} {
		if t := cleanShareTitle(c, &h); t != "" {
			h.title, h.by = t, MatchedMetadataFetch
			return h
		}
	}
	if t := cleanShareTitle(shared, &h); t != "" {
		h.title, h.by = t, MatchedTextSearch
	}
	return h
}

// normalize asks the fast model for the title. Disabled, unconfigured,
// failed or timed-out calls fall back to the deterministic cleanup.
func (s *ShareLinks) normalize(ctx context.Context, link *url.URL, shared string, page linkmeta.Metadata) (shareHint, bool) {
	if st := s.LLM.Status(); !st.Enabled || !st.Configured {
		return shareHint{}, false
	}
	in := map[string]string{
		"urlHost": "", "urlPath": "", "sharedText": shareClip(shared, shareTextRunes),
		"pageTitle": shareClip(firstNonEmpty(page.OGTitle, page.Title), sharePageRunes), "pageDescription": shareClip(page.OGDescription, sharePageRunes),
	}
	if link != nil {
		in["urlHost"], in["urlPath"] = linkmeta.NormalizeHost(link.Hostname()), shareClip(link.EscapedPath(), sharePageRunes)
	}
	if in["sharedText"] == "" && in["pageTitle"] == "" && in["pageDescription"] == "" && in["urlPath"] == "" {
		return shareHint{}, false
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return shareHint{}, false
	}
	lctx, cancel := context.WithTimeout(ctx, ShareLinkLLMBudget)
	defer cancel()
	got, _, err := llm.Decode[shareExtract](lctx, s.LLM, llm.Request{
		Prompt: sharePrompt, Profile: llm.Fast, Schema: shareSchema, Input: string(raw), Timeout: ShareLinkLLMBudget,
	}, nil)
	if err != nil || got.Title == nil {
		return shareHint{}, false
	}
	h := shareHint{year: got.Year, season: got.Season}
	if h.title = cleanShareTitle(*got.Title, &h); h.title == "" {
		return shareHint{}, false
	}
	if got.OriginalTitle != nil {
		h.originalTitle = shareClip(strings.Join(strings.Fields(*got.OriginalTitle), " "), shareTitleRunes)
	}
	if got.Type != nil {
		h.kind = *got.Type
	}
	if got.Platform != nil && PlatformKey(*got.Platform) != "" && *got.Platform != "극장" {
		h.platform = *got.Platform
	}
	return h, true
}

// match runs the regular movie and TV search with the title (then the
// original title) and returns the best relevant result, or nil.
func (s *ShareLinks) match(ctx context.Context, h shareHint) (*SearchItem, error) {
	types := []string{catalog.Movie, catalog.TV}
	if h.kind != "" {
		types = []string{h.kind}
	}
	q := db.New(s.Registrar.DB)
	for _, title := range []string{h.title, h.originalTitle} {
		if title == "" {
			continue
		}
		res, err := Search(ctx, q, s.Providers, title, types)
		if err != nil {
			return nil, fmt.Errorf("share link match: %w", err)
		}
		it := QuickParseItem{Title: title, Year: h.year}
		pickMatch(&it, res.Items)
		if it.Matched == nil {
			continue
		}
		m := *it.Matched
		if m.Type == catalog.TV {
			// A season hint picks that season; otherwise the series itself.
			series, _, _ := strings.Cut(m.SourceID, "-s")
			m.SourceID = series
			if h.season != nil {
				want := series + "-s" + strconv.FormatInt(*h.season, 10)
				if i := slices.IndexFunc(res.Items, func(x SearchItem) bool { return x.Type == catalog.TV && x.SourceID == want }); i >= 0 {
					m = res.Items[i]
				}
			}
		}
		return &m, nil
	}
	return nil, nil
}

var linkInText = regexp.MustCompile(`(?i)https?://[^\s<>"'“”‘’「」『』《》〈〉]+`)

// splitShare finds the first http(s) link in url (or else in input) and the
// share text around it. A url field without a valid link is an error; input
// may be text only.
func splitShare(rawURL, input string) (*url.URL, string, error) {
	shared := strings.Join(strings.Fields(linkInText.ReplaceAllString(input, " ")), " ")
	src := rawURL
	if src == "" {
		src = input
	}
	found := strings.TrimRight(linkInText.FindString(src), ".,;:!?)]}…。、")
	u, err := url.Parse(found)
	if found == "" || err != nil || u.Host == "" || u.User != nil {
		if rawURL != "" {
			return nil, "", fmt.Errorf("%w: url is not an http(s) link", ErrInvalidRegistration)
		}
		return nil, shared, nil
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = linkmeta.NormalizeHost(u.Host)
	return u, shared, nil
}

var tmdbPath = regexp.MustCompile(`^/(?:[a-z]{2}(?:-[A-Za-z]{2})?/)?(movie|tv)/(\d{1,10})(?:-[^/]*)?(?:/season/(\d{1,3}))?(?:/.*)?$`)

// parseTMDBURL maps themoviedb.org movie, TV and TV season pages to a
// registration (seasons use the <series>-s<season> ID from search).
func parseTMDBURL(u *url.URL) (kind, id string, ok bool) {
	if !linkmeta.HostMatches(u.Hostname(), "themoviedb.org") {
		return "", "", false
	}
	m := tmdbPath.FindStringSubmatch(u.EscapedPath())
	if m == nil {
		return "", "", false
	}
	n, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil || n <= 0 {
		return "", "", false
	}
	id = strconv.FormatInt(n, 10)
	if m[1] == catalog.TV && m[3] != "" {
		season, _ := strconv.Atoi(m[3])
		id += "-s" + strconv.Itoa(season)
	}
	return m[1], id, true
}

// ottHosts maps streaming hosts (and subdomains) to fixed platform names.
var ottHosts = []struct{ domain, name string }{
	{"netflix.com", "넷플릭스"}, {"tving.com", "티빙"}, {"coupangplay.com", "쿠팡플레이"}, {"wavve.com", "웨이브"},
	{"disneyplus.com", "디즈니+"}, {"watcha.com", "왓챠"}, {"tv.apple.com", "Apple TV+"},
}

func ottPlatform(host string) string {
	for _, o := range ottHosts {
		if linkmeta.HostMatches(host, o.domain) {
			return o.name
		}
	}
	return ""
}

// trackingParams are dropped before hashing a link, so the same page shared
// twice maps to the same manual work. Content IDs in the query (wavve) stay.
var trackingParams = []string{"s", "t", "si", "trkid", "trg", "vlang", "clip", "fbclid", "gclid", "ref", "share", "shareid", "from", "feature"}

// shareSourceID is the deterministic manual source ID of a shared link (or
// of the text when there is none).
func shareSourceID(link *url.URL, input string) string {
	key := "text:" + strings.Join(strings.Fields(input), " ")
	if link != nil {
		q := link.Query()
		for k := range q {
			lk := strings.ToLower(k)
			if strings.HasPrefix(lk, "utm_") || slices.Contains(trackingParams, lk) {
				q.Del(k)
			}
		}
		host := strings.TrimPrefix(linkmeta.NormalizeHost(link.Hostname()), "www.")
		path := strings.TrimRight(link.EscapedPath(), "/")
		key = "url:" + host + path
		if enc := q.Encode(); enc != "" { // Encode sorts keys
			key += "?" + enc
		}
	}
	sum := sha256.Sum256([]byte(key))
	return "share-" + hex.EncodeToString(sum[:])[:24]
}

var (
	quoted       = regexp.MustCompile(`[「『《〈“"‘]([^「」『』《》〈〉“”"‘’]{1,200})[」』》〉”"’]`)
	seasonWord   = regexp.MustCompile(`(?i)\s*(?:시즌|season)\s*(\d{1,3})\b`)
	yearParen    = regexp.MustCompile(`\s*[(\[]((?:18|19|20)\d{2})[)\]]`)
	sepParts     = regexp.MustCompile(`\s+[|\-–—·:]\s+|\s*\|\s*`)
	brandPrefix  = regexp.MustCompile(`(?i)^(?:지금\s*)?(?:넷플릭스|티빙|쿠팡플레이|웨이브|디즈니\+|디즈니플러스|왓챠|애플\s*tv\+?|netflix|tving|wavve|watcha|disney\+|apple\s*tv\+?|coupang\s*play)\s*(?:에서는|에서|의)?\s+`)
	watchPrefix  = regexp.MustCompile(`(?i)^(?:watch|stream|check out)\s+`)
	watchSuffix  = regexp.MustCompile(`(?i)\s*(?:을\(를\)|을|를)?\s*(?:지금\s*)?(?:시청하기|시청하세요|시청해\s*보세요|보러\s*가기|보기|보세요|감상하세요|확인해\s*보세요|확인하세요)\s*[.!~]*$`)
	onBrandTail  = regexp.MustCompile(`(?i)\s+(?:on|at)\s+(?:netflix|disney\+|apple\s*tv\+?|tving|wavve|watcha|coupang\s*play)\b.*$`)
	brandWords   = []string{"netflix", "넷플릭스", "tving", "티빙", "coupangplay", "쿠팡플레이", "wavve", "웨이브", "disney+", "disneyplus", "디즈니+", "디즈니플러스", "watcha", "왓챠", "watchapedia", "왓챠피디아", "pedia", "appletv+", "appletv", "애플tv+", "imdb", "tmdb", "themoviedb", "themoviedatabase"}
	fillerWords  = []string{"officialsite", "official", "site", "공식사이트", "공식", "사이트", "watch", "online", "streaming", "now", "tvshows", "movies", "tv", "앱", "홈페이지"}
	trimTitleSet = " \t\"'“”‘’「」『』《》〈〉-–—|·:.,!?~"
)

// cleanShareTitle turns a page title or share text into a search title:
// quoted titles win, service names, "Watch"/"시청하기" phrases, years and
// season words are removed (year and season go into h when unset).
func cleanShareTitle(s string, h *shareHint) string {
	s = strings.Join(strings.Fields(linkInText.ReplaceAllString(s, " ")), " ")
	if s == "" {
		return ""
	}
	if m := quoted.FindStringSubmatch(s); m != nil && strings.TrimSpace(m[1]) != "" {
		s = m[1]
	}
	s = dropBrandParts(s)
	for range 2 {
		s = brandPrefix.ReplaceAllString(s, "")
		s = watchPrefix.ReplaceAllString(s, "")
		s = onBrandTail.ReplaceAllString(s, "")
		s = watchSuffix.ReplaceAllString(s, "")
		s = strings.Trim(s, trimTitleSet)
	}
	if m := seasonWord.FindStringSubmatch(s); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && h != nil && h.season == nil {
			h.season = &n
		}
		s = seasonWord.ReplaceAllString(s, "")
	}
	if m := yearParen.FindStringSubmatch(s); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && h != nil && h.year == nil {
			h.year = &n
		}
		s = yearParen.ReplaceAllString(s, "")
	}
	s = strings.Trim(strings.Join(strings.Fields(s), " "), trimTitleSet)
	if s == "" || brandOnly(s) {
		return ""
	}
	return shareClip(s, shareTitleRunes)
}

// dropBrandParts removes leading and trailing " | Netflix"-style parts and
// keeps the middle as written, so "Mission: Impossible - Dead Reckoning"
// stays whole.
func dropBrandParts(s string) string {
	seps := sepParts.FindAllStringIndex(s, -1)
	type part struct{ start, end int }
	parts := make([]part, 0, len(seps)+1)
	prev := 0
	for _, sp := range seps {
		parts = append(parts, part{prev, sp[0]})
		prev = sp[1]
	}
	parts = append(parts, part{prev, len(s)})
	lo, hi := 0, len(parts)-1
	for lo <= hi && brandOnly(s[parts[lo].start:parts[lo].end]) {
		lo++
	}
	for hi >= lo && brandOnly(s[parts[hi].start:parts[hi].end]) {
		hi--
	}
	if lo > hi {
		return ""
	}
	return s[parts[lo].start:parts[hi].end]
}

// brandOnly reports text made only of service names and words like "Official Site".
func brandOnly(s string) bool {
	n := normalizeProvider(s)
	if n == "" {
		return true
	}
	found := false
	for {
		cut := false
		for _, w := range append(brandWords, fillerWords...) {
			if rest, ok := strings.CutPrefix(n, w); ok {
				found = found || slices.Contains(brandWords, w)
				n, cut = rest, true
				break
			}
		}
		if !cut {
			break
		}
	}
	return n == "" && found
}

func shareClip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		s = strings.TrimRightFunc(string(r[:n]), unicode.IsSpace)
	}
	return s
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
