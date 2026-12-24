package api

import (
	"context"
	"database/sql"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"my-library/server/internal/auth"
	"my-library/server/internal/library"
	"my-library/server/internal/llm"
	"my-library/server/internal/media/images"
)

type healthOutput struct {
	Status int
	Body   struct {
		Status string `json:"status"`
	}
}

// Options wires the metadata providers, artwork storage and event stream.
// Zero values are valid: providers report not_configured, images 404, and
// /api/events stays open without events. A nil Auth is not "open": every
// protected route answers 401.
type Options struct {
	Auth      *auth.Guard
	DataDir   string // serves DATA_DIR/images at /api/images/
	Providers library.Providers
	Hub       *Hub
	Wake      func()      // nudges the job worker after a registration commits
	LLM       *llm.Client // nil reads as disabled
	// AISummaries serves YouTube summaries; nil answers as if AI were disabled.
	AISummaries *library.AISummaries
	// Reports makes and lists AI reports. Share the scheduler's instance so
	// both use one lock; nil builds one from the connection and LLM.
	Reports *library.Reporter
	// Curator is shared with HomeBanners when the server runs the banner scheduler;
	// nil builds one from the connection, LLM and providers.
	Curator *library.Curator
	// HomeBanners serves and pre-generates home banner slides. Share the
	// scheduler's instance so both use one lock; nil builds one from Curator.
	HomeBanners *library.HomeBanners
	// LinkFetcher reads shared pages for POST /api/works/from-link. nil skips
	// page reads (tests inject a mock; main wires the SSRF-safe linkmeta fetcher).
	LinkFetcher library.LinkFetcher
	// Now is used by quick parse and daily suggestions; nil is time.Now.
	Now func() time.Time
	// SuggestionsLoc sets the daily rollover timezone; nil is time.Local.
	SuggestionsLoc *time.Location
	// BannerLoc sets the home banner's day and time slots; nil uses SuggestionsLoc, then time.Local.
	BannerLoc *time.Location
}

// OpenAPI builds the same contract as the HTTP server without opening a database.
func OpenAPI() *huma.OpenAPI { return register(chi.NewRouter(), nil, Options{}).OpenAPI() }

func healthz(conn *sql.DB) func(context.Context, *struct{}) (*healthOutput, error) {
	return func(ctx context.Context, _ *struct{}) (*healthOutput, error) {
		out := &healthOutput{Status: http.StatusOK}
		out.Body.Status = "ok"
		if conn != nil {
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if err := conn.PingContext(pctx); err != nil {
				out.Status = http.StatusServiceUnavailable
				out.Body.Status = "unavailable"
			}
		}
		return out, nil
	}
}

func register(r chi.Router, conn *sql.DB, opts Options) huma.API {
	api := humachi.New(r, huma.DefaultConfig("my-library", "0.1.0"))
	huma.Get(api, "/healthz", healthz(conn), func(op *huma.Operation) {
		op.OperationID = "healthz"
		op.Description = "Public. 200 {status: ok}, or 503 {status: unavailable} when the database does not answer."
	})
	registerAuth(api, opts.Auth)
	registerLibrary(api, conn, opts.Hub)
	registerRounds(api, conn)
	registerStats(api, conn)
	registerSettings(api, conn, opts.Hub)
	registerMedia(api, conn, opts)
	registerEvents(api, opts.Hub)
	registerBackup(api, conn, opts.DataDir)
	registerImport(api, conn, opts.Hub)
	registerAI(api, opts.LLM)
	registerAISummary(api, conn, opts)
	registerQuickParse(api, conn, opts)
	registerCurate(api, conn, opts)
	registerReports(api, conn, opts)
	return api
}

// New serves health, API routes, the MCP endpoint, stored artwork, and the embedded production SPA.
// Every route that reads user data lives under /api so one auth policy can cover it.
func New(dist fs.FS, conn *sql.DB, opts Options) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler { return guardHandler(opts.Auth, next) })
	register(r, conn, opts)
	r.Handle(mcpPath, newMCP(r))
	r.Get(library.ImagePrefix+"{name}", serveImage(opts.DataDir))
	r.Head(library.ImagePrefix+"{name}", serveImage(opts.DataDir))
	previews := images.New("", nil).Thumbnail
	r.Get("/api/catalog/posters/{name}", catalogPreview(tmdbPoster, previews))
	r.Get("/api/catalog/covers/{name}", catalogPreview(kakaoCover, previews))
	r.Get("/api/catalog/videos/{name}", catalogPreview(youtubeStill, previews))
	r.HandleFunc("/*", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api" || strings.HasPrefix(req.URL.Path, "/api/") {
			http.NotFound(w, req)
			return
		}
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		name := strings.Trim(req.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		if !fs.ValidPath(name) {
			http.NotFound(w, req)
			return
		}
		info, err := fs.Stat(dist, name)
		if err == nil && !info.IsDir() {
			if strings.HasPrefix(name, "assets/") || strings.HasPrefix(name, "fonts/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else if name == "index.html" || name == "sw.js" || name == "manifest.webmanifest" {
				w.Header().Set("Cache-Control", "no-cache")
			}
			http.FileServerFS(dist).ServeHTTP(w, req)
			return
		}
		// Missing assets must stay 404, not return HTML with a successful status.
		if (name != "index.html" && strings.Contains(path.Base(name), ".")) || strings.HasPrefix(name, "assets/") {
			http.NotFound(w, req)
			return
		}
		index, err := fs.ReadFile(dist, "index.html")
		if err != nil {
			http.Error(w, "SPA build unavailable; run make build or use Vite on :5173", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		if req.Method != http.MethodHead {
			_, _ = w.Write(index)
		}
	})
	return r
}

// Search previews come through this server, so the browser never talks to a provider's image CDN.
// A route takes only the image's own name; the host and the rest of the address are fixed here.
var (
	tmdbPosterName   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}\.jpg$`)
	kakaoCoverName   = regexp.MustCompile(`^([0-9]{1,12})-([0-9]{8,14})\.jpg$`)
	youtubeStillName = regexp.MustCompile(`^([a-zA-Z0-9_-]{11})\.jpg$`)
)

func tmdbPoster(name string) string {
	if !tmdbPosterName.MatchString(name) {
		return ""
	}
	return "https://image.tmdb.org/t/p/w185/" + name
}

func kakaoCover(name string) string {
	m := kakaoCoverName.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return "https://t1.daumcdn.net/lbook/image/" + m[1] + "?timestamp=" + m[2]
}

func youtubeStill(name string) string {
	m := youtubeStillName.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	// hqdefault exists for every video; the larger sizes do not.
	return "https://i.ytimg.com/vi/" + m[1] + "/hqdefault.jpg"
}

func catalogPreview(address func(name string) string, thumbnail func(context.Context, string) ([]byte, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		name := chi.URLParam(req, "name")
		source := address(name)
		if source == "" {
			http.NotFound(w, req)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
		defer cancel()
		data, err := thumbnail(ctx, source)
		if err != nil {
			http.NotFound(w, req)
			return
		}
		etag := `"` + name + `"`
		w.Header().Set("Cache-Control", "private, max-age=604800")
		w.Header().Set("ETag", etag)
		if req.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(data)
	}
}
