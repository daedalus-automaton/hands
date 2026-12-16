package tools_test

import (
	"os"
	"strings"
	"testing"
)

// mv / rm (§2.3): the relocation and deletion pair. Both are jailed by the
// resolver and limited to regular files. mv never overwrites — the
// destination must be free and its parent must already exist (git mv
// semantics); rm refuses directories outright — there is no recursive
// delete — and both refuse secrets, lock files, and ignored directories
// from the closed refusal vocabulary.

func TestMvMovesFileWithinJail(t *testing.T) {
	mv := newTool(t, "mv")
	mv.write("code.txt", "alpha beta gamma\n")
	mv.dir("docs")
	if err := os.Chmod(mv.root+"/code.txt", 0o640); err != nil {
		t.Fatal(err)
	}

	got := mv.call(`{"from": "code.txt", "to": "docs/renamed.txt"}`)
	want := "moved code.txt -> docs/renamed.txt (17 bytes)"
	if got != want {
		t.Errorf("mv result = %q, want %q", got, want)
	}
	if _, err := os.Stat(mv.root + "/code.txt"); !os.IsNotExist(err) {
		t.Errorf("source still on disk after mv (err %v), want it gone", err)
	}
	b, err := os.ReadFile(mv.root + "/docs/renamed.txt")
	if err != nil || string(b) != "alpha beta gamma\n" {
		t.Errorf("file after mv = %q (err %v), want the content carried over", b, err)
	}
	if info, err := os.Stat(mv.root + "/docs/renamed.txt"); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mv changed the file mode to %v (err %v), want the mode preserved", info.Mode(), err)
	}
}

// The no-overwrite half of the mv contract: a taken destination refuses,
// and both files come out untouched.
func TestMvDoesNotOverwrite(t *testing.T) {
	mv := newTool(t, "mv")
	mv.write("src.txt", "moving")
	mv.write("dst.txt", "kept")

	got := mv.call(`{"from": "src.txt", "to": "dst.txt"}`)
	want := "error: dst.txt already exists — mv does not overwrite; choose a destination that is free"
	if got != want {
		t.Errorf("mv result = %q, want %q", got, want)
	}
	if b, err := os.ReadFile(mv.root + "/dst.txt"); err != nil || string(b) != "kept" {
		t.Errorf("destination after refused mv = %q (err %v), want it untouched", b, err)
	}
	if b, err := os.ReadFile(mv.root + "/src.txt"); err != nil || string(b) != "moving" {
		t.Errorf("source after refused mv = %q (err %v), want it untouched", b, err)
	}
}

// Resolve follows a final symlink (pinned for read/edit), so the mv/rm
// source gate must look at the named path: a named symlink refuses rather
// than mv acting on the referent while the link survives.
func TestMvRefusesNamedSymlinkSource(t *testing.T) {
	mv := newTool(t, "mv")
	mv.write("target.txt", "kept")
	mustSymlink(t, mv.root, "target.txt", "link.txt")

	if got := mv.call(`{"from": "link.txt", "to": "moved.txt"}`); !strings.HasPrefix(got, "refused (non-regular):") {
		t.Errorf("mv of a symlink source = %q, want the non-regular refusal", got)
	}
	if b, err := os.ReadFile(mv.root + "/target.txt"); err != nil || string(b) != "kept" {
		t.Errorf("referent after refused mv = %q (err %v), want it untouched", b, err)
	}
	if info, err := os.Lstat(mv.root + "/link.txt"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link after refused mv (err %v), want it still a symlink", err)
	}
}

func TestMvContract(t *testing.T) {
	mv := newTool(t, "mv")
	mv.write("a.txt", "x")
	mv.dir("adir")
	mustSymlink(t, mv.root, "/tmp", "out")

	tests := []struct {
		name string
		args string
		want string
	}{
		{"missing source", `{"from": "missing.txt", "to": "new.txt"}`, "error:"},
		{"source is a directory", `{"from": "adir", "to": "new.txt"}`, "refused (non-regular):"},
		{"destination is an existing directory", `{"from": "a.txt", "to": "adir"}`, "error: adir already exists"},
		{"missing destination directory", `{"from": "a.txt", "to": "nope/new.txt"}`, "error: destination directory for nope/new.txt does not exist"},
		{"absolute from", `{"from": "/etc/passwd", "to": "new.txt"}`, "refused (absolute-path):"},
		{"dot-dot from", `{"from": "../outside.txt", "to": "new.txt"}`, "refused (dot-dot):"},
		{"ignored dir in from", `{"from": ".git/config", "to": "new.txt"}`, "refused (ignored-dir):"},
		{"secret source", `{"from": ".env", "to": "new.txt"}`, "refused (secret-file):"},
		{"absolute to", `{"from": "a.txt", "to": "/tmp/x.txt"}`, "refused (absolute-path):"},
		{"dot-dot to", `{"from": "a.txt", "to": "../outside.txt"}`, "refused (dot-dot):"},
		{"ignored dir in to", `{"from": "a.txt", "to": ".git/new.txt"}`, "refused (ignored-dir):"},
		{"lock-file destination", `{"from": "a.txt", "to": "go.sum"}`, "refused (secret-file):"},
		{"symlink escape in to", `{"from": "a.txt", "to": "out/new.txt"}`, "refused (symlink-escape):"},
		{"missing from arg", `{"to": "new.txt"}`, "error: arguments must be a JSON object"},
		{"malformed args", `nope`, "error: arguments must be a JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mv.call(tt.args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("mv result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}

func TestRmRemovesFile(t *testing.T) {
	rm := newTool(t, "rm")
	rm.write("gone.txt", "bye\n")

	if got := rm.call(`{"path": "gone.txt"}`); got != "removed gone.txt (4 bytes)" {
		t.Errorf("rm result = %q, want the removal declared", got)
	}
	if _, err := os.Stat(rm.root + "/gone.txt"); !os.IsNotExist(err) {
		t.Errorf("file still on disk after rm (err %v), want it gone", err)
	}
}

// rm refuses directories outright — there is no recursive delete — and a
// refused call leaves the target on disk.
func TestRmNeverRemovesDirectories(t *testing.T) {
	rm := newTool(t, "rm")
	rm.dir("adir")

	if got := rm.call(`{"path": "adir"}`); !strings.HasPrefix(got, "refused (non-regular):") {
		t.Errorf("rm of a directory = %q, want the non-regular refusal", got)
	}
	if info, err := os.Stat(rm.root + "/adir"); err != nil || !info.IsDir() {
		t.Errorf("directory after refused rm (err %v), want it untouched", err)
	}
}

// Same named-symlink gate on the rm side: the link refuses and both the
// link and its referent stay on disk.
func TestRmRefusesNamedSymlinkSource(t *testing.T) {
	rm := newTool(t, "rm")
	rm.write("target.txt", "kept")
	mustSymlink(t, rm.root, "target.txt", "link.txt")

	if got := rm.call(`{"path": "link.txt"}`); !strings.HasPrefix(got, "refused (non-regular):") {
		t.Errorf("rm of a symlink = %q, want the non-regular refusal", got)
	}
	if b, err := os.ReadFile(rm.root + "/target.txt"); err != nil || string(b) != "kept" {
		t.Errorf("referent after refused rm = %q (err %v), want it untouched", b, err)
	}
	if info, err := os.Lstat(rm.root + "/link.txt"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link after refused rm (err %v), want it still a symlink", err)
	}
}

func TestRmContract(t *testing.T) {
	rm := newTool(t, "rm")
	rm.write(".env", "S=1\n")
	rm.write("go.sum", "deps\n")

	tests := []struct {
		name string
		args string
		want string
	}{
		{"missing file", `{"path": "missing.txt"}`, "error:"},
		{"absolute path", `{"path": "/tmp/x.txt"}`, "refused (absolute-path):"},
		{"dot dot", `{"path": "../outside.txt"}`, "refused (dot-dot):"},
		{"ignored dir", `{"path": ".git/config"}`, "refused (ignored-dir):"},
		{"secret file", `{"path": ".env"}`, "refused (secret-file):"},
		{"lock file", `{"path": "go.sum"}`, "refused (secret-file):"},
		{"missing path arg", `{}`, "error: arguments must be a JSON object"},
		{"malformed args", `nope`, "error: arguments must be a JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rm.call(tt.args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("rm result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}
