package youtube

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const testVideo = "BMMT97_eSI8"

func TestCleanSubtitlesVTT(t *testing.T) {
	raw := "\ufeffWEBVTT\nKind: captions\nLanguage: ko\n\nNOTE 메모는\n버린다\n\nSTYLE\n::cue { color: red }\n\n" +
		"1\n00:00:01.000 --> 00:00:02.500 align:start position:0%\n안녕하세요<00:00:01.500><c> 여러분</c>\n\n" +
		"00:00:02.500 --> 00:00:04.000\n안녕하세요 여러분\n오늘은 &amp; 도쿄 &lt;여행&gt;\n\n" +
		"00:00:04.000 --> 00:00:05.000\n오늘은 &amp; 도쿄 &lt;여행&gt;\n\n" +
		"01:00:05.000 --> 01:00:06.000\n<i>마지막</i>   줄\n"
	got := CleanSubtitles(raw)
	want := "안녕하세요 여러분\n오늘은 & 도쿄 <여행>\n마지막 줄"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCleanSubtitlesSRT(t *testing.T) {
	raw := "1\r\n00:00:01,000 --> 00:00:02,000\r\nHello <b>world</b>\r\n\r\n2\r\n00:00:02,000 --> 00:00:03,000\r\nHello world\r\nSecond line\r\n\r\n3\r\n00:00:03,000 --> 00:00:04,000\r\n42\r\nThird\r\n"
	if got, want := CleanSubtitles(raw), "Hello world\nSecond line\nThird"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// fakeYtDlp writes an executable that stands in for yt-dlp. Every run appends
// its arguments to the returned log file. manual and auto map a language to
// the subtitle text written for --write-subs and --write-auto-subs runs.
func fakeYtDlp(t *testing.T, manual, auto map[string]string, exit int) (bin, argLog string) {
	t.Helper()
	dir := t.TempDir()
	argLog = filepath.Join(dir, "args.log")
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("echo \"home=$HOME\" >> '" + argLog + "'\n")
	b.WriteString("printf '%s\\n' \"$@\" >> '" + argLog + "'\n")
	b.WriteString("echo '---' >> '" + argLog + "'\n")
	b.WriteString("out=''; mode=''; prev=''\nfor a in \"$@\"; do\n  if [ \"$prev\" = '-P' ]; then out=\"$a\"; fi\n")
	b.WriteString("  case \"$a\" in --write-subs) mode=manual;; --write-auto-subs) mode=auto;; esac\n  prev=\"$a\"\ndone\n")
	write := func(mode string, subs map[string]string) {
		b.WriteString("if [ \"$mode\" = '" + mode + "' ]; then\n  :\n")
		for lang, text := range subs {
			b.WriteString("cat > \"$out/" + testVideo + "." + lang + ".vtt\" <<'EOS'\nWEBVTT\n\n00:00:00.000 --> 00:00:01.000\n" + text + "\nEOS\n")
		}
		b.WriteString("fi\n")
	}
	write("manual", manual)
	write("auto", auto)
	b.WriteString("exit " + string(rune('0'+exit)) + "\n")
	bin = filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(bin, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argLog
}

func TestYtDlpPriority(t *testing.T) {
	for _, tc := range []struct {
		name         string
		manual, auto map[string]string
		lang, text   string
		isAuto       bool
	}{
		{"korean first", map[string]string{"en": "english", "ko": "한국어", "ja": "日本語"}, map[string]string{"ko": "자동"}, "ko", "한국어", false},
		{"then english", map[string]string{"ja": "日本語", "en-US": "english"}, map[string]string{"ko": "자동"}, "en-US", "english", false},
		{"other manual", map[string]string{"ja": "日本語"}, map[string]string{"ko": "자동"}, "ja", "日本語", false},
		{"then automatic", nil, map[string]string{"en": "auto english", "ko": "자동 한국어"}, "ko", "자동 한국어", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, _ := fakeYtDlp(t, tc.manual, tc.auto, 0)
			got, err := YtDlp{Path: bin}.Fetch(t.Context(), testVideo)
			if err != nil {
				t.Fatal(err)
			}
			if got.Lang != tc.lang || got.Text != tc.text || got.Auto != tc.isAuto {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestYtDlpArgumentsAndCleanup(t *testing.T) {
	bin, argLog := fakeYtDlp(t, nil, nil, 0)
	_, err := YtDlp{Path: bin}.Fetch(t.Context(), testVideo)
	if !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("err = %v", err)
	}
	raw, err := os.ReadFile(argLog)
	if err != nil {
		t.Fatal(err)
	}
	runs := strings.Split(strings.TrimSuffix(string(raw), "---\n"), "---\n")
	if len(runs) != 2 {
		t.Fatalf("runs = %d: %s", len(runs), raw)
	}
	for i, want := range []string{"--write-subs", "--write-auto-subs"} {
		lines := strings.Split(strings.TrimSpace(runs[i]), "\n")
		home, args := strings.TrimPrefix(lines[0], "home="), lines[1:]
		// HOME and the output directory are one fresh temp dir, removed after the run.
		if p := args[slices.Index(args, "-P")+1]; p != home || !strings.Contains(home, "my-library-subs-") {
			t.Fatalf("output dir %q, HOME %q", p, home)
		}
		if _, err := os.Stat(home); !os.IsNotExist(err) {
			t.Fatalf("temp dir left behind: %v", err)
		}
		for _, flag := range []string{"--ignore-config", "--no-cache-dir", "--skip-download", "--no-playlist", want, "--"} {
			if !slices.Contains(args, flag) {
				t.Fatalf("run %d lacks %s: %v", i, flag, args)
			}
		}
		if args[len(args)-1] != "https://www.youtube.com/watch?v="+testVideo || args[len(args)-2] != "--" {
			t.Fatalf("url args = %v", args[len(args)-2:])
		}
	}
}

func TestYtDlpMissingAndFailures(t *testing.T) {
	if _, err := (YtDlp{Path: filepath.Join(t.TempDir(), "no-such-yt-dlp")}).Fetch(t.Context(), testVideo); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("missing tool: %v", err)
	}
	// yt-dlp failing (video gone, network) without files reads as "no subtitles".
	bin, _ := fakeYtDlp(t, nil, nil, 1)
	if _, err := (YtDlp{Path: bin}).Fetch(t.Context(), testVideo); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("failing tool: %v", err)
	}
	// Never runs for something that is not a video ID.
	bin, argLog := fakeYtDlp(t, map[string]string{"ko": "x"}, nil, 0)
	for _, id := range []string{"", "--exec=rm", "BMMT97_eSI8;", "https://x"} {
		if _, err := (YtDlp{Path: bin}).Fetch(t.Context(), id); err == nil {
			t.Fatalf("accepted %q", id)
		}
	}
	if _, err := os.Stat(argLog); !os.IsNotExist(err) {
		t.Fatal("yt-dlp ran for an invalid id")
	}
}

func TestYtDlpLimits(t *testing.T) {
	long := strings.Repeat("가나다라마바사 ", 50)
	bin, _ := fakeYtDlp(t, map[string]string{"ko": long}, nil, 0)
	got, err := YtDlp{Path: bin, MaxRunes: 20}.Fetch(t.Context(), testVideo)
	if err != nil || len([]rune(got.Text)) != 20 {
		t.Fatalf("got %d runes, %v", len([]rune(got.Text)), err)
	}
	// MaxBytes cuts the file before cleaning.
	got, err = YtDlp{Path: bin, MaxBytes: 60}.Fetch(t.Context(), testVideo)
	if err != nil || len(got.Text) > 60 {
		t.Fatalf("got %d bytes, %v", len(got.Text), err)
	}
	// A hung yt-dlp is stopped at the timeout.
	dir := t.TempDir()
	slow := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := (YtDlp{Path: slow, Timeout: 200 * time.Millisecond}).Fetch(t.Context(), testVideo); err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("timeout: %v after %v", err, time.Since(start))
	}
}
