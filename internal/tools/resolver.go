package tools

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The path jail (§2.3): relative paths only, no "..", EvalSymlinks after
// join, resolved path under the worktree root, ignored-dir components
// rejected before and after resolution. Every refusal names one kind from
// the closed vocabulary below.

// RefusalKind is the closed refusal vocabulary (§2.3). A refusal is always
// exactly one kind, so callers can audit coverage mechanically.
type RefusalKind string

const (
	RefuseAbsolute   RefusalKind = "absolute-path"  // the path was not relative to the worktree
	RefuseDotDot     RefusalKind = "dot-dot"        // the path contained ".."
	RefuseIgnoredDir RefusalKind = "ignored-dir"    // the path enters an ignored directory
	RefuseEscape     RefusalKind = "symlink-escape" // the resolved path left the worktree
	RefuseSecret     RefusalKind = "secret-file"    // the path names a secret or lock file
	RefuseBinary     RefusalKind = "binary"         // the content carries a NUL byte
	RefuseOversized  RefusalKind = "oversized"      // the content exceeds a declared cap
	RefuseNonRegular RefusalKind = "non-regular"    // the target is not a regular file
	RefuseUnreadable RefusalKind = "unreadable"     // the content could not be accessed (stat/open/permission failed)
	RefuseNotAllowed RefusalKind = "not-allowed"    // the tool exists but this round's allowlist scopes it out (spec 002, §6 step 5)
)

// Refusal is the typed form of a tool refusal. It never reaches the harness
// as an error state: tools catch it and put Reason — plain language the
// model can act on — on the tool result (§2.3).
type Refusal struct {
	Kind   RefusalKind
	Path   string
	Reason string
}

func (r *Refusal) Error() string { return r.Reason }

func refuse(kind RefusalKind, path, format string, arg ...any) *Refusal {
	return &Refusal{Kind: kind, Path: path, Reason: fmt.Sprintf(format, arg...)}
}

// ignoredDirs are directory names no tool may address or enter (§2.3).
// Deliberately tiny: version-control internals only — everything else in
// the worktree is addressable data.
var ignoredDirs = map[string]bool{".git": true}

// lockFiles are refused by exact name (§2.3): machine-generated,
// context-heavy files that are never worth a round-trip.
var lockFiles = []string{
	"Cargo.lock", "composer.lock", "Gemfile.lock", "go.sum", "package-lock.json",
	"packages.lock.json", "Pipfile.lock", "pnpm-lock.yaml", "poetry.lock",
	"pubspec.lock", "uv.lock", "yarn.lock", "bun.lockb", "flake.lock",
}

// isSecret reports whether any component of the worktree-relative path
// names a secret file (§2.3): .env* by prefix except .env.example, lock
// files by exact name.
func isSecret(rel string) bool {
	for _, comp := range strings.Split(rel, "/") {
		if strings.HasPrefix(comp, ".env") && comp != ".env.example" {
			return true
		}
		if slices.Contains(lockFiles, comp) {
			return true
		}
	}
	return false
}

// Resolver jails paths to one worktree root. The root is fixed at
// construction — resolved by the caller or the CLI face from the process
// working directory (§2.3), never inside the loop.
type Resolver struct {
	root  string   // absolute, symlink-resolved
	reads []string // extra symlink-resolved roots the read path may enter (skills, §2.9)
}

// NewResolver validates the worktree root — it must exist and be a dir, the
// Request.Worktree contract — and canonicalizes it once, so every later
// comparison happens in resolved space.
func NewResolver(worktree string) (*Resolver, error) {
	abs, err := filepath.Abs(worktree)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree: %w", err)
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("worktree %s is not a directory", worktree)
	}
	return &Resolver{root: root}, nil
}

// Root is the jail root: the absolute, symlink-resolved worktree path.
func (r *Resolver) Root() string { return r.root }

// AddReadRoot grants one extra directory to the read path only (§2.9):
// skill files live outside the worktree, and read is the tool that fetches
// them. Write paths never see these roots. A dir that does not exist is
// skipped — an absent skills directory grants nothing, which is not an
// error.
func (r *Resolver) AddReadRoot(dir string) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return
	}
	r.reads = append(r.reads, resolved)
}

// rel renders a jailed absolute path relative to the root, slash-separated,
// for display and for walks.
func (r *Resolver) rel(abs string) string {
	rel, err := filepath.Rel(r.root, abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(rel)
}

// relPrefix renders a jailed directory as a worktree-relative display
// prefix: "" for the root, else "dir/" — so walk results read as paths the
// model can hand straight back to read or edit.
func relPrefix(r *Resolver, dir string) string {
	base := r.rel(dir)
	if base == "." {
		return ""
	}
	return base + "/"
}

// Resolve jails p to the worktree and returns its absolute, symlink-resolved
// path. Errors are a *Refusal for every closed-vocabulary case and an
// ordinary error for a path that does not exist — tools render both as text.
func (r *Resolver) Resolve(p string) (string, error) {
	rel, err := r.lexical(p)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(r.root, rel))
	if err != nil {
		return "", err
	}
	return r.resolved(resolved)
}

// ResolveRead is the read path's jail (§2.9): worktree-relative paths go
// through Resolve; an absolute path is accepted only when it resolves
// under one of the extra read roots — the skills directories. Everything
// else refuses as absolute, so the exception cannot widen into a general
// escape hatch.
func (r *Resolver) ResolveRead(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return r.Resolve(p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	for _, root := range r.reads {
		if path, err := jailed(root, resolved); err == nil {
			return path, nil
		}
	}
	return "", refuse(RefuseAbsolute, p,
		"path %q is absolute — use a worktree-relative path (only files under the hands skills directories may be named absolutely)", p)
}

// ResolveCreate jails the path of a file a tool may create: the deepest
// existing ancestor is symlink-resolved and jailed, and the remaining
// components kept under the lexical rules. Missing directories under that
// ancestor are not a refusal — write creates them; the jail is decided
// here, the creation at the write site.
func (r *Resolver) ResolveCreate(p string) (string, error) {
	rel, err := r.lexical(p)
	if err != nil {
		return "", err
	}
	full := filepath.Join(r.root, rel)
	if resolved, err := filepath.EvalSymlinks(full); err == nil {
		return r.resolved(resolved)
	}
	// The file is new. Walk up to the deepest ancestor that exists — the
	// only place a symlink can turn the path — resolve and jail it, then
	// rejoin the missing components under the lexical rules. The root
	// itself always resolves, so the walk terminates.
	dir := filepath.Dir(full)
	for {
		parent, err := filepath.EvalSymlinks(dir)
		if err == nil {
			if _, err := r.resolved(parent); err != nil {
				return "", err
			}
			return filepath.Join(parent, strings.TrimPrefix(full, dir+string(filepath.Separator))), nil
		}
		dir = filepath.Dir(dir)
	}
}

// lexical enforces the path-form rules that hold before the filesystem is
// consulted: relative, no "..", no ignored-dir or secret components.
func (r *Resolver) lexical(p string) (string, error) {
	if p == "" {
		p = "."
	}
	if filepath.IsAbs(p) {
		return "", refuse(RefuseAbsolute, p, "path %q is absolute — use a path relative to the worktree root", p)
	}
	clean := filepath.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", refuse(RefuseDotDot, p, "path %q must not contain %q — the worktree root is the top", p, "..")
	}
	for _, comp := range strings.Split(clean, string(filepath.Separator)) {
		if ignoredDirs[comp] {
			return "", refuse(RefuseIgnoredDir, p, "path %q enters %q, which tools never touch", p, comp)
		}
	}
	if isSecret(filepath.ToSlash(clean)) {
		return "", refuse(RefuseSecret, p, "path %q names a secret or lock file (env files, lock files) — tools never read or write those", p)
	}
	return clean, nil
}

// resolved re-derives the jail conditions after symlink resolution
// against the worktree root.
func (r *Resolver) resolved(path string) (string, error) {
	return jailed(r.root, path)
}

// jailed re-derives the jail conditions after symlink resolution: the
// path must sit under root and enter no ignored or secret name now that
// symlinks (which may point anywhere) are out of the way.
func jailed(root, path string) (string, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", refuse(RefuseEscape, path, "%s resolves outside the worktree — tools stay inside it", path)
	}
	for _, comp := range strings.Split(rel, string(filepath.Separator)) {
		if ignoredDirs[comp] {
			return "", refuse(RefuseIgnoredDir, path, "%s resolves into %q, which tools never touch", path, comp)
		}
	}
	if isSecret(filepath.ToSlash(rel)) {
		return "", refuse(RefuseSecret, path, "%s resolves to a secret or lock file — tools never read or write those", path)
	}
	return path, nil
}

// statRegular checks the target is a regular file: directories, fifos,
// devices, and sockets refuse as non-regular (§2.3).
func statRegular(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return refuse(RefuseNonRegular, path, "%s is not a regular file — only regular files carry content", path)
	}
	return nil
}

// statNamedRegular is the mv/rm source gate. Resolve has already resolved
// the final symlink, so gating the resolved path cannot see the link and
// mv/rm would act on the referent while the link survives; the named path
// is checked instead, and a named symlink refuses as non-regular (§2.3).
func statNamedRegular(r *Resolver, p string) error {
	rel, err := r.lexical(p)
	if err != nil {
		return err
	}
	info, err := os.Lstat(filepath.Join(r.root, rel))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return refuse(RefuseNonRegular, p, "%s is not a regular file — only regular files carry content", p)
	}
	return nil
}

// sniffBinary reports whether the first bytes of f carry a NUL — the
// closed-vocabulary test for binary content (§2.3).
func sniffBinary(f io.Reader) bool {
	var buf [8000]byte
	n, _ := io.ReadFull(f, buf[:])
	return bytes.IndexByte(buf[:n], 0) >= 0
}
