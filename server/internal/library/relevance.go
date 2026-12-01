package library

import (
	"slices"
	"strings"
	"unicode"
)

// particles may follow a matched word without making it a different word,
// e.g. "해리 포터와" for 해리포터 or "한강의" for 한강.
var particles = []string{"와", "과", "의", "은", "는", "이", "가", "을", "를", "도", "에", "로", "으로", "에서", "와의", "과의", "만", "처럼"}

// folded is text lowercased with separators removed. word[i] is the index of
// the word rune i belongs to; wordEnd[w] is the end of word w.
type folded struct {
	runes   []rune
	word    []int
	wordEnd []int
}

func fold(s string) folded {
	var f folded
	inWord := false
	for _, r := range strings.ToLower(s) {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			inWord = false
			continue
		}
		if !inWord {
			f.wordEnd = append(f.wordEnd, 0)
			inWord = true
		}
		w := len(f.wordEnd) - 1
		f.runes = append(f.runes, r)
		f.word = append(f.word, w)
		f.wordEnd[w] = len(f.runes)
	}
	return f
}

// matcher scores how well a title or name matches a search query.
type matcher struct {
	whole  []rune   // the query with separators removed
	tokens [][]rune // each query word
}

func newMatcher(query string) matcher {
	q := fold(query)
	m := matcher{whole: q.runes}
	for w, end := range q.wordEnd {
		start := end
		for start > 0 && q.word[start-1] == w {
			start--
		}
		m.tokens = append(m.tokens, q.runes[start:end])
	}
	return m
}

// score is 3 for the same text, 2 when the query appears as whole words
// (spacing ignored), 1 when every query word does, and 0 otherwise. A match
// inside another word does not count ("듄" in "듄듄"), except a title that
// starts with a query of two or more letters ("한강" in "한강블루스").
func (m matcher) score(text string) int {
	if len(m.whole) == 0 || text == "" {
		return 0
	}
	t := fold(text)
	switch {
	case slices.Equal(t.runes, m.whole):
		return 3
	case t.contains(m.whole):
		return 2
	case len(m.tokens) > 1 && all(m.tokens, t.contains):
		return 1
	}
	return 0
}

func all(tokens [][]rune, ok func([]rune) bool) bool {
	for _, tok := range tokens {
		if !ok(tok) {
			return false
		}
	}
	return true
}

func (t folded) contains(q []rune) bool {
	for pos := 0; pos+len(q) <= len(t.runes); pos++ {
		if (pos == 0 || t.word[pos] != t.word[pos-1]) && slices.Equal(t.runes[pos:pos+len(q)], q) && t.endsWord(pos, len(q)) {
			return true
		}
	}
	return false
}

// endsWord reports whether a match at pos of n runes ends at a word boundary,
// before a particle, or is a title-leading prefix of two or more letters.
func (t folded) endsWord(pos, n int) bool {
	end := pos + n
	if end == len(t.runes) || t.word[end] != t.word[end-1] {
		return true
	}
	rest := string(t.runes[end:t.wordEnd[t.word[end-1]]])
	return slices.Contains(particles, rest) || pos == 0 && n >= 2
}
