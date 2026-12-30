package library

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/jobs"
	"my-library/server/internal/media/catalog"
)

// Registration errors. Provider errors never block manual registration.
var (
	ErrInvalidRegistration = errors.New("invalid registration")
	ErrProviderMissing     = errors.New("provider not configured")
	ErrProviderFailed      = errors.New("provider unavailable")
	ErrProviderNotFound    = errors.New("provider item not found")
	ErrWorkNotFound        = errors.New("work not found")
	ErrUndoRefused         = errors.New("registration can no longer be undone")
)

// UndoWindow is how long a new registration can be cancelled.
const UndoWindow = 10 * time.Minute

// Undo deletes a registration only while it is new and untouched: created
// within UndoWindow, entry never updated, no round added, and allowed(workCreatedAt) true (the
// API checks the undo token there). Stored image files are content-addressed
// and may be shared, so they are left in place.
func (r *Registrar) Undo(ctx context.Context, id string, allowed func(workCreatedAt string) bool) error {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin undo: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	q := db.New(tx)
	reg, err := q.GetRegistration(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrWorkNotFound
	}
	if err != nil {
		return fmt.Errorf("load registration: %w", err)
	}
	created, err := time.Parse(db.TimestampLayout, reg.WorkCreatedAt)
	if err != nil || !allowed(reg.WorkCreatedAt) || reg.EntryUpdatedAt != reg.EntryCreatedAt || now().Sub(created) > UndoWindow {
		return ErrUndoRefused
	}
	// An added round is an edit even when its timestamp equals the registration's.
	if later, err := q.HasLaterRounds(ctx, id); err != nil {
		return fmt.Errorf("check rounds: %w", err)
	} else if later != 0 {
		return ErrUndoRefused
	}
	for _, del := range []func(context.Context, string) error{q.DeleteWorkTags, q.DeleteWorkRounds, q.DeleteEntry, q.DeleteWorkJobs} {
		if err := del(ctx, id); err != nil {
			return fmt.Errorf("undo registration: %w", err)
		}
	}
	if n, err := q.DeleteWork(ctx, id); err != nil {
		return fmt.Errorf("delete work: %w", err)
	} else if n != 1 {
		return ErrWorkNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit undo: %w", err)
	}
	return nil
}

// RemoveMembership hides the work from the library without discarding its record.
func RemoveMembership(ctx context.Context, q *db.Queries, id, stamp string) error {
	n, err := q.RemoveMembership(ctx, db.RemoveMembershipParams{ID: id, RemovedAt: &stamp})
	if err != nil {
		return fmt.Errorf("remove library membership: %w", err)
	}
	if n == 0 {
		return ErrWorkNotFound
	}
	return nil
}

func (r *Registrar) Delete(ctx context.Context, id string) error {
	return RemoveMembership(ctx, db.New(r.DB), id, r.now().UTC().Format(db.TimestampLayout))
}

// RegisterTimeout bounds the server-side provider lookup during registration.
const RegisterTimeout = 8 * time.Second

// ManualWork is typed metadata for a work without a provider. It never
// carries URLs or artwork.
type ManualWork struct {
	Title          string   `json:"title" minLength:"1" maxLength:"300"`
	OriginalTitle  *string  `json:"originalTitle,omitempty" maxLength:"300"`
	Creators       []string `json:"creators,omitempty" maxItems:"20" nullable:"false"`
	ReleaseDate    *string  `json:"releaseDate,omitempty" format:"date"`
	RuntimeMin     *int64   `json:"runtimeMin,omitempty" minimum:"1" maximum:"100000"`
	EpisodeCount   *int64   `json:"episodeCount,omitempty" minimum:"1" maximum:"100000"`
	EpisodeRuntime *int64   `json:"episodeRuntime,omitempty" minimum:"1" maximum:"100000"`
	DurationSec    *int64   `json:"durationSec,omitempty" minimum:"1" maximum:"10000000"`
	PageCount      *int64   `json:"pageCount,omitempty" minimum:"1" maximum:"100000"`
	Description    *string  `json:"description,omitempty" maxLength:"5000"`
}

// RegisterRequest adds a work and its entry. Provider items are resolved again
// on the server from type, source and sourceId; manual works use Manual.
type RegisterRequest struct {
	Type     string      `json:"type" enum:"movie,tv,youtube,book"`
	Source   string      `json:"source" enum:"tmdb,youtube,kakao,naver,manual"`
	SourceID string      `json:"sourceId,omitempty" maxLength:"64" pattern:"^[A-Za-z0-9_-]+$" doc:"Provider ID from search. For manual works, an optional client request ID that makes retries return the same work."`
	Manual   *ManualWork `json:"manual,omitempty" doc:"Required when source is manual, forbidden otherwise."`
	Rating   *int64      `json:"rating,omitempty" minimum:"1" maximum:"10"`
	Review   *string     `json:"review,omitempty" maxLength:"1000" pattern:"^[^\\r\\n]*$"`
	Status   *string     `json:"status,omitempty" enum:"wishlist,in_progress,done,dropped" doc:"Defaults to done with a rating, wishlist without."`
	Date     *string     `json:"date,omitempty" format:"date" doc:"Finish date (done) or start date (in_progress) instead of today. Not after today; ignored for wishlist and dropped."`
	Platform *string     `json:"platform,omitempty" maxLength:"40" pattern:"^[^\\r\\n]*$" doc:"Where it was watched (e.g. 넷플릭스), stored like a later edit of the entry and copied to round 1. Empty or absent keeps the automatic choice of a sole streaming platform."`
}

// MaxPlatformRunes bounds entries.platform, like a CSV import or entry edit.
const MaxPlatformRunes = 40

// CleanPlatform applies the platform rules: one line, at most 40 characters.
// Empty means unset.
func CleanPlatform(p *string) (*string, error) {
	if p == nil {
		return nil, nil
	}
	v := strings.TrimSpace(*p)
	switch {
	case v == "":
		return nil, nil
	case strings.ContainsAny(v, "\r\n") || utf8.RuneCountInString(v) > MaxPlatformRunes:
		return nil, fmt.Errorf("%w: platform must be one line of at most %d characters", ErrInvalidRegistration, MaxPlatformRunes)
	}
	return &v, nil
}

// Registration is the outcome. An active duplicate is returned unchanged.
type Registration struct {
	Work      Work
	Created   bool
	Restored  bool
	CreatedAt string // works.created_at of a new work, for undo tokens
}

// Registrar writes registrations and queues their artwork jobs.
type Registrar struct {
	DB        *sql.DB
	Providers Providers
	Now       func() time.Time
}

// Register resolves provider metadata before opening the write transaction so
// a slow provider never holds the SQLite writer.
func (r *Registrar) Register(ctx context.Context, req RegisterRequest) (Registration, error) {
	q := db.New(r.DB)
	if err := validate(req); err != nil {
		return Registration{}, err
	}
	platform, err := CleanPlatform(req.Platform)
	if err != nil {
		return Registration{}, err
	}
	req.Platform = platform
	if req.Date != nil {
		if _, err := time.Parse(time.DateOnly, *req.Date); err != nil || *req.Date > r.now().Format(time.DateOnly) {
			return Registration{}, fmt.Errorf("%w: date must be a day no later than today", ErrInvalidRegistration)
		}
	}
	var meta catalog.Metadata
	if req.Source == "manual" {
		meta = manualMetadata(req)
	} else {
		storedID := storedSourceID(req.Type, req.Source, req.SourceID)
		if id, err := r.existing(ctx, q, req.Type, req.Source, storedID); err != nil || id != "" {
			return r.reuse(ctx, q, req, id, err)
		}
		if meta, err = r.resolve(ctx, req); err != nil {
			return Registration{}, err
		}
		meta.Type, meta.Source, meta.SourceID = req.Type, req.Source, storedID
	}
	return r.insert(ctx, q, req, meta)
}

func validate(req RegisterRequest) error {
	if (req.Source == "manual") != (req.Manual != nil) {
		return fmt.Errorf("%w: manual metadata goes with source manual only", ErrInvalidRegistration)
	}
	ok := false
	switch req.Source {
	case catalog.TMDB:
		ok = req.Type == catalog.Movie || req.Type == catalog.TV
	case catalog.YouTube:
		ok = req.Type == catalog.YouTube
	case catalog.Kakao, catalog.Naver:
		ok = req.Type == catalog.Book
	case "manual":
		ok = strings.TrimSpace(req.Manual.Title) != ""
	}
	if !ok {
		return fmt.Errorf("%w: source and type do not match", ErrInvalidRegistration)
	}
	if req.Source != "manual" && req.SourceID == "" {
		return fmt.Errorf("%w: sourceId is required", ErrInvalidRegistration)
	}
	return nil
}

func (r *Registrar) existing(ctx context.Context, q *db.Queries, kind, source, storedID string) (string, error) {
	var id string
	var err error
	if kind == catalog.Book && source != "manual" {
		id, err = q.FindBookByISBN(ctx, storedID)
	} else {
		id, err = q.FindWorkBySource(ctx, db.FindWorkBySourceParams{Source: source, SourceID: storedID})
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("find existing work: %w", err)
	}
	return id, nil
}

func (r *Registrar) load(ctx context.Context, q *db.Queries, id string, err error) (Registration, error) {
	if err != nil {
		return Registration{}, err
	}
	row, err := q.GetWork(ctx, id)
	if err != nil {
		return Registration{}, fmt.Errorf("load existing work: %w", err)
	}
	work, err := FromRow(row.Work, row.Entry)
	return Registration{Work: work}, err
}

// reuse restores an archived duplicate without replacing its personal record.
func (r *Registrar) reuse(ctx context.Context, q *db.Queries, req RegisterRequest, id string, err error) (Registration, error) {
	reg, err := r.load(ctx, q, id, err)
	if err != nil || !reg.Work.Removed {
		return reg, err
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return Registration{}, fmt.Errorf("begin restore: %w", err)
	}
	defer tx.Rollback()
	q = q.WithTx(tx)
	n, err := q.RestoreMembership(ctx, id)
	if err != nil {
		return Registration{}, fmt.Errorf("restore membership: %w", err)
	}
	if n != 0 {
		now := r.now()
		if err := q.UpdateEntry(ctx, db.UpdateEntryParams{WorkID: id, Status: req.Status,
			Today: new(now.Format(time.DateOnly)), UpdatedAt: now.UTC().Format(db.TimestampLayout)}); err != nil {
			return Registration{}, fmt.Errorf("update restored entry: %w", err)
		}
	}
	reg, err = r.load(ctx, q, id, nil)
	if err != nil {
		return Registration{}, err
	}
	if err := tx.Commit(); err != nil {
		return Registration{}, fmt.Errorf("commit restore: %w", err)
	}
	reg.Restored = n != 0
	return reg, nil
}

// CatalogDetail reads a stored detail when possible, or provider metadata without writing.
func (r *Registrar) CatalogDetail(ctx context.Context, kind, source, id string) (CatalogDetail, error) {
	req := RegisterRequest{Type: kind, Source: source, SourceID: id}
	if err := validate(req); err != nil {
		return CatalogDetail{}, err
	}
	q := db.New(r.DB)
	stored, err := r.existing(ctx, q, kind, source, storedSourceID(kind, source, id))
	if err != nil {
		return CatalogDetail{}, err
	}
	if stored != "" {
		reg, err := r.load(ctx, q, stored, nil)
		if err != nil {
			return CatalogDetail{}, err
		}
		w := reg.Work
		item := SearchItem{Type: kind, Source: source, SourceID: id, WorkID: &stored, Title: w.Title, Creators: nonNil(w.Creators),
			OriginalTitle: w.OriginalTitle, ReleaseDate: w.ReleaseDate, Description: w.Description, RuntimeMin: w.RuntimeMin,
			EpisodeCount: w.EpisodeCount, EpisodeRuntime: w.EpisodeRuntime, DurationSec: w.DurationSec, PageCount: w.PageCount}
		return CatalogDetail{SearchItem: item, Genres: nonNil(w.Genres), Cast: nonNil(w.Cast)}, nil
	}
	meta, err := r.resolve(ctx, req)
	if err != nil {
		return CatalogDetail{}, err
	}
	item := toItem(meta)
	item.Description = text(meta.Description)
	return CatalogDetail{SearchItem: item, Genres: nonNil(meta.Genres), Cast: nonNil(meta.Cast)}, nil
}

func (r *Registrar) resolve(ctx context.Context, req RegisterRequest) (catalog.Metadata, error) {
	ctx, cancel := context.WithTimeout(ctx, RegisterTimeout)
	defer cancel()
	var meta catalog.Metadata
	err := catalog.ErrNotConfigured
	switch req.Source {
	case catalog.TMDB:
		if r.Providers.Screen != nil {
			meta, err = r.Providers.Screen.Detail(ctx, req.Type, req.SourceID)
		}
	case catalog.YouTube:
		if r.Providers.Video != nil {
			meta, err = r.Providers.Video.Resolve(ctx, req.SourceID)
		}
	default:
		if b := r.Providers.book(req.Source); b != nil {
			meta, err = b.Detail(ctx, req.SourceID)
		}
	}
	switch {
	case err != nil:
		return meta, providerErr(err)
	case meta.SourceID != req.SourceID || strings.TrimSpace(meta.Title) == "":
		return meta, fmt.Errorf("%w: provider returned a different item", ErrProviderFailed)
	}
	return meta, nil
}

// providerErr turns a provider client's failure into the error the API answers with.
func providerErr(err error) error {
	switch {
	case errors.Is(err, catalog.ErrNotConfigured):
		return ErrProviderMissing
	case errors.Is(err, catalog.ErrNotFound), errors.Is(err, catalog.ErrInvalidInput):
		return ErrProviderNotFound
	default:
		return fmt.Errorf("%w: %w", ErrProviderFailed, err)
	}
}

func manualMetadata(req RegisterRequest) catalog.Metadata {
	m := req.Manual
	meta := catalog.Metadata{Type: req.Type, Source: "manual", SourceID: req.SourceID, Title: strings.TrimSpace(m.Title)}
	if m.OriginalTitle != nil {
		meta.OriginalTitle = *m.OriginalTitle
	}
	for _, c := range m.Creators {
		if c = strings.TrimSpace(c); c != "" {
			meta.Creators = append(meta.Creators, c)
		}
	}
	if m.ReleaseDate != nil {
		meta.ReleaseDate = *m.ReleaseDate
	}
	if m.Description != nil {
		meta.Description = *m.Description
	}
	for dst, src := range map[*int64]*int64{&meta.RuntimeMin: m.RuntimeMin, &meta.EpisodeCount: m.EpisodeCount,
		&meta.EpisodeRuntime: m.EpisodeRuntime, &meta.DurationSec: m.DurationSec, &meta.PageCount: m.PageCount} {
		if src != nil {
			*dst = *src
		}
	}
	return meta
}

func (r *Registrar) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Registrar) insert(ctx context.Context, q *db.Queries, req RegisterRequest, meta catalog.Metadata) (Registration, error) {
	t := r.now()
	stamp, today := t.UTC().Format(db.TimestampLayout), t.Format(time.DateOnly)
	if req.Date != nil {
		today = *req.Date
	}
	id, err := randomID()
	if err != nil {
		return Registration{}, err
	}
	if meta.Source == "manual" && meta.SourceID == "" {
		meta.SourceID = id
	}
	creators, err := json.Marshal(nonNil(meta.Creators))
	if err != nil {
		return Registration{}, fmt.Errorf("encode creators: %w", err)
	}
	art := Artwork{Genres: meta.Genres}
	if meta.Source == catalog.TMDB {
		art.Cast = cleanCast(meta.Cast)
		art.SeriesKey = text(meta.SeriesKey)
		art.SeriesTitle = text(meta.SeriesTitle)
	}
	if meta.Type == catalog.YouTube && meta.Source == catalog.YouTube {
		art.VideoID = &req.SourceID
	}
	extra, err := json.Marshal(art)
	if err != nil {
		return Registration{}, fmt.Errorf("encode extra: %w", err)
	}
	status := "wishlist"
	if req.Rating != nil {
		status = "done"
	}
	if req.Status != nil {
		status = *req.Status
	}
	var started, finished *string
	switch status {
	case "in_progress":
		started = &today
	case "done":
		finished = &today
	}
	var url *string
	if meta.Source != "manual" {
		url = text(meta.URL)
	}

	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return Registration{}, fmt.Errorf("begin registration: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	qtx := q.WithTx(tx)
	// A concurrent book registration from the other provider is caught here too.
	if meta.Source != "manual" {
		if existing, err := r.existing(ctx, qtx, meta.Type, meta.Source, meta.SourceID); err != nil || existing != "" {
			_ = tx.Rollback()
			return r.reuse(ctx, q, req, existing, err)
		}
	}
	added, err := qtx.InsertWork(ctx, db.InsertWorkParams{
		ID: id, Type: meta.Type, Source: meta.Source, SourceID: meta.SourceID, Title: meta.Title,
		OriginalTitle: text(meta.OriginalTitle), Creators: string(creators), ReleaseDate: text(catalog.Date(meta.ReleaseDate)),
		RuntimeMin: count(meta.RuntimeMin), EpisodeCount: count(meta.EpisodeCount), EpisodeRuntime: count(meta.EpisodeRuntime),
		DurationSec: count(meta.DurationSec), PageCount: count(meta.PageCount), Description: text(meta.Description),
		Url: url, Extra: string(extra), CreatedAt: stamp, UpdatedAt: stamp,
	})
	if err != nil {
		return Registration{}, fmt.Errorf("insert work: %w", err)
	}
	if added == 0 {
		// Same source and source_id raced in, or a manual retry: keep that record as is.
		_ = tx.Rollback()
		existing, err := r.existing(ctx, q, "", meta.Source, meta.SourceID)
		if err == nil && existing == "" {
			err = fmt.Errorf("work conflict without a match")
		}
		return r.reuse(ctx, q, req, existing, err)
	}
	if err := qtx.InsertSeedEntry(ctx, db.InsertSeedEntryParams{
		ID: id, WorkID: id, Status: status, Rating: req.Rating, Review: text(deref(req.Review)),
		StartedAt: started, FinishedAt: finished, CreatedAt: stamp, UpdatedAt: stamp,
	}); err != nil {
		return Registration{}, fmt.Errorf("insert entry: %w", err)
	}
	// A chosen platform is written with the registration's own timestamp, so
	// the entry still reads as untouched (undo works) and the round 1 trigger
	// copies it. The automatic sole-platform pick only fills a NULL platform.
	if req.Platform != nil {
		if err := qtx.UpdateEntry(ctx, db.UpdateEntryParams{SetPlatform: true, Platform: req.Platform, Today: &today, UpdatedAt: stamp, WorkID: id}); err != nil {
			return Registration{}, fmt.Errorf("set entry platform: %w", err)
		}
	}
	if meta.Source != "manual" {
		if err := jobs.EnqueueImages(ctx, tx, id, jobs.ImageInput{Poster: meta.PosterURLs, Backdrop: meta.BackdropURLs}); err != nil {
			return Registration{}, fmt.Errorf("enqueue images: %w", err)
		}
	}
	// Streaming providers are fetched after commit by the job queue, so a slow
	// or failing TMDB never blocks or fails the registration itself.
	if meta.Source == catalog.TMDB && (meta.Type == catalog.Movie || meta.Type == catalog.TV) {
		if _, err := jobs.Enqueue(ctx, tx, jobs.KindTMDBWatch, id, jobs.PriorityNew); err != nil {
			return Registration{}, fmt.Errorf("enqueue watch providers: %w", err)
		}
	}
	row, err := qtx.GetWork(ctx, id)
	if err != nil {
		return Registration{}, fmt.Errorf("load new work: %w", err)
	}
	work, err := FromRow(row.Work, row.Entry)
	if err != nil {
		return Registration{}, err
	}
	if err := tx.Commit(); err != nil {
		return Registration{}, fmt.Errorf("commit registration: %w", err)
	}
	return Registration{Work: work, Created: true, CreatedAt: stamp}, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate work id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
