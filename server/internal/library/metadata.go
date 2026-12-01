package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/jobs"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/images"
)

// ReasonNotConfigured is the skip reason when TMDB has no (valid) key. Only
// these skips are reopened on a later start; every other finished job stays.
const ReasonNotConfigured = "provider not configured"

// WatchRegion is the only region whose providers are fetched and shown.
const WatchRegion = "KR"

// Pacing of background TMDB calls. TMDB allows far more; this keeps a large
// backfill polite and leaves room for searches the user makes meanwhile.
const (
	defaultTMDBPace    = 250 * time.Millisecond
	defaultRatePause   = 10 * time.Second
	MetadataJobTimeout = 15 * time.Second
	logoJobTimeout     = 30 * time.Second
)

// LogoStore saves provider logos (images.Store satisfies it).
type LogoStore interface {
	Save(ctx context.Context, kind images.Kind, candidates []string) (images.Result, error)
}

// MetadataJobs fills TMDB metadata in the background: an empty cast, KR
// streaming providers and their logos. Handlers only change works.extra.cast
// (when empty), works.extra.watch and watch_providers. For new registrations,
// Watch can also fill a platform on an untouched record.
type MetadataJobs struct {
	DB        *sql.DB
	Providers Providers
	Logos     LogoStore
	Now       func() time.Time
	gate      gate
}

// NewMetadataJobs returns handlers pacing TMDB calls pace apart (0 = default).
func NewMetadataJobs(conn *sql.DB, p Providers, logos LogoStore, pace time.Duration) *MetadataJobs {
	if pace <= 0 {
		pace = defaultTMDBPace
	}
	m := &MetadataJobs{DB: conn, Providers: p, Logos: logos, Now: time.Now}
	m.gate = gate{pace: pace, now: func() time.Time { return m.Now() }}
	return m
}

// Register adds the metadata kinds to q.
func (m *MetadataJobs) Register(q *jobs.Queue) {
	opts := jobs.HandlerOptions{Timeout: MetadataJobTimeout, MaxAttempts: 6}
	q.Register(jobs.KindTMDBCast, m.Cast, opts)
	q.Register(jobs.KindTMDBWatch, m.Watch, opts)
	q.Register(jobs.KindWatchCatalog, m.Catalog, opts)
	q.Register(jobs.KindWatchLogo, m.Logo, jobs.HandlerOptions{Timeout: logoJobTimeout})
}

// gate spaces TMDB calls and pauses all of them after a 429. The queue runs
// one job at a time, so a simple mutex is enough.
type gate struct {
	mu          sync.Mutex
	pace        time.Duration
	next, until time.Time
	now         func() time.Time
}

func (g *gate) wait(ctx context.Context) error {
	g.mu.Lock()
	now := g.now()
	if now.Before(g.until) {
		until := g.until
		g.mu.Unlock()
		// Not this job's fault: no attempt is spent while paused.
		return jobs.RetryAt(until, true, errors.New("TMDB rate limit pause"))
	}
	delay := g.next.Sub(now)
	g.next = maxTime(now, g.next).Add(g.pace)
	g.mu.Unlock()
	if delay <= 0 {
		return nil
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (g *gate) pause(d time.Duration) time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.until = maxTime(g.until, g.now().Add(max(d, defaultRatePause)))
	return g.until
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// providerError turns a TMDB error into a job outcome.
func (m *MetadataJobs) providerError(err error) error {
	var limited catalog.RateLimitError
	switch {
	case errors.As(err, &limited):
		return jobs.RetryAt(m.gate.pause(limited.RetryAfter), false, err)
	case errors.Is(err, catalog.ErrNotConfigured):
		return jobs.Skip(ReasonNotConfigured)
	case errors.Is(err, catalog.ErrNotFound), errors.Is(err, catalog.ErrInvalidInput):
		return jobs.Skip("not found on TMDB")
	default: // 5xx, network, timeouts: try again later
		return jobs.Retry(err)
	}
}

// tmdbWork loads a work's TMDB kind and remote ID ("10", "123-s2").
func (m *MetadataJobs) tmdbWork(ctx context.Context, id string) (db.GetWorkSourceRow, string, error) {
	row, err := db.New(m.DB).GetWorkSource(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, "", jobs.Skip("work not found")
	}
	if err != nil {
		return row, "", jobs.Retry(fmt.Errorf("load work: %w", err))
	}
	remote, ok := strings.CutPrefix(row.SourceID, row.Type+":")
	if row.Source != catalog.TMDB || (row.Type != catalog.Movie && row.Type != catalog.TV) || !ok || remote == "" {
		return row, "", jobs.Skip("not a TMDB movie or TV work")
	}
	return row, remote, nil
}

// Cast fills extra.cast of a TMDB work whose cast is empty. A season uses its
// season credits, falling back to the series (as at registration). A stored
// cast is never replaced, and a deleted work is never written.
func (m *MetadataJobs) Cast(ctx context.Context, id string) error {
	row, remote, err := m.tmdbWork(ctx, id)
	if err != nil {
		return err
	}
	if row.CastCount > 0 {
		return jobs.Skip("cast already stored")
	}
	if m.Providers.Screen == nil {
		return jobs.Skip(ReasonNotConfigured)
	}
	if err := m.gate.wait(ctx); err != nil {
		return err
	}
	meta, err := m.Providers.Screen.Detail(ctx, row.Type, remote)
	if err != nil {
		return m.providerError(err)
	}
	if meta.SourceID != remote {
		return jobs.Retry(errors.New("TMDB returned a different item"))
	}
	cast := cleanCast(meta.Cast)
	if len(cast) == 0 {
		return jobs.Skip("TMDB has no cast")
	}
	data, err := json.Marshal(cast)
	if err != nil {
		return fmt.Errorf("encode cast: %w", err)
	}
	n, err := db.New(m.DB).SetWorkCastIfEmpty(ctx, db.SetWorkCastIfEmptyParams{Cast: string(data), ID: id})
	if err != nil {
		return jobs.Retry(fmt.Errorf("store cast: %w", err))
	}
	if n == 0 {
		return jobs.Skip("work deleted or cast filled meanwhile")
	}
	return nil
}

// storedWatch is works.extra.watch. An empty Providers list with a FetchedAt
// means TMDB was asked and has no KR flatrate entry.
type storedWatch struct {
	Region    string          `json:"region"`
	Scope     string          `json:"scope"`
	FetchedAt string          `json:"fetchedAt"`
	Providers []storedService `json:"providers"`
}

type storedService struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Watch stores the KR flatrate providers of a work. Only a successful answer
// writes, so a provider failure keeps whatever was stored before.
func (m *MetadataJobs) Watch(ctx context.Context, id string) error {
	row, remote, err := m.tmdbWork(ctx, id)
	if err != nil {
		return err
	}
	if m.Providers.Watch == nil {
		return jobs.Skip(ReasonNotConfigured)
	}
	if err := m.gate.wait(ctx); err != nil {
		return err
	}
	w, err := m.Providers.Watch.WatchProviders(ctx, row.Type, remote)
	if err != nil {
		return m.providerError(err)
	}
	stored := storedWatch{Region: WatchRegion, Scope: w.Scope, FetchedAt: m.stamp(), Providers: []storedService{}}
	if stored.Scope != catalog.WatchScopeSeries {
		stored.Scope = catalog.WatchScopeTitle
	}
	for _, p := range w.Providers {
		stored.Providers = append(stored.Providers, storedService{ID: p.ID, Name: p.Name})
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("encode watch providers: %w", err)
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	tx, err := m.DB.BeginTx(wctx, nil)
	if err != nil {
		return jobs.Retry(fmt.Errorf("begin watch update: %w", err))
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	q := db.New(tx)
	if stored.Scope == catalog.WatchScopeTitle {
		if platform := soleWatchPlatform(w.Providers); platform != "" {
			if err := q.SelectRegistrationPlatform(wctx, db.SelectRegistrationPlatformParams{
				Platform: &platform, WorkID: id, JobKind: jobs.KindTMDBWatch, JobPriority: jobs.PriorityNew,
			}); err != nil {
				return jobs.Retry(fmt.Errorf("select registration platform: %w", err))
			}
		}
	}
	n, err := q.SetWorkWatch(wctx, db.SetWorkWatchParams{Watch: string(data), ID: id})
	if err != nil {
		return jobs.Retry(fmt.Errorf("store watch providers: %w", err))
	}
	if n == 0 {
		return jobs.Skip("work deleted meanwhile")
	}
	if err := m.saveProviders(wctx, tx, w.Providers, jobs.PriorityNew); err != nil {
		return jobs.Retry(err)
	}
	if err := tx.Commit(); err != nil {
		return jobs.Retry(fmt.Errorf("commit watch update: %w", err))
	}
	return nil
}

func soleWatchPlatform(providers []catalog.WatchProvider) string {
	var platform string
	for _, p := range providers {
		def, _, ok := matchPlatform(p.Name, true)
		if !ok || (platform != "" && platform != def.name) {
			return ""
		}
		platform = def.name
	}
	return platform
}

// saveProviders records providers and queues one logo download per provider.
func (m *MetadataJobs) saveProviders(ctx context.Context, tx *sql.Tx, list []catalog.WatchProvider, priority int) error {
	q := db.New(tx)
	now := m.stamp()
	for _, p := range list {
		var logo *string
		if p.LogoURL != "" && images.ValidCandidate(p.LogoURL) {
			logo = &p.LogoURL
		}
		if err := q.UpsertWatchProvider(ctx, db.UpsertWatchProviderParams{ID: p.ID, Name: truncateRunes(p.Name, 200), LogoSource: logo, UpdatedAt: now}); err != nil {
			return fmt.Errorf("store watch provider: %w", err)
		}
		if logo != nil {
			if _, err := jobs.Enqueue(ctx, tx, jobs.KindWatchLogo, strconv.FormatInt(p.ID, 10), priority); err != nil {
				return err
			}
		}
	}
	return nil
}

// Catalog stores the KR providers matching the fixed platforms so their logos
// exist before any work lists them.
func (m *MetadataJobs) Catalog(ctx context.Context, region string) error {
	if region != WatchRegion {
		return jobs.Skip("unsupported region")
	}
	if m.Providers.Watch == nil {
		return jobs.Skip(ReasonNotConfigured)
	}
	if err := m.gate.wait(ctx); err != nil {
		return err
	}
	list, err := m.Providers.Watch.ProviderCatalog(ctx)
	if err != nil {
		return m.providerError(err)
	}
	best := map[string]catalog.WatchProvider{}
	rank := map[string]int{}
	for _, p := range list {
		def, r, ok := matchPlatform(p.Name, false)
		if !ok || p.LogoURL == "" {
			continue
		}
		if cur, seen := best[def.key]; !seen || r < rank[def.key] || (r == rank[def.key] && p.Priority < cur.Priority) {
			best[def.key], rank[def.key] = p, r
		}
	}
	picked := make([]catalog.WatchProvider, 0, len(best))
	for _, def := range platformDefs {
		if p, ok := best[def.key]; ok {
			picked = append(picked, p)
		}
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	tx, err := m.DB.BeginTx(wctx, nil)
	if err != nil {
		return jobs.Retry(fmt.Errorf("begin catalog update: %w", err))
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	if err := m.saveProviders(wctx, tx, picked, jobs.PriorityNew); err != nil {
		return jobs.Retry(err)
	}
	if err := tx.Commit(); err != nil {
		return jobs.Retry(fmt.Errorf("commit catalog update: %w", err))
	}
	return nil
}

// Logo downloads one provider logo into DATA_DIR/images, like artwork. A
// failure only means the name is shown without a logo.
func (m *MetadataJobs) Logo(ctx context.Context, subject string) error {
	id, err := strconv.ParseInt(subject, 10, 64)
	if err != nil || id <= 0 {
		return jobs.Skip("invalid provider id")
	}
	q := db.New(m.DB)
	p, err := q.GetWatchProvider(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return jobs.Skip("provider not found")
	}
	if err != nil {
		return jobs.Retry(fmt.Errorf("load provider: %w", err))
	}
	if p.LogoPath != nil {
		return jobs.Skip("logo already stored")
	}
	if p.LogoSource == nil || !images.ValidCandidate(*p.LogoSource) {
		return jobs.Skip("no logo")
	}
	if m.Logos == nil {
		return jobs.Skip("no image store")
	}
	res, err := m.Logos.Save(ctx, images.Logo, []string{*p.LogoSource})
	switch {
	case err == nil:
	case images.IsTransient(err), errors.Is(err, context.DeadlineExceeded):
		return jobs.Retry(err)
	default:
		return err
	}
	n, err := q.SetWatchProviderLogo(ctx, db.SetWatchProviderLogoParams{LogoPath: &res.Path, UpdatedAt: m.stamp(), ID: id, LogoSource: p.LogoSource})
	if err != nil {
		return jobs.Retry(fmt.Errorf("store logo: %w", err))
	}
	if n == 0 {
		return jobs.Skip("provider changed meanwhile")
	}
	return nil
}

func (m *MetadataJobs) stamp() string { return m.Now().UTC().Format(db.TimestampLayout) }

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// Configured reports whether a client says it has credentials. Clients
// without a Configured method count as configured.
func configured(client any) bool {
	if client == nil {
		return false
	}
	if c, ok := client.(interface{ Configured() bool }); ok {
		return c.Configured()
	}
	return true
}

// BackfillResult counts jobs added by EnqueueBackfill.
type BackfillResult struct {
	Cast, Watch, Reopened int
	Catalog               bool
	NotConfigured         bool
}

// EnqueueBackfill queues the metadata jobs existing works are missing: cast
// for TMDB works with an empty cast, providers for works never checked, and
// the provider catalog once. A work that already has a job of that kind, in
// any status, is skipped, so running it on every start repeats nothing; only
// jobs skipped because TMDB was not configured are reopened. Without TMDB
// credentials it queues nothing.
func EnqueueBackfill(ctx context.Context, conn *sql.DB, p Providers) (BackfillResult, error) {
	var res BackfillResult
	if !configured(p.Screen) || p.Watch == nil || !configured(p.Watch) {
		res.NotConfigured = true
		return res, nil
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("begin backfill: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	for _, kind := range []string{jobs.KindTMDBCast, jobs.KindTMDBWatch, jobs.KindWatchCatalog, jobs.KindWatchLogo} {
		n, err := jobs.Reopen(ctx, tx, kind, ReasonNotConfigured)
		if err != nil {
			return res, err
		}
		res.Reopened += int(n)
	}
	rows, err := db.New(tx).ListTMDBBackfill(ctx)
	if err != nil {
		return res, fmt.Errorf("list TMDB works: %w", err)
	}
	for _, r := range rows {
		if r.CastCount == 0 {
			added, err := jobs.Enqueue(ctx, tx, jobs.KindTMDBCast, r.ID, jobs.PriorityBackfill)
			if err != nil {
				return res, err
			}
			res.Cast += boolInt(added)
		}
		if r.HasWatch == 0 {
			added, err := jobs.Enqueue(ctx, tx, jobs.KindTMDBWatch, r.ID, jobs.PriorityBackfill)
			if err != nil {
				return res, err
			}
			res.Watch += boolInt(added)
		}
	}
	if res.Catalog, err = jobs.Enqueue(ctx, tx, jobs.KindWatchCatalog, WatchRegion, jobs.PriorityNew); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("commit backfill: %w", err)
	}
	return res, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// WatchProviders is where a TMDB work can be streamed in Korea (subscription
// only), as last fetched. Data by JustWatch via TMDB.
type WatchProviders struct {
	Region    string      `json:"region" doc:"Always KR."`
	Scope     string      `json:"scope" enum:"title,series" doc:"series: a season shows its series' providers."`
	FetchedAt string      `json:"fetchedAt" format:"date-time" doc:"When TMDB was asked. Availability changes over time."`
	Items     []WatchItem `json:"items" nullable:"false" doc:"Empty means checked and none."`
}

// WatchItem is one service. Variants of a fixed platform (e.g. ad tiers) are merged.
type WatchItem struct {
	Key      string  `json:"key" doc:"Fixed platform key (netflix, tving, ...) or tmdb-<id>."`
	Name     string  `json:"name"`
	Platform *string `json:"platform,omitempty" doc:"The matching fixed platform value for entries.platform, if any."`
	LogoURL  *string `json:"logoUrl,omitempty"`
}

// providerIndex is the stored provider list with fixed-platform logos resolved.
type providerIndex struct {
	byID     map[int64]db.WatchProvider
	platform map[string]*string // fixed key -> logo URL
}

func loadProviders(ctx context.Context, q *db.Queries) (providerIndex, error) {
	rows, err := q.ListWatchProviders(ctx)
	if err != nil {
		return providerIndex{}, fmt.Errorf("list watch providers: %w", err)
	}
	idx := providerIndex{byID: make(map[int64]db.WatchProvider, len(rows)), platform: map[string]*string{}}
	rank := map[string]int{}
	for _, r := range rows {
		idx.byID[r.ID] = r
		u := ImageURL(r.LogoPath)
		if u == nil {
			continue
		}
		def, rk, ok := matchPlatform(r.Name, false)
		if !ok {
			continue
		}
		if cur, seen := rank[def.key]; !seen || rk < cur {
			idx.platform[def.key], rank[def.key] = u, rk
		}
	}
	return idx, nil
}

// Platforms is the fixed "어디서 봤나요" list with locally stored logos.
func Platforms(ctx context.Context, q *db.Queries) ([]Platform, error) {
	idx, err := loadProviders(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]Platform, 0, len(platformDefs))
	for _, def := range platformDefs {
		out = append(out, Platform{Key: def.key, Name: def.name, LogoURL: idx.platform[def.key], Theater: def.key == TheaterKey})
	}
	return out, nil
}

// AttachWatch adds the stored providers of a TMDB work to view. Works never
// checked keep WatchProviders nil.
func AttachWatch(ctx context.Context, q *db.Queries, view *Work, extra string) error {
	var holder struct {
		Watch *storedWatch `json:"watch"`
	}
	if json.Unmarshal([]byte(extra), &holder) != nil || holder.Watch == nil || holder.Watch.FetchedAt == "" {
		return nil
	}
	idx, err := loadProviders(ctx, q)
	if err != nil {
		return err
	}
	w := holder.Watch
	out := &WatchProviders{Region: WatchRegion, Scope: catalog.WatchScopeTitle, FetchedAt: w.FetchedAt, Items: []WatchItem{}}
	if w.Scope == catalog.WatchScopeSeries {
		out.Scope = catalog.WatchScopeSeries
	}
	seen := map[string]bool{}
	for _, s := range w.Providers {
		name := s.Name
		if row, ok := idx.byID[s.ID]; ok {
			name = row.Name
		}
		item := WatchItem{Key: "tmdb-" + strconv.FormatInt(s.ID, 10), Name: name}
		if row, ok := idx.byID[s.ID]; ok {
			item.LogoURL = ImageURL(row.LogoPath)
		}
		if def, _, ok := matchPlatform(name, true); ok {
			item.Key, item.Name, item.Platform = def.key, def.name, &def.name
			if u := idx.platform[def.key]; u != nil {
				item.LogoURL = u
			}
		}
		if seen[item.Key] {
			continue
		}
		seen[item.Key] = true
		out.Items = append(out.Items, item)
	}
	view.WatchProviders = out
	return nil
}

// LogBackfill reports a backfill without failing startup.
func LogBackfill(res BackfillResult, err error) {
	switch {
	case err != nil:
		slog.Warn("metadata backfill not queued", "error", err)
	case res.NotConfigured:
		slog.Info("metadata backfill waits for TMDB credentials")
	default:
		slog.Info("metadata backfill queued", "cast", res.Cast, "watch", res.Watch, "catalog", res.Catalog, "reopened", res.Reopened)
	}
}
