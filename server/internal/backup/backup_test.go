package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"my-library/server/internal/db"
)

type fixture struct {
	dir    string
	conn   *sql.DB
	images map[string][]byte // name -> content
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(t.Context(), filepath.Join(dir, DBName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	f := &fixture{dir: dir, conn: conn, images: map[string][]byte{}}
	poster := f.image(t, "poster-bytes")
	backdrop := f.image(t, "backdrop-bytes")
	// Unreferenced and temp images must stay out of the backup.
	f.image(t, "orphan")
	if err := os.WriteFile(filepath.Join(dir, "images", ".tmp-123"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("APP_PASSWORD=never-in-backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO works (id, type, source, source_id, title, original_title, creators, release_date, runtime_min, description, poster_path, backdrop_path, extra, created_at, updated_at)
VALUES ('w1', 'movie', 'tmdb', 'movie:1', '듄: 파트 2', 'Dune: Part Two', '["드니 빌뇌브"]', '2024-02-28', 166, '줄, "따옴표"
두 줄', 'images/`+poster+`', 'images/`+backdrop+`', '{"genres":["SF"]}', '2026-01-01T00:00:00.000Z', '2026-01-02T00:00:00.000Z')`)
	f.exec(t, `INSERT INTO entries (id, work_id, status, rating, review, started_at, finished_at, seen_in_progress, seen_done, created_at, updated_at)
VALUES ('e1', 'w1', 'done', 9, '=좋았다', '2026-01-01', '2026-01-03', 1, 1, '2026-01-01T00:00:00.000Z', '2026-01-03T00:00:00.000Z')`)
	f.exec(t, `INSERT INTO works (id, type, source, source_id, title, created_at, updated_at) VALUES ('w2', 'book', 'manual', 'req-1', '직접 쓴 책', '2026-02-01T00:00:00.000Z', '2026-02-01T00:00:00.000Z')`)
	f.exec(t, `INSERT INTO entries (id, work_id, status) VALUES ('e2', 'w2', 'wishlist')`)
	f.exec(t, `INSERT INTO tags (id, name) VALUES ('t1', '다시 볼 것')`)
	f.exec(t, `INSERT INTO work_tags (work_id, tag_id, source) VALUES ('w1', 't1', 'user')`)
	return f
}

func (f *fixture) exec(t *testing.T, q string) {
	t.Helper()
	if _, err := f.conn.Exec(q); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) image(t *testing.T, content string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	name := hex.EncodeToString(sum[:]) + ".jpg"
	if err := os.MkdirAll(filepath.Join(f.dir, "images"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "images", name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	f.images[name] = []byte(content)
	return name
}

func (f *fixture) backup(t *testing.T) string {
	t.Helper()
	a, err := NewWriter(f.conn, f.dir).Create(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	out := filepath.Join(t.TempDir(), a.Name)
	data, err := io.ReadAll(a.File)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) != a.Size {
		t.Fatalf("size %d != %d", len(data), a.Size)
	}
	if err := os.WriteFile(out, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

func exportOf(t *testing.T, conn *sql.DB) Export {
	t.Helper()
	ex, err := ReadExport(t.Context(), conn, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return ex
}

func zipNames(t *testing.T, path string) []string {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	return names
}

func TestRoundTrip(t *testing.T) {
	f := newFixture(t)
	zipPath := f.backup(t)

	names := zipNames(t, zipPath)
	if len(names) != 4 { // library.db, 2 images, manifest
		t.Fatalf("archive = %v", names)
	}
	for _, n := range names {
		if strings.Contains(n, ".env") || strings.Contains(n, ".tmp-") || strings.Contains(n, "-wal") {
			t.Fatalf("unexpected entry %s", n)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(f.dir, tempPrefix+"*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}

	target := filepath.Join(t.TempDir(), "new-volume")
	m, err := Restore(t.Context(), zipPath, target)
	if err != nil {
		t.Fatal(err)
	}
	if m.Works != 2 || m.Entries != 2 || len(m.MissingImages) != 0 {
		t.Fatalf("manifest = %+v", m)
	}
	restored, err := db.Open(t.Context(), filepath.Join(target, DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	want, got := exportOf(t, f.conn), exportOf(t, restored)
	if !reflect.DeepEqual(want, got) {
		a, _ := json.Marshal(want)
		b, _ := json.Marshal(got)
		t.Fatalf("export differs:\n%s\n%s", a, b)
	}
	w1 := got.Works[0]
	if w1.Entry == nil || *w1.Entry.Rating != 9 || *w1.Entry.StartedAt != "2026-01-01" || *w1.Entry.FinishedAt != "2026-01-03" || len(w1.Tags) != 1 {
		t.Fatalf("restored work = %+v", w1)
	}
	for _, p := range []*string{w1.PosterPath, w1.BackdropPath} {
		data, err := os.ReadFile(filepath.Join(target, *p))
		if err != nil || !bytes.Equal(data, f.images[strings.TrimPrefix(*p, "images/")]) {
			t.Fatalf("image %s: %v", *p, err)
		}
	}
	entries, _ := os.ReadDir(target)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), restorePrefix) || e.Name() == ".env" {
			t.Fatalf("unexpected file in target: %s", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(target, "images", ".tmp-123")); !os.IsNotExist(err) {
		t.Fatal("temp image restored")
	}

	// A second restore into the now-populated directory is refused and changes nothing.
	before, _ := os.ReadFile(filepath.Join(target, DBName))
	if _, err := Restore(t.Context(), zipPath, target); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("restore over data: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(target, DBName))
	if !bytes.Equal(before, after) {
		t.Fatal("existing database changed")
	}
}

func TestExports(t *testing.T) {
	f := newFixture(t)
	ex := exportOf(t, f.conn)
	if len(ex.Works) != 2 || ex.Works[0].ID != "w1" || ex.Works[1].Entry.Status != "wishlist" || ex.Works[1].Entry.Rating != nil {
		t.Fatalf("export = %+v", ex)
	}
	var buf bytes.Buffer
	if err := WriteCSV(&buf, ex); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("\uFEFF")) {
		t.Fatal("BOM missing")
	}
	rows, err := csv.NewReader(bytes.NewReader(buf.Bytes()[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[1][2] != "듄: 파트 2" || rows[1][7] != "9" || rows[1][8] != "4.5" || rows[1][9] != "'=좋았다" || rows[1][10] != "" || rows[1][13] != "다시 볼 것" {
		t.Fatalf("csv = %q", rows)
	}
}

func TestMissingImageIsRecorded(t *testing.T) {
	f := newFixture(t)
	var poster string
	if err := f.conn.QueryRow(`SELECT poster_path FROM works WHERE id = 'w1'`).Scan(&poster); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, poster), []byte("damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	zipPath := f.backup(t)
	target := t.TempDir()
	m, err := Restore(t.Context(), zipPath, target)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.MissingImages, []string{poster}) {
		t.Fatalf("missing = %v", m.MissingImages)
	}
}

// rewrite copies a valid backup, letting edit change entries, then reseals it.
func rewrite(t *testing.T, src string, edit func(name string, data []byte) (string, []byte, bool)) string {
	t.Helper()
	zr, err := zip.OpenReader(src)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := filepath.Join(t.TempDir(), "edited.zip")
	fh, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(fh)
	for _, f := range zr.File {
		rc, _ := f.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		name, data, keep := edit(f.Name, data)
		if !keep {
			continue
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	fh.Close()
	return out
}

func manifestEdit(fn func(*Manifest)) func(string, []byte) (string, []byte, bool) {
	return func(name string, data []byte) (string, []byte, bool) {
		if name != ManifestName {
			return name, data, true
		}
		var m Manifest
		_ = json.Unmarshal(data, &m)
		fn(&m)
		data, _ = json.Marshal(m)
		return name, data, true
	}
}

func TestRestoreRejects(t *testing.T) {
	f := newFixture(t)
	good := f.backup(t)
	var imageName string
	for _, n := range zipNames(t, good) {
		if strings.HasPrefix(n, "images/") {
			imageName = n
			break
		}
	}
	cases := map[string]string{
		"traversal": rewrite(t, good, func(n string, d []byte) (string, []byte, bool) {
			if n == imageName {
				return "../escape.jpg", d, true
			}
			return n, d, true
		}),
		"absolute": rewrite(t, good, func(n string, d []byte) (string, []byte, bool) {
			if n == imageName {
				return "/tmp/abs.jpg", d, true
			}
			return n, d, true
		}),
		"extra file": rewrite(t, good, func(n string, d []byte) (string, []byte, bool) {
			if n == imageName {
				return ".env", d, true
			}
			return n, d, true
		}),
		"missing referenced image": rewrite(t, good, func(n string, d []byte) (string, []byte, bool) {
			return n, d, n != imageName
		}),
		"corrupt database": rewrite(t, good, func(n string, d []byte) (string, []byte, bool) {
			if n == DBName {
				d = bytes.Repeat([]byte{0x42}, len(d))
			}
			return n, d, true
		}),
		"newer schema": "",
		"bad format":   rewrite(t, good, manifestEdit(func(m *Manifest) { m.Format = "other" })),
		"not a zip":    filepath.Join(t.TempDir(), "x.zip"),
	}
	_ = os.WriteFile(cases["not a zip"], []byte("plain text"), 0o600)

	// Image whose bytes do not match its content-hash name, with a consistent manifest.
	cases["image content mismatch"] = rewrite(t, good, func(n string, d []byte) (string, []byte, bool) {
		if n == imageName {
			return n, []byte("other"), true
		}
		if n == ManifestName {
			var m Manifest
			_ = json.Unmarshal(d, &m)
			sum := sha256.Sum256([]byte("other"))
			m.Files[imageName] = FileInfo{Size: 5, SHA256: hex.EncodeToString(sum[:])}
			d, _ = json.Marshal(m)
		}
		return n, d, true
	})
	cases["missing referenced image, consistent manifest"] = rewrite(t, good, func(n string, d []byte) (string, []byte, bool) {
		if n == ManifestName {
			var m Manifest
			_ = json.Unmarshal(d, &m)
			delete(m.Files, imageName)
			d, _ = json.Marshal(m)
		}
		return n, d, n != imageName
	})
	cases["corrupt database, consistent manifest"] = rewrite(t, good, func(n string, d []byte) (string, []byte, bool) {
		if n == DBName {
			d = bytes.Repeat([]byte{0x42}, len(d))
		}
		if n == ManifestName {
			var m Manifest
			_ = json.Unmarshal(d, &m)
			info := m.Files[DBName]
			sum := sha256.Sum256(bytes.Repeat([]byte{0x42}, int(info.Size)))
			m.Files[DBName] = FileInfo{Size: info.Size, SHA256: hex.EncodeToString(sum[:])}
			d, _ = json.Marshal(m)
		}
		return n, d, true
	})
	// Database from a future server version.
	future := t.TempDir()
	conn, err := db.Open(t.Context(), filepath.Join(future, DBName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (99999, 1)`); err != nil {
		t.Fatal(err)
	}
	ff := &fixture{dir: future, conn: conn}
	cases["newer schema"] = ff.backup(t)
	conn.Close()

	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "vol")
			_, err := Restore(t.Context(), path, target)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v", err)
			}
			t.Log(err)
			entries, _ := os.ReadDir(target)
			if len(entries) != 0 {
				t.Fatalf("target not empty after failure: %v", entries)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(target), "escape.jpg")); err == nil {
				t.Fatal("file escaped target")
			}
		})
	}
}

func TestRestoreRefusesNonEmpty(t *testing.T) {
	f := newFixture(t)
	good := f.backup(t)
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "keep.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(t.Context(), good, target); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("err = %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(target, "keep.txt")); string(data) != "mine" {
		t.Fatal("existing file changed")
	}
}

func TestConcurrentRestoreIntoSameTarget(t *testing.T) {
	f := newFixture(t)
	good := f.backup(t)
	target := filepath.Join(t.TempDir(), "vol")
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = Restore(context.Background(), good, target)
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrNotEmpty) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok > 1 {
		t.Fatalf("%d restores succeeded", ok)
	}
	entries, _ := os.ReadDir(target)
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if ok == 1 && fmt.Sprint(names) != "[images library.db]" || ok == 0 && len(names) != 0 {
		t.Fatalf("target = %v (ok=%d)", names, ok)
	}
}

func TestBackupDuringWrites(t *testing.T) {
	f := newFixture(t)
	w := NewWriter(f.conn, f.dir)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ctx.Err() == nil; i++ {
			id := fmt.Sprintf("bulk-%d", i)
			_, _ = f.conn.Exec(`INSERT INTO works (id, type, source, source_id, title) VALUES (?, 'book', 'manual', ?, '동시 쓰기')`, id, id)
			_, _ = f.conn.Exec(`INSERT INTO entries (id, work_id, status) VALUES (?, ?, 'wishlist')`, "e"+id, id)
		}
	}()
	// Overlapping requests: one runs, others get ErrBusy.
	var busy, done int
	var mu sync.Mutex
	var paths []string
	var bwg sync.WaitGroup
	for range 4 {
		bwg.Add(1)
		go func() {
			defer bwg.Done()
			a, err := w.Create(t.Context())
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, ErrBusy) {
				busy++
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			done++
			p := filepath.Join(t.TempDir(), "b.zip")
			data, _ := io.ReadAll(a.File)
			_ = os.WriteFile(p, data, 0o600)
			_ = a.Close()
			paths = append(paths, p)
		}()
	}
	bwg.Wait()
	cancel()
	wg.Wait()
	if done < 1 || done+busy != 4 {
		t.Fatalf("done=%d busy=%d", done, busy)
	}
	for _, p := range paths {
		target := t.TempDir()
		m, err := Restore(t.Context(), p, target)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := db.Open(t.Context(), filepath.Join(target, DBName))
		if err != nil {
			t.Fatal(err)
		}
		var works, entries int64
		_ = conn.QueryRow(`SELECT (SELECT COUNT(*) FROM works), (SELECT COUNT(*) FROM entries)`).Scan(&works, &entries)
		conn.Close()
		if works != m.Works || entries != m.Entries || works < 2 {
			t.Fatalf("snapshot counts %d/%d, manifest %d/%d", works, entries, m.Works, m.Entries)
		}
	}
}
