// Package images downloads provider artwork once and stores a bounded local copy.
package images

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Kind selects the output size budget.
type Kind string

const (
	Poster   Kind = "poster"
	Backdrop Kind = "backdrop"
	Logo     Kind = "logo" // streaming service logos
)

const (
	jpegQuality      = 85
	candidateTimeout = 20 * time.Second
	staleTempAge     = time.Hour
)

// Result describes one stored image. Path is relative to the data directory.
type Result struct {
	Path          string // images/<sha256>.jpg
	ThumbHash     string // standard base64
	DominantColor string // #rrggbb
	Width, Height int
}

// Store writes images below <dataDir>/images.
type Store struct {
	dir    string
	client *http.Client
	allow  func(*url.URL) bool // tests replace the CDN allowlist
}

// New returns a Store. A nil client uses a transport that refuses non-public
// peers; a supplied client is copied and still gets the redirect policy.
func New(dataDir string, client *http.Client) *Store {
	s := &Store{dir: filepath.Join(dataDir, "images"), allow: allowedURL}
	if client == nil {
		client = &http.Client{Transport: cdnTransport(), Timeout: candidateTimeout + 5*time.Second}
	} else {
		c := *client
		client = &c
	}
	client.CheckRedirect = s.checkRedirect
	s.client = client
	return s
}

// Thumbnail returns a small JPEG without storing a library image. Video stills are shown across a
// phone's width, so wide images keep more pixels than posters and covers.
func (s *Store) Thumbnail(ctx context.Context, raw string) ([]byte, error) {
	img, err := s.fetch(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("fetch thumbnail: %w", err)
	}
	maxW, maxH := 185, 278
	if b := img.Bounds(); b.Dx() > b.Dy() {
		maxW, maxH = 480, 360
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, resizeFit(flatten(img), maxW, maxH), &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, fmt.Errorf("encode thumbnail: %w", err)
	}
	return buf.Bytes(), nil
}

// Save tries candidates in order and stores the first usable image. When every
// candidate fails, the error is transient if any failure may be temporary.
func (s *Store) Save(ctx context.Context, kind Kind, candidates []string) (Result, error) {
	if len(candidates) > MaxCandidates {
		candidates = candidates[:MaxCandidates]
	}
	if len(candidates) == 0 {
		return Result{}, errors.New("no image candidates")
	}
	var failures []error
	for i, raw := range candidates {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		cctx, cancel := context.WithTimeout(ctx, candidateTimeout)
		img, err := s.fetch(cctx, raw)
		cancel()
		if err == nil {
			res, perr := s.process(img, kind)
			if perr == nil {
				return res, nil
			}
			err = perr
		}
		if cerr := ctx.Err(); cerr != nil {
			return Result{}, cerr
		}
		if errors.Is(err, context.DeadlineExceeded) && !IsTransient(err) {
			err = transientError{err}
		}
		failures = append(failures, fmt.Errorf("candidate %d: %w", i+1, err))
	}
	return Result{}, fmt.Errorf("no usable image: %w", errors.Join(failures...))
}

func (s *Store) process(img imageSource, kind Kind) (Result, error) {
	box := posterBox
	switch kind {
	case Backdrop:
		box = backdropBox
	case Logo:
		box = logoBox
	}
	flat := flatten(img)
	out := resizeFit(flat, box.w, box.h)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return Result{}, errors.New("could not encode image")
	}
	small := resizeFit(out, 100, 100)
	path, err := s.writeAtomic(buf.Bytes())
	if err != nil {
		return Result{}, err
	}
	b := out.Bounds()
	return Result{
		Path:          path,
		ThumbHash:     base64.StdEncoding.EncodeToString(thumbHash(small)),
		DominantColor: dominantColor(small),
		Width:         b.Dx(), Height: b.Dy(),
	}, nil
}

// writeAtomic stores data under its content hash: write a temp file in the same
// directory, fsync, then rename. Existing files are never overwritten or removed.
func (s *Store) writeAtomic(data []byte) (string, error) {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return "", fmt.Errorf("create image directory: %w", err)
	}
	s.removeStaleTemps()
	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:]) + ".jpg"
	final := filepath.Join(s.dir, name)
	rel := "images/" + name
	if st, err := os.Stat(final); err == nil && st.Mode().IsRegular() && st.Size() == int64(len(data)) {
		return rel, nil
	}
	tmp, err := os.CreateTemp(s.dir, ".tmp-*")
	if err != nil {
		return "", fmt.Errorf("create temp image: %w", err)
	}
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return "", fmt.Errorf("write image: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("sync image: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("close image: %w", err)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("chmod image: %w", err)
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("publish image: %w", err)
	}
	if d, err := os.Open(s.dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return rel, nil
}

// removeStaleTemps deletes only this package's abandoned temp files.
func (s *Store) removeStaleTemps() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".tmp-") {
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > staleTempAge {
			_ = os.Remove(filepath.Join(s.dir, e.Name()))
		}
	}
}
