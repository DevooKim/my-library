package backup

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const ExportFormat = "my-library-export"

// ExportTag is a tag attached to a work.
type ExportTag struct {
	Name   string `json:"name"`
	Source string `json:"source" enum:"ai,user"`
}

// ExportEntry is the personal record. Rating is in half stars (1-10).
type ExportEntry struct {
	Status     string  `json:"status" enum:"wishlist,in_progress,done,dropped"`
	Rating     *int64  `json:"rating" doc:"Half-star units, 1-10 (2 = one star)."`
	Review     *string `json:"review"`
	Platform   *string `json:"platform"`
	StartedAt  *string `json:"startedAt"`
	FinishedAt *string `json:"finishedAt"`
	CreatedAt  string  `json:"createdAt"`
	UpdatedAt  string  `json:"updatedAt"`
}

// ExportRound is one viewing or reading. Round 1 mirrors the entry's
// finishedAt, rating and platform; it is not an extra viewing.
type ExportRound struct {
	Number     int64   `json:"number"`
	FinishedAt *string `json:"finishedAt"`
	Rating     *int64  `json:"rating" doc:"Half-star units, 1-10."`
	Platform   *string `json:"platform"`
	CreatedAt  string  `json:"createdAt"`
	UpdatedAt  string  `json:"updatedAt"`
}

// ExportWork is one work with its metadata, record, rounds and tags.
type ExportWork struct {
	ID             string          `json:"id"`
	Type           string          `json:"type" enum:"movie,tv,youtube,book"`
	Source         string          `json:"source"`
	SourceID       string          `json:"sourceId"`
	Title          string          `json:"title"`
	OriginalTitle  *string         `json:"originalTitle"`
	Creators       []string        `json:"creators" nullable:"false"`
	ReleaseDate    *string         `json:"releaseDate"`
	RuntimeMin     *int64          `json:"runtimeMin"`
	EpisodeCount   *int64          `json:"episodeCount"`
	EpisodeRuntime *int64          `json:"episodeRuntime"`
	DurationSec    *int64          `json:"durationSec"`
	PageCount      *int64          `json:"pageCount"`
	Description    *string         `json:"description"`
	URL            *string         `json:"url"`
	PosterPath     *string         `json:"posterPath" doc:"DATA_DIR-relative stored image, if any."`
	BackdropPath   *string         `json:"backdropPath"`
	Cast           []string        `json:"cast" nullable:"false" doc:"Billed cast from extra.cast (TMDB), in order."`
	Extra          json.RawMessage `json:"extra" doc:"Provider metadata object."`
	CreatedAt      string          `json:"createdAt"`
	UpdatedAt      string          `json:"updatedAt"`
	Entry          *ExportEntry    `json:"entry"`
	Tags           []ExportTag     `json:"tags" nullable:"false"`
	Rounds         []ExportRound   `json:"rounds" nullable:"false"`
}

// Export is the human-readable JSON export.
type Export struct {
	Format     string       `json:"format"`
	Version    int          `json:"version"`
	ExportedAt string       `json:"exportedAt" format:"date-time"`
	Works      []ExportWork `json:"works" nullable:"false"`
}

// ReadExport loads active library works in one read transaction, oldest first.
func ReadExport(ctx context.Context, conn *sql.DB, now time.Time) (Export, error) {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Export{}, fmt.Errorf("begin export: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // read-only
	out := Export{Format: ExportFormat, Version: 1, ExportedAt: now.UTC().Format(time.RFC3339), Works: []ExportWork{}}
	rows, err := tx.QueryContext(ctx, `
SELECT w.id, w.type, w.source, w.source_id, w.title, w.original_title, w.creators, w.release_date,
  w.runtime_min, w.episode_count, w.episode_runtime, w.duration_sec, w.page_count, w.description, w.url,
  w.poster_path, w.backdrop_path, w.extra, w.created_at, w.updated_at,
  e.status, e.rating, e.review, e.platform, e.started_at, e.finished_at, e.created_at, e.updated_at
FROM works w LEFT JOIN entries e ON e.work_id = w.id
WHERE w.removed_at IS NULL
ORDER BY w.created_at, w.id`)
	if err != nil {
		return Export{}, fmt.Errorf("query export: %w", err)
	}
	defer rows.Close()
	index := map[string]int{}
	for rows.Next() {
		var w ExportWork
		var creators, extra string
		var status, eCreated, eUpdated sql.NullString
		e := ExportEntry{}
		if err := rows.Scan(&w.ID, &w.Type, &w.Source, &w.SourceID, &w.Title, &w.OriginalTitle, &creators, &w.ReleaseDate,
			&w.RuntimeMin, &w.EpisodeCount, &w.EpisodeRuntime, &w.DurationSec, &w.PageCount, &w.Description, &w.URL,
			&w.PosterPath, &w.BackdropPath, &extra, &w.CreatedAt, &w.UpdatedAt,
			&status, &e.Rating, &e.Review, &e.Platform, &e.StartedAt, &e.FinishedAt, &eCreated, &eUpdated); err != nil {
			return Export{}, fmt.Errorf("scan export: %w", err)
		}
		if err := json.Unmarshal([]byte(creators), &w.Creators); err != nil {
			return Export{}, fmt.Errorf("decode creators of %s: %w", w.ID, err)
		}
		if w.Creators == nil {
			w.Creators = []string{}
		}
		w.Extra = json.RawMessage(extra)
		w.Cast = castOf(extra)
		if status.Valid {
			e.Status, e.CreatedAt, e.UpdatedAt = status.String, eCreated.String, eUpdated.String
			w.Entry = &e
		}
		w.Tags = []ExportTag{}
		w.Rounds = []ExportRound{}
		index[w.ID] = len(out.Works)
		out.Works = append(out.Works, w)
	}
	if err := rows.Err(); err != nil {
		return Export{}, fmt.Errorf("read export: %w", err)
	}
	tags, err := tx.QueryContext(ctx, `SELECT wt.work_id, t.name, wt.source FROM work_tags wt JOIN tags t ON t.id = wt.tag_id ORDER BY wt.work_id, t.name`)
	if err != nil {
		return Export{}, fmt.Errorf("query tags: %w", err)
	}
	defer tags.Close()
	for tags.Next() {
		var id string
		var tag ExportTag
		if err := tags.Scan(&id, &tag.Name, &tag.Source); err != nil {
			return Export{}, fmt.Errorf("scan tag: %w", err)
		}
		if i, ok := index[id]; ok {
			out.Works[i].Tags = append(out.Works[i].Tags, tag)
		}
	}
	if err := tags.Err(); err != nil {
		return Export{}, fmt.Errorf("read tags: %w", err)
	}
	rounds, err := tx.QueryContext(ctx, `SELECT work_id, number, finished_at, rating, platform, created_at, updated_at FROM rounds ORDER BY work_id, number`)
	if err != nil {
		return Export{}, fmt.Errorf("query rounds: %w", err)
	}
	defer rounds.Close()
	for rounds.Next() {
		var id string
		var r ExportRound
		if err := rounds.Scan(&id, &r.Number, &r.FinishedAt, &r.Rating, &r.Platform, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return Export{}, fmt.Errorf("scan round: %w", err)
		}
		if i, ok := index[id]; ok {
			out.Works[i].Rounds = append(out.Works[i].Rounds, r)
		}
	}
	if err := rounds.Err(); err != nil {
		return Export{}, fmt.Errorf("read rounds: %w", err)
	}
	return out, nil
}

var csvHeader = []string{
	"id", "type", "title", "originalTitle", "creators", "releaseDate", "status", "rating", "stars",
	"review", "platform", "startedAt", "finishedAt", "tags", "source", "sourceId", "url", "createdAt", "updatedAt",
	"rounds", "cast",
}

// csvRound is one element of the CSV "rounds" cell: a JSON array per work.
type csvRound struct {
	Number     int64   `json:"number"`
	FinishedAt *string `json:"finishedAt"`
	Rating     *int64  `json:"rating"`
	Platform   *string `json:"platform"`
}

// WriteCSV writes one row per work (the last column holds every round as a JSON array), UTF-8 with a BOM so spreadsheet apps read Korean.
// Free-text cells that start like a formula get a leading apostrophe.
func WriteCSV(w io.Writer, ex Export) error {
	if _, err := io.WriteString(w, "\uFEFF"); err != nil {
		return fmt.Errorf("write CSV: %w", err)
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(csvHeader); err != nil {
		return fmt.Errorf("write CSV: %w", err)
	}
	for _, work := range ex.Works {
		e := work.Entry
		if e == nil {
			e = &ExportEntry{}
		}
		rating, stars := "", ""
		if e.Rating != nil {
			rating = strconv.FormatInt(*e.Rating, 10)
			stars = strconv.FormatFloat(float64(*e.Rating)/2, 'f', -1, 64)
		}
		tags := make([]string, len(work.Tags))
		for i, t := range work.Tags {
			tags[i] = t.Name
		}
		rounds := make([]csvRound, len(work.Rounds))
		for i, r := range work.Rounds {
			rounds[i] = csvRound{Number: r.Number, FinishedAt: r.FinishedAt, Rating: r.Rating, Platform: r.Platform}
		}
		roundsJSON, err := json.Marshal(rounds)
		if err != nil {
			return fmt.Errorf("encode rounds: %w", err)
		}
		row := []string{
			work.ID, work.Type, text(work.Title), text(str(work.OriginalTitle)), text(strings.Join(work.Creators, " / ")),
			str(work.ReleaseDate), e.Status, rating, stars, text(str(e.Review)), text(str(e.Platform)), str(e.StartedAt), str(e.FinishedAt),
			text(strings.Join(tags, " / ")), work.Source, text(work.SourceID), text(str(work.URL)), work.CreatedAt, work.UpdatedAt,
			string(roundsJSON), text(strings.Join(work.Cast, " / ")),
		}
		if err := cw.Write(row); err != nil {
			return fmt.Errorf("write CSV: %w", err)
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return fmt.Errorf("write CSV: %w", err)
	}
	return nil
}

// castOf reads extra.cast; a missing or malformed value is an empty list.
func castOf(extra string) []string {
	var v struct {
		Cast []string `json:"cast"`
	}
	if json.Unmarshal([]byte(extra), &v) != nil || v.Cast == nil {
		return []string{}
	}
	return v.Cast
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func text(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
