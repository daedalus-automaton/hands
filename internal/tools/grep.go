package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// The grep caps (§2.3): a display cap while the count keeps running to a
// hard stop, a file-count cap declared up front — a cut is always reported,
// never silent.
const (
	grepShowMax     = 100
	grepCountMax    = 10000
	grepFileMax     = 2000
	grepFileSizeMax = 1 << 20 // files above 1 MiB are skipped, counted
	grepClipMax     = 500     // per-match line clip
)

type grepTool struct{ res *Resolver }

func newGrep(res *Resolver) Tool { return grepTool{res: res} }

type grepArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
}

func (t grepTool) Def() (string, json.RawMessage) {
	return "grep", json.RawMessage(`{
  "description": "Search files with an RE2 regular expression. Shows at most ` + strconv.Itoa(grepShowMax) + ` matches but keeps counting to ` + strconv.Itoa(grepCountMax) + `; searches at most ` + strconv.Itoa(grepFileMax) + ` files and skips files over 1 MiB — every cut and skip is declared in the result.",
  "type": "object",
  "properties": {
    "pattern": {"type": "string", "description": "RE2 regular expression."},
    "path": {"type": "string", "description": "File or directory to search. Defaults to the whole worktree."}
  },
  "required": ["pattern"]
}`)
}

func (t grepTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[grepArgs](args)
	if !ok || a.Pattern == "" {
		return `error: arguments must be a JSON object like {"pattern": "TODO", "path": "internal"}`
	}
	re, err := regexp.Compile(a.Pattern)
	if err != nil {
		return fmt.Sprintf("error: bad RE2 pattern %q: %v", a.Pattern, err)
	}
	path, err := t.res.Resolve(a.Path)
	if err != nil {
		return toolText(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return toolText(err)
	}
	where := a.Path
	if where == "" {
		where = "."
	}
	g := &grepRun{re: re, skips: skipCounts{}}
	switch {
	case info.Mode().IsRegular():
		g.searchFile(where, path)
	case info.IsDir():
		base := relPrefix(t.res, path)
		skips, err := walkFiles(ctx, t.res.Root(), t.res.rel(path), func(rel, abs string) bool {
			return g.searchFile(base+rel, abs)
		})
		if err != nil {
			return toolText(err)
		}
		g.skips.merge(skips)
	default:
		return toolText(refuse(RefuseNonRegular, a.Path, "%s is not a regular file or directory", a.Path))
	}
	return g.report(where)
}

// grepRun accumulates one search: shown matches, running count, files
// searched, and which caps cut the run.
type grepRun struct {
	re           *regexp.Regexp
	skips        skipCounts
	shown        []string
	matches      int // total counted, display-capped
	filesMatched int
	files        int
	countCut     bool // the count hard stop ended the search
	fileCut      bool // the file-count cap ended the search
}

// searchFile scans one file, updating the run. It returns true when the
// walk should stop (a cap was hit).
func (g *grepRun) searchFile(rel, abs string) bool {
	if g.countCut || g.fileCut {
		return true
	}
	if g.files == grepFileMax {
		g.fileCut = true
		return true
	}
	f, ok := g.openText(abs)
	if !ok {
		return false
	}
	defer f.Close()
	g.files++
	matched, stop := g.scanLines(rel, f)
	if matched {
		g.filesMatched++
	}
	return stop
}

// openText applies the per-file guards — size cap, binary sniff — counting
// every skip under its honest kind; a cut is declared by the run's report,
// never silent.
func (g *grepRun) openText(abs string) (*os.File, bool) {
	info, err := os.Stat(abs)
	if err != nil {
		g.skips.add(RefuseUnreadable)
		return nil, false
	}
	if info.Size() > grepFileSizeMax {
		g.skips.add(RefuseOversized)
		return nil, false
	}
	f, err := os.Open(abs)
	if err != nil {
		g.skips.add(RefuseUnreadable)
		return nil, false
	}
	if sniffBinary(f) {
		f.Close()
		g.skips.add(RefuseBinary)
		return nil, false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil { // the sniff consumed the head
		f.Close()
		g.skips.add(RefuseUnreadable)
		return nil, false
	}
	return f, true
}

// scanLines matches every line of one open file, showing the first
// grepShowMax while the count runs to the hard stop. It reports whether
// the file matched and whether a cap ended the whole search.
func (g *grepRun) scanLines(rel string, f *os.File) (matched, stop bool) {
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), grepFileSizeMax)
	for lineno := 1; scanner.Scan(); lineno++ {
		if !g.re.Match(scanner.Bytes()) {
			continue
		}
		g.matches++
		matched = true
		if len(g.shown) < grepShowMax {
			g.shown = append(g.shown, rel+":"+strconv.Itoa(lineno)+":"+clipLine(scanner.Text()))
		}
		if g.matches >= grepCountMax {
			g.countCut = true
			return matched, true
		}
	}
	return matched, false
}

// report renders the header (file cap declared up front), the shown
// matches, and the closing declaration of counts, cuts, and skips.
func (g *grepRun) report(path string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "searching %s — up to %d files, showing first %d matches\n", path, grepFileMax, grepShowMax)
	for _, m := range g.shown {
		out.WriteString(m)
		out.WriteByte('\n')
	}
	fmt.Fprintf(&out, "%d matches in %d of %d files searched", g.matches, g.filesMatched, g.files)
	if g.matches > len(g.shown) {
		fmt.Fprintf(&out, "; display capped at %d", grepShowMax)
	}
	if g.countCut {
		fmt.Fprintf(&out, "; count stopped at the %d-match hard limit", grepCountMax)
	}
	if g.fileCut {
		fmt.Fprintf(&out, "; search stopped at the %d-file cap — use a narrower path", grepFileMax)
	}
	if s := g.skips.render(); s != "" {
		out.WriteString("; skipped: " + s)
	}
	out.WriteByte('\n')
	return out.String()
}

// clipLine trims a match line to the display clip, rune-safe.
func clipLine(s string) string {
	if len(s) <= grepClipMax {
		return s
	}
	return string(cutUTF8(s, grepClipMax)) + "…"
}
