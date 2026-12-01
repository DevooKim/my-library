package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	fixture, err := os.ReadFile("../web/src/fixtures/works.json")
	if err != nil {
		return fmt.Errorf("read Web fixture: %w", err)
	}
	var works []library.Work
	if err := json.Unmarshal(fixture, &works); err != nil {
		return fmt.Errorf("decode Web fixture: %w", err)
	}
	// Ignore DATA_DIR: this command only seeds the separate development database.
	const path = "../data/dev/library.db"
	conn, err := db.Open(ctx, path)
	if err != nil {
		return err
	}
	defer conn.Close()
	count, err := seed(ctx, conn, works)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %d개 추가\n", path, count)
	return nil
}

func seed(ctx context.Context, conn *sql.DB, works []library.Work) (int64, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin fixture import: %w", err)
	}
	defer tx.Rollback()
	q := db.New(tx)
	var count int64
	for _, work := range works {
		added, err := seedWork(ctx, q, work)
		if err != nil {
			return 0, fmt.Errorf("seed %q: %w", work.ID, err)
		}
		count += added
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit fixture import: %w", err)
	}
	return count, nil
}

func seedWork(ctx context.Context, q *db.Queries, w library.Work) (int64, error) {
	updated, err := time.Parse(time.RFC3339, w.UpdatedAt)
	if err != nil {
		return 0, fmt.Errorf("parse updatedAt: %w", err)
	}
	source, sourceID := "manual", w.ID
	var url *string
	if w.Type == "youtube" && w.VideoID != nil {
		source, sourceID = "youtube", *w.VideoID
		url = new("https://www.youtube.com/watch?v=" + sourceID)
	}
	creators, err := json.Marshal(w.Creators)
	if err != nil {
		return 0, fmt.Errorf("encode creators: %w", err)
	}
	extra, err := json.Marshal(w.Artwork)
	if err != nil {
		return 0, fmt.Errorf("encode artwork: %w", err)
	}
	timestamp := updated.UTC().Format(db.TimestampLayout)
	added, err := q.InsertSeedWork(ctx, db.InsertSeedWorkParams{
		ID: w.ID, Type: w.Type, Source: source, SourceID: sourceID, Title: w.Title, OriginalTitle: w.OriginalTitle,
		Creators: string(creators), ReleaseDate: w.ReleaseDate, RuntimeMin: w.RuntimeMin, EpisodeCount: w.EpisodeCount,
		EpisodeRuntime: w.EpisodeRuntime, DurationSec: w.DurationSec, PageCount: w.PageCount, Description: w.Description,
		Url: url, DominantColor: &w.Color, Extra: string(extra), CreatedAt: timestamp, UpdatedAt: timestamp,
	})
	if err != nil {
		return 0, fmt.Errorf("insert work: %w", err)
	}
	if added == 0 {
		return 0, nil
	}
	if err := q.InsertSeedEntry(ctx, db.InsertSeedEntryParams{
		ID: w.ID, WorkID: w.ID, Status: w.Status, Rating: w.Rating, Review: w.Review,
		StartedAt: w.StartedAt, FinishedAt: w.FinishedAt, CreatedAt: timestamp, UpdatedAt: timestamp,
	}); err != nil {
		return 0, fmt.Errorf("insert entry: %w", err)
	}
	return added, nil
}
