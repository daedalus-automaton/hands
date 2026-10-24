package tools

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// skipCounts tallies what a walk could not visit, by refusal kind — the
// caller declares the counts at the end of its result, never silently
// (§2.3: cut always reported).
type skipCounts map[RefusalKind]int

func (s skipCounts) add(kind RefusalKind) { s[kind]++ }

// merge folds another tally into s.
func (s skipCounts) merge(o skipCounts) {
	for k, n := range o {
		s[k] += n
	}
}

// render names each non-empty skip kind with its count, for the trailing
// declaration of a walk-backed result.
func (s skipCounts) render() string {
	var parts []string
	for _, kind := range []RefusalKind{RefuseIgnoredDir, RefuseSecret, RefuseBinary, RefuseOversized, RefuseNonRegular, RefuseUnreadable, RefuseEscape} {
		if n := s[kind]; n > 0 {
			parts = append(parts, string(kind)+"×"+strconv.Itoa(n))
		}
	}
	return strings.Join(parts, ", ")
}

// walker carries one walk's state: the base directory, the skip tally, and
// the caller's file visitor.
type walker struct {
	ctx   context.Context
	base  string
	skips skipCounts
	visit func(rel, abs string) (stop bool)
}

// walkFiles visits every regular file under root/relDir in lexical order.
// It never descends into ignored directories (counted, not entered) and
// never follows symlinks — a symlinked subtree is skipped as non-regular
// rather than followed, so cycles and escapes die here; symlinked files are
// counted the same way. visit receives the slash-separated path relative to
// the walk root and the absolute path; returning true stops the walk early,
// without error. Unreadable subtrees prune with an unreadable count; every
// other error aborts the walk.
func walkFiles(ctx context.Context, root, relDir string, visit func(rel, abs string) (stop bool)) (skipCounts, error) {
	w := &walker{ctx: ctx, base: filepath.Join(root, relDir), skips: skipCounts{}, visit: visit}
	return w.skips, filepath.WalkDir(w.base, w.step)
}

// step is the WalkDir callback: prune unreadable directories, honor
// cancellation, skip ignored and non-regular entries, and visit the rest.
func (w *walker) step(path string, d fs.DirEntry, err error) error {
	switch {
	case err != nil:
		if d != nil && d.IsDir() && os.IsPermission(err) {
			w.skips.add(RefuseUnreadable)
			return fs.SkipDir
		}
		return err
	case w.ctx.Err() != nil:
		return w.ctx.Err()
	case d.IsDir():
		return w.dir(path, d)
	case !d.Type().IsRegular():
		w.skips.add(RefuseNonRegular)
		return nil
	}
	return w.file(path)
}

// dir prunes ignored directories below the walk base.
func (w *walker) dir(path string, d fs.DirEntry) error {
	if path != w.base && ignoredDirs[d.Name()] {
		w.skips.add(RefuseIgnoredDir)
		return fs.SkipDir
	}
	return nil
}

// file refuses secret names and hands the rest to the visitor.
func (w *walker) file(path string) error {
	rel, err := filepath.Rel(w.base, path)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	if isSecret(rel) {
		w.skips.add(RefuseSecret)
		return nil
	}
	if w.visit(rel, path) {
		return fs.SkipAll
	}
	return nil
}
