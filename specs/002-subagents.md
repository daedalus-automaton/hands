# 002 — subagents

Status: design — Q&A resolved (§4, §7.3), execution-ready (§6, §7.4). Research prebuild statements (opencode, pi) live in `~/Projects/tasks/hands/subagents.md` and are not re-derived here.

## TL;DR — the approach

- A parent loop calls a `task` tool (`{name, prompt}`) and hands spawns a **child loop in a goroutine** — in-process, own context window, own `internal/context` assembly, own provider SSE stream (opencode's model; pi's subprocesses are barred by R7).
- **One in-flight child** (sequential v1): the tool blocks on the child's typed `Result{Text, Usage, Err}` over a channel — event-loop purity preserved, loop untouched.
- Subagents are **registered in Go** by the embedding consumer; no config, no markdown discovery, no trust surface.
- **Hard recursion bar**: child tool registries are built without the `task` tool — an omission, not a check.
- Child rounds are **ordinary rounds** with a nullable `parent_round_id` column — gapless seq, attach/resume/export for free; full child trace lives there, the parent sees one size-capped (50 KB) tool result plus usage.
- Child gets its **own budget** from config defaults; cancellation is a `context.Context` cascade from the parent round — no new frames, no protocol change, R10 untouched.
- **MCP tools (§7) are just more tool calls**: a tools-only MCP client feeds external tools into the same registry — hands never execs (stdio servers ride consumer-owned pipes), no config schema, prefix-named, refusals via the existing vocabulary.

## 1. Feature

A parent hands loop can delegate scoped, self-contained work to a child agent loop: a new `task` tool call spawns a child loop running in its own goroutine with its own context window (no parent history), its own `internal/context` assembly, and its own provider SSE stream. The child runs to a terminal event and returns one typed result message over a channel to the parent's tool call; the parent sees a single tool result (final text + usage). The child is an ordinary hands round — persisted, gapless `seq`, replayable via §5.1 `attach`, resumable/exportable like any other session. Recursion is hard-barred: the child's tool registry simply omits the `task` tool. Cancelling a parent round cascades to its children through `context.Context`; no new frames or protocol surface.

This is opencode's in-process session model, realized with the Go runtime; pi's subprocess model is structurally barred in-hands (R7: no exec anywhere, and hands is an embedded library per §5).

## 2. File map (new feature — files to create/change)

- `internal/subagents/subagents.go` (new): the `Registry` (ordered set of subagent definitions: name, description, prompt additions, tool allowlist, model override) and the `Runner` that constructs a child loop and runs it in a goroutine, returning a typed `Result{Text, Usage, Err}`.
- `internal/tools/task.go` (new): the parent-facing `task` tool (`{name, prompt}`), description generated from the registry. It receives a narrow `TaskFunc` — it never imports `internal/loop`, so no import cycle; the composition root (`cmd/hands`) wires `TaskFunc` to the `Runner`.
- `internal/loop/loop.go` (change): accept an optional extra tool (the task tool) at construction; otherwise untouched — the child is a plain second loop instance, not a loop feature.
- `internal/session` (change): nullable `parent_round_id` column so a child round links to the spawning parent round; one migration. No other store change — child rounds are ordinary rows.
- `internal/tools` (change): registry gains a per-loop tool-allowlist so a child can be scoped (read-only scout vs. write-capable worker) with the existing closed refusal vocabulary for denied tools.

## 3. Decided

- **Process model: goroutine, not subprocess.** R7 bars exec; the child loop runs in its own goroutine and reports via channel, satisfying the house rule that background workers never mutate shared state directly.
- **Cancellation: `context.Context` cascade only.** The child context derives from the parent round's context; `cancel(round_id)` (§5.1) kills the tree. No child-addressable cancel frame, no protocol change — YAGNI until a consumer needs to kill one child of many.
- **Child rounds are ordinary rounds.** Own `round_id`, own gapless `seq`, so §5.1 `attach`/resume/export work with zero new machinery.
- **Single result surfacing.** The parent transcript gains exactly one tool-result message per child (final text + usage). Child WireEvents never stream into the parent transcript; the parent context stays lean and the full trace lives in the child round.

## 4. Open gaps — Q&A round 1

### Q1: Where are subagents defined?

hands is an embedded library (§5); the question is whether subagent rosters live in Go code, config.yaml, or markdown files (the opencode/pi frontmatter style).

Options:
- A: Go API registry — the embedding consumer registers subagents programmatically at the composition root; hands core ships none.
- B: config.yaml section — declarative roster in the existing strict-decoding config; new schema + validation surface.
- C: markdown files with frontmatter in a discovered directory — drop-in authoring like opencode/pi; adds file discovery, parsing, and an untrusted-repo security surface (pi needed opt-in + confirmation for project-local agents).

Recommendation: A — no config schema, no discovery, no trust surface; hands core stays a library and the CLI can later add one or two built-ins if a real use appears. Trade-off: no markdown drop-in authoring; that is a consumer convenience, not a core need (YAGNI).

- Answer: A — the trio confirms it: no new permanent surfaces to carry forever (stability), a compile-checked roster that cannot drift from code (quality), nothing to discover, validate, or gate on trust at load time (experience).

### Q2: Execution model — sequential or parallel children?

The loop today executes tool calls one at a time. Goroutines make concurrency possible; the question is whether the parent may hold multiple in-flight children.

Options:
- A: sequential v1 — at most one in-flight child; the task tool spawns the child goroutine and blocks on its result channel. Loop untouched; the goroutine + channel shape keeps event-loop purity and makes a later parallel upgrade local.
- B: parallel children — the parent loop must track multiple pending tool calls, match results by id, and render interleaved progress; a structural change to the loop's core contract.

Recommendation: A — the smallest diff that delivers the feature; parallelism is a loop restructure that no current use demands (YAGNI), and the channel-based shape does not paint us into it. Trade-off: multi-scout workflows run serialized (slower wall-clock) until B is ever justified.

- Answer: A — the trio confirms it: the loop's single-in-flight contract is never eroded and no interleaved-progress surface is added (stability); the parent transcript stays a clean, ordered record (quality); wall-clock serialization is the one cost, and it is bounded by child count (experience).

### Q3: Are child rounds persisted, and how are they linked?

pi discards child sessions; hands's store is already round-shaped. The question is persistence plus the parent↔child linkage schema.

Options:
- A: persist as ordinary rounds with a nullable `parent_round_id` column (one migration); children attach/resume/export like any round.
- B: ephemeral children (pi-style) — no store rows; nothing to migrate, but no forensics and the child's trace is unrecoverable.
- C: dedicated child-rounds table — parallel schema, duplicated replay logic; a second mechanism for no gain.

Recommendation: A — the store already handles everything, the linkage column is the whole diff, and cheap forensics is a long-run experience win. Trade-off: one migration and child rows accumulate (acceptable; sessions are prunable like any other).

- Answer: A — the trio confirms it: one nullable column, no second mechanism (stability); a child's full trace is recoverable and attachable years later, where ephemeral children destroy the evidence (experience, decisive); replay keeps using the one audited path (quality).

### Q4: Budget source for a child?

Each loop carries budgets and brakes. Does a child draw down the parent's remaining budget or get its own?

Options:
- A: own budget from config defaults — child cost is bounded independently; usage is returned in the tool result so the parent model sees what each child cost and can stop spawning.
- B: shared ledger — children draw down the parent's remaining budget; bounds total spend tightly but couples child failure modes (a brake tripping mid-child) into the parent and needs a synchronized ledger across goroutines.

Recommendation: A — sequential children + recursion bar + visible usage already bound total cost; a cross-goroutine shared ledger is new synchronization logic for a bound A achieves more simply. Trade-off: a runaway parent could serially overspend, mitigated by usage-in-result.

- Answer: A — the trio confirms it: no cross-goroutine synchronized ledger, no coupling between child brakes and parent state (stability); each child's cost signal is clean and per-child, not a moving share of a shrinking pool (quality); spend stays bounded per child with usage surfaced to the parent (experience).

### Q5: Recursion policy?

Options:
- A: hard bar — the child's tool registry omits `task`; no depth concept exists anywhere.
- B: configurable depth cap — new config surface, and the invariant "a task tool call never nests" erodes a little with every depth level used.

Recommendation: A — unambiguous forever, zero mechanism (an omission, not a check); opencode reaches the same place with an override and it is the one piece of its design worth copying verbatim. Trade-off: a child cannot delegate, which is exactly the point.

- Answer: A — the trio confirms it: the "a task tool call never nests" invariant holds with zero mechanism and cannot erode (stability); there is no depth setting to misconfigure or silently exceed (quality); no depth semantics to document or debug (experience).

### Q6: What exactly does the parent's tool result contain?

Options:
- A: final text + usage summary, capped size (pi caps at 50 KB); full trace lives in the child round.
- B: full child transcript inlined — no cap needed but floods the parent context window and doubles storage of every token the child produced.

Recommendation: A — the parent needs the answer and the cost, not the transcript; the cap keeps a runaway child from blowing the parent's window (long-run quality: the parent's context stays trustworthy). Trade-off: parent cannot cite child internals without attaching the child round — which it can.

- Answer: A — the trio confirms it: no transcript-inlining surface is added (stability); the parent's context window stays a trustworthy signal regardless of child size (quality, decisive); forensics on child internals go through `attach` on the child round, the already-audited lens (experience).

## 5. Invariant restatement

The mechanism adds no new invariant category: the child is a loop (not a special object), its rounds obey the D10 gapless-seq rules like any round, its goroutine delivers state only as typed messages over a channel (event-loop purity), R7 holds (the child is in-process — no exec anywhere), R10 holds (`hands serve` and the unix socket are untouched), and the task tool's refusals use the existing closed refusal vocabulary. Cancellation rides the existing `cancel(round_id)` frame via `context.Context` tree teardown; §5.1 gains no frames.

## 6. Execution-ready handoff

Ordered implementation steps:

1. Create `internal/subagents/subagents.go` — `Definition` (name, description, prompt additions, tool allowlist, optional model override), `Registry` (ordered, compile-registered by the embedding consumer), and `Runner`, which constructs a child loop from a definition and runs it in a goroutine, returning a typed `Result{Text, Usage, Err}` over a channel. The child context derives from the parent round's `context.Context`.
2. Create `internal/tools/task.go` — the `task` tool (`{name, prompt}`), description generated from the `Registry`. It depends on a narrow injected `TaskFunc`, never on `internal/loop` (no import cycle). The result is the child's final text plus usage, size-capped (50 KB, one shared constant). Child registries are built without the task tool — the recursion bar is this omission.
3. Change `internal/loop/loop.go` — accept an optional extra tool at construction. Nothing else in the loop changes; the child is a plain second loop instance.
4. Change `internal/session` — one migration adding a nullable `parent_round_id` column; the runner sets it on child rounds so a child is linked to the spawning parent round.
5. Change `internal/tools` — registry gains a per-loop tool allowlist so a child can be scoped (read-only scout vs. write-capable worker); denied tools refuse via the existing closed refusal vocabulary.
6. Wire `cmd/hands` — the composition root registers a `TaskFunc` that closes over the `Runner` and the loop constructor. No built-in roster ships in hands core.

Test surface for the follow-up sessions: existing store tests cover replay of ordinary rounds (a child round must pass them unchanged, including the new nullable column); the test-only session adds a round-trip test (spawn child → terminal result → child round attachable with `parent_round_id` set), a recursion-bar test (a child's tool registry has no `task`), a refusal test for allowlist-denied tools, a cancellation-cascade test (parent context cancel produces the child's terminal failure event), and a cap test (oversized child text is truncated in the tool result, full text in the child round).

Verification commands: `go build -o /dev/null ./...`, `go test ./...` (targeted: `go test ./internal/subagents/... ./internal/tools/... ./internal/session/... ./internal/loop/...`).

## 7. MCP tools — external tools as tool calls (added 2026-10-25)

### 7.1 Prior art (verified 2026-10-25)

- **opencode**: MCP servers are config-defined (`opencode.jsonc`, `mcp` key). Local servers run as **child processes over stdio** (opencode execs them); remote servers connect by URL over SSE/HTTP with `headers` or automatic OAuth (401 detection, dynamic client registration, token cache, `opencode mcp auth` CLI). MCP tools appear alongside built-ins **prefixed with the server name** (`mcp_<server>_<tool>`), with per-tool glob enable/disable (`tools` key) and a 30 s default call timeout. The docs warn that a server's tool descriptions alone can exceed the context limit.
- **pi**: the core stance was explicit refusal — "pi does not and will not support MCP … MCP servers are overkill" (Mario Zechner, Nov 2025). Secondary reporting (Oct 2026) says pi later shipped MCP in core anyway, reversing the stance under demand.
- **Go ecosystem**: the official `github.com/modelcontextprotocol/go-sdk` (with Google) reached v1.0.0 in late 2025, covering both clients and servers.

Sources: [opencode MCP docs](https://opencode.ai/docs/mcp-servers/), [Mario Zechner's pi post](https://mariozechner.at/posts/2025-11-30-pi-coding-agent), [modelcontextprotocol/go-sdk](https://github.com/modelcontextprotocol/go-sdk).

### 7.2 Decided (long-run trio)

- **An MCP tool is just another tool call.** MCP tools enter the existing `internal/tools` registry and interface — no second execution model, no new agent surface, no new provider face. The subagent work's per-loop tool allowlist scopes which rounds see which MCP tools for free.
- **R7 holds verbatim: hands never execs.** The MCP client is transport-agnostic: it speaks the protocol over an `io.Reader`/`io.Writer` pair (stdio) and over HTTP/SSE (remote). For local servers, the **embedding consumer owns the process** — the composition root execs the server and hands its pipes; the hands tree contains no exec anywhere.
- **Tools-only scope.** The client implements `tools/list` and `tools/call` — the stable core of the protocol. Resources, prompts, sampling, elicitation, roots: out of scope until a consumer demands one (YAGNI).
- **Definition surface is the Go API** — same trio answer as Q1: the consumer registers servers programmatically with an **explicit tool allowlist**. No config schema (stability), and the allowlist keeps tool descriptions from bloating the parent context — the failure opencode itself documents (quality/experience).
- **Naming and failure semantics**: tools are registered as `mcp_<server>_<tool>` (unambiguous provenance, collision-free with built-ins); a failed server means its tools are **absent from the registry, never stubs**; tool-call errors map into the existing typed error vocabulary and the closed refusal surface — no new error taxonomy.
- **No OAuth in core.** Remote auth is header-based at registration (consumer supplies credentials); the 401/OAuth/dynamic-registration machinery is a consumer concern. Call timeouts reuse the provider layer's bounded-timeout patterns.

### 7.3 Q&A round 2 — resolved

### Q7: Which MCP client implementation?

The client needs `tools/list` + `tools/call` over JSON-RPC. Build or depend?

Options:
- A: minimal stdlib client — hand-rolled JSON-RPC framing, tools-only, ~the same size as the provider layer's hand-rolled SSE parsing (phase 3 precedent).
- B: official `modelcontextprotocol/go-sdk` — full protocol coverage maintained upstream; v1.0.0 only since late 2025, and it pulls the whole protocol surface for two methods.
- C: no client in hands — consumer-side adapter only (the a2a option-1 shape).

Recommendation: A — stability: no churn-prone dependency and no new permanent API beyond one small package; quality: the tools-only surface is tiny and protocol-stable, so drift risk is bounded, and it matches hands' existing hand-rolled-wire precedent; experience: zero dependency tax. Trade-off: hands owns protocol-drift watch for the two methods — small, and the escape hatch to B stays open if the surface ever grows.

- Answer: A (2026-10-25)

### Q8: stdio support in core, or remote-only?

Most of today's MCP server ecosystem is stdio-spawned; hands cannot exec (R7).

Options:
- A: transport-agnostic client — the core ships both the pipe transport and the HTTP/SSE transport; consumers exec local servers themselves and hand hands the pipes.
- B: remote-only — smallest client, but cuts off the majority of existing servers.

Recommendation: A — experience: the consumer can use the existing server ecosystem on day one instead of waiting for hosted servers; stability: R7 stays verbatim because the exec lives in consumer code, not the hands tree; quality: one client, two transports, one test surface. Trade-off: pipe-lifecycle edge cases (half-close, stalled stderr) become hands test surface — bounded and testable, unlike an R7 exception, which would erode the invariant forever.

- Answer: A (2026-10-25) — opencode's dual-transport stance is replicated: hands speaks both wires. The one opencode mechanism that cannot cross over is exec-from-config (R7 bars exec in the hands tree), so that boundary moves to the composition root: the consumer execs the local server and hands the pipes to hands. Stdio in MCP is the wire, not an output surface — JSON-RPC requests go into the server's stdin, tool definitions and results come back on its stdout as ordinary tool results in the parent round; the server's stderr is its log stream and is drained or ignored by the consumer, never reaching the model.

### 7.4 Replication map — opencode mechanism → hands shape (Go advantages)

| opencode mechanism | hands replication | Go advantage used |
| --- | --- | --- |
| `mcp` config key, both `local` (exec'd stdio) and `remote` (SSE/HTTP) server types | one `Client`, two transports behind a `Transport` interface (`io.ReadWriteCloser` for pipes, `net/http` for streamable HTTP/SSE); exec happens in the consumer's composition root, never in the hands tree | small interfaces: the transport is a two-method interface, so stdio and HTTP are two thin implementations, zero dependency (stdlib only) |
| proxying the model's tool call to the server, 30 s default timeout | `CallTool(ctx, server, tool, args)` — each call is a `context.Context`-scoped request; the opencode timeout becomes a ctx deadline; killing a server's context tears down its in-flight calls | `context.Context` deadline/cancellation composition; goroutine-per-server reader loop matches JSON-RPC response ids to pending calls via channels |
| tools appear alongside built-ins, prefixed `mcp_<server>_<tool>` | same prefix rule at registration into the existing `internal/tools` registry; the subagent per-loop allowlist scopes them per round for free | the registry is already an interface — MCP tools are just more `Tool` implementations, no new execution model |
| per-tool glob enable/disable in config | explicit tool allowlist at registration (Go API) — no glob language, no config surface | plain Go slices/maps at the composition root; compile-time instead of pattern-matching at runtime |
| auto-OAuth, token cache, `opencode mcp auth` CLI | out of scope in core — header-based credentials at registration; OAuth is a consumer concern | nothing Go-specific: YAGNI |
| "server's tool descriptions can exceed the context limit" warning | allowlist is mandatory at registration, so description bloat is bounded by construction; a dead server's tools are absent, never stubs | — |

File map additions (on top of §2): `internal/mcp/mcp.go` (new) — `Transport`, `PipeTransport`, `HTTPTransport`, `Client` with `ListTools`/`CallTool`, one goroutine per connected server, request-id matching over channels, ctx-scoped deadlines; `internal/tools` (change) — MCP tools register as ordinary `Tool` implementations under the `mcp_<server>_<tool>` prefix. Verification adds `go test ./internal/mcp/...`.
