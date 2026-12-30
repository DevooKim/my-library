// Package catalog defines the provider-neutral metadata returned by media clients.
package catalog

import (
	"errors"
	"strings"
	"time"
)

const (
	Movie   = "movie"
	TV      = "tv"
	YouTube = "youtube" // Both a work type and a source.
	Book    = "book"

	TMDB   = "tmdb"
	Aladin = "aladin"
	Kakao  = "kakao"
	Naver  = "naver"
)

var (
	ErrInvalidInput  = errors.New("invalid media provider input")
	ErrNotConfigured = errors.New("media provider not configured")
	ErrNotFound      = errors.New("media item not found")
	ErrUpstream      = errors.New("media provider request failed")
)

// Metadata describes an external work, not the user's entry. Empty fields and
// zero measurements mean unavailable. Artwork candidates are in priority order.
type Metadata struct {
	Type          string
	Source        string
	SourceID      string
	Title         string
	OriginalTitle string
	Creators      []string
	Cast          []string // Billed cast, top few in order (TMDB only).
	ReleaseDate   string   // YYYY-MM-DD

	RuntimeMin     int64
	EpisodeCount   int64
	EpisodeRuntime int64 // minutes
	DurationSec    int64
	PageCount      int64

	Description  string
	Genres       []string
	URL          string
	PosterURLs   []string // Also used for book covers and YouTube thumbnails.
	BackdropURLs []string
	SeriesKey    string // Shared series identifier (e.g. tv:<id>, collection:<id>)
	SeriesTitle  string // Display title of the series when grouped

	Popularity float64 // How much it is looked at now (TMDB only), to rank searches.
	Votes      int64   // How many people have rated it (TMDB only).
}

// SearchResult uses the same shape as Metadata but may omit detail-only fields.
type SearchResult = Metadata

// What someone did in a work, or is known for.
const (
	RoleDirector = "director"
	RoleCreator  = "creator" // of a TV show
	RoleWriter   = "writer"
	RoleCast     = "cast"
)

// Person is someone TMDB credits on movies and TV. Role is what they are known
// for, or "" for other crew.
type Person struct {
	ID         string
	Name       string
	Role       string
	PhotoURLs  []string
	KnownFor   []string // titles
	Popularity float64
}

// Credit is one work of a person and the most telling thing they did in it.
type Credit struct {
	Metadata
	Role   string
	AsSelf bool // a host or guest, not a part
}

// Date keeps the provider's calendar date without applying a timezone shift.
func Date(value string) string {
	day, _, _ := strings.Cut(value, "T")
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return ""
	}
	return day
}

// ErrRateLimited marks a provider rate limit. Errors that wrap it also wrap
// ErrUpstream; RateLimitError carries the provider's Retry-After hint.
var ErrRateLimited = errors.New("media provider rate limited")

// RateLimitError is returned for HTTP 429. RetryAfter is zero when the
// provider gave no usable hint.
type RateLimitError struct{ RetryAfter time.Duration }

func (e RateLimitError) Error() string { return "media provider rate limited" }

func (e RateLimitError) Is(target error) bool {
	return target == ErrRateLimited || target == ErrUpstream
}

// Watch scopes: a season's providers come from its series.
const (
	WatchScopeTitle  = "title"
	WatchScopeSeries = "series"
)

// WatchProvider is one streaming service from TMDB watch/providers (data by
// JustWatch). LogoURL is an approved image CDN URL, or "" when there is none.
type WatchProvider struct {
	ID       int64
	Name     string
	LogoURL  string
	Priority int64
}

// Watch lists the subscription (flatrate) providers of one title in one region.
type Watch struct {
	Region    string
	Scope     string // WatchScopeTitle or WatchScopeSeries
	Providers []WatchProvider
}

// Series groups related parts of a TV show (seasons) or a movie collection.
type Series struct {
	ID    string
	Title string
	Items []Metadata
}
