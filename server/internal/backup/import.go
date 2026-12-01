package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

// CSV import limits. A full export of a personal library is far below them.
const (
	ImportMaxBytes  = 5 << 20
	ImportMaxRows   = 5000
	importMaxRounds = 200
	importMaxTags   = 30
	importMaxNames  = 20
)

// Import outcomes of one CSV row.
const (
	ImportAdd       = "add"
	ImportDuplicate = "duplicate"
	ImportInvalid   = "invalid"
)

// ImportFileError rejects a whole file (encoding, header, size, broken CSV).
// Nothing is read or written. Message is shown to the user as is.
type ImportFileError struct{ Message string }

func (e *ImportFileError) Error() string { return e.Message }

func fileError(format string, args ...any) error {
	return &ImportFileError{Message: fmt.Sprintf(format, args...)}
}

// ImportRow is one row that is skipped, or added with a note.
type ImportRow struct {
	Line    int    `json:"line" doc:"CSV record number; the header is 1."`
	Title   string `json:"title"`
	Outcome string `json:"outcome" enum:"add,duplicate,invalid"`
	Reason  string `json:"reason"`
}

// ImportReport describes a preview or a finished import. A preview runs the
// same writes and rolls them back, so its counts are what a commit would do
// unless the library changes in between.
type ImportReport struct {
	Committed  bool        `json:"committed" doc:"false for a preview: nothing was saved."`
	Total      int         `json:"total" doc:"Data rows read (blank lines are ignored)."`
	Added      int         `json:"added"`
	Duplicates int         `json:"duplicates"`
	Invalid    int         `json:"invalid"`
	Rounds     int         `json:"rounds" doc:"Extra rounds (2nd and later) added."`
	Columns    []string    `json:"columns" nullable:"false" doc:"Known columns found in the header."`
	Missing    []string    `json:"missing" nullable:"false" doc:"Optional known columns the file does not have (e.g. platform, rounds, cast in older exports)."`
	Ignored    []string    `json:"ignored" nullable:"false" doc:"Unknown header names; their cells are not read."`
	Rows       []ImportRow `json:"rows" nullable:"false" doc:"Skipped rows, and added rows with a note, in file order."`
}

var (
	requiredColumns = []string{"type", "title", "status", "source", "sourceId"}
	optionalColumns = []string{"id", "originalTitle", "creators", "releaseDate", "rating", "stars", "review", "platform",
		"startedAt", "finishedAt", "tags", "url", "createdAt", "updatedAt", "rounds", "cast"}

	tmdbID    = regexp.MustCompile(`^(movie|tv):[1-9][0-9]{0,9}(-s[0-9]{1,3})?$`)
	videoID   = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	isbnID    = regexp.MustCompile(`^([0-9]{9}[0-9X]|[0-9]{13})$`)
	manualID  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	urlHosts  = map[string][]string{"tmdb": {"themoviedb.org"}, "youtube": {"youtube.com"}, "kakao": {"daum.net", "kakao.com"}, "naver": {"naver.com"}, "aladin": {"aladin.co.kr"}}
	bookSrc   = []string{"kakao", "naver", "aladin"}
	statusSet = []string{"wishlist", "in_progress", "done", "dropped"}
)

// importRound is one element of the CSV "rounds" cell.
type importRound struct {
	Number     int64   `json:"number"`
	FinishedAt *string `json:"finishedAt"`
	Rating     *int64  `json:"rating"`
	Platform   *string `json:"platform"`
}

// importWork is a validated row ready to insert.
type importWork struct {
	line                       int
	kind, source, sourceID     string
	title                      string
	originalTitle, releaseDate *string
	creators, tags, cast       []string
	status                     string
	rating                     *int64
	review, platform           *string
	startedAt, finishedAt      *string
	url                        *string
	createdAt, updatedAt       string
	rounds                     []importRound
	hasRounds                  bool
	notes                      []string
}

type parsedRow struct {
	line  int
	title string
	work  *importWork
	err   string
}

type parsedFile struct {
	report ImportReport
	rows   []parsedRow
}

// ImportCSV reads a CSV in the export layout (current or older headers) and
// adds the works it does not have yet. With commit false it is a dry run:
// every write happens inside a transaction that is rolled back. With commit
// true the whole import is one transaction: a database error or a cancelled
// request saves nothing. Rows that fail validation are skipped and reported;
// existing works are never changed. No URL in the file is ever fetched.
func ImportCSV(ctx context.Context, conn *sql.DB, data []byte, commit bool, now time.Time) (ImportReport, error) {
	parsed, err := parseImport(data, now)
	if err != nil {
		return ImportReport{}, err
	}
	report := parsed.report
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return ImportReport{}, fmt.Errorf("begin import: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a preview always rolls back
	seen := map[string]bool{}
	for _, row := range parsed.rows {
		if err := ctx.Err(); err != nil {
			return ImportReport{}, err
		}
		if row.work == nil {
			report.Invalid++
			report.Rows = append(report.Rows, ImportRow{Line: row.line, Title: row.title, Outcome: ImportInvalid, Reason: row.err})
			continue
		}
		w := row.work
		key := dedupeKey(w)
		dup := seen[key]
		if !dup {
			if dup, err = existsInDB(ctx, tx, w); err != nil {
				return ImportReport{}, err
			}
		}
		if dup {
			report.Duplicates++
			report.Rows = append(report.Rows, ImportRow{Line: w.line, Title: w.title, Outcome: ImportDuplicate, Reason: duplicateReason(w, seen[key])})
			continue
		}
		seen[key] = true
		rounds, err := insertImported(ctx, tx, w)
		if err != nil {
			if ctx.Err() != nil {
				return ImportReport{}, ctx.Err()
			}
			var skip rowError
			if !errors.As(err, &skip) {
				return ImportReport{}, err
			}
			report.Invalid++
			report.Rows = append(report.Rows, ImportRow{Line: w.line, Title: w.title, Outcome: ImportInvalid, Reason: string(skip)})
			continue
		}
		report.Added++
		report.Rounds += rounds
		if len(w.notes) > 0 {
			report.Rows = append(report.Rows, ImportRow{Line: w.line, Title: w.title, Outcome: ImportAdd, Reason: strings.Join(w.notes, " ")})
		}
	}
	if !commit {
		return report, nil
	}
	if err := ctx.Err(); err != nil {
		return ImportReport{}, err
	}
	if err := tx.Commit(); err != nil {
		return ImportReport{}, fmt.Errorf("commit import: %w", err)
	}
	report.Committed = true
	return report, nil
}

func parseImport(data []byte, now time.Time) (parsedFile, error) {
	out := parsedFile{report: ImportReport{Columns: []string{}, Missing: []string{}, Ignored: []string{}, Rows: []ImportRow{}}}
	if len(data) > ImportMaxBytes {
		return out, fileError("파일이 너무 커요. %dMB까지 가져올 수 있어요.", ImportMaxBytes>>20)
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if len(bytes.TrimSpace(data)) == 0 {
		return out, fileError("빈 파일이에요.")
	}
	if !utf8.Valid(data) {
		return out, fileError("UTF-8 CSV만 가져올 수 있어요. 스프레드시트에서 ‘CSV UTF-8’로 저장해 주세요.")
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return out, fileError("첫 줄(열 이름)을 읽지 못했어요.")
	}
	index := map[string]int{}
	for i, name := range header {
		name = strings.TrimSpace(name)
		if _, dup := index[name]; dup {
			return out, fileError("열 이름 ‘%s’가 두 번 있어요.", name)
		}
		index[name] = i
		if !slices.Contains(requiredColumns, name) && !slices.Contains(optionalColumns, name) {
			out.report.Ignored = append(out.report.Ignored, name)
		}
	}
	var missing []string
	for _, name := range requiredColumns {
		if _, ok := index[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return out, fileError("이 앱에서 내보낸 CSV가 아니에요. 필요한 열이 없어요: %s", strings.Join(missing, ", "))
	}
	for _, name := range append(slices.Clone(requiredColumns), optionalColumns...) {
		if _, ok := index[name]; ok {
			out.report.Columns = append(out.report.Columns, name)
		} else {
			out.report.Missing = append(out.report.Missing, name)
		}
	}
	for record := 2; ; record++ {
		fields, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			line := record
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				line = pe.StartLine
			}
			return out, fileError("%d번째 줄 근처의 CSV 형식이 깨져 있어요(따옴표를 확인해 주세요). 아무것도 가져오지 않았어요.", line)
		}
		if out.report.Total++; out.report.Total > ImportMaxRows {
			return out, fileError("행이 너무 많아요. %d행까지 가져올 수 있어요.", ImportMaxRows)
		}
		cell := func(name string) string {
			if i, ok := index[name]; ok && i < len(fields) {
				return strings.TrimSpace(fields[i])
			}
			return ""
		}
		row := parsedRow{line: record, title: unguard(cell("title"))}
		if len(fields) != len(header) {
			row.err = fmt.Sprintf("열 개수가 열 이름과 달라요(%d개, 필요 %d개).", len(fields), len(header))
		} else {
			row.work, row.err = validateRow(record, cell, now)
		}
		out.rows = append(out.rows, row)
	}
	return out, nil
}

// unguard removes the apostrophe the export puts before cells that look like
// a formula (= + - @ tab CR). Other leading apostrophes are kept.
func unguard(s string) string {
	if len(s) >= 2 && s[0] == '\'' && strings.ContainsRune("=+-@\t\r", rune(s[1])) {
		return s[1:]
	}
	return s
}

func optText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func validDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

func optDate(cell, label string) (*string, string) {
	if cell == "" {
		return nil, ""
	}
	if !validDate(cell) {
		return nil, label + "는 YYYY-MM-DD 날짜여야 해요."
	}
	return &cell, ""
}

func stamp(cell string, fallback time.Time) string {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, cell); err == nil {
			return t.UTC().Format(db.TimestampLayout)
		}
	}
	return fallback.UTC().Format(db.TimestampLayout)
}

func splitNames(cell string, max, maxRunes int) ([]string, bool) {
	out := []string{}
	if cell == "" {
		return out, true
	}
	for _, part := range strings.Split(cell, " / ") {
		if part = strings.TrimSpace(part); part == "" || slices.Contains(out, part) {
			continue
		}
		if utf8.RuneCountInString(part) > maxRunes {
			return nil, false
		}
		out = append(out, part)
	}
	return out, len(out) <= max
}

func validateRow(line int, cell func(string) string, now time.Time) (*importWork, string) {
	w := &importWork{line: line, kind: cell("type"), source: cell("source"), sourceID: unguard(cell("sourceId")), title: unguard(cell("title"))}
	if w.title == "" {
		return nil, "제목이 비어 있어요."
	}
	if utf8.RuneCountInString(w.title) > 300 {
		return nil, "제목이 300자를 넘어요."
	}
	if msg := validateSource(w); msg != "" {
		return nil, msg
	}
	if v := unguard(cell("originalTitle")); v != "" {
		if utf8.RuneCountInString(v) > 300 {
			return nil, "원제가 300자를 넘어요."
		}
		w.originalTitle = &v
	}
	var ok bool
	if w.creators, ok = splitNames(unguard(cell("creators")), importMaxNames, 200); !ok {
		return nil, "만든 사람이 너무 많거나 길어요."
	}
	var msg string
	if w.releaseDate, msg = optDate(cell("releaseDate"), "공개일"); msg != "" {
		return nil, msg
	}
	if w.status = cell("status"); !slices.Contains(statusSet, w.status) {
		if w.status == "" {
			return nil, "상태가 비어 있어요."
		}
		return nil, "상태는 wishlist, in_progress, done, dropped 중 하나여야 해요."
	}
	if w.rating, msg = parseRating(cell("rating"), cell("stars")); msg != "" {
		return nil, msg
	}
	if v := unguard(cell("review")); v != "" {
		if strings.ContainsAny(v, "\r\n") {
			return nil, "한줄평에 줄바꿈이 있어요."
		}
		if utf8.RuneCountInString(v) > 1000 {
			return nil, "한줄평이 1000자를 넘어요."
		}
		w.review = &v
	}
	if w.platform, msg = parsePlatform(unguard(cell("platform"))); msg != "" {
		return nil, msg
	}
	if w.startedAt, msg = optDate(cell("startedAt"), "시작일"); msg != "" {
		return nil, msg
	}
	if w.finishedAt, msg = optDate(cell("finishedAt"), "완료일"); msg != "" {
		return nil, msg
	}
	tags, ok := splitNames(unguard(cell("tags")), importMaxTags, 200)
	if !ok {
		return nil, "태그가 너무 많거나 길어요."
	}
	w.tags = library.NormalizeTags(tags, importMaxTags)
	if w.source == "tmdb" {
		cast, _ := splitNames(unguard(cell("cast")), 1000, 1000)
		w.cast = library.CleanCast(cast)
	}
	w.url = importURL(w, unguard(cell("url")))
	w.createdAt = stamp(cell("createdAt"), now)
	w.updatedAt = stamp(cell("updatedAt"), now)
	if w.updatedAt < w.createdAt {
		w.updatedAt = w.createdAt
	}
	if msg = parseRounds(w, cell("rounds")); msg != "" {
		return nil, msg
	}
	return w, ""
}

func validateSource(w *importWork) string {
	ok := false
	switch w.source {
	case "tmdb":
		ok = w.kind == "movie" || w.kind == "tv"
	case "youtube":
		ok = w.kind == "youtube"
	case "kakao", "naver", "aladin":
		ok = w.kind == "book"
	case "manual":
		ok = slices.Contains([]string{"movie", "tv", "youtube", "book"}, w.kind)
	default:
		return "출처(source)를 알 수 없어요."
	}
	if !ok {
		return "종류(type)와 출처(source)가 맞지 않아요."
	}
	switch w.source {
	case "tmdb":
		m := tmdbID.FindStringSubmatch(w.sourceID)
		if m == nil || m[1] != w.kind || (w.kind == "movie" && m[2] != "") {
			return "TMDB 식별자(sourceId)가 올바르지 않아요."
		}
	case "youtube":
		if !videoID.MatchString(w.sourceID) {
			return "유튜브 영상 ID가 올바르지 않아요."
		}
	case "kakao", "naver", "aladin":
		if !isbnID.MatchString(w.sourceID) {
			return "책 식별자(ISBN)가 올바르지 않아요."
		}
	case "manual":
		if w.sourceID == "" {
			// A stable ID makes a second import of the same hand-written row a duplicate.
			sum := sha256.Sum256([]byte(w.kind + "\n" + w.title))
			w.sourceID = "csv-" + hex.EncodeToString(sum[:12])
		} else if !manualID.MatchString(w.sourceID) {
			return "직접 등록 식별자(sourceId)가 올바르지 않아요."
		}
	}
	return ""
}

func parseRating(rating, stars string) (*int64, string) {
	var out *int64
	if rating != "" {
		n, err := strconv.ParseInt(rating, 10, 64)
		if err != nil || n < 1 || n > 10 {
			return nil, "별점(rating)은 1~10 정수여야 해요(2 = 별 하나)."
		}
		out = &n
	}
	if stars != "" {
		f, err := strconv.ParseFloat(stars, 64)
		n := int64(f * 2)
		if err != nil || float64(n) != f*2 || n < 1 || n > 10 {
			return nil, "별점(stars)은 0.5~5 사이 0.5 단위여야 해요."
		}
		if out != nil && *out != n {
			return nil, "rating과 stars가 서로 달라요."
		}
		out = &n
	}
	return out, ""
}

func parsePlatform(v string) (*string, string) {
	if v == "" {
		return nil, ""
	}
	if strings.ContainsAny(v, "\r\n") || utf8.RuneCountInString(v) > 40 {
		return nil, "플랫폼은 한 줄, 40자까지예요."
	}
	return &v, ""
}

// importURL keeps a provider page link only when it is https on that
// provider's own domain. It is stored as text and never requested.
func importURL(w *importWork, raw string) *string {
	if raw == "" {
		return nil
	}
	if w.source != "manual" {
		if u, err := url.Parse(raw); err == nil && u.Scheme == "https" && u.User == nil {
			host := strings.ToLower(u.Hostname())
			for _, allowed := range urlHosts[w.source] {
				if host == allowed || strings.HasSuffix(host, "."+allowed) {
					return &raw
				}
			}
		}
	}
	w.notes = append(w.notes, "출처 링크(url)는 공급자 주소가 아니라서 저장하지 않았어요.")
	return nil
}

func parseRounds(w *importWork, cell string) string {
	if cell == "" || cell == "[]" {
		return ""
	}
	var list []importRound
	// "null" decodes without an error into a nil list; treat it as unreadable.
	if err := json.Unmarshal([]byte(cell), &list); err != nil || list == nil {
		return "회차(rounds) 열을 읽지 못했어요."
	}
	if len(list) == 0 {
		return ""
	}
	if len(list) > importMaxRounds {
		return fmt.Sprintf("회차가 너무 많아요(최대 %d개).", importMaxRounds)
	}
	seen := map[int64]bool{}
	for i, r := range list {
		switch {
		case r.Number < 1 || r.Number > 100000 || seen[r.Number]:
			return "회차 번호가 잘못됐거나 겹쳐요."
		case r.FinishedAt != nil && !validDate(*r.FinishedAt):
			return fmt.Sprintf("%d회차 완료일이 날짜가 아니에요.", r.Number)
		case r.Rating != nil && (*r.Rating < 1 || *r.Rating > 10):
			return fmt.Sprintf("%d회차 별점은 1~10이어야 해요.", r.Number)
		}
		if r.Platform != nil {
			p, msg := parsePlatform(strings.TrimSpace(*r.Platform))
			if msg != "" {
				return fmt.Sprintf("%d회차 %s", r.Number, msg)
			}
			list[i].Platform = p
		}
		seen[r.Number] = true
	}
	slices.SortFunc(list, func(a, b importRound) int { return int(a.Number - b.Number) })
	w.hasRounds = len(list) > 0
	if first := list[0]; first.Number == 1 && !(eqPtr(first.FinishedAt, w.finishedAt) && eqPtr(first.Rating, w.rating) && eqPtr(first.Platform, w.platform)) {
		w.notes = append(w.notes, "1회차는 기록의 별점·완료일·플랫폼을 따라요.")
	}
	w.rounds = list
	return ""
}

func eqPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func dedupeKey(w *importWork) string {
	if slices.Contains(bookSrc, w.source) {
		return "isbn:" + w.sourceID
	}
	return w.source + ":" + w.sourceID
}

func duplicateReason(w *importWork, inFile bool) string {
	if inFile {
		return "파일 안에 같은 작품이 앞에 있어요."
	}
	if slices.Contains(bookSrc, w.source) {
		return "같은 ISBN의 책이 이미 있어요."
	}
	return "같은 작품이 이미 있어요."
}

func existsInDB(ctx context.Context, tx *sql.Tx, w *importWork) (bool, error) {
	var n int
	var err error
	if slices.Contains(bookSrc, w.source) {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM works WHERE type = 'book' AND source IN ('kakao', 'naver', 'aladin') AND source_id = ?`, w.sourceID).Scan(&n)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM works WHERE source = ? AND source_id = ?`, w.source, w.sourceID).Scan(&n)
	}
	if err != nil {
		return false, fmt.Errorf("check duplicate: %w", err)
	}
	return n > 0, nil
}

// rowError skips one row after a database constraint refused it.
type rowError string

func (e rowError) Error() string { return string(e) }

func newImportID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// insertImported writes one work, its entry, rounds and tags inside a
// savepoint, so a row the database refuses is skipped without touching the
// others. It returns how many extra rounds (number > 1) were added.
func insertImported(ctx context.Context, tx *sql.Tx, w *importWork) (int, error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT import_row`); err != nil {
		return 0, fmt.Errorf("savepoint: %w", err)
	}
	rounds, err := insertRow(ctx, tx, w)
	if err != nil {
		if _, rbErr := tx.ExecContext(ctx, `ROLLBACK TO import_row`); rbErr != nil {
			return 0, fmt.Errorf("rollback row: %w", rbErr)
		}
		if _, rbErr := tx.ExecContext(ctx, `RELEASE import_row`); rbErr != nil {
			return 0, fmt.Errorf("release row: %w", rbErr)
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		var skip rowError
		if errors.As(err, &skip) {
			return 0, err
		}
		return 0, rowError("저장할 수 없는 값이 있어요.")
	}
	if _, err := tx.ExecContext(ctx, `RELEASE import_row`); err != nil {
		return 0, fmt.Errorf("release row: %w", err)
	}
	return rounds, nil
}

func insertRow(ctx context.Context, tx *sql.Tx, w *importWork) (int, error) {
	id, err := newImportID()
	if err != nil {
		return 0, err
	}
	creators, err := json.Marshal(w.creators)
	if err != nil {
		return 0, err
	}
	art := library.Artwork{Cast: w.cast}
	if w.source == "youtube" {
		art.VideoID = &w.sourceID
	}
	extra, err := json.Marshal(art)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `
INSERT INTO works (id, type, source, source_id, title, original_title, creators, release_date, url, extra, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		id, w.kind, w.source, w.sourceID, w.title, w.originalTitle, string(creators), w.releaseDate, w.url, string(extra), w.createdAt, w.updatedAt)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, rowError("같은 작품이 이미 있어요.")
	}
	// rounds_first_on_insert creates round 1 from these values when the entry is
	// done, rated or finished, exactly as for a registration.
	if _, err := tx.ExecContext(ctx, `
INSERT INTO entries (id, work_id, status, rating, review, platform, started_at, finished_at, seen_in_progress, seen_done, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, id, w.status, w.rating, w.review, w.platform, w.startedAt, w.finishedAt,
		w.status == "in_progress" || w.startedAt != nil, w.status == "done" || w.finishedAt != nil, w.createdAt, w.updatedAt); err != nil {
		return 0, err
	}
	added := 0
	if w.hasRounds {
		// Round 1 always mirrors the entry. It is kept even after a record went
		// back to wishlist, so restore it when the file had rounds.
		if _, err := tx.ExecContext(ctx, `
INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, created_at, updated_at)
SELECT lower(hex(randomblob(16))), ?, 1, ?, ?, ?, ?, ?
WHERE NOT EXISTS (SELECT 1 FROM rounds WHERE work_id = ? AND number = 1)`,
			id, w.finishedAt, w.rating, w.platform, w.updatedAt, w.updatedAt, id); err != nil {
			return 0, err
		}
		for _, r := range w.rounds {
			if r.Number == 1 {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, created_at, updated_at)
VALUES (lower(hex(randomblob(16))), ?, ?, ?, ?, ?, ?, ?)`, id, r.Number, r.FinishedAt, r.Rating, r.Platform, w.updatedAt, w.updatedAt); err != nil {
				return 0, err
			}
			added++
		}
	}
	for _, name := range w.tags {
		tagID, err := newImportID()
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tags (id, name) VALUES (?, ?) ON CONFLICT (name) DO NOTHING`, tagID, name); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO work_tags (work_id, tag_id, source, created_at) SELECT ?, id, 'user', ? FROM tags WHERE name = ?
ON CONFLICT (work_id, tag_id) DO NOTHING`, id, w.updatedAt, name); err != nil {
			return 0, err
		}
	}
	return added, nil
}
