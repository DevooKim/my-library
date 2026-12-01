package library

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalizeTags(t *testing.T) {
	for raw, want := range map[string]string{
		"  #도쿄 ":                       "도쿄",
		"＃여행\t코스":                      "여행 코스",
		"Travel   VLOG":                "travel vlog",
		"\n":                           "",
		"#":                            "",
		strings.Repeat("가", 40):        strings.Repeat("가", TagMaxRunes),
		"a\x00b":                       "a b",
		strings.Repeat("ab ", 8) + "c": "ab ab ab ab ab ab ab ab",
	} {
		if got := NormalizeTag(raw); got != want {
			t.Errorf("NormalizeTag(%q) = %q, want %q", raw, got, want)
		}
	}
	got := NormalizeTags([]string{"#도쿄", "도쿄", " 도쿄 ", "", "맛집", "MUKBANG", "mukbang", "3박4일", "여섯", "일곱"}, 5)
	if want := []string{"도쿄", "맛집", "mukbang", "3박4일", "여섯"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeTags = %v", got)
	}
}

func TestSplitText(t *testing.T) {
	if got := SplitText("짧은 글", 100, 3); !reflect.DeepEqual(got, []string{"짧은 글"}) {
		t.Fatalf("short = %v", got)
	}
	lines := make([]string, 30)
	for i := range lines {
		lines[i] = strings.Repeat("가", 9) // 9 runes + newline
	}
	got := SplitText(strings.Join(lines, "\n"), 50, 10)
	if len(got) != 6 {
		t.Fatalf("parts = %d", len(got))
	}
	for _, p := range got {
		if n := utf8.RuneCountInString(p); n > 50 {
			t.Fatalf("part of %d runes", n)
		}
	}
	// At most max parts; the rest is dropped.
	if got := SplitText(strings.Join(lines, "\n"), 50, 2); len(got) != 2 {
		t.Fatalf("capped parts = %d", len(got))
	}
	// A single line longer than a part is cut.
	got = SplitText(strings.Repeat("a", 25), 10, 5)
	if want := []string{"aaaaaaaaaa", "aaaaaaaaaa", "aaaaa"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("long line = %v", got)
	}
	if got := SplitText("", 10, 5); len(got) != 0 {
		t.Fatalf("empty = %v", got)
	}
}

func TestReasonCode(t *testing.T) {
	for stored, want := range map[string]string{
		"rate_limited":               "rate_limited",
		"no_source":                  "no_source",
		"interrupted too many times": ReasonInterrupted,
		"context deadline exceeded":  "timeout",
		"store summary: disk I/O":    ReasonInternal,
	} {
		if got := ReasonCode(stored); got != want {
			t.Errorf("ReasonCode(%q) = %q", stored, got)
		}
	}
	// The OpenAPI enum lists exactly the codes the server produces.
	field, _ := reflect.TypeFor[AISummaryState]().FieldByName("Reason")
	enum := strings.Split(field.Tag.Get("enum"), ",")
	if a, b := slices.Sorted(slices.Values(enum)), slices.Sorted(slices.Values(AISummaryReasons)); !slices.Equal(a, b) {
		t.Fatalf("enum %v != reasons %v", a, b)
	}
}

func TestCheckSummary(t *testing.T) {
	ok := summaryOutput{Summary: []string{"하나", "둘", "셋"}, Tags: []string{"a", "b", "c"}}
	if err := checkSummary(ok); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]summaryOutput{
		"blank line":     {Summary: []string{"하나", "  ", "셋"}, Tags: ok.Tags},
		"long line":      {Summary: []string{"하나", strings.Repeat("가", SummaryLineRunes+1), "셋"}, Tags: ok.Tags},
		"duplicate tags": {Summary: ok.Summary, Tags: []string{"#도쿄", "도쿄", "DOKYO", "dokyo"}},
	} {
		if checkSummary(bad) == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
