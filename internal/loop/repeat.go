package loop

import (
	"fmt"
	"strings"
)

// Repetition-tail detection: a degenerate model reply that loops a span of
// itself verbatim would otherwise ride the caller's events, the session
// store, and every later request at full length. The detector is a pure
// function over the turn's text — word-exact shingles, one linear pass, no
// model call — run at the append boundary (settleAssistant), where the
// crop is the single cut every consumer takes (ruled D1: crop at persist;
// the store's assistant text is not byte-verbatim past this point, and the
// marker preserves the material fact — a loop happened, N long — any
// forensic read needs). Thinking never reaches this text: thinking deltas
// are dropped at absorption, so the scope is assistant prose only, and
// tool-call arguments live in Message.Calls, outside it by construction.

const (
	// repeatWindow is the shingle width in words: the unit whose verbatim
	// recurrence the detector counts.
	repeatWindow = 8

	// repeatCount flags a single window on its repeatCount-th occurrence:
	// a healthy reply does not restate an 8-word span this often.
	repeatCount = 5

	// repeatCover flags when windows recurring at least twice blanket more
	// than this fraction of the reply's word positions — the many-mild-
	// repeats shape no single window reaches repeatCount on.
	repeatCover = 0.30

	// repeatMarker replaces the cropped tail; %d is the looped window's
	// occurrence count.
	repeatMarker = "[...repeated %d×, truncated]"
)

// repHit is a detected repetition tail: where the looped window first
// occurs and how often it recurs.
type repHit struct {
	off   int // byte offset of the window's first occurrence in the text
	count int // occurrences of the window
}

// detectRepeat applies the flag rule to an assistant turn's text: any
// single window occurring repeatCount times or more, or windows recurring
// at least twice whose spans together cover more than repeatCover of the
// word positions. The reported hit is the earliest-starting hard repeat,
// else the most repeated window of a blanketed reply — a key's first
// offset belongs to it alone, so neither choice can tie across windows.
func detectRepeat(text string) (repHit, bool) {
	words, offs := scanWords(text)
	n := len(words) - repeatWindow + 1
	if n <= 0 {
		return repHit{}, false
	}
	keys := make([]string, n)
	counts := make(map[string]int, n)
	first := make(map[string]int, n)
	for i := 0; i < n; i++ {
		keys[i] = strings.Join(words[i:i+repeatWindow], " ")
		counts[keys[i]]++
		if _, seen := first[keys[i]]; !seen {
			first[keys[i]] = offs[i]
		}
	}
	// Rule 1: a window that recurs hard — crop at the loop's start.
	hit := repHit{off: -1}
	for i := 0; i < n; i++ {
		if c := counts[keys[i]]; c >= repeatCount && (hit.off < 0 || first[keys[i]] < hit.off) {
			hit = repHit{first[keys[i]], c}
		}
	}
	if hit.off >= 0 {
		return hit, true
	}
	// Rule 2: no single window recurs hard, but recurring windows blanket
	// more than repeatCover of the reply; the crop cites the most repeated
	// of them.
	covered := make([]bool, len(words))
	cover := 0
	for i := 0; i < n; i++ {
		c := counts[keys[i]]
		if c < 2 {
			continue
		}
		for j := i; j < i+repeatWindow; j++ {
			if !covered[j] {
				covered[j] = true
				cover++
			}
		}
		if c > hit.count || (c == hit.count && first[keys[i]] < hit.off) {
			hit = repHit{first[keys[i]], c}
		}
	}
	if hit.off < 0 || float64(cover) <= repeatCover*float64(len(words)) {
		return repHit{}, false
	}
	return hit, true
}

// cropRepeat renders the cropped form of a flagged reply: everything
// before the looped window's first occurrence, plus the marker carrying
// the recurrence count.
func cropRepeat(text string, hit repHit) string {
	return text[:hit.off] + fmt.Sprintf(repeatMarker, hit.count)
}

// scanWords splits text into its whitespace-separated words, each with its
// byte offset in text — fields emerge in order over non-whitespace runs,
// so each is found by a forward search from the previous field's end.
func scanWords(text string) ([]string, []int) {
	fields := strings.Fields(text)
	offs := make([]int, len(fields))
	cur := 0
	for i, w := range fields {
		offs[i] = cur + strings.Index(text[cur:], w)
		cur = offs[i] + len(w)
	}
	return fields, offs
}
