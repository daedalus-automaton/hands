package context

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// The minimal repo map (D8): a directory tree with per-extension file
// counts under a line budget; when the budget would overflow, deeper
// levels are summed into their nearest rendered ancestor as a "+N files in
// M subdirs" clause. Counts only — no tree-sitter, no symbols — feeding
// the stable prefix (§2.4).

// repoMapLines caps the map's rendered lines.
const repoMapLines = 48

// dirCounts is one directory's census: its direct files by extension and
// the recursive totals below it.
type dirCounts struct {
	exts    map[string]int
	below   int // files anywhere below this dir
	subdirs int // directories anywhere below this dir
}

// repoMap walks the worktree and renders the counted tree. .git is the
// only exclusion — the walk is read-only and counts bytes of nothing.
func repoMap(worktree string) string {
	counts := census(worktree)
	for rel := range counts {
		if rel == "." {
			continue
		}
		ensureDir(counts, filepath.Dir(rel)).subdirs++
	}
	return render(counts)
}

// census walks the worktree into per-directory file counts. Unreadable
// entries contribute nothing to a count map.
func census(worktree string) map[string]*dirCounts {
	counts := map[string]*dirCounts{".": {exts: map[string]int{}}}
	_ = filepath.WalkDir(worktree, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries contribute nothing to a count map
		}
		rel, err := filepath.Rel(worktree, path)
		if err != nil {
			return nil
		}
		if rel != "." && hasComponent(rel, ".git") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if _, ok := counts[rel]; !ok {
				counts[rel] = &dirCounts{exts: map[string]int{}}
			}
			return nil
		}
		dc := ensureDir(counts, filepath.Dir(rel))
		dc.exts[extOf(d.Name())]++
		for dir := filepath.Dir(rel); ; dir = filepath.Dir(dir) {
			ensureDir(counts, dir).below++
			if dir == "." {
				break
			}
		}
		return nil
	})
	return counts
}

// render draws the counted tree under the line budget: a subtree fits
// only whole, else its line carries the summed clause for what's below.
func render(counts map[string]*dirCounts) string {
	var b strings.Builder
	rendered := 0
	var walk func(rel string)
	walk = func(rel string) {
		if rendered >= repoMapLines {
			return
		}
		children := childDirs(counts, rel)
		need := 1
		for _, c := range children {
			need += mapNeed(counts, c)
		}
		descend := rendered+need <= repoMapLines
		b.WriteString(mapLine(counts, rel, !descend))
		b.WriteString("\n")
		rendered++
		if descend {
			for _, c := range children {
				walk(c)
			}
		}
	}
	walk(".")
	return strings.TrimRight(b.String(), "\n")
}

// mapLine renders one directory line: the path ("" for the root), the
// per-extension counts sorted, and — when this line is the deepest rendered
// level — the summed clause for everything below.
func mapLine(counts map[string]*dirCounts, rel string, summed bool) string {
	dc := counts[rel]
	exts := make([]string, 0, len(dc.exts))
	for e := range dc.exts {
		exts = append(exts, e)
	}
	sort.Strings(exts)
	parts := make([]string, 0, len(exts)+1)
	for _, e := range exts {
		parts = append(parts, e+":"+strconv.Itoa(dc.exts[e]))
	}
	if summed && dc.below > 0 {
		parts = append(parts, "+"+strconv.Itoa(dc.below)+" files in "+strconv.Itoa(dc.subdirs)+" subdirs")
	}
	label := rel
	if label == "." {
		label = "(root)"
	}
	return "  " + label + "/  " + strings.Join(parts, " ")
}

// mapNeed is the line count rendering rel's whole subtree takes.
func mapNeed(counts map[string]*dirCounts, rel string) int {
	n := 1
	for _, c := range childDirs(counts, rel) {
		n += mapNeed(counts, c)
	}
	return n
}

// childDirs names rel's direct subdirectories, sorted.
func childDirs(counts map[string]*dirCounts, rel string) []string {
	var out []string
	for dir := range counts {
		if dir != "." && filepath.Dir(dir) == rel {
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out
}

// ensureDir returns the census for rel, creating empty entries on the way.
func ensureDir(counts map[string]*dirCounts, rel string) *dirCounts {
	dc, ok := counts[rel]
	if !ok {
		dc = &dirCounts{exts: map[string]int{}}
		counts[rel] = dc
	}
	return dc
}

// hasComponent reports whether any path component of rel names name.
func hasComponent(rel, name string) bool {
	for _, comp := range strings.Split(rel, string(filepath.Separator)) {
		if comp == name {
			return true
		}
	}
	return false
}

// extOf is the file's extension without the dot, lowercased; dotfiles and
// extension-less files count under "noext" — a leading dot starts a name,
// not a suffix (".hidden" has no extension).
func extOf(name string) string {
	if strings.HasPrefix(name, ".") {
		return "noext"
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if ext == "" {
		return "noext"
	}
	return ext
}
