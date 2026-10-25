package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/daedalus-automaton/hands/internal/tools"
)

// The task tool (spec 002, §6 step 2): the parent's one door to a child
// round. Exercised through its exported face over a stub TaskFunc — the
// tool's own contract is argument validation, result composition, the
// 50 KB cap, and error mapping; the child-loop side lives in internal/subagents.

// taskCap is the size cap on the child text surfaced to the parent
// (spec 002 §3, Q6) — pinned here as the contract, mirrored by taskTextCap.
const taskCap = 50 << 10

func rosterOf(names ...string) []tools.Subagent {
	out := make([]tools.Subagent, len(names))
	for i, n := range names {
		out[i] = tools.Subagent{Name: n, Description: "the " + n + " job"}
	}
	return out
}

// The teaching description is generated from the roster: the model only
// ever sees names that can run, and the schema teaches {name, prompt}.
func TestTaskDescribesRoster(t *testing.T) {
	tool := tools.NewTask(func(context.Context, string, string) (tools.TaskResult, error) {
		return tools.TaskResult{}, nil
	}, rosterOf("scout", "worker"))

	name, raw := tool.Def()
	if name != "task" {
		t.Fatalf("tool name is %q, want task", name)
	}
	var schema struct {
		Description string                     `json:"description"`
		Type        string                     `json:"type"`
		Properties  map[string]json.RawMessage `json:"properties"`
		Required    []string                   `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	if schema.Type != "object" {
		t.Errorf("schema type is %q, want object", schema.Type)
	}
	for _, field := range []string{"name", "prompt"} {
		if _, ok := schema.Properties[field]; !ok {
			t.Errorf("schema properties lack %q", field)
		}
	}
	if len(schema.Required) != 2 || schema.Required[0] != "name" || schema.Required[1] != "prompt" {
		t.Errorf("schema required is %v, want [name prompt]", schema.Required)
	}
	for _, s := range rosterOf("scout", "worker") {
		line := "- " + s.Name + ": " + s.Description
		if !strings.Contains(schema.Description, line) {
			t.Errorf("description lacks the roster line %q:\n%s", line, schema.Description)
		}
	}
	if !strings.Contains(schema.Description, "own fresh context") {
		t.Error("description does not teach that the child sees nothing of the conversation")
	}
}

func TestTaskValidatesArguments(t *testing.T) {
	ran := false
	tool := tools.NewTask(func(context.Context, string, string) (tools.TaskResult, error) {
		ran = true
		return tools.TaskResult{Text: "ran"}, nil
	}, rosterOf("scout"))

	tests := []struct {
		name string
		args string
		want string
	}{
		{"missing name", `{}`, "name is required"},
		{"blank name", `{"name": "  ", "prompt": "go"}`, "name is required"},
		{"missing prompt", `{"name": "scout"}`, "prompt is required"},
		{"blank prompt", `{"name": "scout", "prompt": " \t "}`, "prompt is required"},
		{"malformed JSON", `{nope`, "arguments must be a JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := call(t, tool, tt.args); !strings.Contains(got, tt.want) {
				t.Fatalf("result %q does not name the problem (%q)", got, tt.want)
			}
		})
	}
	if ran {
		t.Error("the TaskFunc ran on an invalid call, want refusal before spawn")
	}
}

// The result composition: the child's final text plus the usage line,
// errors mapped into the plain-language error vocabulary (§2.3).
func TestTaskComposesResult(t *testing.T) {
	tests := []struct {
		name string
		res  tools.TaskResult
		err  error
		want string
	}{
		{
			name: "text with usage",
			res:  tools.TaskResult{Text: "the answer", Usage: "5 in / 2 out tokens"},
			want: "the answer\n\n[subagent usage: 5 in / 2 out tokens]",
		},
		{
			name: "text without usage",
			res:  tools.TaskResult{Text: "bare"},
			want: "bare",
		},
		{
			name: "failure",
			res:  tools.TaskResult{},
			err:  errors.New("the child died mid-round"),
			want: `error: subagent "scout" failed: the child died mid-round`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := tools.NewTask(func(_ context.Context, name, prompt string) (tools.TaskResult, error) {
				if name != "scout" || prompt != "the whole task" {
					t.Errorf("TaskFunc got (%q, %q), want the call's name and prompt verbatim", name, prompt)
				}
				return tt.res, tt.err
			}, rosterOf("scout"))
			if got := call(t, tool, `{"name": "scout", "prompt": "the whole task"}`); got != tt.want {
				t.Fatalf("result is %q, want %q", got, tt.want)
			}
		})
	}
}

// The cap (Q6): a runaway child cannot blow the parent's window — the
// oversized text is cut at the cap with the truncation named, and text
// under the cap rides whole.
func TestTaskCapsOversizedResult(t *testing.T) {
	tests := []struct {
		name string
		size int
		cut  bool
	}{
		{"under the cap", 1024, false},
		{"over the cap", taskCap + 4096, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := tools.NewTask(func(context.Context, string, string) (tools.TaskResult, error) {
				return tools.TaskResult{Text: strings.Repeat("a", tt.size), Usage: "1 in / 1 out tokens"}, nil
			}, rosterOf("scout"))
			got := call(t, tool, `{"name": "scout", "prompt": "recite"}`)
			if marker := "[truncated at the result cap"; strings.Contains(got, marker) != tt.cut {
				t.Fatalf("truncation marker present is %v, want %v", strings.Contains(got, marker), tt.cut)
			}
			if idx := strings.Index(got, "\n[truncated"); tt.cut {
				if idx != taskCap {
					t.Fatalf("text was cut at %d bytes, want the %d cap", idx, taskCap)
				}
			} else if idx != -1 {
				t.Fatalf("uncapped result contains %q", "\n[truncated")
			}
			if !strings.HasSuffix(got, "[subagent usage: 1 in / 1 out tokens]") {
				t.Errorf("result lost the usage line past the cap (len %d, cut %v)", len(got), tt.cut)
			}
		})
	}
}
