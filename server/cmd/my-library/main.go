package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
	_ "time/tzdata" // TZ (e.g. Asia/Seoul) resolves even without zoneinfo on the host

	"my-library/server/internal/api"
	"my-library/server/internal/auth"
	"my-library/server/internal/backup"
	"my-library/server/internal/db"
	"my-library/server/internal/jobs"
	"my-library/server/internal/library"
	"my-library/server/internal/llm"
	"my-library/server/internal/media/books"
	"my-library/server/internal/media/catalog"
	"my-library/server/internal/media/images"
	"my-library/server/internal/media/linkmeta"
	"my-library/server/internal/media/tmdb"
	"my-library/server/internal/media/youtube"
	"my-library/server/web"
)

const usage = `usage:
  my-library [serve]                       run the server (needs APP_PASSWORD, SESSION_SECRET)
  my-library healthcheck                   GET http://127.0.0.1:$PORT/healthz, exit 0 if healthy
  my-library restore [-data DIR] <zip>     restore a backup into an empty DIR (default $DATA_DIR)`

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = run()
	case "healthcheck":
		err = healthcheck()
	case "restore":
		err = restore(args)
	case "-h", "--help", "help":
		fmt.Println(usage)
		return
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func healthcheck() error {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + envOr("PORT", "8080") + "/healthz")
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: status %d", resp.StatusCode)
	}
	return nil
}

func restore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	dataDir := fs.String("data", envOr("DATA_DIR", "./data"), "empty data directory to restore into")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("restore needs exactly one backup zip\n%s", usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	m, err := backup.Restore(ctx, fs.Arg(0), *dataDir)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	log.Printf("restored %d works, %d entries, %d images into %s (backup %s, schema %d, %d images were missing at backup time)",
		m.Works, m.Entries, len(m.Files)-1, *dataDir, m.CreatedAt, m.SchemaVersion, len(m.MissingImages))
	return nil
}

// stopBackground cancels the job worker and report scheduler, stops the daily
// suggestion generation, and returns only after all of them have finished.
// hub.Close is safe to call again after the HTTP shutdown hook already ran it.
func stopBackground(stopWorker, closeHub func(), done ...<-chan struct{}) {
	stopWorker()
	closeHub()
	for _, c := range done {
		<-c
	}
}

func run() error {
	// Refuse to serve without login configured.
	authCfg, err := auth.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	guard, err := auth.New(authCfg)
	if err != nil {
		return err
	}
	dist, err := web.Dist()
	if err != nil {
		return err
	}
	port := envOr("PORT", "8080")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dataDir := envOr("DATA_DIR", "./data")
	conn, err := db.Open(ctx, filepath.Join(dataDir, "library.db"))
	if err != nil {
		return err
	}
	defer conn.Close()

	// One worker per database. It stops before conn.Close (deferred above runs last).
	hub := api.NewHub()
	store := images.New(dataDir, nil)
	queue := jobs.New(conn, store)

	// Keys come from the environment only; a missing key disables that provider.
	screen := tmdb.New()
	providers := library.Providers{
		Screen: screen, Video: youtube.New(), Watch: screen,
		Books: []library.BookSource{{Source: catalog.Kakao, Client: books.NewKakao()}, {Source: catalog.Naver, Client: books.NewNaver()}},
	}
	// Cast and streaming providers for existing works are filled in the
	// background. Each work is queued at most once per kind across restarts.
	library.NewMetadataJobs(conn, providers, store, 0).Register(queue)
	library.LogBackfill(library.EnqueueBackfill(ctx, conn, providers))

	// AI is optional: disabled or unconfigured only changes the settings screen
	// and the summary block. Nothing here calls the provider at startup, and no
	// summary is ever queued except by the detail page's button.
	// The report scheduler below is the one exception: with AI enabled and
	// configured, its first tick at boot may make a missing previous month or
	// year report.
	ai := llm.New(llm.ConfigFromEnv(os.Getenv), llm.DBRecorder{DB: conn})
	if st := ai.Status(); st.Enabled && !st.Configured {
		log.Printf("AI enabled but not configured; missing %v", st.Missing)
	}
	summaries := &library.AISummaries{DB: conn, LLM: ai, Transcripts: youtube.YtDlp{}, Notify: hub.AIEvent}
	summaries.Register(queue)
	// Monthly and yearly reports: after the 1st the month that ended, after
	// January 1 the year that ended, in the TZ time zone. Disabled or
	// unconfigured AI makes every tick a no-op; nothing blocks startup.
	reports := &library.Reporter{DB: conn, LLM: ai, Loc: time.Local}
	reportsDone := make(chan struct{})
	curator := &library.Curator{DB: conn, LLM: ai, Providers: providers}
	banners := library.NewHomeBanners(curator, nil, time.Local)
	bannersDone := make(chan struct{})
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		if err := queue.Run(workerCtx, hub.JobEvent); err != nil {
			log.Printf("job worker stopped: %v", err)
		}
	}()
	go func() {
		defer close(reportsDone)
		reports.Run(workerCtx)
	}()
	go func() {
		defer close(bannersDone)
		banners.Run(workerCtx)
	}()
	// Everything that can still write to the database stops here, before the
	// deferred conn.Close. The HTTP shutdown hook runs hub.Close on its own
	// goroutine and is not awaited, so it cannot be the only place that waits.
	defer stopBackground(stopWorker, hub.Close, workerDone, reportsDone, bannersDone)

	server := &http.Server{
		Addr: ":" + port,
		Handler: api.New(dist, conn, api.Options{
			Auth: guard, DataDir: dataDir, Providers: providers, Hub: hub, Wake: queue.Wake, LLM: ai, AISummaries: summaries,
			Reports: reports, Curator: curator, HomeBanners: banners, LinkFetcher: linkmeta.New(),
		}),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	server.RegisterOnShutdown(hub.Close)
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	log.Printf("my-library listening on :%s", port)
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve HTTP: %w", err)
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return fmt.Errorf("shutdown HTTP: %w", err)
		}
	}
	return nil
}
