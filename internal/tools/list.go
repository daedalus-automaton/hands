package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
)

// listMax is the entries-per-call cap (§2.3); the cut is declared.
const listMax = 500

type listTool struct{ res *Resolver }

func newList(res *Resolver) Tool { return listTool{res: res} }

type listArgs struct {
	Path string `json:"path"`
}

func (t listTool) Def() (string, json.RawMessage) {
	return "list", json.RawMessage(`{
  "description": "List one directory relative to the worktree root: name, type, size. Non-recursive — descend by listing subdirectories. At most ` + strconv.Itoa(listMax) + ` entries per call; if cut, the count of hidden entries is declared.",
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Directory to list. Defaults to the worktree root."}
  }
}`)
}

func (t listTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[listArgs](args)
	if !ok {
		return `error: arguments must be a JSON object like {"path": "src"}`
	}
	dir, err := t.res.Resolve(a.Path)
	if err != nil {
		return toolText(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return toolText(fmt.Errorf("%s: %w", a.Path, err))
	}
	hiddenSecrets := countHidden(entries) // secret names are knowable lexically, before any cap cuts
	out := ""
	shown := 0
	for _, e := range entries {
		if e.Type().IsRegular() && isSecret(e.Name()) {
			continue
		}
		if shown == listMax {
			return out + fmt.Sprintf("[entry cap %d hit — %d of %d entries shown%s; list a narrower path]",
				listMax, shown, len(entries)-hiddenSecrets, declareSecrets(hiddenSecrets))
		}
		out += listLine(e)
		shown++
	}
	out += fmt.Sprintf("[%d entries; end of listing%s]", shown, declareSecrets(hiddenSecrets))
	return out
}

// countHidden tallies entries a listing will hide: regular files whose
// names are secret (§2.3).
func countHidden(entries []os.DirEntry) int {
	n := 0
	for _, e := range entries {
		if e.Type().IsRegular() && isSecret(e.Name()) {
			n++
		}
	}
	return n
}

// listLine renders one entry: name, type, size in bytes for regular files.
func listLine(e os.DirEntry) string {
	kind, size := "file", "-"
	switch {
	case e.IsDir():
		kind, size = "dir", "-"
	case !e.Type().IsRegular():
		kind = "non-regular"
	default:
		if info, err := e.Info(); err == nil {
			size = strconv.FormatInt(info.Size(), 10)
		}
	}
	return e.Name() + "\t" + kind + "\t" + size + "\n"
}

// declareSecrets renders the trailing declaration for hidden secret names.
func declareSecrets(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("; %d secret file(s) hidden", n)
}
