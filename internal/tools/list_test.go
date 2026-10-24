package tools_test

import (
	"fmt"
	"strings"
	"testing"
)

// The list tool (§2.3): one directory per call, name/type/size per entry,
// the entries-per-call cap declared with the hidden count, secret names
// hidden but counted.

func TestListRootDirectory(t *testing.T) {
	ls := newTool(t, "list")
	ls.write(".env", "S=1\n")
	ls.write(".env.example", "F=1\n")
	ls.write("go.sum", "sums")
	ls.write("main.go", "package main\n")
	ls.dir("sub")
	mustSymlink(ls.t, ls.root, "sub", "link")

	got := ls.call(`{}`)
	want := ".env.example\tfile\t4\n" +
		"link\tnon-regular\t-\n" +
		"main.go\tfile\t13\n" +
		"sub\tdir\t-\n" +
		"[4 entries; end of listing; 2 secret file(s) hidden]"
	if got != want {
		t.Errorf("root listing = %q, want %q", got, want)
	}
}

func TestListSubdirectory(t *testing.T) {
	ls := newTool(t, "list")
	ls.write("sub/a.txt", "hi")
	ls.write("sub/.env", "S=1\n")

	got := ls.call(`{"path": "sub"}`)
	want := "a.txt\tfile\t2\n[1 entries; end of listing; 1 secret file(s) hidden]"
	if got != want {
		t.Errorf("sub listing = %q, want %q", got, want)
	}
}

func TestListEntryCapDeclaresHiddenCount(t *testing.T) {
	ls := newTool(t, "list")
	ls.dir("big")
	for i := 0; i < 505; i++ {
		ls.write(fmt.Sprintf("big/f%03d", i), "x")
	}

	got := ls.call(`{"path": "big"}`)
	if n := strings.Count(got, "\n"); n != 500 { // one newline per shown entry; the declaration line has none
		t.Fatalf("capped listing has %d newlines, want 500", n)
	}
	want := "[entry cap 500 hit — 500 of 505 entries shown; list a narrower path]"
	if !strings.HasSuffix(got, want) {
		t.Errorf("capped listing ends with %q, want %q", tail(got), want)
	}
}

func TestListRefusalsAndErrors(t *testing.T) {
	ls := newTool(t, "list")
	ls.write("main.go", "x")
	ls.dir(".git")

	tests := []struct {
		name string
		args string
		want string
	}{
		{"ignored dir", `{"path": ".git"}`, "refused (ignored-dir):"},
		{"secret file", `{"path": "go.sum"}`, "refused (secret-file):"},
		{"missing dir", `{"path": "nope"}`, "error:"},
		{"a file is not a directory", `{"path": "main.go"}`, "error: main.go:"},
		{"malformed args", `nope`, "error: arguments must be a JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ls.call(tt.args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("list result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}
