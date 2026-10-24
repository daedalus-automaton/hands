package tools_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daedalus-automaton/hands/internal/tools"
)

// The path jail (§2.3): every refusal names exactly one kind from the
// closed vocabulary, rendered as "refused (<kind>): <reason>" on the tool
// result. These tests pin the vocabulary strings — callers audit coverage
// against them mechanically.

func TestResolverRefusalVocabulary(t *testing.T) {
	res, root := newResolver(t)

	mustWrite(t, root, "sub/.env", "SECRET=1")
	mustWrite(t, root, "go.sum", "checksums")
	mustWrite(t, root, ".env.example", "FINE=1")
	mustWrite(t, root, "plain.txt", "text")
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, root, "plain.txt", "filelink")

	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, root, outside, "escape") // link points outside the worktree
	mustSymlink(t, root, ".git", "dirlink") // link resolves into an ignored dir

	tests := []struct {
		name string
		path string
		kind tools.RefusalKind // "" means: resolves, no refusal
	}{
		{"absolute path", "/etc/passwd", tools.RefuseAbsolute},
		{"dot-dot escape", "../outside", tools.RefuseDotDot},
		{"dot-dot buried", "sub/../../outside", tools.RefuseDotDot},
		{"dot-dot as whole path", "..", tools.RefuseDotDot},
		{"ignored dir lexical", ".git/config", tools.RefuseIgnoredDir},
		{"ignored dir mid-path", "sub/.git/x", tools.RefuseIgnoredDir},
		{"ignored dir after resolution", "dirlink", tools.RefuseIgnoredDir},
		{"env file", "sub/.env", tools.RefuseSecret},
		{"env file by prefix", ".env.production", tools.RefuseSecret},
		{"lock file", "go.sum", tools.RefuseSecret},
		{"lock file mid-path", "sub/go.sum", tools.RefuseSecret},
		{"symlink escape", "escape", tools.RefuseEscape},
		{"env example is addressable", ".env.example", ""},
		{"plain file resolves", "plain.txt", ""},
		{"symlink into the worktree resolves", "filelink", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := res.Resolve(tt.path)
			if tt.kind == "" {
				if err != nil {
					t.Fatalf("Resolve(%q): unexpected refusal %v", tt.path, err)
				}
				if !strings.HasPrefix(got, res.Root()+"/") {
					t.Errorf("Resolve(%q) = %q, want a path under root %s", tt.path, got, res.Root())
				}
				return
			}
			ref, ok := err.(*tools.Refusal)
			if !ok {
				t.Fatalf("Resolve(%q): got %v, want a refusal", tt.path, err)
			}
			if ref.Kind != tt.kind {
				t.Errorf("Resolve(%q): refusal kind is %q, want %q", tt.path, ref.Kind, tt.kind)
			}
		})
	}
}

func TestResolverRootIsCanonical(t *testing.T) {
	res, root := newResolver(t)
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if res.Root() != resolved {
		t.Errorf("Root() = %q, want the symlink-resolved %q", res.Root(), resolved)
	}
}

func TestNewResolverRejectsNonDirectory(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tools.NewResolver(file); err == nil {
		t.Error("NewResolver on a file: got nil error, want one")
	}
	if _, err := tools.NewResolver(filepath.Join(root, "missing")); err == nil {
		t.Error("NewResolver on a missing path: got nil error, want one")
	}
}

func TestResolverResolveCreate(t *testing.T) {
	res, root := newResolver(t)
	mustWrite(t, root, "existing/old.txt", "x")
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("existing file resolves like Resolve", func(t *testing.T) {
		got, err := res.ResolveCreate("existing/old.txt")
		if err != nil {
			t.Fatalf("ResolveCreate: %v", err)
		}
		want, _ := res.Resolve("existing/old.txt")
		if got != want {
			t.Errorf("ResolveCreate = %q, want %q", got, want)
		}
	})

	t.Run("new file with existing parent lands under root", func(t *testing.T) {
		got, err := res.ResolveCreate("existing/new.txt")
		if err != nil {
			t.Fatalf("ResolveCreate: %v", err)
		}
		if !strings.HasPrefix(got, res.Root()+"/") {
			t.Errorf("ResolveCreate = %q, want a path under root", got)
		}
	})

	t.Run("missing parent is an ordinary error", func(t *testing.T) {
		_, err := res.ResolveCreate("no/such/dir/new.txt")
		if err == nil {
			t.Fatal("ResolveCreate with a missing parent: got nil error, want one")
		}
		if strings.Contains(err.Error(), "refused") {
			t.Errorf("missing parent read as a refusal %q, want an ordinary error", err)
		}
	})

	t.Run("lexical refusals still apply", func(t *testing.T) {
		if _, err := res.ResolveCreate("../x"); err == nil {
			t.Fatal("ResolveCreate(..): got nil error, want one")
		}
	})

	t.Run("symlinked parent is jailed after resolution", func(t *testing.T) {
		outside := t.TempDir()
		mustSymlink(t, root, outside, "outlink")
		_, err := res.ResolveCreate("outlink/new.txt")
		ref, ok := err.(*tools.Refusal)
		if !ok || ref.Kind != tools.RefuseEscape {
			t.Fatalf("ResolveCreate through an escaping symlink: got %v, want a %q refusal", err, tools.RefuseEscape)
		}
	})
}
