package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
)

type rmTool struct{ res *Resolver }

func newRm(res *Resolver) Tool { return rmTool{res: res} }

type rmArgs struct {
	Path string `json:"path"`
}

func (t rmTool) Def() (string, json.RawMessage) {
	return "rm", json.RawMessage(`{
  "description": "Delete an existing regular file, relative to the worktree root. Directories are refused — there is no recursive delete. Secrets and lock files are refused.",
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File to delete, relative to the worktree root."}
  },
  "required": ["path"]
}`)
}

func (t rmTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[rmArgs](args)
	if !ok || a.Path == "" {
		return `error: arguments must be a JSON object like {"path": "old.go"}`
	}
	path, err := t.res.Resolve(a.Path)
	if err != nil {
		return toolText(err)
	}
	if err := statNamedRegular(t.res, a.Path); err != nil {
		return toolText(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return toolText(err)
	}
	if err := os.Remove(path); err != nil {
		return toolText(err)
	}
	return fmt.Sprintf("removed %s (%d bytes)", a.Path, info.Size())
}
