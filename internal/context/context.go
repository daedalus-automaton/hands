// Package context assembles the round's system prompt (§2.9, step 7): the
// harness pre-prompt, the environment block, global and local operator
// context, imported CLI context, the caller's system additions, the skills
// index, and the minimal repo map — in the fixed, cache-stable assembly
// order, owned by the one Assemble function so the prefix-stability rule
// (§2.4) has a single owner. The package shadows the stdlib name by the
// spec's own layout (§3.1); importers alias it.
package context

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Inputs is everything assembly reads. Now is captured once by the caller
// and frozen into the round, so the environment block is byte-stable for
// the run's whole life.
type Inputs struct {
	Worktree string    // jail root, resolved caller-side (§2.3)
	System   []string  // caller-supplied system additions, in order
	Imports  []string  // config context.import names (§4)
	Now      time.Time // the round's frozen clock for the date line
}

// Assemble builds the system text in the fixed order (§2.9): harness rules
// → environment → global context → local context → imported CLI context →
// caller additions → skills index → repo map. A layer with nothing to say
// is omitted; the layers that exist are joined in the same order every
// time. The task prompt is not part of this text: it rides as the first
// user message.
func Assemble(in Inputs) (string, error) {
	imports, err := importTexts(in.Imports)
	if err != nil {
		return "", err
	}
	env, err := environmentBlock(in)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(harnessRules)
	writeSection(&b, "environment", env)
	writeSection(&b, "operator context — global", strings.Join(dirTexts(globalContextDir()), "\n\n"))
	writeSection(&b, "operator context — project", localContextTexts(in.Worktree))
	writeSection(&b, "imported CLI context", imports)
	writeSection(&b, "caller instructions", strings.Join(in.System, "\n\n"))
	skills, err := skillIndex(SkillsDirs(in.Worktree))
	if err != nil {
		return "", err
	}
	writeSection(&b, "skills", skills)
	writeSection(&b, "repository map", repoMap(in.Worktree))
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

// writeSection appends one "# name" layer when it has content; empty
// layers contribute no header, keeping the text free of dead weight.
func writeSection(b *strings.Builder, name, body string) {
	if strings.TrimSpace(body) == "" {
		return
	}
	b.WriteString("\n\n# " + name + "\n\n" + strings.TrimRight(body, "\n") + "\n")
}

// environmentBlock is the ambient facts every coding harness injects
// (§2.9): resolved worktree root, platform, the frozen date, and whether
// the root is a git repository or a linked worktree.
func environmentBlock(in Inputs) (string, error) {
	abs, err := filepath.Abs(in.Worktree)
	if err != nil {
		return "", fmt.Errorf("environment block: %w", err)
	}
	return strings.Join([]string{
		"worktree: " + abs + " (" + gitShape(abs) + ")",
		"platform: " + runtime.GOOS + "/" + runtime.GOARCH,
		"date: " + in.Now.Format("2006-01-02"),
	}, "\n"), nil
}

// gitShape names the worktree's git status without running git: a .git
// directory is a repository, a .git file is a linked worktree, absence is
// neither.
func gitShape(root string) string {
	info, err := os.Stat(filepath.Join(root, ".git"))
	switch {
	case err != nil:
		return "not a git repository"
	case info.IsDir():
		return "git repository"
	default:
		return "linked git worktree"
	}
}

// globalContextDir is the operator's global context directory (§2.9).
func globalContextDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "hands", "context")
}

// localContextTexts reads the project-authored layer (§2.9): .hands/HANDS.md
// as the single-file form, then .hands/context/*.md sorted by name.
func localContextTexts(worktree string) string {
	var texts []string
	if s, ok := readFile(filepath.Join(worktree, ".hands", "HANDS.md")); ok {
		texts = append(texts, s)
	}
	texts = append(texts, dirTexts(filepath.Join(worktree, ".hands", "context"))...)
	return strings.Join(texts, "\n\n")
}

// dirTexts reads every *.md of dir, sorted by name, each labeled by its
// source path. A missing directory contributes nothing.
func dirTexts(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var texts []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		if s, ok := readFile(filepath.Join(dir, e.Name())); ok {
			texts = append(texts, "## "+filepath.Join(dir, e.Name())+"\n\n"+s)
		}
	}
	return texts
}

// importTexts resolves the config context.import names (§2.9, D6, D7):
// each named CLI contributes its *global* context file, read-only and
// labeled. Worktree files stay ordinary repo files — D6 — so a CLI whose
// convention is worktree-only (the agents family) contributes nothing
// today. An unknown name is an error: a silently skipped import would hide
// a config typo.
func importTexts(names []string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("context imports: %w", err)
	}
	global := map[string]string{
		"claude": filepath.Join(home, ".claude", "CLAUDE.md"),
	}
	var texts []string
	for _, name := range names {
		path, ok := global[name]
		if !ok {
			return "", fmt.Errorf("context.import: unknown CLI name %q (known: claude)", name)
		}
		if s, ok := readFile(path); ok {
			texts = append(texts, "## "+path+"\n\n"+s)
		}
	}
	return strings.Join(texts, "\n\n"), nil
}

// readFile reads a UTF-8 text file, reporting ok=false for anything
// missing or unreadable — context files are optional by nature.
func readFile(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(raw), true
}
