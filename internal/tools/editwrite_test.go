package tools_test

import (
	"os"
	"strings"
	"testing"
)

// edit / write (§2.3): exact-string replace and create-file, jailed by the
// resolver, byte-exact on both sides, content capped at 1 MiB.

func TestEditReplacesExactlyOnce(t *testing.T) {
	ed := newTool(t, "edit")
	ed.write("code.txt", "alpha beta gamma\n")
	if err := os.Chmod(ed.root+"/code.txt", 0o640); err != nil {
		t.Fatal(err)
	}

	got := ed.call(`{"path": "code.txt", "old_string": "beta", "new_string": "delta"}`)
	want := "edited code.txt (1 replacement; file now 18 bytes)"
	if got != want {
		t.Errorf("edit result = %q, want %q", got, want)
	}
	if b, err := os.ReadFile(ed.root + "/code.txt"); err != nil || string(b) != "alpha delta gamma\n" {
		t.Errorf("file after edit = %q (err %v), want the replacement applied", b, err)
	}
	if info, err := os.Stat(ed.root + "/code.txt"); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("edit changed the file mode to %v (err %v)", info.Mode(), err)
	}
}

func TestEditReplacementContract(t *testing.T) {
	ed := newTool(t, "edit")
	ed.write("code.txt", "alpha beta gamma\n")
	ed.write("double.txt", "aXa")

	tests := []struct {
		name string
		args string
		want string
	}{
		{"no match", `{"path": "code.txt", "old_string": "zzz", "new_string": "y"}`, "error: old_string not found in code.txt"},
		{"ambiguous match", `{"path": "double.txt", "old_string": "a", "new_string": "b"}`, "error: old_string matches 2 times in double.txt"},
		{"nothing to change", `{"path": "code.txt", "old_string": "beta", "new_string": "beta"}`, "error: old_string and new_string are identical"},
		{"empty needle", `{"path": "code.txt", "old_string": "", "new_string": "x"}`, "error: old_string is required"},
		{"missing file", `{"path": "missing.txt", "old_string": "a", "new_string": "b"}`, "error:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ed.call(tt.args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("edit result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}

func TestEditRefusesNonText(t *testing.T) {
	ed := newTool(t, "edit")
	ed.write("blob.bin", "text\x00nul")
	ed.write("latin.txt", "caf\xe9 // invalid UTF-8, no NUL")
	ed.write("big.txt", strings.Repeat("a", 1<<20+1))

	tests := []struct {
		name string
		path string
		want string
	}{
		{"binary file", "blob.bin", "refused (binary): blob.bin is binary"},
		{"invalid UTF-8", "latin.txt", "refused (binary): latin.txt is not valid UTF-8"},
		{"oversized file", "big.txt", "refused (oversized): big.txt is 1048577 bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := `{"path": "` + tt.path + `", "old_string": "a", "new_string": "b"}`
			if got := ed.call(args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("edit result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}

func TestEditIsJailed(t *testing.T) {
	ed := newTool(t, "edit")
	ed.write(".env", "SECRET=1\n")

	if got := ed.call(`{"path": ".env", "old_string": "SECRET", "new_string": "x"}`); !strings.HasPrefix(got, "refused (secret-file):") {
		t.Errorf("edit of a secret = %q", got)
	}
	if got := ed.call(`{"path": "/etc/passwd", "old_string": "a", "new_string": "b"}`); !strings.HasPrefix(got, "refused (absolute-path):") {
		t.Errorf("edit with an absolute path = %q", got)
	}
	if got := ed.call(`nope`); !strings.HasPrefix(got, "error: arguments must be a JSON object") {
		t.Errorf("edit with malformed args = %q", got)
	}
}

func TestWriteCreatesFile(t *testing.T) {
	w := newTool(t, "write")

	got := w.call(`{"path": "new.txt", "content": "hello"}`)
	if got != "wrote new.txt (5 bytes)" {
		t.Errorf("write result = %q", got)
	}
	b, err := os.ReadFile(w.root + "/new.txt")
	if err != nil || string(b) != "hello" {
		t.Errorf("file after write = %q (err %v), want %q", b, err, "hello")
	}
	if info, err := os.Stat(w.root + "/new.txt"); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("new file mode is %v (err %v), want 0600", info.Mode(), err)
	}
}

func TestWriteReplacesWholesaleAndKeepsMode(t *testing.T) {
	w := newTool(t, "write")
	w.write("old.txt", "old")
	if err := os.Chmod(w.root+"/old.txt", 0o640); err != nil {
		t.Fatal(err)
	}

	if got := w.call(`{"path": "old.txt", "content": "brand new"}`); got != "wrote old.txt (9 bytes)" {
		t.Errorf("write result = %q", got)
	}
	b, err := os.ReadFile(w.root + "/old.txt")
	if err != nil || string(b) != "brand new" {
		t.Errorf("file after write = %q (err %v), want the wholesale replacement", b, err)
	}
	if info, err := os.Stat(w.root + "/old.txt"); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("write changed the file mode to %v (err %v)", info.Mode(), err)
	}
}

func TestWriteCreatesInExistingSubdirectory(t *testing.T) {
	w := newTool(t, "write")
	w.dir("docs")

	if got := w.call(`{"path": "docs/note.md", "content": "x"}`); got != "wrote docs/note.md (1 bytes)" {
		t.Errorf("write into subdir result = %q", got)
	}
}

// Missing parent directories are not a refusal — write creates them, at
// any depth (§2.3: the jail is decided at resolve, the creation at write).
func TestWriteCreatesMissingParentDirectories(t *testing.T) {
	w := newTool(t, "write")

	if got := w.call(`{"path": "deep/nested/leaf.txt", "content": "buried"}`); got != "wrote deep/nested/leaf.txt (6 bytes)" {
		t.Errorf("write under missing dirs result = %q", got)
	}
	b, err := os.ReadFile(w.root + "/deep/nested/leaf.txt")
	if err != nil || string(b) != "buried" {
		t.Errorf("file after write = %q (err %v), want the content at the nested path", b, err)
	}
	if info, err := os.Stat(w.root + "/deep/nested"); err != nil || !info.IsDir() {
		t.Errorf("missing parents not created as directories (err %v)", err)
	}

	// The same path again is an ordinary wholesale replacement of the file
	// that the first write created — the directories already exist.
	if got := w.call(`{"path": "deep/nested/leaf.txt", "content": "reburied"}`); got != "wrote deep/nested/leaf.txt (8 bytes)" {
		t.Errorf("rewrite result = %q", got)
	}
	if b, err := os.ReadFile(w.root + "/deep/nested/leaf.txt"); err != nil || string(b) != "reburied" {
		t.Errorf("file after rewrite = %q (err %v), want the replacement", b, err)
	}
}

func TestWriteRefusalsAndErrors(t *testing.T) {
	w := newTool(t, "write")
	w.dir("adir")
	w.write(".env", "S=1\n")

	tests := []struct {
		name string
		args string
		want string
	}{
		{"oversized content", `{"path": "big.txt", "content": "` + strings.Repeat("a", 1<<20+1) + `"}`, "refused (oversized): content is 1048577 bytes"},
		{"target is a directory", `{"path": "adir", "content": "x"}`, "refused (non-regular): adir exists and is not a regular file"},
		{"secret path", `{"path": ".env", "content": "x"}`, "refused (secret-file):"},
		{"ignored dir", `{"path": ".git/config", "content": "x"}`, "refused (ignored-dir):"},
		{"absolute path", `{"path": "/tmp/x", "content": "x"}`, "refused (absolute-path):"},
		{"missing path arg", `{"content": "x"}`, "error: arguments must be a JSON object"},
		{"malformed args", `nope`, "error: arguments must be a JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := w.call(tt.args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("write result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}
