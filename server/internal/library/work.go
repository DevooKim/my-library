package library

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"my-library/server/internal/db"
	"my-library/server/internal/media/catalog"
)

// Artwork is the display metadata kept in works.extra, including bundled fixture assets.
type Artwork struct {
	Genres      []string `json:"genres,omitempty" nullable:"false"`
	PosterURL   *string  `json:"posterUrl,omitempty"`
	BackdropURL *string  `json:"backdropUrl,omitempty"`
	VideoID     *string  `json:"videoId,omitempty"`
	Cast        []string `json:"cast,omitempty" nullable:"false" doc:"Billed cast in order, up to 5 (TMDB movies and TV)."`
	SeriesKey   *string  `json:"seriesKey,omitempty" doc:"Series identifier shared by parts of a TV show (tv:<id>), of a movie collection (collection:<id>) or of a series put together by hand (manual:<uuid>)."`
	SeriesTitle *string  `json:"seriesTitle,omitempty" doc:"Display title of the series when grouped."`
}

// Work is the API view of a work and its personal record.
type Work struct {
	ID             string   `json:"id"`
	Type           string   `json:"type" enum:"movie,tv,youtube,book"`
	Title          string   `json:"title"`
	OriginalTitle  *string  `json:"originalTitle,omitempty"`
	Creators       []string `json:"creators" nullable:"false"`
	ReleaseDate    *string  `json:"releaseDate,omitempty" format:"date"`
	RuntimeMin     *int64   `json:"runtimeMin,omitempty"`
	EpisodeCount   *int64   `json:"episodeCount,omitempty"`
	EpisodeRuntime *int64   `json:"episodeRuntime,omitempty"`
	DurationSec    *int64   `json:"durationSec,omitempty"`
	PageCount      *int64   `json:"pageCount,omitempty"`
	Description    *string  `json:"description,omitempty"`
	Color          string   `json:"color"`
	// ThumbHash is a standard-base64 placeholder for the stored artwork.
	ThumbHash *string `json:"thumbhash,omitempty"`
	Source    string  `json:"source,omitempty" enum:"tmdb,youtube,aladin,kakao,naver,manual"`
	SourceID  string  `json:"sourceId,omitempty" doc:"Provider ID, as in search results."`
	SourceURL *string `json:"sourceUrl,omitempty" doc:"Provider page for the work, from server-side metadata."`
	Artwork
	Removed    bool    `json:"removed,omitempty" doc:"Not in the library. Metadata and the prior record are retained for restoration."`
	Status     string  `json:"status" enum:"wishlist,in_progress,done,dropped"`
	Rating     *int64  `json:"rating" minimum:"1" maximum:"10"`
	Review     *string `json:"review"`
	Platform   *string `json:"platform" doc:"Where it was watched. Several choices are joined with commas, in the fixed list order."`
	StartedAt  *string `json:"startedAt" format:"date"`
	FinishedAt *string `json:"finishedAt" format:"date"`
	UpdatedAt  string  `json:"updatedAt" format:"date-time"`
	// WatchProviders is only on the single-work responses (get-work, patch-entry).
	WatchProviders *WatchProviders `json:"watchProviders,omitempty" doc:"KR subscription services from TMDB (JustWatch), detail only. Absent until checked or for non-TMDB works."`
}

func FromRow(work db.Work, entry db.Entry) (Work, error) {
	view := Work{
		ID: work.ID, Type: work.Type, Title: work.Title, OriginalTitle: work.OriginalTitle,
		ReleaseDate: work.ReleaseDate, RuntimeMin: work.RuntimeMin, EpisodeCount: work.EpisodeCount,
		EpisodeRuntime: work.EpisodeRuntime, DurationSec: work.DurationSec, PageCount: work.PageCount,
		Description: work.Description, Color: "#24242d", ThumbHash: work.Thumbhash, Source: work.Source,
		SourceID: providerSourceID(work.Type, work.Source, work.SourceID), SourceURL: work.Url,
		Removed: work.RemovedAt != nil, Status: entry.Status, Rating: entry.Rating, Review: entry.Review, Platform: entry.Platform, StartedAt: entry.StartedAt,
		FinishedAt: entry.FinishedAt, UpdatedAt: entry.UpdatedAt,
	}
	if work.DominantColor != nil {
		view.Color = *work.DominantColor
	}
	if err := json.Unmarshal([]byte(work.Creators), &view.Creators); err != nil {
		return Work{}, fmt.Errorf("decode creators: %w", err)
	}
	// Reserved "_image*" keys from the job queue are not part of Artwork, so they stay hidden.
	var extra struct {
		Artwork
		ManualSeries *struct{ Key, Title string } `json:"manualSeries"`
	}
	if err := json.Unmarshal([]byte(work.Extra), &extra); err != nil {
		return Work{}, fmt.Errorf("decode artwork: %w", err)
	}
	view.Artwork = extra.Artwork
	// The user's own series wins over the provider's, which is kept for when it is taken apart.
	if manual := extra.ManualSeries; manual != nil {
		view.SeriesKey, view.SeriesTitle = &manual.Key, &manual.Title
	}
	// Stored artwork wins over bundled fixture paths.
	if u := ImageURL(work.PosterPath); u != nil {
		view.PosterURL = u
	}
	if u := ImageURL(work.BackdropPath); u != nil {
		view.BackdropURL = u
	}
	if view.SeriesKey == nil && work.Source == catalog.TMDB && work.Type == catalog.TV {
		if root, ok := tvSeriesRoot(view.SourceID); ok {
			key := "tv:" + root
			view.SeriesKey = &key
			title := work.Title
			if idx := strings.LastIndex(title, " 시즌 "); idx > 0 {
				title = strings.TrimSpace(title[:idx])
			}
			if title != "" {
				view.SeriesTitle = &title
			}
		}
	}
	return view, nil
}

// ImagePrefix is where stored artwork under DATA_DIR/images is served.
const ImagePrefix = "/api/images/"

var storedImage = regexp.MustCompile(`^images/([0-9a-f]{64}\.jpg)$`)

// ImageName returns the file name of a DATA_DIR-relative path written by the image worker.
func ImageName(path string) (string, bool) {
	m := storedImage.FindStringSubmatch(path)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// ImageURL maps works.poster_path/backdrop_path to the same-origin URL, or nil.
func ImageURL(path *string) *string {
	if path == nil {
		return nil
	}
	name, ok := ImageName(*path)
	if !ok {
		return nil
	}
	u := ImagePrefix + name
	return &u
}
