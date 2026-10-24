package tools_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

// The grep caps (§2.3): a display cap while the count runs to a hard stop,
// a file-count cap declared up front — every cut and skip lands in the
// result, never silent.

// grepTree builds the mixed tree the vocabulary tests search: matches live
// in docs/ and src/, and every skip kind has one representative.
func grepTree(t *testing.T) *fixture {
	g := newTool(t, "grep")
	g.write("docs/x.md", "TODO doc\n")
	g.write("src/a.go", "TODO fix me\nfine line\nTODO again\n")
	g.write("src/b.go", "nothing here\n")
	g.write(".env", "TODO secret\n")                    // secret skip
	g.write("data.bin", "TODO\x00nul\n")                // binary skip
	g.write("big.bin", strings.Repeat("TODOx", 210000)) // oversized skip (> 1 MiB)
	g.write(".git/inner.go", "TODO hidden\n")           // ignored-dir skip
	mustSymlink(g.t, g.root, "src/b.go", "link.go")     // non-regular skip
	return g
}

func TestGrepWholeWorktree(t *testing.T) {
	g := grepTree(t)

	got := g.call(`{"pattern": "TODO"}`)
	want := "searching . — up to 2000 files, showing first 100 matches\n" +
		"docs/x.md:1:TODO doc\n" +
		"src/a.go:1:TODO fix me\n" +
		"src/a.go:3:TODO again\n" +
		"3 matches in 2 of 3 files searched" +
		"; skipped: ignored-dir×1, secret-file×1, binary×1, oversized×1, non-regular×1\n"
	if got != want {
		t.Errorf("grep result =\n%q\nwant\n%q", got, want)
	}
}

func TestGrepSingleFileAndDirectory(t *testing.T) {
	g := grepTree(t)

	got := g.call(`{"pattern": "TODO", "path": "src/a.go"}`)
	if !strings.Contains(got, "searching src/a.go — up to 2000 files, showing first 100 matches\n") ||
		!strings.HasSuffix(got, "2 matches in 1 of 1 files searched\n") {
		t.Errorf("single-file grep = %q", got)
	}

	got = g.call(`{"pattern": "TODO", "path": "src"}`)
	if !strings.Contains(got, "searching src — up to 2000 files, showing first 100 matches\n") ||
		!strings.HasSuffix(got, "2 matches in 1 of 2 files searched\n") {
		t.Errorf("directory grep = %q", got)
	}
}

func TestGrepDisplayCapKeepsCounting(t *testing.T) {
	g := newTool(t, "grep")
	var b strings.Builder
	for i := 1; i <= 150; i++ {
		fmt.Fprintf(&b, "match %d\n", i)
	}
	g.write("many.txt", b.String())

	got := g.call(`{"pattern": "match"}`)
	if !strings.HasSuffix(got, "150 matches in 1 of 1 files searched; display capped at 100\n") {
		t.Errorf("display cap not declared: %q", lastLine(got))
	}
	if strings.Count(got, "many.txt:") != 100 {
		t.Errorf("shown matches = %d, want 100", strings.Count(got, "many.txt:"))
	}
}

func TestGrepCountHardStop(t *testing.T) {
	g := newTool(t, "grep")
	g.write("flood.txt", repeatLines(10005, "hit"))

	got := g.call(`{"pattern": "hit"}`)
	want := "10000 matches in 1 of 1 files searched; display capped at 100; count stopped at the 10000-match hard limit\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("count hard stop not declared: %q", lastLine(got))
	}
}

func TestGrepFileCapStopsSearch(t *testing.T) {
	g := newTool(t, "grep")
	g.dir("many")
	for i := 0; i < 2001; i++ {
		g.write(fmt.Sprintf("many/f%04d.txt", i), "hit\n")
	}

	got := g.call(`{"pattern": "hit", "path": "many"}`)
	want := "2000 matches in 2000 of 2000 files searched; display capped at 100; search stopped at the 2000-file cap — use a narrower path\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("file cap not declared: %q", lastLine(got))
	}
}

func TestGrepSkipsUnreadableSubtree(t *testing.T) {
	g := newTool(t, "grep")
	g.write("open.txt", "hit here\n")
	g.dir("locked")
	if err := os.Chmod(g.root+"/locked", 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(g.root+"/locked", 0o755) })

	got := g.call(`{"pattern": "hit"}`)
	if !strings.Contains(got, "open.txt:1:hit here\n") {
		t.Errorf("readable file not searched: %q", got)
	}
	if !strings.HasSuffix(got, "; skipped: unreadable×1\n") {
		t.Errorf("unreadable subtree not declared: %q", tail(got))
	}
}

func TestGrepClipsLongLines(t *testing.T) {
	g := newTool(t, "grep")
	g.write("clip.txt", "TODO"+strings.Repeat("a", 600)+"\n")

	got := g.call(`{"pattern": "TODO"}`)
	shown := strings.Split(got, "\n")[1] // the one match line, after the header
	if !strings.HasSuffix(shown, "…") {
		t.Errorf("long match line not clipped: %q", shown)
	}
	// The clip is 500 runes ("TODO" + 496 a's), then the ellipsis — the tail
	// of the line never shows.
	if !strings.Contains(shown, strings.Repeat("a", 100)) ||
		strings.Contains(shown, strings.Repeat("a", 497)) {
		t.Errorf("clip is not 500 runes of the line: %q", shown)
	}
}

func TestGrepRefusalsAndErrors(t *testing.T) {
	g := grepTree(t)

	tests := []struct {
		name string
		args string
		want string
	}{
		{"bad pattern", `{"pattern": "["}`, "error: bad RE2 pattern"},
		{"empty pattern", `{}`, "error: arguments must be a JSON object"},
		{"malformed args", `nope`, "error: arguments must be a JSON object"},
		{"missing path", `{"pattern": "x", "path": "nope"}`, "error:"},
		{"ignored path", `{"pattern": "x", "path": ".git/inner.go"}`, "refused (ignored-dir):"},
		{"absolute path", `{"pattern": "x", "path": "/tmp"}`, "refused (absolute-path):"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := g.call(tt.args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("grep result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}

func TestGrepHonoursCancelledContext(t *testing.T) {
	g := grepTree(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := g.tool.Call(ctx, []byte(`{"pattern": "TODO"}`))
	if !strings.HasPrefix(got, "error:") || strings.Contains(got, "TODO") {
		t.Errorf("cancelled grep = %q, want a plain error and no results", got)
	}
}
