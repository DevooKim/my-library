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
}

// SearchResult uses the same shape as Metadata but may omit detail-only fields.
type SearchResult = Metadata

// Date keeps the provider's calendar date without applying a timezone shift.
func Date(value string) string {
	day, _, _ := strings.Cut(value, "T")
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return ""
	}
	return day
}
