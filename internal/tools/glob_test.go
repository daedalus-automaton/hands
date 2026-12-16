package tools_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// The glob tool (§2.3): *, ?, **, {a,b} over worktree-relative paths — no
// "/" in the pattern matches the basename anywhere under the search dir.

// globTree builds the tree the pattern tests search.
func globTree(t *testing.T) *fixture {
	g := newTool(t, "glob")
	g.write("main.go", "package main\n")
	g.write("sub/a.go", "a\n")
	g.write("sub/deep/b.go", "b\n")
	g.write("notes.md", "notes\n")
	g.write("README.md", "readme\n")
	return g
}

func TestGlobStarStarSpansZeroOrMoreDirs(t *testing.T) {
	g := globTree(t)

	got := g.call(`{"pattern": "**/*.go"}`)
	if !strings.Contains(got, "glob **/*.go under .\n") {
		t.Errorf("missing header: %q", got)
	}
	for _, want := range []string{"main.go\n", "sub/a.go\n", "sub/deep/b.go\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("glob **/*.go missed %q: %q", want, got)
		}
	}
	if !strings.HasSuffix(got, "3 matches\n") {
		t.Errorf("glob **/*.go counted wrong: %q", lastLine(got))
	}
}

func TestGlobBasenameMatching(t *testing.T) {
	g := globTree(t)

	// No "/" in the pattern: basename match anywhere under the search dir.
	got := g.call(`{"pattern": "*.go"}`)
	for _, want := range []string{"main.go\n", "sub/a.go\n", "sub/deep/b.go\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("glob *.go missed %q: %q", want, got)
		}
	}
	if !strings.HasSuffix(got, "3 matches\n") {
		t.Errorf("glob *.go counted wrong: %q", lastLine(got))
	}
}

func TestGlobSegmentAndQuestionMarks(t *testing.T) {
	g := globTree(t)

	// "*" and "?" stay within one path segment.
	got := g.call(`{"pattern": "sub/*.go"}`)
	if !strings.Contains(got, "sub/a.go\n") || strings.Contains(got, "sub/deep/b.go\n") {
		t.Errorf("glob sub/*.go crossed a segment: %q", got)
	}
	if !strings.HasSuffix(got, "1 matches\n") {
		t.Errorf("glob sub/*.go counted wrong: %q", lastLine(got))
	}

	got = g.call(`{"pattern": "?.go"}`)
	if !strings.Contains(got, "sub/a.go\n") || strings.Contains(got, "main.go\n") {
		t.Errorf("glob ?.go matched the wrong names: %q", got)
	}
}

func TestGlobBraceAlternation(t *testing.T) {
	g := globTree(t)

	got := g.call(`{"pattern": "*.{md,go}"}`)
	for _, want := range []string{"main.go\n", "sub/a.go\n", "notes.md\n", "README.md\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("glob *.{md,go} missed %q: %q", want, got)
		}
	}
	if !strings.HasSuffix(got, "5 matches\n") {
		t.Errorf("glob *.{md,go} counted wrong: %q", lastLine(got))
	}

	// Alternations nest.
	b := newTool(t, "glob")
	b.write("braces/a.txt", "a\n")
	b.write("braces/b.txt", "b\n")
	b.write("braces/c.txt", "c\n")
	got = b.call(`{"pattern": "{a,{b,c}}.txt", "path": "braces"}`)
	if !strings.HasSuffix(got, "3 matches\n") {
		t.Errorf("nested braces counted wrong: %q", lastLine(got))
	}

	// A comma outside braces is a literal.
	c := newTool(t, "glob")
	c.write("misc/x,y.txt", "xy\n")
	c.write("misc/x.txt", "x\n")
	got = c.call(`{"pattern": "x,y.txt", "path": "misc"}`)
	if !strings.HasSuffix(got, "1 matches\n") {
		t.Errorf("literal comma matched wrong: %q", lastLine(got))
	}

	// A trailing ** reaches everything below the prefix.
	got = g.call(`{"pattern": "sub/**"}`)
	if !strings.HasSuffix(got, "2 matches\n") {
		t.Errorf("trailing ** counted wrong: %q", lastLine(got))
	}
}

func TestGlobSearchPathPrefixesResults(t *testing.T) {
	g := globTree(t)

	got := g.call(`{"pattern": "**/*.go", "path": "sub"}`)
	if !strings.Contains(got, "glob **/*.go under sub\n") {
		t.Errorf("missing header: %q", got)
	}
	if !strings.Contains(got, "sub/a.go\n") || !strings.Contains(got, "sub/deep/b.go\n") {
		t.Errorf("results are not worktree-relative: %q", got)
	}
	if !strings.HasSuffix(got, "2 matches\n") {
		t.Errorf("glob under sub counted wrong: %q", lastLine(got))
	}
}

func TestGlobDeclaresSkips(t *testing.T) {
	g := globTree(t)
	g.write(".env", "S=1\n")
	g.write("blob.bin", "x\x00y\n")
	g.write(".git/x.go", "x\n")
	mustSymlink(g.t, g.root, "main.go", "link.go")

	// Glob matches names: the binary file's name is a legitimate result —
	// only the walk-level skips (ignored dirs, secrets, symlinks) are
	// declared. "bin" here matches "blob.bin", so 6 results remain.
	got := g.call(`{"pattern": "**/*"}`)
	want := "6 matches; skipped: ignored-dir×1, secret-file×1, non-regular×1\n"
	if !strings.HasSuffix(got, want) {
		t.Errorf("skips not declared: %q, want suffix %q", lastLine(got), want)
	}
	if strings.Contains(got, "\n.env\n") {
		t.Errorf("a secret name showed as a result: %q", got)
	}
}

func TestGlobDisplayCapKeepsCounting(t *testing.T) {
	g := newTool(t, "glob")
	for i := 0; i < 505; i++ {
		g.write("many/m"+pad(i)+".dat", "x")
	}

	got := g.call(`{"pattern": "*.dat", "path": "many"}`)
	if !strings.HasSuffix(got, "505 matches; display capped at 500\n") {
		t.Errorf("display cap not declared: %q", lastLine(got))
	}
}

func TestGlobBadPatterns(t *testing.T) {
	g := globTree(t)

	if got := g.call(`{"pattern": "{"}`); !strings.Contains(got, `bad glob pattern "{": unclosed { in glob pattern "{"`) {
		t.Errorf("unclosed brace = %q", got)
	}
	if got := g.call(`{"pattern": "a}b"}`); !strings.Contains(got, `bad glob pattern "a}b": unmatched }`) {
		t.Errorf("unmatched brace = %q", got)
	}
}

func TestGlobRefusalsAndErrors(t *testing.T) {
	g := globTree(t)

	tests := []struct {
		name string
		args string
		want string
	}{
		{"path is a file", `{"pattern": "*.go", "path": "main.go"}`, "error: main.go is not a directory"},
		{"empty pattern", `{}`, "error: arguments must be a JSON object"},
		{"malformed args", `nope`, "error: arguments must be a JSON object"},
		{"ignored path", `{"pattern": "*.go", "path": ".git"}`, "refused (ignored-dir):"},
		{"missing path", `{"pattern": "*.go", "path": "nope"}`, "error:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := g.call(tt.args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("glob result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}

func TestGlobHonoursCancelledContext(t *testing.T) {
	g := globTree(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := g.tool.Call(ctx, []byte(`{"pattern": "**/*.go"}`))
	if !strings.HasPrefix(got, "error:") || strings.Contains(got, "main.go") {
		t.Errorf("cancelled glob = %q, want a plain error and no results", got)
	}
}

// pad renders i as at least three digits, so names sort lexically.
func pad(i int) string {
	return fmt.Sprintf("%03d", i)
}
