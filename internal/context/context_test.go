package context

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The system prompt assembly (§2.9): one fixed, cache-stable order owned
// by Assemble alone. HOME is pointed at a temp dir so the global layers
// are exactly what the test plants.

func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func mustFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mustIndex asserts the want fragments appear in order — the assembly
// order is the cache-stability contract (§2.4).
func mustOrder(t *testing.T, text string, want ...string) {
	t.Helper()
	pos := 0
	for _, w := range want {
		i := strings.Index(text[pos:], w)
		if i < 0 {
			t.Fatalf("assembled prompt is missing %q after offset %d:\n%s", w, pos, text)
		}
		pos += i + len(w)
	}
}

func TestAssembleFixedOrder(t *testing.T) {
	home := testHome(t)
	wt := t.TempDir()
	mustFile(t, filepath.Join(home, ".config", "hands", "context", "g.md"), "global wisdom")
	mustFile(t, filepath.Join(home, ".config", "hands", "skills", "gamma.md"), "# Gamma skill\nbody")
	mustFile(t, filepath.Join(home, ".claude", "CLAUDE.md"), "claude rules")
	mustFile(t, filepath.Join(wt, ".hands", "HANDS.md"), "project hand rules")
	mustFile(t, filepath.Join(wt, ".hands", "context", "z.md"), "zeta local")
	mustFile(t, filepath.Join(wt, ".hands", "skills", "alpha.md"), "# Alpha skill")
	mustFile(t, filepath.Join(wt, ".hands", "skills", "beta.md"), "no heading here")

	now := time.Date(2026, 10, 24, 9, 30, 0, 0, time.UTC)
	sys, err := Assemble(Inputs{Worktree: wt, System: []string{"caller additions"}, Imports: []string{"claude"}, Now: now})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}

	mustOrder(t, sys,
		"You are the agent of hands",
		"# environment",
		"# operator context — global",
		"global wisdom",
		"# operator context — project",
		"project hand rules",
		"zeta local",
		"# imported CLI context",
		"claude rules",
		"# caller instructions",
		"caller additions",
		"# skills",
		"- gamma — Gamma skill (global; read "+filepath.Join(home, ".config", "hands", "skills", "gamma.md")+")",
		"- alpha — Alpha skill (project; read "+filepath.Join(wt, ".hands", "skills", "alpha.md")+")",
		"- beta — (no description)",
		"# repository map",
		"(root)",
	)
	if !strings.Contains(sys, "date: 2026-10-24") {
		t.Errorf("environment block lost the frozen date:\n%s", sys)
	}
	if strings.Contains(sys, "old system") || strings.Contains(sys, "not-wanted") {
		t.Error("assembled prompt carries foreign text")
	}

	// The prefix is stable: the same inputs assemble byte-identically.
	again, err := Assemble(Inputs{Worktree: wt, System: []string{"caller additions"}, Imports: []string{"claude"}, Now: now})
	if err != nil {
		t.Fatalf("second Assemble: %v", err)
	}
	if again != sys {
		t.Error("same inputs assembled different bytes — the prompt prefix is not stable (§2.4)")
	}
}

// Layers with nothing to say are omitted, headers and all; the prompt
// never carries dead weight (§2.9).
func TestAssembleMinimal(t *testing.T) {
	testHome(t)
	wt := t.TempDir()
	sys, err := Assemble(Inputs{Worktree: wt, Now: time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	for _, absent := range []string{
		"# operator context", "# imported CLI context", "# caller instructions", "# skills",
	} {
		if strings.Contains(sys, absent) {
			t.Errorf("minimal prompt carries an empty layer %q", absent)
		}
	}
	mustOrder(t, sys, "You are the agent of hands", "# environment", "# repository map")
}

// An unknown context.import name is an error — a silently skipped import
// would hide a config typo (D6).
func TestAssembleUnknownImportErrors(t *testing.T) {
	testHome(t)
	_, err := Assemble(Inputs{Worktree: t.TempDir(), Imports: []string{"ghost"}, Now: time.Now()})
	if err == nil || !strings.Contains(err.Error(), `unknown CLI name "ghost"`) {
		t.Fatalf("err %v, want the unknown import named", err)
	}
}

// A known import whose global file is missing contributes nothing and is
// not an error (context files are optional by nature).
func TestAssembleImportMissingFile(t *testing.T) {
	testHome(t)
	sys, err := Assemble(Inputs{Worktree: t.TempDir(), Imports: []string{"claude"}, Now: time.Now()})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if strings.Contains(sys, "# imported CLI context") {
		t.Errorf("missing import file still rendered a layer:\n%s", sys)
	}
}

// The environment block reads the worktree's git shape without running
// git: a .git dir is a repository, a .git file a linked worktree (§2.9).
func TestEnvironmentBlockGitShapes(t *testing.T) {
	tests := []struct {
		name string
		seed func(t *testing.T, dir string)
		want string
	}{
		{"plain directory", func(t *testing.T, dir string) {}, "not a git repository"},
		{"git repository", func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "git repository"},
		{"linked worktree", func(t *testing.T, dir string) {
			mustFile(t, filepath.Join(dir, ".git"), "gitdir: /elsewhere")
		}, "linked git worktree"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testHome(t)
			wt := t.TempDir()
			tt.seed(t, wt)
			sys, err := Assemble(Inputs{Worktree: wt, Now: time.Now()})
			if err != nil {
				t.Fatalf("Assemble: %v", err)
			}
			if !strings.Contains(sys, "worktree: "+wt+" ("+tt.want+")") {
				t.Errorf("environment block lacks %q:\n%s", tt.want, sys)
			}
		})
	}
}
