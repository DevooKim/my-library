package youtube

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Transcript is cleaned subtitle text: no timestamps, cue numbers, tags or
// repeated lines.
type Transcript struct {
	Lang string // e.g. "ko", "en-US"
	Auto bool   // automatic captions
	Text string
}

// TranscriptFetcher gets subtitles of one video. videoID must already be a
// validated YouTube ID (it is the only part of the URL that varies).
type TranscriptFetcher interface {
	Fetch(ctx context.Context, videoID string) (Transcript, error)
}

// Transcript errors. Both mean "use the description instead".
var (
	ErrToolMissing  = errors.New("yt-dlp is not installed")
	ErrNoTranscript = errors.New("no subtitles")
)

// Bounds of one fetch.
const (
	DefaultYtDlpTimeout = 90 * time.Second
	// DefaultMaxSubtitleBytes caps each subtitle file read from disk.
	DefaultMaxSubtitleBytes = 4 << 20
	// DefaultMaxTranscriptRunes caps the cleaned text handed to the summary.
	DefaultMaxTranscriptRunes = 60_000
)

// YtDlp runs the yt-dlp executable. Zero fields use the defaults.
type YtDlp struct {
	Path     string        // executable name or path; default "yt-dlp" on PATH
	Timeout  time.Duration // whole fetch (both passes)
	MaxBytes int64         // per subtitle file
	MaxRunes int           // cleaned text
}

// Fetch tries manual subtitles first (Korean, then English, then any other
// language yt-dlp returned), then automatic captions in the same order. It
// downloads only subtitles, never the video, into a fresh temporary
// directory that is removed before returning.
func (y YtDlp) Fetch(ctx context.Context, videoID string) (Transcript, error) {
	if !validID(videoID) {
		return Transcript{}, fmt.Errorf("transcript: invalid video id")
	}
	bin := y.Path
	if bin == "" {
		bin = "yt-dlp"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return Transcript{}, ErrToolMissing
	}
	timeout := y.Timeout
	if timeout <= 0 {
		timeout = DefaultYtDlpTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for _, auto := range []bool{false, true} {
		t, err := y.pass(ctx, path, videoID, auto)
		if err == nil {
			return t, nil
		}
		if !errors.Is(err, ErrNoTranscript) {
			return Transcript{}, err
		}
	}
	return Transcript{}, ErrNoTranscript
}

// pass runs yt-dlp once for manual (auto=false) or automatic subtitles.
func (y YtDlp) pass(ctx context.Context, path, videoID string, auto bool) (Transcript, error) {
	dir, err := os.MkdirTemp("", "my-library-subs-")
	if err != nil {
		return Transcript{}, fmt.Errorf("transcript temp dir: %w", err)
	}
	defer os.RemoveAll(dir)
	which := "--write-subs"
	if auto {
		which = "--write-auto-subs"
	}
	// Arguments only, no shell. The URL is built from the validated ID.
	// --ignore-config: the server's yt-dlp config must not change what runs.
	args := []string{
		"--ignore-config", "--no-cache-dir", "--no-playlist", "--skip-download", "--no-progress", "--no-warnings",
		which, "--sub-langs", "ko.*,en.*", "--sub-format", "vtt/srt/best",
		"--socket-timeout", "20", "-P", dir, "-o", "%(id)s.%(ext)s",
		"--", "https://www.youtube.com/watch?v=" + videoID,
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = dir
	// A minimal environment: no proxy or credentials from the server, and every
	// cache in the temporary directory (the image's root FS is read-only).
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CACHE_HOME=" + dir, "TMPDIR=" + dir,
		"PYTHONDONTWRITEBYTECODE=1", "LANG=C.UTF-8",
	}
	cmd.Stdin = nil
	// Output is discarded, never buffered or logged: it can echo the video's metadata.
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return Transcript{}, fmt.Errorf("yt-dlp: %w", ctx.Err())
	}
	t, err := y.pick(dir, videoID, auto)
	if err == nil {
		return t, nil
	}
	if runErr != nil && errors.Is(err, ErrNoTranscript) {
		// yt-dlp failed (video gone, network, blocked). There is still the description.
		return Transcript{}, fmt.Errorf("yt-dlp failed: %w", ErrNoTranscript)
	}
	return Transcript{}, err
}

var subFile = regexp.MustCompile(`^(.+)\.([A-Za-z0-9-]{1,20})\.(vtt|srt)$`)

// pick reads the best subtitle file in dir: Korean, then English, then others.
func (y YtDlp) pick(dir, videoID string, auto bool) (Transcript, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Transcript{}, fmt.Errorf("read subtitles: %w", err)
	}
	type file struct{ name, lang, ext string }
	var files []file
	for _, e := range entries {
		m := subFile.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() || m[1] != videoID {
			continue
		}
		files = append(files, file{e.Name(), m[2], m[3]})
	}
	rank := func(lang string) int {
		l := strings.ToLower(lang)
		switch {
		case l == "ko" || strings.HasPrefix(l, "ko-"):
			return 0
		case l == "en" || strings.HasPrefix(l, "en-"):
			return 1
		default:
			return 2
		}
	}
	slices.SortFunc(files, func(a, b file) int {
		if d := rank(a.lang) - rank(b.lang); d != 0 {
			return d
		}
		return strings.Compare(a.name, b.name)
	})
	maxBytes := y.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxSubtitleBytes
	}
	maxRunes := y.MaxRunes
	if maxRunes <= 0 {
		maxRunes = DefaultMaxTranscriptRunes
	}
	for _, f := range files {
		raw, err := readCapped(filepath.Join(dir, f.name), maxBytes)
		if err != nil {
			return Transcript{}, err
		}
		text := CleanSubtitles(raw)
		if text == "" {
			continue
		}
		return Transcript{Lang: f.lang, Auto: auto, Text: truncateRunes(text, maxRunes)}, nil
	}
	return Transcript{}, ErrNoTranscript
}

func readCapped(path string, max int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open subtitles: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return "", fmt.Errorf("read subtitles: %w", err)
	}
	return string(b), nil
}

var (
	cueTiming = regexp.MustCompile(`^\s*(\d{1,2}:)?\d{1,2}:\d{2}[.,]\d{1,3}\s*-->`)
	cueNumber = regexp.MustCompile(`^\d+$`)
	inlineTag = regexp.MustCompile(`<[^>]*>`)
	spaces    = regexp.MustCompile(`\s+`)
)

// recentLines is how far back a repeated caption line is dropped.
const recentLines = 4

// CleanSubtitles turns WebVTT or SRT into plain text: headers, NOTE/STYLE/REGION
// blocks, cue numbers, timings and inline tags are dropped, entities decoded,
// and a line equal to one of the last few lines is skipped (automatic captions
// repeat each line as it scrolls).
func CleanSubtitles(raw string) string {
	raw = strings.TrimPrefix(raw, "\ufeff")
	var out []string
	recent := make([]string, 0, recentLines)
	skipBlock := false
	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			skipBlock = false
			continue
		}
		if skipBlock {
			continue
		}
		switch {
		case strings.HasPrefix(line, "WEBVTT"), strings.HasPrefix(line, "Kind:"), strings.HasPrefix(line, "Language:"):
			continue
		case line == "NOTE" || strings.HasPrefix(line, "NOTE ") || line == "STYLE" || line == "REGION":
			skipBlock = true
			continue
		case cueTiming.MatchString(line), cueNumber.MatchString(line):
			continue
		}
		line = html.UnescapeString(inlineTag.ReplaceAllString(line, ""))
		line = strings.TrimSpace(spaces.ReplaceAllString(line, " "))
		if line == "" || slices.Contains(recent, line) {
			continue
		}
		if len(recent) == recentLines {
			recent = append(recent[:0], recent[1:]...)
		}
		recent = append(recent, line)
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

// ValidID reports whether id has the shape of a YouTube video ID. Only such
// IDs are ever put into a yt-dlp URL.
func ValidID(id string) bool { return validID(id) }
