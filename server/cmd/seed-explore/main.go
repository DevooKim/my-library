// Command seed-explore fills a fresh, empty directory with many generated works
// for browser checks of library exploration. It never touches an existing database.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

func main() {
	dir := flag.String("dir", "", "empty directory for the temporary DATA_DIR")
	count := flag.Int("n", 400, "number of works to generate")
	flag.Parse()
	if err := run(context.Background(), *dir, *count); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, dir string, count int) error {
	if dir == "" || count < 1 {
		return errors.New("usage: seed-explore -dir <empty dir> [-n 400]")
	}
	path := filepath.Join(dir, "library.db")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	fixture, err := os.ReadFile("../web/src/fixtures/works.json")
	if err != nil {
		return fmt.Errorf("read Web fixture: %w", err)
	}
	var templates []library.Work
	if err := json.Unmarshal(fixture, &templates); err != nil {
		return fmt.Errorf("decode Web fixture: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("reserve fresh SQLite file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close reserved SQLite file: %w", err)
	}
	conn, err := db.Open(ctx, path)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := seed(ctx, conn, templates, count); err != nil {
		return err
	}
	fmt.Printf("%s: %d개 추가\n", path, count)
	return nil
}

func seed(ctx context.Context, conn *sql.DB, templates []library.Work, count int) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	q := db.New(tx)
	statuses := []string{"done", "in_progress", "wishlist", "dropped"}
	reviews := []string{"", "", "밤에 다시 보고 싶다", "", "모래 폭풍과 사운드가 오래 남는다.", ""}
	base := time.Now().UTC().Add(-time.Duration(count) * time.Minute)
	for i := range count {
		w := templates[i%len(templates)]
		id := fmt.Sprintf("explore-%04d", i)
		title := fmt.Sprintf("%s %03d", w.Title, i)
		if i < len(templates) {
			title = w.Title // keep the original Korean titles once, so "파트" finds "듄: 파트 2"
		}
		stamp := base.Add(time.Duration(i) * time.Minute).Format(db.TimestampLayout)
		var rating *int64
		if i%3 != 0 {
			rating = new(int64(1 + i%10))
		}
		var review *string
		if r := reviews[i%len(reviews)]; r != "" {
			review = &r
		}
		source, sourceID := "manual", id
		creators, err := json.Marshal(w.Creators)
		if err != nil {
			return fmt.Errorf("encode creators: %w", err)
		}
		extra, err := json.Marshal(w.Artwork)
		if err != nil {
			return fmt.Errorf("encode artwork: %w", err)
		}
		if _, err := q.InsertSeedWork(ctx, db.InsertSeedWorkParams{
			ID: id, Type: w.Type, Source: source, SourceID: sourceID, Title: title, OriginalTitle: w.OriginalTitle,
			Creators: string(creators), ReleaseDate: w.ReleaseDate, RuntimeMin: w.RuntimeMin, EpisodeCount: w.EpisodeCount,
			EpisodeRuntime: w.EpisodeRuntime, DurationSec: w.DurationSec, PageCount: w.PageCount, Description: w.Description,
			DominantColor: &w.Color, Extra: string(extra), CreatedAt: stamp, UpdatedAt: stamp,
		}); err != nil {
			return fmt.Errorf("insert work %s: %w", id, err)
		}
		if err := q.InsertSeedEntry(ctx, db.InsertSeedEntryParams{
			ID: id, WorkID: id, Status: statuses[i%len(statuses)], Rating: rating, Review: review,
			CreatedAt: stamp, UpdatedAt: stamp,
		}); err != nil {
			return fmt.Errorf("insert entry %s: %w", id, err)
		}
	}
	return tx.Commit()
}
