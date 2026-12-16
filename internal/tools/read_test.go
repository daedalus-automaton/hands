package tools_test

import (
	"fmt"
	"strings"
	"testing"
)

// The read caps (§2.3): whole-file preferred, bounded per call, and the cut
// always declared with the place to continue. The declaration strings are
// contract — the model reads them to continue.

func TestReadWholeFile(t *testing.T) {
	rp := newTool(t, "read")
	rp.write("notes.txt", numbered(12, "line"))

	got := rp.call(`{"path": "notes.txt"}`)
	if !strings.Contains(got, "line 1\n") || !strings.Contains(got, "line 12\n") {
		t.Errorf("whole read missed content: %q", got)
	}
	if !strings.HasSuffix(got, "[lines 1–12; end of file]") {
		t.Errorf("whole read ends with %q", tail(got))
	}
}

func TestReadWindow(t *testing.T) {
	rp := newTool(t, "read")
	rp.write("notes.txt", numbered(12, "line"))

	got := rp.call(`{"path": "notes.txt", "offset": 5, "limit": 3}`)
	if strings.Contains(got, "line 4\n") || strings.Contains(got, "line 8\n") {
		t.Errorf("window read left its bounds: %q", got)
	}
	if !strings.Contains(got, "line 5\n") || !strings.Contains(got, "line 7\n") {
		t.Errorf("window read missed its bounds: %q", got)
	}
	if !strings.HasSuffix(got, "[showing lines 5–7 — file continues; next read: offset 8]") {
		t.Errorf("window read ends with %q", tail(got))
	}

	got = rp.call(`{"path": "notes.txt", "offset": 10, "limit": 100}`)
	if !strings.HasSuffix(got, "[lines 10–12; end of file]") {
		t.Errorf("window to EOF ends with %q", tail(got))
	}

	got = rp.call(`{"path": "notes.txt", "offset": -5, "limit": 2}`)
	if !strings.HasSuffix(got, "[showing lines 1–2 — file continues; next read: offset 3]") {
		t.Errorf("negative offset did not clamp to 1: ends with %q", tail(got))
	}
}

func TestReadOffsetPastEnd(t *testing.T) {
	rp := newTool(t, "read")
	rp.write("notes.txt", numbered(12, "line"))

	got := rp.call(`{"path": "notes.txt", "offset": 20}`)
	if got != "error: notes.txt has 12 lines — offset 20 is past the end" {
		t.Errorf("far past-end read = %q", got)
	}
	got = rp.call(`{"path": "notes.txt", "offset": 13}`)
	if got != "error: notes.txt ends at line 12 — offset 13 is past the end" {
		t.Errorf("one-past-end read = %q", got)
	}
}

func TestReadLineCapClamps(t *testing.T) {
	rp := newTool(t, "read")
	rp.write("long.txt", numbered(2500, "row"))

	got := rp.call(`{"path": "long.txt"}`)
	if !strings.HasSuffix(got, "[showing lines 1–2000 — file continues; next read: offset 2001]") {
		t.Errorf("default line cap not applied: ends with %q", tail(got))
	}
}

func TestReadByteCapCutsWithContinuation(t *testing.T) {
	rp := newTool(t, "read")
	rp.write("wide.txt", repeatLines(300, strings.Repeat("a", 999))) // 1000 bytes per line

	got := rp.call(`{"path": "wide.txt"}`)
	want := "[stopped at the 262144-byte cap at line 263 — continue with offset 264]"
	if !strings.HasSuffix(got, want) {
		t.Errorf("byte cap cut not declared: ends with %q", tail(got))
	}
}

func TestReadByteCapExactlySpentAtEOF(t *testing.T) {
	rp := newTool(t, "read")
	rp.write("exact.txt", repeatLines(256, strings.Repeat("a", 1023))) // 256 × 1024 = the byte cap

	got := rp.call(`{"path": "exact.txt"}`)
	if !strings.HasSuffix(got, "[lines 1–256; end of file]") {
		t.Errorf("exact-cap read declared a phantom continuation: ends with %q", tail(got))
	}
	if strings.Contains(got, "continue with offset") {
		t.Errorf("exact-cap read invents a next offset: %q", tail(got))
	}
}

func TestReadRefusals(t *testing.T) {
	rp := newTool(t, "read")
	rp.write(".env", "SECRET=1")
	rp.write("blob.bin", "text\x00with nul")
	rp.dir("adir")

	tests := []struct {
		name string
		args string
		want string
	}{
		{"binary file", `{"path": "blob.bin"}`, "refused (binary): blob.bin is binary"},
		{"secret file", `{"path": ".env"}`, "refused (secret-file):"},
		{"directory", `{"path": "adir"}`, "refused (non-regular):"},
		{"ignored dir", `{"path": ".git/config"}`, "refused (ignored-dir):"},
		{"absolute path", `{"path": "/etc/passwd"}`, "refused (absolute-path):"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rp.call(tt.args); !strings.HasPrefix(got, tt.want) {
				t.Errorf("read result = %q, want prefix %q", got, tt.want)
			}
		})
	}
}

func TestReadOrdinaryErrors(t *testing.T) {
	rp := newTool(t, "read")
	rp.write("notes.txt", "x\n")

	got := rp.call(`{"path": "missing.txt"}`)
	if !strings.HasPrefix(got, "error:") || strings.Contains(got, "refused") {
		t.Errorf("missing file read = %q, want a plain error, not a refusal", got)
	}

	for _, args := range []string{`not json`, `{"offset": 1}`} {
		if got := rp.call(args); !strings.HasPrefix(got, "error: arguments must be a JSON object") {
			t.Errorf("read with args %s = %q, want the usage text", args, got)
		}
	}
}

// numbered renders count lines: "<word> N\n" for N in 1..count.
func numbered(count int, word string) string {
	var b strings.Builder
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&b, "%s %d\n", word, i)
	}
	return b.String()
}

// repeatLines renders count lines of exactly s.
func repeatLines(count int, s string) string {
	return strings.Repeat(s+"\n", count)
}
