# hands — usage

hands is consumed by linking the Go module and calling `loop.Run` in-process (typed request and events from the top-level `protocol` package — the embedder-facing stability contract), or by driving the standalone `hands` CLI. Both faces run the same conversation loop; the CLI is the product face and the probe.

## Module face

```go
term, err := loop.Run(ctx, provider, store, toolSet, protocol.Request{...}, loop.Knobs{...}, func(ev protocol.Event) { ... })
```

- `protocol.Request` carries the round: caller-minted `RoundID`, `Session` (empty = fresh conversation, otherwise the UUID from a previous round's `started` event), `Worktree` (the jail root, resolved by you), `Prompt`, `System` additions, the `Delivery` spec (tool name + JSON schema), and `Budget` caps (USD cents, tokens, tool calls, wall clock; zero = configured default, never unlimited).
- `loop.Knobs` carries the configured defaults: `WarnFrac` (budget warning threshold, default 0.70), `DefaultUSDCents` (the `run.budget_usd_cents` value), and `Imports` (the `context.import` list for system assembly).
- `loop.Run` returns the round's one terminal event — `delivered` or `partial` with a nil error, `failed` with a classified error (`errors.Is` against the `protocol.Err*` sentinels). Every fact of the round arrives through the emit callback: `started` (session UUID first, so you can record it before completion), `tool_call`, `tool_result` (truncated), `usage`, `note`, `warning`, and exactly one terminal event last.
- Sessions persist in `~/.config/hands/hands.db` (SQLite, WAL): every completed message INSERTs on arrival, a resume replays the rows, and failed rounds land there too. Passing the same `Session` UUID after a crash or a restart rebuilds the conversation — recovery is replay, never forensics (§5.3).
- The tool set comes from `tools.New(worktree, delivery, skillsDirs...)`: `list`, `read`, `grep`, `glob`, `note`, `edit`, `write`, `webfetch`, and the delivery tool, all jailed to the worktree (§2.3). The optional extra roots open the skills directories to the `read` path only.
- Budgets brake independently: at 70% of any cap a warning rides the next tool result and the event stream; an exceeded cap flips the round into a closing phase — delivery tool only, forced call, fresh 60s window on a non-cancellable context — and the round ends `partial` with the brake named, or `failed` if nothing delivers. A USD cap only counts when a cost figure exists (`cost_source` says which); a tokens-only provider leaves the money brake dormant and the token/call/wall brakes carry the round.
- Loop deaths are declared: `killed` (your context cancelled), `livelock` (the same successful call three times in a row), `no-delivery` (two consecutive turns without a tool call), `stuck` (stream silent for 2 minutes), `delivery-invalid` (the payload violated the schema twice — the first violation earns one free correction round), `context-window` (the preflight refused an oversized prompt), plus the provider taxonomy (`terminal`, `retriable`, `api-exhausted`).

## CLI

```text
hands round [-f prompt.md] [--format text|json] [prompt words...]
hands resume <uuid> [-f prompt.md] [--format text|json] [prompt words...]
hands export <uuid>
hands sessions
hands config init
```

- `hands round` runs one round with the process's working directory as the worktree — called from a folder, hands reads that folder (§2.3). The prompt comes from `-f` or the remaining words. Exit code 0 on `delivered`/`partial`, 1 on `failed`.
- `hands resume <uuid>` continues a stored session in a new process; the model sees the full replayed history.
- Text mode (default) prints readable progress to stderr — session token, tool calls and results, usage, warnings — and the delivery payload as indented JSON on stdout. `--format json` writes the exact `protocol.Event` stream to stdout, one JSON object per line, and nothing else on stdout (D9).
- `hands export <uuid>` prints the session's store rows as JSONL — the grep/probe lens over the durable truth (§2.2).
- `hands sessions` lists stored sessions, newest first, with message counts.
- `hands config init` writes the default `~/.config/hands/config.yaml`; it refuses to overwrite an existing file.

## Configuration

`~/.config/hands/config.yaml` — provider-only (§4): `provider.type` (`anthropic` | `openai`, required), `url` (the endpoint base — a value already naming the full path, e.g. an OpenAI-compatible `…/v4/chat/completions`, is used verbatim), `key`, `model`, `timeout_ms`, `context_tokens` (the window-preflight sizing knob, default 200000), `max_output_tokens`, `thinking`. Plus `context.import` (CLI names whose global context embeds read-only — `claude` today) and `run` (`budget_usd_cents`, `warn_frac`). Unknown fields anywhere are load errors. Credentials can also ride per-request for module consumers (D2); the CLI takes them from this file.

## Context and skills

- `~/.config/hands/context/*.md` — operator-authored global context, embedded in every round.
- `<worktree>/.hands/HANDS.md` and `<worktree>/.hands/context/*.md` — project-authored local context.
- `~/.config/hands/skills/` and `<worktree>/.hands/skills/` — skills: named markdown files whose first heading is the description. The system prompt carries only the index; the model fetches a body with `read` (skill files may use their absolute path — the only absolute paths the read path accepts).
- Assembly order is fixed and cache-stable (§2.9): harness rules → environment → global context → local context → imported CLI context → caller system additions → skills index → repo map. The system prompt assembles once per `loop.Run` and stays byte-identical for the round.
- Unattended by design: hands never asks for permission mid-round. The path jail confines what tools may touch; it does not sandbox — wrap hands in your own isolation layer (§2.3).

## Still to come

- `hands serve` — the WebSocket transport over the unix socket (§5.1): TODO.
