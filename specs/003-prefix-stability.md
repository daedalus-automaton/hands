# 003 — prefix stability across resumes

Status: design — Q&A resolved (§4, §5), execution-ready (§6); one amendment confirm open (§4 D2 note).

## 1. Origin and verified facts

Peer-session handoff (wa-termo-colibri, 2026-10-29) investigated daedalus run `wa-termo-slim-bootstrap` / `01a1856c`: the jailed agent wedged ~11h on a starved colibri backend (M1, 1.2 tok/s decode, single slot), with `cache_read_tokens=0` and `cache_write_tokens=0` on every relay ledger entry — every call re-prefills the full ~15-22k-token prompt from scratch. Every hands-side claim in the handoff was re-verified against the tree at `af7e682` on 2026-10-29; all confirmed:

| Claim | Evidence |
|---|---|
| Clock frozen per round, re-frozen on every resume | `internal/loop/loop.go:147` — `Now: time.Now()` inside `newRunner`; resume is a fresh `Run` → fresh clock |
| Date line sits in environment block, section two of the system prompt | `internal/context/context.go:81`, written immediately after `harnessRules` (context.go:46-47) |
| Monotone stubbing keeps the prefix only growing | `internal/loop/prune.go` (stub marker, `isStubbed`, monotone guarantee) |
| Deterministic wire folding, stable tool order (openai) | `internal/provider/openai.go:408` |
| Anthropic wire sets an ephemeral `cache_control` breakpoint on the system's last block; openai chat wire has no cache knob (server-automatic) | `internal/provider/anthropic.go:114-116` |
| No-tool-call nudge | `internal/loop/actions.go:215` |

Verdict shared with the incident: hands behaved correctly at every visible step (resume, orphaned-result delivery, nudge, store integrity); there is no hands correctness bug here. The open design question is cross-resume prefix stability (§2.4's byte-stable prefix today holds only within a round).

Two facts bound the whole design. First, on the incident's backend the zeros appear even mid-round, where hands's prefix is byte-stable by design — so colibri either has no prefix cache (date freezing saves nothing there) or one it does not report (help is real but unmeasurable via the ledger). The change below is justified by the caching backends hands targets generally (llama.cpp, vLLM, Anthropic — what §2.4 was written for), not by a measurable win on colibri. Second, `seedResume` deliberately re-assembles the system prompt each resume ("the repo map may have moved", loop.go:209-212), so the repo map is a second, conditional divergence point that any date fix does not remove.

## 2. Design intent

Make the request prefix hands sends on resume as byte-stable as the truth allows, under the long-run trio: stability (no new permanent surfaces, no eroding invariants), quality (signals stay truthful years from now), experience (restart-heavy ops stop paying a full re-prefill per restart on caching backends). Implementation complexity is explicitly out of scope for the decisions; the trio decides.

## 3. File map (applied over the implemented feature)

- `internal/loop/loop.go` — `newRunner` clock source per Q1/Q2; `Store` interface (loop.go:72-77) grows per Q2.
- `internal/context/context.go` — `Inputs.Now` doc comment: semantics become the session's frozen clock (context.go:20-27).
- `internal/session` (store impl) — session meta write/read side per Q2.
- `specs/001-bootstrap.md` — §2.4/§2.9 wording: "the round's frozen clock" becomes the decided semantics.
- Tests beside each touched file, per the house two-phase round rules.

## 4. Decisions

### D1 (Q1): Clock freezing granularity for the system-prompt date line — B, freeze per session (2026-10-29, Hugo)

The date line is the one guaranteed byte-difference between a resumed prompt and the one the cache last saw. Who freezes it, and for how long?

Options considered:
- A: Keep the per-round freeze (status quo). Date always fresh; every resume diverges the prefix a few KB in and re-prefills the whole prompt on caching backends; §2.4's byte-stable prefix holds within a round only.
- B: Freeze the clock per session. The date is captured once at session creation and reused on every resume; the prefix is byte-stable across restarts; the date can go stale by the session's lifetime — bounded, since sessions end at delivery, and even today the date goes stale mid-round past midnight, so the marginal tax is the session-vs-round delta only.
- C: Move the date out of the stable prefix — it rides each round's first user turn instead of the environment block. Date stays fresh and the prompt-stable property holds, but "today" now lives in a second place with its own injection mechanism forever.

Decision: B — the only option that improves all three axes at once. Stability: one date surface, and §2.4's byte-stable prefix holds unconditionally instead of carrying a permanent per-round carve-out (A) or a second date mechanism that must stay consistent (C). Quality: staleness bounded by session lifetime, which the midnight case shows is already tolerated within rounds. Experience: restart-heavy daedalus ops stop paying a full re-prefill per restart on caching backends.

### D2 (Q2): Where the session-frozen date lives — A, session meta in the store (2026-10-29, Hugo)

The loop cannot recover a session start date today: the `Store` interface is `NewSession`/`Append`/`Replay` with no meta read, and `protocol.Message` carries no timestamp.

Options considered:
- A: Session meta in the store. `NewSession` already accepts a meta blob; add the read side. hands owns the value end to end; the loop `Store` interface grows one read.
- B: A `protocol.Request` field the caller feeds. No store change, but every caller (daedalus runner, `hands serve`, CLI) must now remember and supply a per-session value across restarts, and a wrong or absent value silently changes the prompt.
- C: Derive the date by parsing hands's own stored round-1 system message. No interface change, but hands parses its own output, which breaks silently if the wording ever moves.

Decision: A — single owner inside hands, matching the decoupling invariant. B mints a new permanent contract surface every caller must honor correctly forever (stability), and its failure mode is a silent prompt change (quality). C is self-parsing fragility (quality).

**Amendment (2026-10-29, pending one-word confirm):** D3 resolved to B — resume reuses the stored round-1 system prompt verbatim. That stored prompt already contains the round-1 date line, so it is itself the per-session carrier of the frozen clock: the D2-A store meta read becomes dead machinery unless the date is ever needed outside the prompt. Proposal: supersede D2 with "no new Store surface; the frozen date rides the stored prompt." If D3-B were ever rolled back, D2-A revives as decided.

## 5. Decisions (round 2)

### D3 (Q3): seedResume re-assembly vs stored round-1 prompt — B, reuse the stored round-1 system prompt (2026-10-29, Hugo)

Options considered:
- A: Keep re-assembly (status quo). The repo map and context layers reflect reality each resume; remaining divergence is truthful — the map really changed.
- B: Reuse the stored round-1 system prompt wholesale. Maximum byte stability, but a stale repo map then misleads the agent for the rest of the session — a signal that lies.
- C: Split the prompt: freeze everything except the repo map and move it to the tail. Saves the head, but on a byte-prefix cache the conversation after the tail still misses, so the savings are illusory.

Decision: B — the prefix becomes byte-stable for the session's whole life, and D1's session-frozen date falls out of it for free. The parsing-layer concern was ruled out of scope: the only known consumer of the prompt lives on the daedalus side (maintainer, 2026-10-29). The recorded trade: the repo map goes stale the moment the session edits its own repo — the map is a navigation aid the agent can work around by re-reading files, and the staleness is bounded by session lifetime; the maintainer accepted this against A's truthful-but-cache-busting map.

### D4 (Q4): per-message usage in hands.db — A, skip (2026-10-29, Hugo)

Options considered:
- A: Skip (status quo). The relay ledger covers diagnosis; no new schema surface.
- B: Add usage fields to stored messages. Offline forensics without the relay, at the price of permanent schema and wire-usage plumbing for a need not yet demonstrated.

Decision: A — YAGNI. The relay ledger already records what hands emits per round (§2.1 usage event); storing it in hands.db buys forensics without the relay, a workflow that does not exist today, at the price of a permanent schema surface.

## 6. Execution handoff

Execution-ready once the D2 amendment is confirmed. The implementation session opens this doc and executes directly without re-deriving the plan.

- Steps:
  1. `internal/loop/loop.go` — `newRunner`: assemble the system prompt only for fresh sessions (`req.Session == ""`). On resume, skip `hctx.Assemble` entirely and take the stored round-1 system message verbatim; if the stored prompt is missing (legacy or edge), fall back to fresh assembly so resume never fails.
  2. `internal/loop/loop.go` — `seedResume`: stop skipping the stored `MessageSystem` row — it becomes the session's standing system prompt; update the doc comment: "round 1's truth" is now the session's truth for its whole life.
  3. `internal/context/context.go` — `Inputs.Now` doc comment: the fresh-session clock, frozen into the stored system prompt for the session's life (§4 D1; the date needs no mechanism of its own — it rides the stored prompt).
  4. Store meta read per D2 — **only if the amendment is rejected**; with the amendment confirmed this step does not exist.
  5. `specs/001-bootstrap.md` — §2.4/§2.9 wording: the byte-stable prefix spans the session (stored round-1 prompt reused verbatim on resume).
  6. House two-phase round: dev-only session lands application code; test-only session lands regression coverage (resume reuses the stored prompt byte-for-byte; fresh sessions assemble; missing-stored-prompt fallback) and runs the full suite to green.
- Verification: `go build -o /dev/null ./...`, `go test ./...`, targeted `go test ./internal/loop/... ./internal/context/...`.

