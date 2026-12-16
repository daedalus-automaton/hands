package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// contentMax bounds the file contents edit reads and write accepts; above
// it the tool refuses as oversized rather than round-tripping megabytes the
// model cannot have authored deliberately.
const contentMax = 1 << 20 // 1 MiB

type editTool struct{ res *Resolver }

func newEdit(res *Resolver) Tool { return editTool{res: res} }

type editArgs struct {
	Path string `json:"path"`
	Old  string `json:"old_string"`
	New  string `json:"new_string"`
}

func (t editTool) Def() (string, json.RawMessage) {
	return "edit", json.RawMessage(`{
  "description": "Replace text in an existing text file, byte-exact — no whitespace or line-ending normalization. old_string must match exactly once; include surrounding lines to make it unique. Secrets, binaries, and files over 1 MiB are refused.",
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File to edit, relative to the worktree root."},
    "old_string": {"type": "string", "description": "Exact current text to replace."},
    "new_string": {"type": "string", "description": "Exact replacement text."}
  },
  "required": ["path", "old_string", "new_string"]
}`)
}

func (t editTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[editArgs](args)
	if !ok || a.Path == "" {
		return `error: arguments must be a JSON object like {"path": "main.go", "old_string": "...", "new_string": "..."}`
	}
	if err := editValidate(a); err != nil {
		return toolText(err)
	}
	path, raw, err := t.loadText(a.Path)
	if err != nil {
		return toolText(err)
	}
	updated, err := replaceOnce(a, raw)
	if err != nil {
		return toolText(err)
	}
	if err := writeLocked(path, []byte(updated)); err != nil {
		return toolText(err)
	}
	return fmt.Sprintf("edited %s (1 replacement; file now %d bytes)", a.Path, len(updated))
}

// editValidate checks the argument contract: a real needle, and something
// to change.
func editValidate(a editArgs) error {
	switch {
	case a.Old == "":
		return fmt.Errorf("old_string is required and must not be empty")
	case a.Old == a.New:
		return fmt.Errorf("old_string and new_string are identical — nothing to change")
	}
	return nil
}

// loadText runs the jailed read guards for edit: resolve, regular-file,
// size cap, binary sniff. It returns the resolved path and file bytes.
func (t editTool) loadText(p string) (string, []byte, error) {
	path, err := t.res.Resolve(p)
	if err != nil {
		return "", nil, err
	}
	if err := statRegular(path); err != nil {
		return "", nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", nil, err
	}
	if info.Size() > contentMax {
		return "", nil, refuse(RefuseOversized, p, "%s is %d bytes — edit refuses files over %d; split the change", p, info.Size(), contentMax)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	if sniffBinary(bytes.NewReader(raw)) {
		return "", nil, refuse(RefuseBinary, p, "%s is binary (NUL in the first bytes) — edit replaces text only", p)
	}
	return path, raw, nil
}

// replaceOnce applies the exact-string replacement contract: valid UTF-8
// file content, exactly one match, no normalization of either side. The
// replacement string needs no UTF-8 guard — JSON decoding coerces it.
func replaceOnce(a editArgs, content []byte) (string, error) {
	if !utf8.Valid(content) {
		return "", refuse(RefuseBinary, a.Path, "%s is not valid UTF-8 — edit writes text only", a.Path)
	}
	switch n := strings.Count(string(content), a.Old); {
	case n == 0:
		return "", fmt.Errorf("old_string not found in %s — match is byte-exact; re-read the file and copy the current text", a.Path)
	case n > 1:
		return "", fmt.Errorf("old_string matches %d times in %s — include more surrounding text so it matches exactly once", n, a.Path)
	}
	return strings.Replace(string(content), a.Old, a.New, 1), nil
}

type writeTool struct{ res *Resolver }

func newWrite(res *Resolver) Tool { return writeTool{res: res} }

type writeArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func (t writeTool) Def() (string, json.RawMessage) {
	return "write", json.RawMessage(`{
  "description": "Create a file (or replace one wholesale) with the given text content, relative to the worktree root. Missing parent directories are created as needed. For changing part of an existing file prefer edit. Secrets and content over 1 MiB are refused.",
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File to write, relative to the worktree root."},
    "content": {"type": "string", "description": "Full file content."}
  },
  "required": ["path", "content"]
}`)
}

func (t writeTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[writeArgs](args)
	if !ok || a.Path == "" {
		return `error: arguments must be a JSON object like {"path": "docs/note.md", "content": "..."}`
	}
	if len(a.Content) > contentMax {
		return toolText(refuse(RefuseOversized, a.Path, "content is %d bytes — the cap is %d; write the file in parts with edit", len(a.Content), contentMax))
	}
	path, err := t.res.ResolveCreate(a.Path)
	if err != nil {
		return toolText(err)
	}
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return toolText(refuse(RefuseNonRegular, a.Path, "%s exists and is not a regular file", a.Path))
	}
	if err := writeLocked(path, []byte(a.Content)); err != nil {
		return toolText(err)
	}
	return fmt.Sprintf("wrote %s (%d bytes)", a.Path, len(a.Content))
}

// writeLocked replaces path's content atomically: a temp file in the same
// directory, carrying the original permission mode (0600 for a new file —
// never world-readable by accident), renamed over the target. Missing
// parent directories are created first — write accepts nested new paths;
// edit's targets always exist, so for it the call is a no-op.
func writeLocked(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".hands-write-*")
	if err != nil {
		return err
	}
	name := f.Name()
	if _, err := f.Write(content); err != nil {
		f.Close()
		os.Remove(name)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}
