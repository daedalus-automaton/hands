package context

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The minimal repo map (D8): a counted directory tree under a line
// budget, .git excluded, deeper levels summed into their nearest rendered
// ancestor when the budget would overflow.

func TestRepoMapCountsFilesByExtension(t *testing.T) {
	wt := t.TempDir()
	mustFile(t, filepath.Join(wt, "a.go"), "x")
	mustFile(t, filepath.Join(wt, "b.GO"), "x")
	mustFile(t, filepath.Join(wt, "README"), "x")
	mustFile(t, filepath.Join(wt, "sub", "c.go"), "x")
	mustFile(t, filepath.Join(wt, "sub", "deep", "d.md"), "x")
	mustFile(t, filepath.Join(wt, ".git", "hidden"), "x")

	out := repoMap(wt)
	want := []string{
		"  (root)/  go:2 noext:1",
		"  sub/  go:1",
		"  sub" + string(filepath.Separator) + "deep/  md:1",
	}
	lines := strings.Split(out, "\n")
	if len(lines) != len(want) {
		t.Fatalf("repo map drew %d lines:\n%s", len(lines), out)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, lines[i], want[i])
		}
	}
}

// A leading dot starts a name, not a suffix: dotfiles count under
// "noext" beside extension-less files (§2.9). Regression guard for
// backlog/bugs/repomap-dotfile-bucket-mismatch.md — the pre-fix extOf
// bucketed dotfiles under their suffix name (hidden:1 gitignore:1), which
// this census distinguishes.
func TestRepoMapBucketsDotfilesUnderNoext(t *testing.T) {
	wt := t.TempDir()
	mustFile(t, filepath.Join(wt, "a.go"), "x")
	mustFile(t, filepath.Join(wt, "README"), "x")
	mustFile(t, filepath.Join(wt, ".hidden"), "x")
	mustFile(t, filepath.Join(wt, ".gitignore"), "x")

	out := repoMap(wt)
	if lines := strings.Split(out, "\n"); len(lines) != 1 || lines[0] != "  (root)/  go:1 noext:3" {
		t.Fatalf("repo map %q, want the single root line with dotfiles in noext: %q", out, "  (root)/  go:1 noext:3")
	}
}

func TestRenderFitsSmallTreeWhole(t *testing.T) {
	wt := t.TempDir()
	mustFile(t, filepath.Join(wt, "a.go"), "x")
	mustFile(t, filepath.Join(wt, "sub", "b.go"), "x")
	mustFile(t, filepath.Join(wt, "sub", "deep", "c.md"), "x")

	out := render(census(wt))
	lines := strings.Split(out, "\n")
	if len(lines) != 3 {
		t.Fatalf("render drew %d lines (%q), want the whole tree", len(lines), out)
	}
	if !strings.HasPrefix(lines[0], "  (root)/  go:1") {
		t.Errorf("root line %q lacks the label and its own go count", lines[0])
	}
	if !strings.Contains(out, "  sub/  go:1") || !strings.Contains(out, "  sub"+string(filepath.Separator)+"deep/  md:1") {
		t.Errorf("child lines missing from %q", out)
	}
}

// Past the line budget the tree is not truncated mid-subtree: deeper
// levels are summed into the nearest rendered ancestor (D8).
func TestRenderBudgetSumsDeepTrees(t *testing.T) {
	wt := t.TempDir()
	dirs := repoMapLines + 20
	for i := 0; i < dirs; i++ {
		dir := filepath.Join(wt, "d"+string(rune('a'+i%26))+string(rune('a'+i/26)))
		mustFile(t, filepath.Join(dir, "f.go"), "x")
	}

	out := repoMap(wt)
	lines := strings.Split(out, "\n")
	if len(lines) != 1 {
		t.Fatalf("render drew %d lines, want the budget to hold the tree at the root", len(lines))
	}
	want := "+" + strconv.Itoa(dirs) + " files in " + strconv.Itoa(dirs) + " subdirs"
	if !strings.Contains(lines[0], want) {
		t.Errorf("root line %q lacks the summed clause %q", lines[0], want)
	}
}

func TestHasComponent(t *testing.T) {
	if !hasComponent("a/b/c", "b") {
		t.Error("middle component missed")
	}
	if hasComponent("abc", "b") {
		t.Error("substring matched as a component")
	}
	if hasComponent("a/b/c", "d") {
		t.Error("absent component matched")
	}
}
