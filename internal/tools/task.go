package tools

import (
	"context"
	"encoding/json"
	"fmt"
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

// taskMaxDelegates is the bound on one call's parallel fan-out: at most
// eight children per task call (the runner runs at most four at a time).
// A pinned constant, not config.
const taskMaxDelegates = 8

// TaskResult is what one spawned child reports to the task tool (§3): the
// final answer, the one-line usage summary, and the child's failure when
// it died — inside a parallel call a failed child is its own error
// section, not a failed call.
type TaskResult struct {
	Text  string
	Usage string
	Err   error
}

// TaskSpec is one delegation inside a task call: the registered subagent
// to run and the child's whole, self-contained task.
type TaskSpec struct {
	Name   string
	Prompt string
}

// TaskFunc spawns child rounds to their terminals: each spec's name selects
// the registered subagent, each prompt is that child's full task. It
// returns exactly one result per spec, in the request's order, and blocks
// until every child reaches a terminal — the parent's tool call is the
// synchronization point.
type TaskFunc func(ctx context.Context, specs []TaskSpec) ([]TaskResult, error)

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
	desc.WriteString("Delegate a self-contained task to a registered subagent and get its final answer. The child runs with its own fresh context — it sees nothing of this conversation, so the prompt carries the whole task. To run several at once, pass tasks instead — an array of {name, prompt}, at most 8 — and the result comes back as one section per task, in request order. Registered subagents:")
	for _, s := range roster {
		desc.WriteString("\n- " + s.Name + ": " + s.Description)
	}
	raw, _ := json.Marshal(desc.String()) // a string never fails to marshal
	schema := `{
  "description": ` + string(raw) + `,
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "Which subagent to run — one of the registered names. The single-call form: give prompt too, and leave tasks unset."},
    "prompt": {"type": "string", "description": "The child's whole task, self-contained: goals, constraints, and what to report back."},
    "tasks": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "description": "The parallel form: run up to 8 subagents at once and read one result section per task, in request order. Either this or name/prompt — never both.",
      "items": {
        "type": "object",
        "required": ["name", "prompt"],
        "properties": {
          "name": {"type": "string", "description": "Which subagent to run — one of the registered names."},
          "prompt": {"type": "string", "description": "That child's whole task, self-contained: goals, constraints, and what to report back."}
        }
      }
    }
  }
}`
	return taskTool{fn: fn, schema: json.RawMessage(schema)}
}

type taskTool struct {
	fn     TaskFunc
	schema json.RawMessage
}

func (t taskTool) Def() (string, json.RawMessage) { return "task", t.schema }

type taskArgs struct {
	Name   string        `json:"name"`
	Prompt string        `json:"prompt"`
	Tasks  []taskSpecArg `json:"tasks"`
}

type taskSpecArg struct {
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
}

func (t taskTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[taskArgs](args)
	if !ok {
		return `error: arguments must be a JSON object like {"name": "scout", "prompt": "map the auth flow and report entry points"}`
	}
	if a.Tasks == nil {
		// The single-call form: one delegation, validated and rendered
		// exactly as before the parallel form existed.
		return t.callSingle(ctx, a)
	}
	specs, errMsg := parallelSpecs(a)
	if errMsg != "" {
		return errMsg
	}
	return t.run(ctx, specs, false)
}

// callSingle validates the single-call form and runs its one delegation:
// the name and prompt are both required, since the child starts with no
// context of its own and the prompt carries the whole task.
func (t taskTool) callSingle(ctx context.Context, a taskArgs) string {
	if strings.TrimSpace(a.Name) == "" {
		return "error: name is required — one of the registered subagents"
	}
	if strings.TrimSpace(a.Prompt) == "" {
		return "error: prompt is required — the child starts with no context of its own, so the prompt carries the whole task"
	}
	return t.run(ctx, []TaskSpec{{Name: a.Name, Prompt: a.Prompt}}, true)
}

// parallelSpecs validates the parallel form and folds it into specs: one
// form only, at least one and at most taskMaxDelegates entries, and every
// entry carrying both a name and a prompt. A non-empty message is the
// call's refusal, verbatim.
func parallelSpecs(a taskArgs) ([]TaskSpec, string) {
	if a.Name != "" || a.Prompt != "" {
		return nil, `error: pass one form — either {"name", "prompt"} for a single delegation or "tasks" for a parallel fan-out, not both`
	}
	if len(a.Tasks) == 0 {
		return nil, `error: tasks is empty — list at least one {"name", "prompt"} entry, or use the single {"name", "prompt"} form`
	}
	if len(a.Tasks) > taskMaxDelegates {
		return nil, fmt.Sprintf("error: tasks takes at most %d entries, got %d", taskMaxDelegates, len(a.Tasks))
	}
	specs := make([]TaskSpec, len(a.Tasks))
	for i, ts := range a.Tasks {
		if msg := specArgError(i, ts); msg != "" {
			return nil, msg
		}
		specs[i] = TaskSpec{Name: ts.Name, Prompt: ts.Prompt}
	}
	return specs, ""
}

// specArgError is one parallel entry's missing-field refusal, naming the
// entry's index; empty means the entry is well-formed.
func specArgError(i int, ts taskSpecArg) string {
	if strings.TrimSpace(ts.Name) == "" {
		return fmt.Sprintf("error: tasks[%d]: name is required — one of the registered subagents", i)
	}
	if strings.TrimSpace(ts.Prompt) == "" {
		return fmt.Sprintf("error: tasks[%d]: prompt is required — the child starts with no context of its own, so the prompt carries the whole task", i)
	}
	return ""
}

// run fans the specs out through the TaskFunc and renders the result: the
// single form keeps the bare answer-plus-usage shape; the parallel form
// renders one section per spec in request order — sections the parent
// model can map back to its own call intent.
func (t taskTool) run(ctx context.Context, specs []TaskSpec, single bool) string {
	results, err := t.fn(ctx, specs)
	if err != nil {
		return "error: task call failed: " + err.Error()
	}
	if len(results) != len(specs) {
		return fmt.Sprintf("error: task call returned %d results for %d tasks", len(results), len(specs))
	}
	if single {
		return renderChild(specs[0].Name, results[0])
	}
	sections := make([]string, len(specs))
	for i, spec := range specs {
		sections[i] = fmt.Sprintf("== task %d: %s ==\n%s", i+1, spec.Name, renderChild(spec.Name, results[i]))
	}
	return strings.Join(sections, "\n\n")
}

// renderChild is one child's body: the capped text plus the usage line, or
// the child's failure — with whatever usage it already spent — as its own
// error section (Q4: a failed child never fails its siblings).
func renderChild(name string, res TaskResult) string {
	if res.Err != nil {
		out := "error: subagent " + strconv.Quote(name) + " failed: " + res.Err.Error()
		if res.Usage != "" {
			out += "\n\n[subagent usage: " + res.Usage + "]"
		}
		return out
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
