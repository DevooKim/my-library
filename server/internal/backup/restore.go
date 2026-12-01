package backup

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"my-library/server/internal/db"
)

const (
	restorePrefix   = ".restore-"
	maxManifestSize = 16 << 20
	maxDBSize       = 4 << 30
	maxImageSize    = 64 << 20
	maxTotalSize    = 64 << 30
	maxEntries      = 500_000
)

var (
	ErrNotEmpty = errors.New("restore target is not empty")
	ErrInvalid  = errors.New("invalid backup")
	imageEntry  = regexp.MustCompile(`^images/([0-9a-f]{64})\.jpg$`)
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Restore verifies zipPath completely, then publishes it into the empty
// directory dataDir without overwriting anything. On failure dataDir is left
// as it was (empty).
func Restore(ctx context.Context, zipPath, dataDir string) (Manifest, error) {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return Manifest{}, fmt.Errorf("resolve data directory: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return Manifest{}, fmt.Errorf("create data directory: %w", err)
	}
	if err := requireEmpty(dataDir, ""); err != nil {
		return Manifest{}, err
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return Manifest{}, invalid("open zip: %v", err)
	}
	defer zr.Close()
	files, m, err := checkArchive(&zr.Reader)
	if err != nil {
		return Manifest{}, err
	}

	stage, err := os.MkdirTemp(dataDir, restorePrefix)
	if err != nil {
		return Manifest{}, fmt.Errorf("create staging directory: %w", err)
	}
	defer os.RemoveAll(stage)
	if err := os.Mkdir(filepath.Join(stage, imagesDir), 0o755); err != nil {
		return Manifest{}, fmt.Errorf("create staging images: %w", err)
	}
	for _, f := range files {
		if err := extract(ctx, f, stage, m.Files[f.Name]); err != nil {
			return Manifest{}, err
		}
	}
	if err := checkDatabase(ctx, filepath.Join(stage, DBName), m); err != nil {
		return Manifest{}, err
	}
	if err := publish(stage, dataDir, files); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// requireEmpty fails unless dir holds nothing (except the named staging entry).
func requireEmpty(dir, except string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read data directory: %w", err)
	}
	for _, e := range entries {
		if e.Name() != except {
			return fmt.Errorf("%w: %s contains %s", ErrNotEmpty, dir, e.Name())
		}
	}
	return nil
}

// checkArchive validates names, types and sizes from the central directory
// and reads the manifest. Nothing is written yet.
func checkArchive(zr *zip.Reader) ([]*zip.File, Manifest, error) {
	var m Manifest
	if len(zr.File) > maxEntries {
		return nil, m, invalid("too many entries")
	}
	var manifest *zip.File
	files := []*zip.File{}
	seen := map[string]bool{}
	var total uint64
	for _, f := range zr.File {
		name := f.Name
		if seen[name] {
			return nil, m, invalid("duplicate entry %q", name)
		}
		seen[name] = true
		if !f.Mode().IsRegular() {
			return nil, m, invalid("entry %q is not a regular file", name)
		}
		if f.Method != zip.Store && f.Method != zip.Deflate {
			return nil, m, invalid("entry %q uses an unsupported compression", name)
		}
		limit := uint64(0)
		switch {
		case name == ManifestName:
			manifest, limit = f, maxManifestSize
		case name == DBName:
			files, limit = append(files, f), maxDBSize
		case imageEntry.MatchString(name):
			files, limit = append(files, f), maxImageSize
		default:
			return nil, m, invalid("unexpected entry %q", name)
		}
		if f.UncompressedSize64 > limit {
			return nil, m, invalid("entry %q is too large", name)
		}
		total += f.UncompressedSize64
	}
	if total > maxTotalSize {
		return nil, m, invalid("archive is too large")
	}
	if manifest == nil || !seen[DBName] {
		return nil, m, invalid("manifest.json or library.db missing")
	}
	rc, err := manifest.Open()
	if err != nil {
		return nil, m, invalid("open manifest: %v", err)
	}
	defer rc.Close()
	dec := json.NewDecoder(io.LimitReader(rc, maxManifestSize))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, m, invalid("read manifest: %v", err)
	}
	if m.Format != Format || m.Version != Version {
		return nil, m, invalid("unsupported format %q version %d", m.Format, m.Version)
	}
	if len(m.Files) != len(files) {
		return nil, m, invalid("manifest lists %d files, archive has %d", len(m.Files), len(files))
	}
	for _, f := range files {
		info, ok := m.Files[f.Name]
		if !ok || info.Size < 0 || uint64(info.Size) != f.UncompressedSize64 || len(info.SHA256) != 64 {
			return nil, m, invalid("manifest does not match %q", f.Name)
		}
	}
	for _, p := range m.MissingImages {
		if !imageEntry.MatchString(p) {
			return nil, m, invalid("bad missing image name %q", p)
		}
	}
	// Extract the database first so a broken archive fails before images are copied.
	slices.SortStableFunc(files, func(a, b *zip.File) int {
		if a.Name == DBName {
			return -1
		}
		if b.Name == DBName {
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return files, m, nil
}

// extract copies one entry into stage, enforcing its size and hash.
// Names were validated, so stage/name never leaves stage.
func extract(ctx context.Context, f *zip.File, stage string, info FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return invalid("open %q: %v", f.Name, err)
	}
	defer rc.Close()
	out, err := os.OpenFile(filepath.Join(stage, filepath.FromSlash(f.Name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create %s: %w", f.Name, err)
	}
	defer out.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(rc, info.Size+1))
	if err != nil {
		return invalid("read %q: %v", f.Name, err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if n != info.Size || sum != info.SHA256 {
		return invalid("%q does not match its manifest checksum", f.Name)
	}
	if m := imageEntry.FindStringSubmatch(f.Name); m != nil && m[1] != sum {
		return invalid("%q content does not match its name", f.Name)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", f.Name, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close %s: %w", f.Name, err)
	}
	return nil
}

// checkDatabase verifies integrity, schema version and image references,
// then applies this binary's migrations to the staged copy.
func checkDatabase(ctx context.Context, path string, m Manifest) error {
	conn, err := openReadOnly(path)
	if err != nil {
		return err
	}
	var result string
	err = conn.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result)
	if err != nil || result != "ok" {
		conn.Close()
		return invalid("database integrity check failed")
	}
	rows, err := conn.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		conn.Close()
		return invalid("database foreign key check failed: %v", err)
	}
	broken := rows.Next()
	rows.Close()
	if broken {
		conn.Close()
		return invalid("database has broken references")
	}
	version, err := db.SchemaVersion(ctx, conn)
	if err != nil {
		conn.Close()
		return invalid("%v", err)
	}
	refs, err := referencedImages(ctx, conn)
	conn.Close()
	if err != nil {
		return invalid("%v", err)
	}
	latest, err := db.LatestVersion()
	if err != nil {
		return err
	}
	if version > latest {
		return invalid("backup schema %d is newer than this server (%d); update the server first", version, latest)
	}
	for _, name := range refs {
		rel := imagesDir + "/" + name
		if _, ok := m.Files[rel]; !ok && !slices.Contains(m.MissingImages, rel) {
			return invalid("referenced image %s is missing", rel)
		}
	}
	migrated, err := db.Open(ctx, path)
	if err != nil {
		return fmt.Errorf("migrate restored database: %w", err)
	}
	if err := migrated.Close(); err != nil {
		return fmt.Errorf("close restored database: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if info, err := os.Stat(path + suffix); err == nil && info.Size() > 0 && suffix == "-wal" {
			return fmt.Errorf("restored database left an unmerged WAL")
		}
		_ = os.Remove(path + suffix)
	}
	return nil
}

// publish hard-links (or exclusively copies) staged files into dataDir.
// Neither link nor O_EXCL replaces an existing file; library.db goes last
// so a server never sees a database without its images.
func publish(stage, dataDir string, files []*zip.File) (err error) {
	if err := requireEmpty(dataDir, filepath.Base(stage)); err != nil {
		return err
	}
	created := []string{}
	defer func() {
		if err != nil {
			for i := len(created) - 1; i >= 0; i-- {
				_ = os.Remove(created[i])
			}
		}
	}()
	imgDir := filepath.Join(dataDir, imagesDir)
	if err := os.Mkdir(imgDir, 0o755); err != nil {
		return fmt.Errorf("create images directory: %w", err)
	}
	created = append(created, imgDir)
	var dbFile string
	for _, f := range files {
		if f.Name == DBName {
			dbFile = f.Name
			continue
		}
		dst := filepath.Join(dataDir, filepath.FromSlash(f.Name))
		if err := place(filepath.Join(stage, filepath.FromSlash(f.Name)), dst, 0o644); err != nil {
			return err
		}
		created = append(created, dst)
	}
	syncDir(imgDir)
	dst := filepath.Join(dataDir, dbFile)
	if err := place(filepath.Join(stage, dbFile), dst, 0o600); err != nil {
		return err
	}
	created = append(created, dst)
	syncDir(dataDir)
	return nil
}

func place(src, dst string, perm os.FileMode) error {
	err := os.Link(src, dst)
	if err == nil {
		return os.Chmod(dst, perm)
	}
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s appeared during restore", ErrNotEmpty, dst)
	}
	var linkErr *os.LinkError
	if !errors.As(err, &linkErr) || !(errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.EMLINK)) {
		return fmt.Errorf("publish %s: %w", dst, err)
	}
	// Filesystems without hard links: copy into a file that must not exist yet.
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("publish %s: %w", dst, err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s appeared during restore", ErrNotEmpty, dst)
		}
		return fmt.Errorf("publish %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("publish %s: %w", dst, err)
	}
	if err := out.Sync(); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("publish %s: %w", dst, err)
	}
	return out.Close()
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
