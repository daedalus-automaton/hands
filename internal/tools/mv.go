package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type mvTool struct{ res *Resolver }

func newMv(res *Resolver) Tool { return mvTool{res: res} }

type mvArgs struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (t mvTool) Def() (string, json.RawMessage) {
	return "mv", json.RawMessage(`{
  "description": "Move (rename) an existing regular file to a new worktree-relative path, preserving content and mode. The destination must not exist — nothing is overwritten — and its parent directory must already exist. Directories are not moved.",
  "type": "object",
  "properties": {
    "from": {"type": "string", "description": "File to move, relative to the worktree root."},
    "to": {"type": "string", "description": "New path for the file, relative to the worktree root; it must not already exist."}
  },
  "required": ["from", "to"]
}`)
}

func (t mvTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[mvArgs](args)
	if !ok || a.From == "" || a.To == "" {
		return `error: arguments must be a JSON object like {"from": "util.go", "to": "internal/util.go"}`
	}
	src, dst, size, err := t.targets(a)
	if err != nil {
		return toolText(err)
	}
	if err := os.Rename(src, dst); err != nil {
		return toolText(err)
	}
	return fmt.Sprintf("moved %s -> %s (%d bytes)", a.From, a.To, size)
}

// targets runs the mv contract: source and destination jailed, the source
// an existing regular file, the destination absent and its parent an
// existing directory. It returns the resolved paths and the source size.
func (t mvTool) targets(a mvArgs) (src, dst string, size int64, err error) {
	src, err = t.res.Resolve(a.From)
	if err != nil {
		return "", "", 0, err
	}
	if err := statNamedRegular(t.res, a.From); err != nil {
		return "", "", 0, err
	}
	info, err := os.Stat(src)
	if err != nil {
		return "", "", 0, err
	}
	dst, err = t.res.ResolveCreate(a.To)
	if err != nil {
		return "", "", 0, err
	}
	if _, err := os.Lstat(dst); err == nil {
		return "", "", 0, fmt.Errorf("%s already exists — mv does not overwrite; choose a destination that is free", a.To)
	} else if !os.IsNotExist(err) {
		return "", "", 0, err
	}
	if dir, err := os.Stat(filepath.Dir(dst)); err != nil || !dir.IsDir() {
		return "", "", 0, fmt.Errorf("destination directory for %s does not exist — create it (a write into it) before the move", a.To)
	}
	return src, dst, info.Size(), nil
}
