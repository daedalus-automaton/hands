package tools

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// The task tool (spec 002, §6 step 2): the parent's one door to a child
// round. It depends on the narrow TaskFunc only — never on the child-loop
// machinery — so the tools package stays decoupled and the child registry
// is simply built without this tool: the omission is the recursion bar.

// taskTextCap is the size cap on the child text surfaced to the parent
// (spec 002 §3, Q6): a runaway child cannot blow the parent's window; the
// full text lives in the child round.
const taskTextCap = 50 << 10

// TaskResult is what a spawned child reports to the task tool (§3): the
// final answer plus the one-line usage summary.
type TaskResult struct {
	Text  string
	Usage string
}

// TaskFunc spawns one child round to its terminal: name selects the
// registered subagent, prompt is the child's full, self-contained task.
// It blocks until the child reaches a terminal — the parent's tool call is
// the synchronization point (Q2: one in-flight child).
type TaskFunc func(ctx context.Context, name, prompt string) (TaskResult, error)

// Subagent is one roster entry of the task tool's teaching description.
type Subagent struct {
	Name        string
	Description string
}

// NewTask builds the parent-facing task tool. The roster is the registered
// subagents — the description is generated from it, so the model only ever
// sees names that can run.
func NewTask(fn TaskFunc, roster []Subagent) Tool {
	var desc strings.Builder
	desc.WriteString("Delegate a self-contained task to a registered subagent and get its final answer. The child runs with its own fresh context — it sees nothing of this conversation, so the prompt carries the whole task. Registered subagents:")
	for _, s := range roster {
		desc.WriteString("\n- " + s.Name + ": " + s.Description)
	}
	raw, _ := json.Marshal(desc.String()) // a string never fails to marshal
	schema := `{
  "description": ` + string(raw) + `,
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "Which subagent to run — one of the registered names."},
    "prompt": {"type": "string", "description": "The child's whole task, self-contained: goals, constraints, and what to report back."}
  },
  "required": ["name", "prompt"]
}`
	return taskTool{fn: fn, schema: json.RawMessage(schema)}
}

type taskTool struct {
	fn     TaskFunc
	schema json.RawMessage
}

func (t taskTool) Def() (string, json.RawMessage) { return "task", t.schema }

type taskArgs struct {
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
}

func (t taskTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[taskArgs](args)
	if !ok {
		return `error: arguments must be a JSON object like {"name": "scout", "prompt": "map the auth flow and report entry points"}`
	}
	if strings.TrimSpace(a.Name) == "" {
		return "error: name is required — one of the registered subagents"
	}
	if strings.TrimSpace(a.Prompt) == "" {
		return "error: prompt is required — the child starts with no context of its own, so the prompt carries the whole task"
	}
	res, err := t.fn(ctx, a.Name, a.Prompt)
	if err != nil {
		return "error: subagent " + strconv.Quote(a.Name) + " failed: " + err.Error()
	}
	out := res.Text
	if len(out) > taskTextCap {
		out = string(cutUTF8(out, taskTextCap)) + "\n[truncated at the result cap — the child's full text lives in its session]"
	}
	if res.Usage != "" {
		out += "\n\n[subagent usage: " + res.Usage + "]"
	}
	return out
}
