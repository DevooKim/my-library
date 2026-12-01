package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"my-library/server/internal/db"
)

var importNow = time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)

func emptyDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func execAll(t *testing.T, conn *sql.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := conn.Exec(s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
}

func csvOf(t *testing.T, conn *sql.DB) []byte {
	t.Helper()
	ex, err := ReadExport(t.Context(), conn, importNow)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WriteCSV(&buf, ex); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// rowsWithoutID parses an export and drops the id column (new IDs on import).
func rowsWithoutID(t *testing.T, data []byte) [][]string {
	t.Helper()
	records, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	out := make([][]string, 0, len(records))
	for _, r := range records {
		out = append(out, r[1:])
	}
	// Export order is created_at, id; equal created_at would order by the new id.
	slices.SortFunc(out[1:], func(a, b []string) int { return strings.Compare(strings.Join(a, "\x00"), strings.Join(b, "\x00")) })
	return out
}

func snapshot(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var out string
	q := `SELECT json_array(
  (SELECT json_group_array(json_array(id, type, source, source_id, title, original_title, creators, release_date, runtime_min, description, url, poster_path, extra, created_at, updated_at)) FROM (SELECT * FROM works ORDER BY id)),
  (SELECT json_group_array(json_array(work_id, status, rating, review, platform, started_at, finished_at, seen_in_progress, seen_done, created_at, updated_at)) FROM (SELECT * FROM entries ORDER BY work_id)),
  (SELECT json_group_array(json_array(work_id, number, finished_at, rating, platform, created_at, updated_at)) FROM (SELECT * FROM rounds ORDER BY work_id, number)),
  (SELECT json_group_array(json_array(work_id, tag_id, source)) FROM (SELECT * FROM work_tags ORDER BY work_id, tag_id)),
  (SELECT json_group_array(name) FROM (SELECT name FROM tags ORDER BY name)),
  (SELECT COUNT(*) FROM jobs))`
	if err := conn.QueryRow(q).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func seedVaried(t *testing.T, conn *sql.DB) {
	t.Helper()
	execAll(t, conn,
		`INSERT INTO works (id, type, source, source_id, title, original_title, creators, release_date, runtime_min, url, extra, created_at, updated_at)
VALUES ('a1', 'movie', 'tmdb', 'movie:438631', '=수식 같은 제목, "인용"', 'Dune, "Part" Two', '["드니 빌뇌브","-작가"]', '2024-02-28', 166,
 'https://www.themoviedb.org/movie/438631', '{"genres":["SF"],"cast":["티모시 샬라메","젠데이아","+기호 배우"],"watch":{"region":"KR"}}', '2026-01-01T00:00:00.000Z', '2026-01-05T00:00:00.000Z')`,
		`INSERT INTO entries (id, work_id, status, rating, review, platform, started_at, finished_at, seen_in_progress, seen_done, created_at, updated_at)
VALUES ('a1', 'a1', 'done', 9, '=좋았다, "정말"', '넷플릭스', '2026-01-01', '2026-01-03', 1, 1, '2026-01-01T00:00:00.000Z', '2026-01-03T00:00:00.000Z')`,
		`INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, created_at, updated_at) VALUES
 ('r2', 'a1', 2, '2026-03-01', 10, '극장', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00.000Z'),
 ('r3', 'a1', 3, NULL, NULL, NULL, '2026-04-01T00:00:00.000Z', '2026-04-01T00:00:00.000Z')`,
		`INSERT INTO tags (id, name) VALUES ('t1', '다시 볼 것'), ('t2', 'sf')`,
		`INSERT INTO work_tags (work_id, tag_id, source) VALUES ('a1', 't1', 'user'), ('a1', 't2', 'ai')`,
		// Legacy series ID (before seasons) with a free-text platform.
		`INSERT INTO works (id, type, source, source_id, title, created_at, updated_at) VALUES ('a2', 'tv', 'tmdb', 'tv:8', '데블스 플랜', '2026-02-01T00:00:00.000Z', '2026-02-01T00:00:00.000Z')`,
		`INSERT INTO entries (id, work_id, status, platform, started_at, seen_in_progress, created_at, updated_at) VALUES ('a2', 'a2', 'in_progress', '동네 비디오', '2026-02-01', 1, '2026-02-01T00:00:00.000Z', '2026-02-02T00:00:00.000Z')`,
		`INSERT INTO works (id, type, source, source_id, title, created_at, updated_at) VALUES ('a3', 'tv', 'tmdb', 'tv:9-s2', '시즌 2', '2026-02-03T00:00:00.000Z', '2026-02-03T00:00:00.000Z')`,
		`INSERT INTO entries (id, work_id, status, created_at, updated_at) VALUES ('a3', 'a3', 'wishlist', '2026-02-03T00:00:00.000Z', '2026-02-03T00:00:00.000Z')`,
		`INSERT INTO works (id, type, source, source_id, title, creators, url, extra, created_at, updated_at) VALUES ('a4', 'youtube', 'youtube', 'BMMT97_eSI8', '영상 @제목', '["채널"]', 'https://www.youtube.com/watch?v=BMMT97_eSI8', '{"videoId":"BMMT97_eSI8"}', '2026-02-04T00:00:00.000Z', '2026-02-04T00:00:00.000Z')`,
		`INSERT INTO entries (id, work_id, status, finished_at, seen_done, created_at, updated_at) VALUES ('a4', 'a4', 'done', '2026-02-04', 1, '2026-02-04T00:00:00.000Z', '2026-02-04T00:00:00.000Z')`,
		`INSERT INTO works (id, type, source, source_id, title, creators, url, created_at, updated_at) VALUES ('a5', 'book', 'kakao', '9788936434120', '소년이 온다', '["한강"]', 'https://search.daum.net/search?w=bookpage&q=1', '2026-02-05T00:00:00.000Z', '2026-02-05T00:00:00.000Z')`,
		`INSERT INTO entries (id, work_id, status, rating, created_at, updated_at) VALUES ('a5', 'a5', 'dropped', 3, '2026-02-05T00:00:00.000Z', '2026-02-05T00:00:00.000Z')`,
		`INSERT INTO works (id, type, source, source_id, title, created_at, updated_at) VALUES ('a6', 'book', 'manual', 'req-1', '직접 쓴 책', '2026-02-06T00:00:00.000Z', '2026-02-06T00:00:00.000Z')`,
		`INSERT INTO entries (id, work_id, status, created_at, updated_at) VALUES ('a6', 'a6', 'wishlist', '2026-02-06T00:00:00.000Z', '2026-02-06T00:00:00.000Z')`,
		// Done, then moved back to wishlist with the values cleared: round 1 stays.
		`INSERT INTO works (id, type, source, source_id, title, created_at, updated_at) VALUES ('a7', 'movie', 'tmdb', 'movie:7', '다시 찜', '2026-02-07T00:00:00.000Z', '2026-02-07T00:00:00.000Z')`,
		`INSERT INTO entries (id, work_id, status, rating, finished_at, seen_done, created_at, updated_at) VALUES ('a7', 'a7', 'done', 6, '2026-02-07', 1, '2026-02-07T00:00:00.000Z', '2026-02-07T00:00:00.000Z')`,
		`UPDATE entries SET status = 'wishlist', rating = NULL, finished_at = NULL, updated_at = '2026-02-08T00:00:00.000Z' WHERE work_id = 'a7'`,
	)
}

func TestImportRoundTripIntoEmptyDB(t *testing.T) {
	src := emptyDB(t)
	seedVaried(t, src)
	exported := csvOf(t, src)

	dst := emptyDB(t)
	preview, err := ImportCSV(t.Context(), dst, exported, false, importNow)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Committed || preview.Added != 7 || preview.Invalid != 0 || preview.Duplicates != 0 || preview.Rounds != 2 {
		t.Fatalf("preview = %+v", preview)
	}
	var works int
	if err := dst.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&works); err != nil || works != 0 {
		t.Fatalf("preview wrote %d works (%v)", works, err)
	}
	report, err := ImportCSV(t.Context(), dst, exported, true, importNow)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Committed || report.Added != 7 || report.Rounds != 2 || len(report.Missing) != 0 || len(report.Ignored) != 0 {
		t.Fatalf("report = %+v", report)
	}
	again := csvOf(t, dst)
	if want, got := rowsWithoutID(t, exported), rowsWithoutID(t, again); !slices.EqualFunc(want, got, slices.Equal) {
		t.Fatalf("round trip differs:\nwant %q\n got %q", want, got)
	}
	// Rounds are the statistics source: the same rows per work.
	var rounds, firstRounds int
	if err := dst.QueryRow(`SELECT COUNT(*), COUNT(*) FILTER (WHERE number = 1) FROM rounds`).Scan(&rounds, &firstRounds); err != nil {
		t.Fatal(err)
	}
	if rounds != 6 || firstRounds != 4 {
		t.Fatalf("rounds = %d, first = %d", rounds, firstRounds)
	}
	// No job is queued and no URL is fetched by an import.
	var jobs int
	if err := dst.QueryRow(`SELECT COUNT(*) FROM jobs`).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("jobs = %d (%v)", jobs, err)
	}
	var extra string
	if err := dst.QueryRow(`SELECT extra FROM works WHERE source_id = 'BMMT97_eSI8'`).Scan(&extra); err != nil || extra != `{"videoId":"BMMT97_eSI8"}` {
		t.Fatalf("youtube extra = %s (%v)", extra, err)
	}

	// Running it again adds nothing and changes nothing.
	before := snapshot(t, dst)
	rerun, err := ImportCSV(t.Context(), dst, exported, true, importNow)
	if err != nil {
		t.Fatal(err)
	}
	if rerun.Added != 0 || rerun.Duplicates != 7 || rerun.Invalid != 0 {
		t.Fatalf("rerun = %+v", rerun)
	}
	if after := snapshot(t, dst); after != before {
		t.Fatalf("rerun changed the library:\n%s\n%s", before, after)
	}
	// Importing into the source library itself is all duplicates, too.
	before = snapshot(t, src)
	if self, err := ImportCSV(t.Context(), src, exported, true, importNow); err != nil || self.Duplicates != 7 {
		t.Fatalf("self import = %+v, %v", self, err)
	}
	if after := snapshot(t, src); after != before {
		t.Fatal("self import changed the source library")
	}
}

const mvpHeader = "id,type,title,originalTitle,creators,releaseDate,status,rating,stars,review,startedAt,finishedAt,tags,source,sourceId,url,createdAt,updatedAt"

func TestImportOlderHeaders(t *testing.T) {
	conn := emptyDB(t)
	mvp := "\uFEFF" + mvpHeader + "\n" +
		`x1,movie,"듄, 파트 2",Dune: Part Two,드니 빌뇌브,2024-02-28,done,9,4.5,"'=좋았다, ""정말""",2026-01-01,2026-01-03,다시 볼 것 / SF,tmdb,movie:693134,https://www.themoviedb.org/movie/693134,2026-01-01T00:00:00.000Z,2026-01-03T00:00:00.000Z` + "\n" +
		`x2,book,채식주의자,,한강,,wishlist,,,,,,,naver,9788936433598,,2026-01-02T00:00:00Z,2026-01-02T00:00:00Z` + "\n"
	report, err := ImportCSV(t.Context(), conn, []byte(mvp), true, importNow)
	if err != nil {
		t.Fatal(err)
	}
	if report.Added != 2 || report.Invalid != 0 || !slices.Equal(report.Missing, []string{"platform", "rounds", "cast"}) {
		t.Fatalf("report = %+v", report)
	}
	var title, review string
	var platform sql.NullString
	var rating int
	if err := conn.QueryRow(`SELECT w.title, e.review, e.platform, e.rating FROM works w JOIN entries e ON e.work_id = w.id WHERE w.source_id = 'movie:693134'`).
		Scan(&title, &review, &platform, &rating); err != nil {
		t.Fatal(err)
	}
	if title != "듄, 파트 2" || review != `=좋았다, "정말"` || platform.Valid || rating != 9 {
		t.Fatalf("row = %q %q %v %d", title, review, platform, rating)
	}
	var round1 int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM rounds r JOIN works w ON w.id = r.work_id WHERE w.source_id = 'movie:693134' AND r.number = 1 AND r.rating = 9 AND r.finished_at = '2026-01-03'`).Scan(&round1); err != nil || round1 != 1 {
		t.Fatalf("round 1 from the entry = %d (%v)", round1, err)
	}
	var tags string
	if err := conn.QueryRow(`SELECT group_concat(t.name || ':' || wt.source, ',') FROM (SELECT * FROM work_tags ORDER BY tag_id) wt JOIN tags t ON t.id = wt.tag_id`).Scan(&tags); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tags, "다시 볼 것:user") || !strings.Contains(tags, "sf:user") {
		t.Fatalf("tags = %s", tags)
	}

	// The 19-column header (platform, no rounds/cast) and 20-column (rounds) both work.
	v19 := strings.Replace(mvpHeader, "review,", "review,platform,", 1) + "\n" +
		`y1,movie,기생충,,,,done,,,,극장,,2026-02-01,,tmdb,movie:496243,,,` + "\n"
	v20 := strings.Replace(mvpHeader, "review,", "review,platform,", 1) + ",rounds\n" +
		`z1,movie,올드보이,,,,done,8,,,,,2026-02-01,,tmdb,movie:670,,,,"[{""number"":1,""finishedAt"":""2026-02-01"",""rating"":8,""platform"":null},{""number"":2,""finishedAt"":""2026-03-01"",""rating"":10,""platform"":""왓챠""}]"` + "\n"
	for name, data := range map[string]string{"v19": v19, "v20": v20} {
		r, err := ImportCSV(t.Context(), conn, []byte(data), true, importNow)
		if err != nil || r.Added != 1 || r.Invalid != 0 {
			t.Fatalf("%s: %+v %v", name, r, err)
		}
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM rounds r JOIN works w ON w.id = r.work_id WHERE w.source_id = 'movie:670'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("v20 rounds = %d (%v)", n, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM entries e JOIN works w ON w.id = e.work_id WHERE w.source_id = 'movie:496243' AND e.platform = '극장'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("v19 platform = %d (%v)", n, err)
	}
}

func TestImportRejectsWholeFile(t *testing.T) {
	conn := emptyDB(t)
	execAll(t, conn, `INSERT INTO works (id, type, source, source_id, title) VALUES ('k', 'movie', 'manual', 'k', '그대로')`,
		`INSERT INTO entries (id, work_id, status) VALUES ('k', 'k', 'wishlist')`)
	before := snapshot(t, conn)
	valid := mvpHeader + "\n" + `,movie,제목,,,,wishlist,,,,,,,manual,m1,,,` + "\n"
	cp949 := []byte(mvpHeader + "\n,movie,")
	cp949 = append(cp949, 0xC1, 0xA6, 0xB8, 0xF1) // "제목" in CP949
	cp949 = append(cp949, []byte(",,,,wishlist,,,,,,,manual,m1,,,\n")...)
	many := mvpHeader + "\n" + strings.Repeat(`,movie,제목,,,,wishlist,,,,,,,manual,,,,`+"\n", ImportMaxRows+1)
	cases := map[string][]byte{
		"empty":         []byte("\uFEFF \n"),
		"cp949":         cp949,
		"not ours":      []byte("name,score\n듄,5\n"),
		"dup header":    []byte(mvpHeader + ",title\n"),
		"broken quotes": []byte(valid + `,movie,"열린 따옴표,,,,wishlist` + "\n" + `,movie,"x"y,,,,wishlist,,,,,,,manual,m2,,,` + "\n"),
		"too many rows": []byte(many),
		"too big":       bytes.Repeat([]byte("a"), ImportMaxBytes+1),
	}
	for name, data := range cases {
		_, err := ImportCSV(t.Context(), conn, data, true, importNow)
		var fe *ImportFileError
		if !errors.As(err, &fe) || fe.Message == "" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if after := snapshot(t, conn); after != before {
		t.Fatal("a rejected file changed the library")
	}
}

func TestImportSkipsInvalidRows(t *testing.T) {
	conn := emptyDB(t)
	execAll(t, conn,
		`INSERT INTO works (id, type, source, source_id, title) VALUES ('n1', 'book', 'naver', '9788936434120', '있던 책')`,
		`INSERT INTO entries (id, work_id, status, review) VALUES ('n1', 'n1', 'done', '내 기록')`,
	)
	before := snapshot(t, conn)
	header := strings.Replace(mvpHeader, "review,", "review,platform,", 1) + ",rounds,cast"
	rows := []string{
		`,movie,정상,,,,done,8,4,,,,,,tmdb,movie:1,javascript:alert(1),,,,`,             // 2 ok, url dropped
		`,movie,,,,,done,,,,,,,,tmdb,movie:2,,,,,`,                                    // 3 empty title
		`,movie,종류 틀림,,,,done,,,,,,,,youtube,BMMT97_eSI8,,,,,`,                        // 4 type/source
		`,movie,시즌 영화,,,,done,,,,,,,,tmdb,movie:3-s1,,,,,`,                            // 5 bad tmdb id
		`,movie,별점,,,,done,11,,,,,,,tmdb,movie:4,,,,,`,                                // 6 rating range
		`,movie,불일치,,,,done,8,3.5,,,,,,tmdb,movie:5,,,,,`,                             // 7 rating vs stars
		`,movie,상태,,,,seen,,,,,,,,tmdb,movie:6,,,,,`,                                  // 8 status
		`,movie,날짜,,,,done,,,,,,2026-02-30,,tmdb,movie:7,,,,,`,                        // 9 date
		`,movie,줄바꿈,,,,done,,,"한 줄` + "\n" + `두 줄",,,,,tmdb,movie:8,,,,,`,             // 10 review newline
		`,movie,회차,,,,done,,,,,,,,tmdb,movie:9,,,,"[{""number"":2,""rating"":12}]",`,  // 11 round rating
		`,movie,회차 JSON,,,,done,,,,,,,,tmdb,movie:10,,,,"[{",`,                        // 12 rounds JSON
		`,book,있던 책,,,,wishlist,,,,,,,,kakao,9788936434120,,,,,`,                      // 13 duplicate ISBN
		`,movie,정상,,,,wishlist,,,,,,,,tmdb,movie:1,,,,,`,                              // 14 duplicate in file
		`,movie,열 부족,done`,                                                            // 15 field count
		`,movie,플랫폼,,,,done,,,,` + strings.Repeat("가", 41) + `,,,,tmdb,movie:11,,,,,`, // 16 platform length
		`,book,수동 책,,,,wishlist,,,,,,,,manual,,,,,,`,                                  // 17 ok, derived id
		`,movie,회차 null,,,,done,,,,,,,,tmdb,movie:12,,,,null,`,                        // 18 rounds null
		`,movie,회차 빈 배열,,,,done,,,,,,,,tmdb,movie:13,,,,"[ ]",`,                       // 19 ok, empty rounds
	}
	data := []byte(header + "\n" + strings.Join(rows, "\n") + "\n")
	report, err := ImportCSV(t.Context(), conn, data, false, importNow)
	if err != nil {
		t.Fatal(err)
	}
	if report.Total != 18 || report.Added != 3 || report.Duplicates != 2 || report.Invalid != 13 {
		t.Fatalf("report = %+v", report)
	}
	lines := map[int]ImportRow{}
	for _, r := range report.Rows {
		lines[r.Line] = r
		if r.Reason == "" {
			t.Errorf("line %d has no reason", r.Line)
		}
	}
	for line, outcome := range map[int]string{2: ImportAdd, 3: ImportInvalid, 9: ImportInvalid, 10: ImportInvalid, 11: ImportInvalid, 13: ImportDuplicate, 14: ImportDuplicate, 15: ImportInvalid, 16: ImportInvalid, 18: ImportInvalid} {
		if lines[line].Outcome != outcome {
			t.Errorf("line %d = %+v, want %s", line, lines[line], outcome)
		}
	}
	if !strings.Contains(lines[18].Reason, "회차") {
		t.Errorf("rounds null reason = %q", lines[18].Reason)
	}
	if !strings.Contains(lines[2].Reason, "url") || !strings.Contains(lines[13].Reason, "ISBN") {
		t.Errorf("reasons: %q / %q", lines[2].Reason, lines[13].Reason)
	}
	if after := snapshot(t, conn); after != before {
		t.Fatal("preview changed the library")
	}
	report, err = ImportCSV(t.Context(), conn, data, true, importNow)
	if err != nil || report.Added != 3 {
		t.Fatalf("commit = %+v, %v", report, err)
	}
	var url sql.NullString
	if err := conn.QueryRow(`SELECT url FROM works WHERE source_id = 'movie:1'`).Scan(&url); err != nil || url.Valid {
		t.Fatalf("url = %v (%v)", url, err)
	}
	// The existing book and its record are untouched.
	var review string
	if err := conn.QueryRow(`SELECT review FROM entries WHERE work_id = 'n1'`).Scan(&review); err != nil || review != "내 기록" {
		t.Fatalf("existing review = %q (%v)", review, err)
	}
	// A hand-written manual row gets a stable ID, so a second import is a duplicate.
	if again, err := ImportCSV(t.Context(), conn, data, true, importNow); err != nil || again.Added != 0 || again.Duplicates != 5 {
		t.Fatalf("again = %+v, %v", again, err)
	}
}

func TestImportCancelledSavesNothing(t *testing.T) {
	src := emptyDB(t)
	seedVaried(t, src)
	exported := csvOf(t, src)
	dst := emptyDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ImportCSV(ctx, dst, exported, true, importNow); err == nil {
		t.Fatal("cancelled import succeeded")
	}
	// Cancel while rows are being written: the deadline fires mid-import.
	big := &bytes.Buffer{}
	big.WriteString(mvpHeader + "\n")
	for i := range 3000 {
		fmt.Fprintf(big, ",movie,영화 %d,,,,done,8,,,,2026-01-01,태그 %d,tmdb,movie:%d,,,\n", i, i, i+1)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err := ImportCSV(ctx, dst, big.Bytes(), true, importNow)
	var works int
	if qerr := dst.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&works); qerr != nil {
		t.Fatal(qerr)
	}
	if err == nil && works != 3000 {
		t.Fatalf("finished import saved %d works", works)
	}
	if err != nil && works != 0 {
		t.Fatalf("cancelled import left %d works", works)
	}
	t.Logf("mid-import cancel: err=%v works=%d", err, works)
}
