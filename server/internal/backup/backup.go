// Package backup writes and restores ZIP backups of DATA_DIR: a VACUUM INTO
// snapshot of the SQLite database plus the images that snapshot references.
package backup

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

const (
	Format       = "my-library-backup"
	Version      = 1
	DBName       = "library.db"
	ManifestName = "manifest.json"
	imagesDir    = "images"
	tempPrefix   = ".backup-"
	staleAfter   = time.Hour
)

// ErrBusy means another backup is being written.
var ErrBusy = errors.New("backup already running")

// FileInfo describes one archived file.
type FileInfo struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is manifest.json at the archive root.
type Manifest struct {
	Format        string              `json:"format"`
	Version       int                 `json:"version"`
	CreatedAt     string              `json:"createdAt"`
	SchemaVersion int64               `json:"schemaVersion"`
	Works         int64               `json:"works"`
	Entries       int64               `json:"entries"`
	Rounds        int64               `json:"rounds"`
	Files         map[string]FileInfo `json:"files"`
	// MissingImages were referenced by the database but absent or damaged in
	// DATA_DIR when the backup was made. Restore accepts them as missing.
	MissingImages []string `json:"missingImages"`
}

// Archive is a finished backup ZIP in a temporary file. Close removes it.
type Archive struct {
	File     *os.File
	Size     int64
	Name     string // suggested download name
	Manifest Manifest
	dir      string
}

func (a *Archive) Close() error {
	err := a.File.Close()
	if rmErr := os.RemoveAll(a.dir); rmErr != nil && err == nil {
		err = rmErr
	}
	return err
}

// Writer creates backups one at a time.
type Writer struct {
	DB      *sql.DB
	DataDir string
	Now     func() time.Time
	sem     chan struct{}
}

func NewWriter(conn *sql.DB, dataDir string) *Writer {
	return &Writer{DB: conn, DataDir: dataDir, Now: time.Now, sem: make(chan struct{}, 1)}
}

// Create builds a complete archive before anything is sent, so a failure
// never reaches the client as a truncated "successful" download.
func (w *Writer) Create(ctx context.Context) (*Archive, error) {
	select {
	case w.sem <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	defer func() { <-w.sem }()

	if err := os.MkdirAll(w.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	removeStale(w.DataDir, w.Now())
	// Temp files live in DATA_DIR: the container root is read-only and /tmp is small.
	dir, err := os.MkdirTemp(w.DataDir, tempPrefix)
	if err != nil {
		return nil, fmt.Errorf("create backup temp directory: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()

	snapshot := filepath.Join(dir, DBName)
	if _, err := w.DB.ExecContext(ctx, `VACUUM INTO ?`, snapshot); err != nil {
		return nil, fmt.Errorf("snapshot database: %w", err)
	}
	now := w.Now().UTC()
	m := Manifest{Format: Format, Version: Version, CreatedAt: now.Format(time.RFC3339), Files: map[string]FileInfo{}, MissingImages: []string{}}
	refs, err := inspect(ctx, snapshot, &m)
	if err != nil {
		return nil, err
	}

	zf, err := os.OpenFile(filepath.Join(dir, "backup.zip"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create backup file: %w", err)
	}
	archive := &Archive{File: zf, dir: dir, Name: "my-library-" + now.Format("20060102-150405") + ".zip"}
	defer func() {
		if !ok {
			_ = zf.Close()
		}
	}()
	zw := zip.NewWriter(zf)
	if err := addFile(ctx, zw, DBName, snapshot, zip.Deflate, now, "", &m); err != nil {
		return nil, err
	}
	for _, name := range refs {
		rel := imagesDir + "/" + name
		err := addFile(ctx, zw, rel, filepath.Join(w.DataDir, imagesDir, name), zip.Store, now, strings.TrimSuffix(name, ".jpg"), &m)
		switch {
		case errors.Is(err, errSkipImage):
			m.MissingImages = append(m.MissingImages, rel)
		case err != nil:
			return nil, err
		}
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}
	mw, err := zw.CreateHeader(&zip.FileHeader{Name: ManifestName, Method: zip.Deflate, Modified: now})
	if err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}
	if _, err := mw.Write(body); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("finish backup: %w", err)
	}
	if err := os.Remove(snapshot); err != nil {
		return nil, fmt.Errorf("remove snapshot: %w", err)
	}
	size, err := zf.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("size backup: %w", err)
	}
	if _, err := zf.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind backup: %w", err)
	}
	archive.Size, archive.Manifest = size, m
	ok = true
	return archive, nil
}

// inspect reads counts, schema version and referenced image names from a snapshot.
func inspect(ctx context.Context, path string, m *Manifest) ([]string, error) {
	conn, err := openReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if m.SchemaVersion, err = db.SchemaVersion(ctx, conn); err != nil {
		return nil, err
	}
	if err := conn.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM works), (SELECT COUNT(*) FROM entries), (SELECT COUNT(*) FROM rounds)`).Scan(&m.Works, &m.Entries, &m.Rounds); err != nil {
		return nil, fmt.Errorf("count records: %w", err)
	}
	return referencedImages(ctx, conn)
}

// referencedImages returns stored image file names (artwork and provider logos). Paths that are not
// content-hash image names (fixtures, junk) are ignored, as the API does.
func referencedImages(ctx context.Context, conn *sql.DB) ([]string, error) {
	query := `SELECT poster_path FROM works WHERE poster_path IS NOT NULL UNION SELECT backdrop_path FROM works WHERE backdrop_path IS NOT NULL`
	// Provider logos (schema 4+). Older snapshots, checked before migrating on restore, have no such table.
	var logos int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'watch_providers'`).Scan(&logos); err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	if logos > 0 {
		query += ` UNION SELECT logo_path FROM watch_providers WHERE logo_path IS NOT NULL`
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("list images: %w", err)
		}
		if name, ok := library.ImageName(p); ok {
			seen[name] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}

var errSkipImage = errors.New("image missing or damaged")

// addFile copies src into the archive and records its hash. When wantHash is
// set (images), a missing, non-regular or mismatching file returns errSkipImage.
func addFile(ctx context.Context, zw *zip.Writer, name, src string, method uint16, mod time.Time, wantHash string, m *Manifest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(src)
	if err != nil {
		if wantHash != "" {
			return errSkipImage
		}
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		if wantHash != "" {
			return errSkipImage
		}
		return fmt.Errorf("stat %s: not a regular file", name)
	}
	if wantHash != "" {
		// Check before writing so a damaged file never enters the archive.
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil || hex.EncodeToString(h.Sum(nil)) != wantHash {
			return errSkipImage
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("rewind %s: %w", name, err)
		}
	}
	w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method, Modified: mod})
	if err != nil {
		return fmt.Errorf("add %s: %w", name, err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), f)
	if err != nil {
		return fmt.Errorf("copy %s: %w", name, err)
	}
	m.Files[name] = FileInfo{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}
	return nil
}

func openReadOnly(path string) (*sql.DB, error) {
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)"}
	conn, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("open snapshot: %w", err)
	}
	conn.SetMaxOpenConns(1)
	return conn, nil
}

// removeStale deletes backup temp directories left by a crash.
func removeStale(dataDir string, now time.Time) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), tempPrefix) {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > staleAfter {
			_ = os.RemoveAll(filepath.Join(dataDir, e.Name()))
		}
	}
}
