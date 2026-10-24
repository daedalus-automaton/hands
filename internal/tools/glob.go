package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// globShowMax caps the displayed matches; the count keeps running so the
// cut is declared exactly (§2.3).
const globShowMax = 500

type globTool struct{ res *Resolver }

func newGlob(res *Resolver) Tool { return globTool{res: res} }

type globArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
}

func (t globTool) Def() (string, json.RawMessage) {
	return "glob", json.RawMessage(`{
  "description": "Find files by name pattern: * and ? within one path segment, ** across segments, {a,b} alternatives. Results are worktree-relative paths you can hand straight to read, grep, or edit. A pattern without / matches the file's basename anywhere under path; with / it matches the worktree-relative path. Shows at most ` + strconv.Itoa(globShowMax) + ` matches, counts the rest, declares every skip.",
  "type": "object",
  "properties": {
    "pattern": {"type": "string", "description": "Glob such as \"**/*.go\", \"internal/**/*_test.go\", or \"*.{md,yaml}\"."},
    "path": {"type": "string", "description": "Directory to search. Defaults to the worktree root."}
  },
  "required": ["pattern"]
}`)
}

func (t globTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[globArgs](args)
	if !ok || a.Pattern == "" {
		return `error: arguments must be a JSON object like {"pattern": "**/*.go", "path": "internal"}`
	}
	gr, err := globRegexp(a.Pattern)
	if err != nil {
		return fmt.Sprintf("error: bad glob pattern %q: %v", a.Pattern, err)
	}
	where, err := t.res.Resolve(a.Path)
	if err != nil {
		return toolText(err)
	}
	info, err := os.Stat(where)
	if err != nil {
		return toolText(err)
	}
	if !info.IsDir() {
		return fmt.Sprintf("error: %s is not a directory — glob searches a directory", a.Path)
	}
	matchBase := !strings.Contains(strings.TrimPrefix(strings.TrimPrefix(a.Pattern, "./"), "/"), "/")
	// Results are worktree-relative so the model can act on them directly,
	// whatever directory the search started from.
	g := &globRun{re: gr, matchBase: matchBase, base: relPrefix(t.res, where), skips: skipCounts{}}
	skips, err := walkFiles(ctx, t.res.Root(), t.res.rel(where), func(rel, abs string) bool {
		g.consider(rel)
		return false
	})
	if err != nil {
		return toolText(err)
	}
	g.skips.merge(skips)
	target := a.Path
	if target == "" {
		target = "."
	}
	return g.report(a.Pattern, target)
}

// globRun accumulates one search: all matches counted, the first
// globShowMax shown, every result a worktree-relative path.
type globRun struct {
	re        *regexp.Regexp
	matchBase bool
	base      string // search dir as a worktree-relative prefix, "" for the root
	skips     skipCounts
	shown     []string
	total     int
}

func (g *globRun) consider(rel string) {
	full := g.base + rel
	target := full
	if g.matchBase {
		target = path.Base(rel)
	}
	if !g.re.MatchString(target) {
		return
	}
	g.total++
	if len(g.shown) < globShowMax {
		g.shown = append(g.shown, full)
	}
}

func (g *globRun) report(pattern, where string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "glob %s under %s\n", pattern, where)
	for _, m := range g.shown {
		out.WriteString(m)
		out.WriteByte('\n')
	}
	fmt.Fprintf(&out, "%d matches", g.total)
	if g.total > len(g.shown) {
		fmt.Fprintf(&out, "; display capped at %d", globShowMax)
	}
	if s := g.skips.render(); s != "" {
		out.WriteString("; skipped: " + s)
	}
	out.WriteByte('\n')
	return out.String()
}

// globRegexp compiles a glob (§2.3: *, ?, **, {a,b}) into an anchored
// regexp over slash-separated paths. * and ? never cross "/", ** does.
func globRegexp(pattern string) (*regexp.Regexp, error) {
	src, err := globSrc(strings.TrimPrefix(strings.TrimPrefix(pattern, "./"), "/"))
	if err != nil {
		return nil, err
	}
	return regexp.Compile("^" + src + "$")
}

// brace is one open {a,b} alternation: the alternatives collected so far
// and the one under construction. The parent output already holds whatever
// preceded the brace, so closing appends the assembled alternation only.
type brace struct {
	opts []string
	cur  strings.Builder
}

// globBuilder translates glob syntax to regexp source. Alternations nest;
// the brace stack carries the output each level built before it opened.
type globBuilder struct {
	out   strings.Builder
	stack []*brace
}

// write appends regexp source to the innermost open alternative, or to the
// top level when none is open.
func (g *globBuilder) write(s string) {
	if len(g.stack) == 0 {
		g.out.WriteString(s)
		return
	}
	g.stack[len(g.stack)-1].cur.WriteString(s)
}

// star emits * or ** at pat[i]; it returns the index after the operator.
// **/ spans zero or more directories, so "**/*.go" reaches the root too.
func (g *globBuilder) star(pat string, i int) int {
	if i+1 >= len(pat) || pat[i+1] != '*' {
		g.write("[^/]*")
		return i
	}
	i++
	if i+1 < len(pat) && pat[i+1] == '/' {
		i++
		g.write("(?:.*/)?")
		return i
	}
	g.write(".*")
	return i
}

// comma closes one alternative of the innermost brace, or is a literal at
// the top level.
func (g *globBuilder) comma() {
	if len(g.stack) == 0 {
		g.write(",")
		return
	}
	top := g.stack[len(g.stack)-1]
	top.opts = append(top.opts, top.cur.String())
	top.cur.Reset()
}

// close assembles the innermost brace's alternation and hands it to the
// parent level.
func (g *globBuilder) close(pat string) error {
	if len(g.stack) == 0 {
		return fmt.Errorf("unmatched } in glob pattern %q", pat)
	}
	top := g.stack[len(g.stack)-1]
	g.stack = g.stack[:len(g.stack)-1]
	top.opts = append(top.opts, top.cur.String())
	g.write("(?:" + strings.Join(top.opts, "|") + ")")
	return nil
}

// globSrc translates glob syntax (§2.3: *, ?, **, {a,b}) to regexp source.
func globSrc(pat string) (string, error) {
	g := &globBuilder{}
	for i := 0; i < len(pat); i++ {
		switch c := pat[i]; c {
		case '*':
			i = g.star(pat, i)
		case '?':
			g.write("[^/]")
		case '{':
			g.stack = append(g.stack, &brace{})
		case ',':
			g.comma()
		case '}':
			if err := g.close(pat); err != nil {
				return "", err
			}
		default:
			g.write(regexp.QuoteMeta(string(c)))
		}
	}
	if len(g.stack) > 0 {
		return "", errors.New("unclosed { in glob pattern " + strconv.Quote(pat))
	}
	return g.out.String(), nil
}
