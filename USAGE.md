# hands — usage

hands is consumed by linking the Go module and calling `Run` in-process from the top-level `hands` package — the embedder's public face, forwarding to the internal loop (typed request and events from the `protocol` package, the stability contract) — or by driving the standalone `hands` CLI. Both faces run the same conversation loop; the CLI is the product face and the probe.

## Module face

```go
term, err := hands.Run(ctx, provider, store, toolSet, protocol.Request{...}, hands.Knobs{...}, func(ev protocol.Event) { ... })
```

- The `hands` package is the only surface an external module can link: Go's `internal` rule bars everything beneath `internal/`, so the façade aliases every type an embedder names (`hands.Provider`, `hands.SessionStore`, `hands.Tools`, `hands.Knobs`, `hands.Store`, `hands.Server`) and forwards the constructors — `hands.NewProvider(cfg, prices)`, `hands.OpenStore(path)`, `hands.DefaultStorePath()`, `hands.NewTools(worktree, delivery, skillsDirs...)`, `hands.NewServer(ctx, p, store, knobs)`, `hands.Listen()`, `hands.SocketPath()`.

- `protocol.Request` carries the round: caller-minted `RoundID`, `Session` (empty = fresh conversation, otherwise the UUID from a previous round's `started` event), `Worktree` (the jail root, resolved by you), `Prompt`, `System` additions, the `Delivery` spec (tool name + JSON schema), and `Budget.MaxTokens` — the one cap, opt-in; unset means unlimited. Optionally `RecoveryModel` names the recovery seat's model (see the seat bullet below).
- `hands.Knobs` carries the configured defaults: `WarnFrac` (budget warning threshold, default 0.70) and `Imports` (the `context.import` list for system assembly). `Seat` — a `(model string) (Provider, error)` factory — is the recovery seat's wiring; nil (the zero value) means no seat and the historical reminder path runs.
- `hands.Run` returns the round's one terminal event — `delivered` or `partial` with a nil error, `failed` with a classified error (`errors.Is` against the `protocol.Err*` sentinels). Every fact of the round arrives through the emit callback: `started` (session UUID first, so you can record it before completion), `tool_call`, `tool_result` (truncated), `text` (a settled assistant turn's reply, verbatim and uncapped — the round's model output as the model wrote it), `usage`, `note`, `warning`, and exactly one terminal event last. The round's caller-visible output is the deliver payload plus these per-turn `text` events; the deliver `summary` alone is not the round's output.
- Sessions persist in `~/.config/hands/hands.db` (SQLite, WAL): every completed message INSERTs on arrival, a resume replays the rows, and failed rounds land there too. Passing the same `Session` UUID after a crash or a restart rebuilds the conversation — recovery is replay, never forensics (§5.3).
- The tool set comes from `tools.New(worktree, delivery, skillsDirs...)`: `list`, `read`, `grep`, `glob`, `note`, `edit`, `write`, `webfetch`, and the delivery tool, all jailed to the worktree (§2.3). The optional extra roots open the skills directories to the `read` path only.
- Budget: the token cap is the only brake, and only when you set it — at 70% of the cap a warning rides the next tool result and the event stream; the exceeded cap flips the round into a closing phase — delivery tool only, forced call, non-cancellable context, the 60s delivery window armed at the closing turn's first content-bearing stream event — and the round ends `partial` with the brake named, or `failed` if nothing delivers. With no cap set the round is unbounded: bounding a round in time or money is your policy, not hands's.
- The recovery seat (optional): a reply with no tool call strands its content in the store and rides a reminder toward the `no-delivery` strike terminal — re-decoding on the same model cannot change that outcome, because the decode reproduces its own answer. When you set `Request.RecoveryModel` and wire `Knobs.Seat`, the first strike whose reply carries real content — 200+ trimmed runes once repeated lines and sentences are collapsed, so a greedy loop cannot dress itself up to the floor — is re-asked on that different model instead: the seat gets the stranded reply as its whole conversation with the delivery tool forced, its transcribed payload passes the same argument normalization and schema validation as a delivery call, and the round ends `delivered` — a braked round ends `partial`, accepting violations with a declared warning, like any closing delivery. The seat's exchange is ephemeral — no store rows, no budget — and it earns one attempt per no-tool-call streak, not per round: strikes reset when tool calls resume, so a later streak earns a fresh attempt. The strike terminal itself never moves: an unreachable or unusable seat announces a warning and the historical reminder runs verbatim (an unwired seat is simply absent — `Knobs.Seat` nil runs the historical path with no events of its own), and the second consecutive no-tool-call turn always fails `no-delivery` with unchanged wording. A caller kill that lands inside the seat's round-trip still fails declared `killed`.
- Loop deaths are declared: `killed` (your context cancelled), `livelock` (the same successful call three times in a row), `stalled` (ten tool calls in a row all failed without a success), `no-delivery` (two consecutive turns without a tool call), `stuck` (stream silent for 20 minutes), `delivery-invalid` (the payload violated the schema twice — the first violation earns one free correction round), `context-window` (the preflight refused an oversized prompt), plus the provider taxonomy (`terminal`, `retriable`, `api-exhausted`).

## CLI

```text
hands round [-f prompt.md] [--format text|json] [prompt words...]
hands resume <uuid> [-f prompt.md] [--format text|json] [prompt words...]
hands export <uuid>
hands sessions
hands serve
hands config init
```

- `hands round` runs one round with the process's working directory as the worktree — called from a folder, hands reads that folder (§2.3). The prompt comes from the remaining words, `-f`, or piped stdin (read only when piped, never a TTY); the words and `-f` together are a usage error. `--recovery-model` names the recovery seat's model (empty, the default, leaves the seat off; the seat's provider is built from the same provider config with that model in place — see the module face's recovery-seat bullet). Exit code 0 on `delivered`/`partial`, 1 on `failed`.
- `hands resume <uuid>` continues a stored session in a new process; the prompt rides the same three channels as `round`, and the model sees the full replayed history.
- Text mode (default) prints readable progress to stderr — session token, tool calls and results, usage, warnings — and the delivery payload as indented JSON on stdout. `--format json` writes the exact `protocol.Event` stream to stdout, one JSON object per line, and nothing else on stdout (D9).
- `hands export <uuid>` prints the session's store rows as JSONL — the grep/probe lens over the durable truth (§2.2).
- `hands sessions` lists stored sessions, newest first, with message counts.
- `hands config init` writes the default `~/.config/hands/config.yaml`; it refuses to overwrite an existing file.

## Serve (WebSocket transport)

`hands serve` hosts the same loop behind a WebSocket transport for process-separated consumers (§5.1, R9/R10). It listens on the hardcoded unix socket `~/.config/hands/hands.sock`, created with mode 0600 — the socket's filesystem permissions are the auth: no token, no TCP. A second serve on a socket a live process still answers refuses to start; a stale socket from a dead process is replaced. One connection carries both directions as JSON envelope frames; the event inside is the exact `protocol.Event` the CLI's `--format json` face speaks (D9), with `round_id` and `seq` riding in the event itself.

Caller → hands frames (the envelope is versioned: `v` names the caller's version and may be omitted, meaning the pre-versioning shape; a frame naming a version newer than the server speaks is refused with a connection-local `failed` event):

```json
{"op":"start","request":{...protocol.Request...}}
{"op":"cancel","round_id":"r1"}
{"op":"attach","round_id":"r1","after_seq":4}
```

- `start` runs one round on the connection that sent it and streams its events from the first. `round_id` is caller-minted and cannot be reused within the serve process's lifetime — a round's buffer is the attach key (§5.3). The request may name `recovery_model`: `hands serve` wires the seat factory from its provider config, so serve callers get the same recovery-seat behavior as the module face.
- `cancel` cooperatively kills a live round; the round's own `failed` terminal is the answer (the vocabulary has no ack frames). Canceling a finished round is a silent no-op.
- `attach` re-rides a round from a cursor: it replays every buffered event with `seq > after_seq` (omitted or `-1` = from the first), then rides live. The newest 64 finished rounds keep their in-memory buffers, terminal included, so a late attach gets the whole round; older buffers are evicted to keep a live daemon's memory bounded, and attaching to an evicted round answers "buffer no longer kept" — itself remembered only for the newest 64 evicted rounds, so an id evicted from even that answers "no such round" — re-drive through the session UUID (`session` on a new `start`) instead, the same path a serve restart sends you down (§5.3).

Hands → caller frames: `{"op":"event","event":{...protocol.Event...}}` — exactly one terminal event last, as everywhere.

- Backpressure never blocks a round: each connection has its own bounded outbound queue, and a consumer that falls too far behind is disconnected — it reattaches with its cursor to receive the gap.
- Control-plane mistakes — unknown round, cursor past the round's end, reused or missing `round_id`, unknown op, an unparseable frame — arrive as connection-local `failed` events with `seq` `-1`; they are never buffered into a round's history.
- Liveness is two layers: WebSocket ping/pong per connection (a missed pong drops the connection), stream-silence per round unchanged (§2.8).
- Shutdown on SIGINT/SIGTERM cancels live rounds through their terminal events and waits for them — a braked round runs out its own closing window — then flushes every connected rider's queue (bounded: a rider that cannot read within the grace loses its tail and reattaches for the gap) before dropping the connections and removing the socket; sessions persist in `hands.db`, so callers resume by UUID (§5.3).

## Configuration

`~/.config/hands/config.yaml` — provider-only (§4): `provider.type` (`anthropic` | `openai`, required), `url` (the endpoint base — a value already naming the full path, e.g. an OpenAI-compatible `…/v4/chat/completions`, is used verbatim), `key`, `model`, `timeout_ms` (the per-read idle on a silent response body; unset = unlimited — a slow prefill may run as long as the engine needs, and event liveness is the round's stream-silence watchdog — while dial, the request write, and the header wait stay bounded by their own constant), `context_tokens` (the window-preflight sizing knob, default 200000), `max_output_tokens`, `thinking`, plus the openai-face thinking knobs `reasoning_effort` (`low|medium|high|""`), `enable_thinking` (`true|false`, unset omits the field), and `chat_template_kwargs` (a map merged verbatim into the request body — the vLLM spelling, e.g. `enable_thinking: false`; refused when `type` is `anthropic`). `hands round` overrides them per call: `--reasoning-effort`, `--enable-thinking`, `--chat-template-kwarg k=v` (repeatable). Plus `context.import` (CLI names whose global context embeds read-only — `claude` today) and `run` (`warn_frac`). Unknown fields anywhere are load errors. Credentials can also ride per-request for module consumers (D2); the CLI takes them from this file.

The §3.4 price table (`cost_source: price_table`) is an embedder capability — `hands.NewProvider`'s second argument; the CLI passes nil and runs `tokens_only` or `reported`. Set `HANDS_LOG=debug` for an operational stderr log at the seams the event stream cannot see (wire retries, the serve lifecycle); unset, hands logs nothing.

## Context and skills

- `~/.config/hands/context/*.md` — operator-authored global context, embedded in every round.
- `<worktree>/.hands/HANDS.md` and `<worktree>/.hands/context/*.md` — project-authored local context.
- `~/.config/hands/skills/` and `<worktree>/.hands/skills/` — skills: named markdown files whose first heading is the description. The system prompt carries only the index; the model fetches a body with `read` (skill files may use their absolute path — the only absolute paths the read path accepts).
- Assembly order is fixed and cache-stable (§2.9): harness rules → environment → global context → local context → imported CLI context → caller system additions → skills index → repo map. The system prompt assembles once per `hands.Run` and stays byte-identical for the round.
- Unattended by design: hands never asks for permission mid-round. The path jail confines what tools may touch; it does not sandbox — wrap hands in your own isolation layer (§2.3).
