# 005 — status: agent/session listing, aliases, liveness

Spec 005 opened 2026-11-06. Status: not implemented — design, Q&A resolved (§4), execution-ready (§6). Prerequisite: 004 applied first. Add `hands status`: a per-session status detail view covering the last prompt sent, the last output arrived, request count, round outcomes, and interruption flags, plus a listing mode; sessions gain aliases stamped from config or a flag. The data this view needs does not exist in the store today (no per-message timestamps, no round records, no aliases), so the spec also decides the smallest durable data model behind it.

## 1. Problem statement

Hands answers "what is happening" only during a round (the viewer's stderr progress lines, cmd/hands/view.go:33) and after it (`hands sessions` shows uuid/created/message-count/meta; `hands export` dumps JSONL rows). Every operational question the maintainer asked is unanswerable from the store: when the last prompt was sent and when the last output arrived (the `messages` table carries no timestamp; `protocol.Message` is kind/text/calls/call_id only), how many provider requests a session consumed (usage events fire per request, loop.go:425, but events are never persisted), how long a session ran, and whether a round was interrupted (a killed round leaves fewer messages with no marker; `round_id` is not persisted, so a resume is indistinguishable from a long-lived session). Separately, there is no way to name a session or agent beyond its UUID, and no way to see which agents are active right now.

## 2. Verified facts (code survey, 2026-11-06, `7df00d2`)

| Fact | Evidence |
|---|---|
| `messages` has no timestamp; only `sessions.created` exists | internal/session/session.go:47-53, 41-46 |
| One INSERT per completed message on arrival — a natural stamp point | session.go:211-226 (`Append`) |
| Usage events fire per provider request but are never persisted | loop.go:425-436 (`usage`), protocol events are in-memory only |
| No round records: terminal outcomes, request counts, interruption invisible | store schema session.go:40-60; `round_id` lives only on in-memory `protocol.Event` |
| Migration machinery exists (check-then-ADD COLUMN, idempotent) | session.go:106-125 (`migrate`, `addColumn`) |
| `sessions.meta` is caller-opaque JSON — an alias convention there would be unenforced | session.go:134-168, `SessionRow` session.go:173-179 |
| `hands sessions` is the only listing verb; uuid/created/count/meta columns | cmd/hands/sessions.go:13-35 |
| Serve keeps live rounds only in memory (`rounds` map); not queryable from outside | internal/serve/serve.go:144-167 |
| Serve answers liveness at a fixed socket path; spec 004 Q6 makes the path config (`serve.socket`) | serve.go:125-134 (`live`), specs/004-config-layers.md Q6 |
| Spec 004 (decided, not implemented) makes `db.path` a config knob: per-worktree stores become possible | specs/004-config-layers.md Q1/Q2 |
| CLI verbs resolve config through `loadConfig` (round.go); sessions/export call `session.DefaultPath()` directly today | cmd/hands/round.go:214-224, cmd/hands/sessions.go:14, 40 |
| D9: the viewer is the render face; json mode emits the exact protocol vocabulary | cmd/hands/view.go:14-19, USAGE.md |

## 3. Decided design

### 3.1 Data model: per-message timestamps

`Append` stamps `time.Now().UnixMilli()` on each message on arrival — the exact moment the store docstring already defines as the truth point ("one INSERT per completed message on arrival"). New nullable `ts` column on `messages`, one `addColumn` migration step. This answers last-prompt-sent (last `user` row), last-output-arrived (last `assistant` row), and session span (first to last ts) with no second mechanism. Existing rows get NULL and render as unknown, never guessed.

### 3.2 Data model: rounds table

One row per round, written by the loop: `round_id`, `session`, `pid` (the process running the round, stamped at insert — the liveness witness per §3.5), `started_at`, `ended_at` (NULL until terminal), `outcome` (delivered | partial | failed | NULL = interrupted), `requests` (provider-request counter, incremented where `usage` already fires), `tokens` (running total from usage payloads). The loop inserts at round start and updates on emit of the terminal event; an interrupted process leaves the NULL-ended row, which is exactly the interruption record. One table, written at two points by the component that already owns the round lifecycle.

### 3.3 Command shape

`hands sessions` stays unchanged (Q4): it is the inventory listing — uuid, created, message count, opaque meta — with little overlap with status. `hands status` requires an argument: `hands status <id|alias>` prints the detail view (created, span, last prompt with its ts and first line, last output with its ts, request/token totals, and the per-round table with outcome, duration, and interruptions flagged); `hands status -a|--all` — the bare word `all` accepted as a synonym — prints the per-session status listing newest-first (uuid, alias or —, state, last activity, message count, request count). Bare `hands status` with no argument is a usage error naming both forms. Text mode is the default face; `--format json` (folding 004's `run.format`) emits the same data as typed JSON objects — status is a query command, not a round, so it defines no new `protocol.Event` kinds and rides no viewer events. The module face is untouched (status is a CLI operator surface; an embedder asks the store directly).

Alias stamping (Q3): `round` and `resume` gain `-a|--alias <name>`; the store gains a `sessions.alias` column. At creation the alias falls through the 004 chain — flag > project `run.name` > global `run.name` > NULL; `resume --alias` on an existing session updates the stored alias. Alias resolution accepts the status argument as an exact alias or a UUID prefix; `resume` and `export` keep UUID-only arguments in this spec (add on demand, not speculatively).

### 3.4 Config resolution rides 004

`status`/`sessions` stop calling `session.DefaultPath()` directly and resolve the store path, socket path, and log level through the layered loader (args > project > global > built-ins). Prerequisite: 004 phase 1 lands first — status is built on the layered loader, never on the single-path loader it replaces. Consequence accepted: with a per-worktree `db.path`, status lists that worktree's store only (the cross-project question is Q2 below).

### 3.5 Liveness: pid witnessed at read time

The state column prints only what can be proven at read time. Every round stamps its own pid in its `rounds` row at start (§3.2); `status` renders a NULL-ended round as active when the pid is still a live hands process — `kill -0` as the portable existence check, the `/proc/<pid>/cmdline` match as the pid-reuse guard where `/proc` exists — and as interrupted (unterminated) when it is gone. Finished rounds show their outcome; no pid check runs on them. The serve socket is only a discovery aid for serve-hosted rounds, never the truth source. Hands is strictly local by construction (unix socket, user-store), so same-machine is assumed; when the pid cannot be checked (foreign store, future remote transport), the state degrades to history-only — never a guess.

## 4. Decisions (Q&A resolved 2026-11-06, Hugo)

### Q1: Does "active" need to cover bare CLI rounds?

The mechanics, with this spec's data model in place: `hands serve` is a long-lived process holding an in-memory registry of in-flight rounds and answering on the unix socket, so "which rounds are active" is a question that process answers exactly when asked through the socket. A bare `hands round` is different: the loop runs synchronously inside the caller's own terminal and the process exits at the terminal event. While it runs, its only durable traces are the message rows it appends on completion and its `rounds` row — and a `rounds` row cannot distinguish running from dead: a running round has `ended_at` NULL because it has not finished, and a `kill -9`ed round has `ended_at` NULL because nothing was left to write it. Message rows stop appearing both when a round is quietly waiting on a slow model and when it ended. So under the socket-only design, the state column for a CLI session shows provable history — last outcome, or "unterminated round" for the NULL-ended row (which answers "was it interrupted") — but never "is it running right now". Only the round's own terminal shows liveness, through the viewer's stderr progress.

Option B (heartbeat lease) closes that gap: every running round ticks a `last_beat` column every N seconds on a goroutine, and status reports active while `now − last_beat < W`. The costs are permanent: a SQLite write every N seconds in every round (WAL write amplification), and two constants whose ratio is the whole signal — a dead process shows "active" for up to W after a `kill -9` (bounded lying window), and the state column's meaning depends forever on readers knowing the window semantics. Option C runs both transports with both mechanisms behind one state column — one provable answer and one heuristic indistinguishable in the output.

Options:
- A. Socket-only (§3.5): CLI rounds never show active; the caller's own terminal is the live view for those. Trade-off: concurrent bare `hands round` processes are invisible to a second terminal's `hands status`.
- B. Store heartbeat lease: every round stamps `last_beat` while running; status lists fresh leases as active, crashed processes go stale after W. Trade-off: a liveness protocol (interval, staleness window) whose false signals erode the state column's meaning over time, and a writer loop in every round for a listing's sake.
- C. Both transports, lease only for CLI rounds. Trade-off: two liveness stories with two failure modes behind one state column.

Recommendation: A — the serve socket is where "list active agents" has a real consumer (a daemon hosting many agents); CLI rounds are short-lived and self-evident to their caller. B earns its cost only if parallel bare `hands round` processes are a real workflow whose aliveness must be visible from elsewhere (a dashboard pane, a script); otherwise it is a protocol nobody needs.

- Answer: Pid-liveness (2026-11-06, Hugo) — neither A nor B as written. Every round stamps its pid in its `rounds` row at start (one write, where the row is already being inserted); at read time `status` checks the pid (`kill -0`, `/proc/<pid>/cmdline` as the reuse guard) and renders a NULL-ended round as active or interrupted accordingly. No heartbeat writer, no interval constants, no lie window after `kill -9`; running CLI rounds show live, which was the original want. Works because hands is local by construction; degrades to history-only when the pid cannot be checked. §3.5 carries the decided design.

### Q2: Cross-project visibility — is there a global view at all?

With 004's `db.path`, each worktree may resolve its own store; `hands status` in repo A sees repo A's agents only. Nothing today indexes store paths across projects.

Options:
- A. Per-store only: status lists the resolved store; no global view exists. Trade-off: no "all my agents everywhere" listing, ever.
- B. Self-registering index: every store registers itself in the global DB; `hands status --all` walks registrations. Trade-off: a second bookkeeping surface every round must maintain forever, prone to registration rot when stores move or are deleted.
- C. Operator-declared store list in global config that `--all` walks. Trade-off: an operator-maintained list that rots silently, duplicating knowledge the filesystem already holds.

Recommendation: A — the registry is permanent machinery serving a rare query, and both B and C trade silent rot for it; per-worktree forensics is the common case and `db.path` keeps stores discoverable by hand. If a real multi-project dashboard need appears, it is a new spec, not an accretion here.

- Answer: A (2026-11-06, Hugo). Status always lists the resolved store — the project layer's `db.path` when set, the global store otherwise. There is no cross-project or global view; a genuine multi-project dashboard would be a new spec.

### Q3: Where does an alias live?

Options:
- A. Store column (`sessions.alias`), set per session: a `--alias` flag on `round`/`resume` stamps it at creation. Trade-off: naming is per-session and manual; nothing names an agent by default.
- B. Config-declared only: a `run.name` knob (project layer per 004) stamps every session created in that worktree — the committed, team-visible channel names the worktree's agent once. Trade-off: cannot nickname individual conversations differently within one worktree.
- C. Both: config stamps the default, `--alias` overrides per session, precedence following 004's chain. Trade-off: two sources for one value, but the precedence pattern is already the house rule.

Recommendation: B — one source, set once per repo in the committed channel; matches §3.5 of 004 and the resume-per-project workflow. Per-session nicknames are speculative until a real multi-agent-per-worktree workflow asks for them.

- Answer: C (2026-11-06, Hugo). A config field (`run.name`, riding the 004 chain) plus a `-a|--alias` argument on `round`/`resume`; precedence flag > project > global. Creation stamps the alias; `resume --alias` updates an existing session's.

### Q4: What happens to the `sessions` verb?

Options:
- A. `status` replaces it: one listing surface; `sessions` is deleted from main.go and USAGE.md. Trade-off: a documented verb disappears (hands is young; scripts built on it are rare and fixable now).
- B. Keep both. Trade-off: two list views of the same rows — a duplicated surface that drifts.
- C. Keep `sessions` and add status columns to it. Trade-off: the verb survives but the name stops pointing at what the feature does; status detail still needs a second verb, so the surface count is unchanged.

Recommendation: A — one command, one vocabulary; deleting a young verb is cheap today and a permanent tax tomorrow.

- Answer: Keep `sessions` (2026-11-06, Hugo). It is the inventory listing with low overlap on status: `status` requires an id/alias for the detail view, and `-a|--all` (bare word `all` accepted) lists per-session statuses. The two verbs keep separate vocabularies — inventory vs. health — and neither absorbs the other.

## 5. File map

Changes to apply the decided design (Q1's answer may extend the liveness side):

1. `internal/session/session.go` — `ts` column + migration step (§3.1); `rounds` table in schema (§3.2); `alias` column + migration (Q3); new store methods: session status listing rows, `SessionDetail` (timestamps, rounds, totals), alias stamp (creation, with the resolved chain value) and alias update (resume).
2. `internal/loop/loop.go` (and `turn.go` where the request cycle closes) — insert the rounds row at start, increment `requests`/`tokens` where `usage` fires, update `ended_at`/`outcome` at terminal emit (§3.2).
3. `cmd/hands/status.go` — new file: `cmdStatus` per §3.3 (detail requires id/alias; `-a|--all`/`all` listing; bare invocation is a usage error), config-layered resolution per §3.4, pid liveness check per §3.5.
4. `cmd/hands/sessions.go` — `cmdSessions`/`cmdExport` unchanged except resolving the store via the layered loader instead of `session.DefaultPath()` (§3.4).
5. `cmd/hands/round.go` — `-a|--alias` flag per Q3 (fold through the 004 override chain alongside `run.name`); thread the worktree through config load as 004 already specifies.
6. `cmd/hands/main.go` — usage text: the `status` verb and its two forms.
7. `USAGE.md` — document status, `run.name` + `--alias`, the state column's meaning (§3.5), and the 004 prerequisites.

## 6. Handoff (execution-ready after Q1 closes and 004 phase 1 lands)

1. `internal/session/session.go`: schema + migrations for `messages.ts`, `rounds`, `alias`; store methods for the listing, detail, and alias stamp/update. Tests in `session_test.go` following the existing patterns (phase 2).
2. `internal/loop`: rounds-row lifecycle writes (start, usage counters, terminal); tests in `loop_test.go`/`store_test.go` patterns covering delivered, partial, failed, and killed-interrupted outcomes (phase 2).
3. `cmd/hands/status.go`: the command per §3.3, config-layered resolution per §3.4, socket liveness probe per §3.5; `-a|--alias` fold in round.go/resume per Q3.
4. `cmd/hands/main.go` + `USAGE.md`: verb surface, documented alias precedence and state semantics.
5. Phase 2 (test-only session): full suite `go build -o /dev/null ./...` && `go test ./...`; status rendering tests in a `status_test.go` pattern; migration test opening a pre-005 store and verifying the added columns leave old rows readable (ts NULL, no guessed values).
6. Bookkeeping: flip this spec's Status to implemented with datetime; update `specs/spec-index.md`.

Verification: `go build -o /dev/null ./... && go test ./...`; a manual pass with a scratch worktree: run `hands serve`, start a round from a second terminal, `hands status` shows the active session; kill a round mid-flight and confirm the interrupted record; `hands status <alias>` and `hands status <uuid-prefix>` resolve.
