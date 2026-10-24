package context

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SkillsDirs names the two skills directories (§2.9): the operator's
// global one and the project's local one. The caller hands these to the
// tool set as read roots, and the index names the same paths, so what the
// index lists is exactly what read can fetch.
func SkillsDirs(worktree string) []string {
	home, err := os.UserHomeDir()
	var global string
	if err == nil {
		global = filepath.Join(home, ".config", "hands", "skills")
	}
	return []string{global, filepath.Join(worktree, ".hands", "skills")}
}

// skillIndex renders the index block (§2.9): one line per skill — name and
// one-line description — labeled global or project, with the path the
// model hands to read. Missing directories and a missing description
// degrade quietly; the index is a pointer, never a loader.
func skillIndex(dirs []string) (string, error) {
	scope := []string{"global", "project"}
	var lines []string
	for i, dir := range dirs {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		sort.Slice(entries, func(a, b int) bool { return entries[a].Name() < entries[b].Name() })
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			lines = append(lines, "- "+skillName(e.Name())+" — "+skillDescription(path)+
				" ("+scope[i]+"; read "+path+")")
		}
	}
	return strings.Join(lines, "\n"), nil
}

// skillName strips the .md suffix: a skill is a context file with a name.
func skillName(file string) string { return strings.TrimSuffix(file, ".md") }

// skillDescription is the file's first heading line, "#" stripped — the
// one-line description header the format pins (§2.9). A file whose first
// content line is not a heading has no description and says so rather
// than inventing text.
func skillDescription(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "(unreadable)"
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			return strings.TrimSpace(strings.TrimLeft(line, "#"))
		}
		return "(no description)"
	}
	return "(no description)"
}
