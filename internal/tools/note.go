package tools

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The notebook bounds (§2.3): a bounded count × length scratchpad — 40
// entries of at most 2000 chars each. A bump past the entry cap drops the
// oldest entry, declared on the result; a single entry beyond the length
// cap is refused.
const (
	noteEntryMax  = 2000
	noteEntryKeep = 40
)

// Notebook is the versioned scratchpad (§2.3): every successful note bumps
// the version, and the loop re-injects the pad as a user message on every
// bump — previous block stubbed — so findings survive context pruning.
// Owned by the loop goroutine; a round's tool calls are sequential (R2).
type Notebook struct {
	version int
	entries []string
}

func newNotebook() *Notebook { return &Notebook{} }

// Snapshot is the pad for re-injection: the current version and the
// numbered entries as one text block.
func (n *Notebook) Snapshot() (version int, text string) {
	if n.version == 0 {
		return 0, ""
	}
	var b strings.Builder
	for i, e := range n.entries {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(strconv.Itoa(i+1) + ". " + e)
	}
	return n.version, b.String()
}

// Len is the pad's entry count — the event stream's fact, taken from the
// entries themselves rather than recounted from the rendered text (a note
// may contain blank lines).
func (n *Notebook) Len() int { return len(n.entries) }

// noteTool appends one entry and bumps the version.
type noteTool struct{ nb *Notebook }

func (n *Notebook) tool() Tool { return noteTool{nb: n} }

type noteArgs struct {
	Text string `json:"text"`
}

func (t noteTool) Def() (string, json.RawMessage) {
	return "note", json.RawMessage(`{
  "description": "Record a finding in the scratchpad. The whole pad rides along even when old context is pruned, so anything you must not lose goes here. At most ` + strconv.Itoa(noteEntryKeep) + ` entries of ` + strconv.Itoa(noteEntryMax) + ` chars; past the entry cap the oldest entry is dropped.",
  "type": "object",
  "properties": {
    "text": {"type": "string", "description": "One finding, self-contained — the pad is all you keep across pruning."}
  },
  "required": ["text"]
}`)
}

func (t noteTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[noteArgs](args)
	if !ok {
		return `error: arguments must be a JSON object like {"text": "root cause is in resolve()"}`
	}
	a.Text = strings.TrimSpace(a.Text)
	if a.Text == "" {
		return "error: an empty note records nothing — write the finding"
	}
	if utf8.RuneCountInString(a.Text) > noteEntryMax {
		return toolText(refuse(RefuseOversized, "", "note is %d chars — the cap is %d; write a shorter note or split it",
			utf8.RuneCountInString(a.Text), noteEntryMax))
	}
	t.nb.version++
	if len(t.nb.entries) == noteEntryKeep {
		dropped := t.nb.entries[0]
		t.nb.entries = append(t.nb.entries[:0], t.nb.entries[1:]...)
		t.nb.entries = append(t.nb.entries, a.Text)
		return noteResult(t.nb, "dropped oldest entry ("+firstWords(dropped, 40)+"…) to stay at "+strconv.Itoa(noteEntryKeep))
	}
	t.nb.entries = append(t.nb.entries, a.Text)
	return noteResult(t.nb, "")
}

func noteResult(nb *Notebook, note string) string {
	out := "note v" + strconv.Itoa(nb.version) + " recorded (" + strconv.Itoa(len(nb.entries)) + " entries in the pad)"
	if note != "" {
		out += "; " + note
	}
	return out
}

// firstWords trims s to roughly n characters at a word boundary, for
// naming a dropped entry in the declaration. The cut never splits a rune.
func firstWords(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if i := strings.LastIndex(s[:n], " "); i > 0 {
		return s[:i]
	}
	return string(cutUTF8(s, n))
}
