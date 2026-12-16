package main

// The CLI's agent roster (spec 002, §6 step 6): the compiled-in scout plus
// the user's markdown roster at ~/.config/hands/agents. The loader is
// exercised through the package face — files under a temp HOME — and the
// round face end to end: the task tool always rides with at least scout,
// and a bad roster fails the launch naming the offending file.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// agentsHome points HOME at a fresh dir and returns its agents directory
// (nothing written yet — the absent-directory case).
func agentsHome(t *testing.T) string {
	t.Helper()
	home := e2eHome(t)
	return filepath.Join(home, ".config", "hands", "agents")
}

// writeAgent writes one markdown agent file into the agents dir.
func writeAgent(t *testing.T, dir, file, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The roster directory's absence is an empty roster, not an error — a
// fresh install still gets the built-in scout.
func TestLoadAgentsAbsentDirectoryIsEmpty(t *testing.T) {
	agentsHome(t)
	defs, err := loadAgents()
	if err != nil {
		t.Fatalf("loadAgents without a directory: %v", err)
	}
	if len(defs) != 0 {
		t.Errorf("loaded %d definitions, want an empty roster", len(defs))
	}
}

// Every regular .md file is one agent: frontmatter into the definition,
// the trimmed body into the prompt, tools folded from the comma list.
// Non-markdown files and subdirectories are not roster entries.
func TestLoadAgentsParsesRosterFiles(t *testing.T) {
	dir := agentsHome(t)
	writeAgent(t, dir, "reviewer.md", `---
name: reviewer
description: Reads a diff and reports risks, most severe first.
tools: list, read, grep, glob
model: sonnet-x
---
You are a code reviewer. Work only from what you can read.

Report findings with file:line references.
`)
	writeAgent(t, dir, "worker.md", "---\nname: worker\ndescription: writes fixes\n---\nFix the thing.\n")
	// CRLF endings: the markers are tolerated with the trailing \r.
	writeAgent(t, dir, "crlf.md", "---\r\nname: crlfer\r\ndescription: windows line endings\r\n---\r\n\r\nTolerated.\r\n")
	// Not roster entries.
	writeAgent(t, dir, "notes.txt", "name: notanagent\ndescription: plain text\n")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeAgent(t, filepath.Join(dir, "sub"), "nested.md", "---\nname: nested\ndescription: not read\n---\nbody")

	defs, err := loadAgents()
	if err != nil {
		t.Fatalf("loadAgents: %v", err)
	}
	if len(defs) != 3 {
		t.Fatalf("loaded %d definitions (%+v), want the three markdown files", len(defs), defs)
	}
	byName := map[string]int{}
	for i, d := range defs {
		byName[d.Name] = i
	}
	i, ok := byName["reviewer"]
	if !ok {
		t.Fatalf("reviewer missing from %+v", defs)
	}
	d := defs[i]
	if d.Description != "Reads a diff and reports risks, most severe first." {
		t.Errorf("description %q, want the frontmatter line", d.Description)
	}
	if d.Prompt != "You are a code reviewer. Work only from what you can read.\n\nReport findings with file:line references." {
		t.Errorf("prompt %q, want the trimmed body", d.Prompt)
	}
	if len(d.Tools) != 4 || d.Tools[0] != "list" || d.Tools[3] != "glob" {
		t.Errorf("tools %v, want the comma list split and trimmed", d.Tools)
	}
	if d.Model != "sonnet-x" {
		t.Errorf("model %q, want the override", d.Model)
	}
	if d := defs[byName["worker"]]; d.Tools != nil || d.Model != "" || d.Prompt != "Fix the thing." {
		t.Errorf("minimal definition %+v, want nil tools, empty model, the body as prompt", d)
	}
	if _, ok := byName["notanagent"]; ok {
		t.Error("a .txt file became a roster entry")
	}
	if _, ok := byName["nested"]; ok {
		t.Error("a subdirectory file became a roster entry")
	}
}

// The frontmatter is strict like the config load: an unknown key, a
// missing name or description, an empty body, and a missing or unclosed
// --- block are load errors naming the offending file.
func TestLoadAgentsRefusesBadFiles(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    []string
	}{
		{
			name:    "unknown frontmatter key",
			content: "---\nname: x\ndescription: y\nfood: pizza\n---\nbody",
			want:    []string{"bad.md", "food"},
		},
		{
			name:    "missing name",
			content: "---\ndescription: y\n---\nbody",
			want:    []string{"bad.md", "name"},
		},
		{
			name:    "missing description",
			content: "---\nname: x\n---\nbody",
			want:    []string{"bad.md", "description"},
		},
		{
			name:    "empty body",
			content: "---\nname: x\ndescription: y\n---\n   \n",
			want:    []string{"bad.md", "body"},
		},
		{
			name:    "no frontmatter",
			content: "You are an agent. Promise.",
			want:    []string{"bad.md", "frontmatter"},
		},
		{
			name:    "unclosed frontmatter",
			content: "---\nname: x\ndescription: y\nbody without a closing marker",
			want:    []string{"bad.md", "frontmatter"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeAgent(t, agentsHome(t), "bad.md", tt.content)
			defs, err := loadAgents()
			if err == nil {
				t.Fatalf("loaded %+v, want a refusal", defs)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
			if defs != nil {
				t.Errorf("definitions %+v returned alongside the error", defs)
			}
		})
	}
}

// A user file claiming the built-in scout's name is a collision naming
// both sources — the roster must stay unambiguous.
func TestLoadAgentsRefusesScoutCollision(t *testing.T) {
	dir := agentsHome(t)
	writeAgent(t, dir, "my-scout.md", "---\nname: scout\ndescription: mine\n---\nbody")
	_, err := loadAgents()
	if err == nil || !strings.Contains(err.Error(), "scout") || !strings.Contains(err.Error(), "my-scout.md") {
		t.Fatalf("err %v, want the collision naming the file and scout", err)
	}
}

// Two files claiming one name is a load error naming both files.
func TestLoadAgentsRefusesDuplicateNames(t *testing.T) {
	dir := agentsHome(t)
	writeAgent(t, dir, "a.md", "---\nname: dup\ndescription: first\n---\nbody")
	writeAgent(t, dir, "b.md", "---\nname: dup\ndescription: second\n---\nbody")
	_, err := loadAgents()
	if err == nil || !strings.Contains(err.Error(), "twice") || !strings.Contains(err.Error(), "a.md") || !strings.Contains(err.Error(), "b.md") {
		t.Fatalf("err %v, want the duplicate naming both files", err)
	}
}

// The comma allowlist folds to a trimmed tool-name list; absent, empty,
// and blank-entry spellings mean the full standard set (nil).
func TestSplitTools(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"list", []string{"list"}},
		{"list,read", []string{"list", "read"}},
		{" list , read ", []string{"list", "read"}},
		{"list,,read", []string{"list", "read"}},
		{" , ", nil},
	}
	for _, tt := range tests {
		if got := splitTools(tt.in); !equalStrings(got, tt.want) {
			t.Errorf("splitTools(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The compiled roster is exactly the read-only scout.
func TestBuiltInAgentsIsTheScout(t *testing.T) {
	defs := builtInAgents()
	if len(defs) != 1 {
		t.Fatalf("%d built-ins, want the one scout", len(defs))
	}
	d := defs[0]
	if d.Name != "scout" || d.Description == "" || d.Prompt != "" || d.Model != "" {
		t.Errorf("built-in definition %+v, want a description-bearing scout without prompt or model", d)
	}
	if len(d.Tools) != 4 {
		t.Errorf("scout tools %v, want the read-only set", d.Tools)
	}
}

// The round face end to end: with no agents directory at all the round's
// request still offers the task tool, and its roster carries the built-in
// scout plus the user's markdown entries (§6 step 6).
func TestCLIRoundOffersTaskToolWithScoutAndRoster(t *testing.T) {
	dir := agentsHome(t)
	writeAgent(t, dir, "reviewer.md", "---\nname: reviewer\ndescription: Reads a diff and reports risks.\n---\nReview rules.\n")

	var mu sync.Mutex
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		body = string(b)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseDeliverReply(`{"summary": "done"}`))
	}))
	defer srv.Close()
	writeE2EConfig(t, srv.URL)

	stdout, stderr, err := capture(t, func() error { return run([]string{"round", "build", "it"}) })
	if err != nil {
		t.Fatalf("hands round: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, `"summary"`) {
		t.Errorf("stdout %q lost the delivery payload", stdout)
	}

	mu.Lock()
	defer mu.Unlock()
	// The teaching description rides the schema's own description field
	// (internal/tools), not a top-level wire field.
	var req struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Description string `json:"description"`
			} `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("request body is not JSON: %v\n%s", err, body)
	}
	var taskDesc string
	for _, tl := range req.Tools {
		if tl.Name == "task" {
			taskDesc = tl.InputSchema.Description
		}
	}
	if taskDesc == "" {
		t.Fatalf("request tools %v lack the task tool", req.Tools)
	}
	for _, line := range []string{
		"- scout: Read-only recon over the worktree",
		"- reviewer: Reads a diff and reports risks.",
	} {
		if !strings.Contains(taskDesc, line) {
			t.Errorf("task description %q lacks the roster line %q", taskDesc, line)
		}
	}
}

// A broken roster fails the launch before anything reaches the wire,
// naming the offending file.
func TestCLIRoundBadAgentRosterRefuses(t *testing.T) {
	dir := agentsHome(t)
	writeAgent(t, dir, "bad.md", "---\nname: x\ndescription: y\nfood: pizza\n---\nbody")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a broken roster's round reached the wire")
	}))
	defer srv.Close()
	writeE2EConfig(t, srv.URL)

	_, _, err := capture(t, func() error { return run([]string{"round", "build", "it"}) })
	if err == nil {
		t.Fatal("round over a broken roster succeeded, want a launch refusal")
	}
	if !strings.Contains(err.Error(), "bad.md") || !strings.Contains(err.Error(), "food") {
		t.Errorf("error %q does not name the file and the offending key", err)
	}
	if rows := storedSessions(t); len(rows) != 0 {
		t.Errorf("%d sessions stored, want none — the refusal precedes any round", len(rows))
	}
}
