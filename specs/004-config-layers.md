# 004 — layered config: project + global layers, operational knobs

Spec 004 opened 2026-11-06 11:29. Status: not implemented — design, Q&A resolved (§4), execution-ready (§7). Add the project config layer spec 001 §4 already designed but the implementation never shipped, and extend the config schema with the operational knobs (logging, store path and persistence, serve socket) the maintainer asked for, keeping CLI flags as overrides over config values.

## 1. Problem statement

`internal/config` loads exactly one file: `~/.config/hands/config.yaml` (`config.DefaultPath`, config.go:67-73). Spec 001 §4 (001-bootstrap.md:180-185) ruled a layered, claude-style scheme — global layer plus `<worktree>/.hands/config.yaml`, project values overriding global per knob, precedence request > project > global > built-ins (D2, 001-bootstrap.md:278) — but the project layer was never implemented, so a per-project provider (a local vLLM for repo A, Anthropic for repo B) is impossible today; every worktree shares one global provider. Alongside, several operationally meaningful values are hard-coded constants with no config surface: the store path (`session.DefaultPath`, session.go:28-34), the serve socket path (`serve.SocketPath`, serve.go:57-64), and the log level (env-only `HANDS_LOG=debug`, logging.go:16-21). This spec ships the project layer per the ruled design and decides which operational knobs earn a config home, under the ponytail ladder.

## 2. Verified facts (code survey, 2026-11-06, `a1a37e9`)

| Fact | Evidence |
|---|---|
| Single config path, global only; no project layer, no search cascade | `internal/config/config.go:67-73` (`DefaultPath`), only call site `cmd/hands/round.go:214-224` (`loadConfig`), also `configcmd.go:14` |
| Layered design ruled in spec 001 §4: `<worktree>/.hands/config.yaml` overrides global per knob | 001-bootstrap.md:180-185 |
| Precedence ruled: request > project config > global config > built-ins | 001-bootstrap.md:214, 278 (D2) |
| Scope ruled provider-only; roles, task prompts, verdict policy, serve settings excluded (R2, R3, R7) | config.go:1-5 package doc; 001-bootstrap.md:182 |
| Strict decode: unknown fields are load errors, whole file or nothing | config.go:78-96 (`KnownFields(true)`, `decodeOne`, `noMoreDocs`) |
| Current schema: provider (11 wire knobs), context.import, run.warn_frac | config.go:25-64 |
| Store path fixed `~/.config/hands/hands.db`, WAL mode, one DB for all sessions, 0600 pre-create | session.go:2-8, 28-34, 72-85 |
| Serve socket fixed `~/.config/hands/hands.sock`, filesystem-permission auth | serve.go:57-64 |
| Log level env-only: `HANDS_LOG=debug` enables a stderr slog handler, else discard; logger built once at package init | logging.go:16-21 |
| Existing flag-over-config pattern: `--reasoning-effort`, `--enable-thinking`, `--chat-template-kwarg` override provider fields after load | round.go:90-96, 132-164 (`applyOverrides`) |
| Round flags with no config counterpart: `-f` (prompt channel), `--format` (text/json output) | round.go:92-93 |
| Serve has zero flags; loads the same global config | serve.go:26-33 |
| `.hands/` in the worktree is read today only as context: HANDS.md, context/*.md, skills/ | context.go:109-116, skills.go:20 |
| `hands config init` writes the global path only, never overwrites | configcmd.go:13-29 |

## 3. Decided design

### 3.1 Project layer lands as ruled in 001 §4 (decided, no new question)

The local layer is `<worktree>/config.yaml` under `.hands/`, exactly the path 001 §4 named: `<worktree>/.hands/config.yaml`. The worktree is the process cwd for `round`/`resume`, matching how `.hands/skills` and `.hands/context` already resolve (skills.go:20, context.go:113). Precedence stays as ruled in 001 D2: CLI args > project config > global config > built-ins. Missing global file with a present project file is not an error; each layer loads independently, and a layer that exists but fails to load (bad YAML, unknown field) is a hard error naming the file — strictness never degrades into silence.

### 3.2 Values that move into config (decided direction, shapes per §5 gaps)

The maintainer named three operational surfaces for config: logging, db persistence, and the db folder path. The survey adds the serve socket path (the only other hard-coded `~/.config/hands/` constant) and the round output format (the one round flag with no config counterpart). Everything already in the schema (provider, context.import, run.warn_frac) stays. Task prompts, roles, verdict policy, and per-request settings remain non-config per R2/R3/R7; the module face still takes a caller-built `Provider` unchanged.

### 3.3 Args override config (decided, pattern exists)

Flags keep winning over every layer, following the `applyOverrides` pattern already in round.go:132-164: an unset flag leaves the config value; a set flag replaces it. New config-backed flags join the same struct and fold, no parallel mechanism. The sampler args (001 D16, ruled 2026-11-12) are the one new flag family with no config counterpart: `--sampler k=v` feeds the provider struct directly and gains no layered key — the same posture `--format` had before Q6, and deliberately kept: the ruled surface is args-only.

### 3.4 Strictness unchanged (decided)

Both layers use `KnownFields(true)` strict decode and the whole-or-nothing load. Unknown fields in either layer are load errors; a typo in the project layer never loads silently. Field-level merge: for every knob the project layer sets, the project value wins; knobs the project layer omits fall through to global, then to built-ins — per-knob override, the exact wording of 001 §4.

### 3.5 The project layer is the committed channel (2026-11-06, Hugo)

Hands follows the claude configuration shape: one global per-user file plus a committed in-repo dot-directory. Everything under `<worktree>/.hands/` is the committed, repo-shared channel — team-visible by design; hands builds no uncommitted local-override channel (no `.hands/config.local.yaml` or gitignore dance). Consequence: the project layer never carries secrets, which §4 Q5 turns into a load rule.

## 4. Decisions (Q&A closed 2026-11-06, Hugo)

### Q1: Amending §4's provider-only scope — do the operational blocks ride the same file?

001 §4 and the package doc rule config provider-only ("serve settings are not config", R7). Adding `db`, `log`, and `serve` blocks amends that scope.

Options:
- A. Amend §4: the schema becomes provider + context + run + operational blocks (db, log, serve). One file, one precedence chain, strict decode everywhere. Trade-off: reopens a ruled scope; the R7 wording ("serve settings ride the Request") needs a stated delta for the socket *path* only — the serve protocol itself stays non-config.
- B. Keep config provider-only; expose db/socket/log paths only as env vars (`HANDS_DB`, `HANDS_SOCK`, `HANDS_LOG` already exists). Trade-off: two configuration channels with two precedence stories to document; the maintainer explicitly asked for these in config.
- C. Provider-only config plus a separate `~/.config/hands/ops.yaml`. Trade-off: two files, two loaders, one user — accidental complexity with no decoupling win, since the same operator authors both.

- Recommendation: A. One file, one precedence chain; the R7 delta is one sentence wide (the socket path, not the serve protocol).
- Answer: A (2026-11-06, Hugo). The R7 wording gains its one-line delta: the socket path is config; the serve protocol and everything per-request stays on the Request.

### Q2: The db block — path and what "persistence" means

The maintainer asked for db persistence and the db folder path as config values.

Options:
- A. `db.path` only. The store is always durable; the path is the knob. Trade-off: no ephemeral-round mode, but none exists in the code today (YAGNI: not building one speculatively).
- B. `db.path` plus `db.memory: true` (a `:memory:` DSN for throwaway rounds/tests). Trade-off: a second storage mode to keep correct (WAL pragmas, migrations, export all have opinions about durability); no caller has asked for it yet.
- C. `db.path` plus `db.wal: false` (rollback-journal mode). Trade-off: touches the DSN pragma string for a mode nothing needs.

- Recommendation: A. Path only; WAL is the ruled storage design (001 §2.2) and no caller has asked for another mode.
- Answer: A (2026-11-06, Hugo). The path is the only knob with demand; the store keeps its single ruled storage mode (001 §2.2).

### Q3: Logging — config knob, env knob, or both?

`HANDS_LOG=debug` is env-only today, and the logger is built at package init from the env alone.

Options:
- A. Config only: `log.level: debug` (accepted values `debug` | omitted = silent). Env var deleted. Trade-off: logging becomes unavailable before config loads — a config-load failure itself can never be logged, and embedders lose the env escape hatch.
- B. Env only, unchanged; no config knob. Trade-off: does not answer the maintainer's ask; ops must export an env var per invocation.
- C. Both, env wins: `log.level` in config, `HANDS_LOG` overrides, logger built after config load. Trade-off: two channels for one knob, but they mirror the established args-over-config instinct and keep a pre-config escape hatch. The init-time construction must move to explicit setup after load (small, contained change in logging.go).

- Recommendation: C. The maintainer asked for the knob; the env var stays as the override, matching the args-over-config ruling everywhere else.
- Answer: C (2026-11-06, Hugo). HANDS_LOG stays as the override face of the same rule that governs flags: env/flags > project > global > built-ins. The logger moves behind an explicit setup call the composition roots make after config load.

### Q4: List fields under per-knob merge — replace or append?

Per-knob merge is decided for scalars. `context.import` is a list; the project layer setting it raises the question.

Options:
- A. Replace: the layer that sets the knob owns it entirely. Simplest merge rule, one sentence to document, no surprise orderings; a project that wants the global imports restates them.
- B. Append: project extends global. Trade-off: a project cannot *remove* a global import, and merge order becomes part of the contract (project entries after global).
- C. Append with a `-` remove marker. Trade-off: a mini-language inside a YAML list; disproportionate to a list with one typical element.

- Recommendation: A. Replace; one merge rule for every knob, and a project restating its imports is one line.
- Answer: A (2026-11-06, Hugo). Replace is one merge contract for every field in the file.

### Q5: `provider.key` in the project layer

The project layer lives in the worktree, typically inside a git repo. A provider key pasted into `.hands/config.yaml` is one `git add` away from a push.

Options:
- A. Reject `provider.key` in the project layer at load: the global layer (or the request face) owns the credential; the project layer configures everything else about the provider. One targeted load error, no secret-scanning heuristics.
- B. Allow it; the operator's responsibility. Trade-off: the accident is one command away and the file sits in a directory hands itself treats as operator-instruction context — the trust boundary does not extend to secrets.
- C. Allow with an env indirection (`key: ${HANDS_KEY}` expansion). Trade-off: a substitution mini-feature for a problem A already closes.

- Recommendation: A. The credential belongs to the operator, not the repo; the project layer configures the wire, the global layer or the request carries the key.
- Answer: A (2026-11-06, Hugo). Strengthened by §3.5's committed-channel ruling: `.hands/config.yaml` is team-visible by design, so a key there is a guaranteed leak path, not an operator-risk footnote. The project loader rejects `provider.key` with an error naming the file and the field; the wire comes from the global layer or the request face.

### Q6: Which args gain config defaults, and the serve socket knob

The maintainer ruled args become config values where sensible. The survey shows `--format` as the one round flag with no config counterpart; the serve socket path is the remaining hard-coded constant; `-f` and the prompt are per-invocation by nature (001 §5) and earn nothing from a default.

Options:
- A. `run.format: text|json` (round/resume output) and `serve.socket: <path>` (full path; empty = built-in default). Flags `--format` and a new `--socket` override. Trade-off: two new knobs, both with live flags that already exist or are trivial.
- B. Only `serve.socket`; keep `--format` flag-only (it is a viewer concern, per-invocation). Trade-off: smaller diff, but a json-default operator must retype the flag every round.
- C. Neither; both stay code constants. Trade-off: leaves the maintainer's stated ask (most args become config values) unmet for the two simplest cases.

- Recommendation: A. Both knobs are one line of config plus one fold line each; it finishes the args-over-config ruling cleanly.
- Answer: A (2026-11-06, Hugo). Both knobs back surfaces that already exist (`--format` shipped; the socket constant already lives in serve.go). `-f` and the prompt stay per-invocation per 001 §5; they earn nothing from a default.

### Q7: `hands config init` under two layers

Options:
- A. Unchanged: `config init` writes the global layer only (never overwrites); the project layer is hand-authored, like `.hands/HANDS.md` today. One documented command, no new surface.
- B. Add `hands config init --local` writing `.hands/config.yaml` with the same template minus `provider.key`. Trade-off: a convenience flag for a file operators author once per repo.

- Recommendation: A. The project layer is authored once per repo, by hand, like `.hands/HANDS.md`; `--local` is a flag with no recurring use.
- Answer: A (2026-11-06, Hugo). No new CLI surface for a once-per-repo act (YAGNI); the committed-channel ruling (§3.5) makes the project layer a hand-authored, hand-committed file like every other `.hands/` member.

## 5. Forward compatibility

The module face is untouched: `loop.Run` keeps receiving a caller-built `provider.Provider` and knobs; layering and precedence live entirely in `internal/config` and the CLI composition roots (round.go, serve.go). A consumer embedding hands gets the same precedence by constructing values in code — no config machinery leaks past `cmd/hands` and `internal/config`. If a future spec adds ephemeral stores or remote sockets, Q2/Q6's decided shapes are where they land.

## 6. Acceptance criteria

1. `hands round` in a worktree with `.hands/config.yaml` merges it over the global config per knob; a knob set only globally still applies; a knob set in both takes the project value.
2. A CLI flag (`--reasoning-effort`, `--enable-thinking`, `--chat-template-kwarg`, and any new flag from Q6) overrides both layers; an unset flag changes nothing.
3. Unknown fields in either layer are load errors naming the file; multi-document YAML is rejected in both.
4. A project layer with `provider.key` set is a load error naming the file and the field (Q5).
5. The decided operational knobs take effect (Q2/Q3/Q6): a configured `db.path` is created and used; a configured `log.level: debug` produces stderr lines with `HANDS_LOG` unset (and `HANDS_LOG` still overrides); a configured `serve.socket` is the path serve listens on and removes at shutdown.
6. Missing global config with a present, valid project config loads fine; a present-but-invalid layer of either kind is a hard error naming that file.
7. Test coverage: table-driven merge tests (scalar override, fall-through, list rule per Q4) in `internal/config/config_test.go`; a CLI-level test proving flag > project > global precedence in `cmd/hands/round_test.go` (or the nearest existing harness); a logging-setup test proving the level knob builds the stderr handler; store/socket path tests following the existing `session_test.go` / `serve_test.go` patterns.

## Reviewer note

**Reviewer note:** during the review phase or session, compare the requested task/implementation/change with the current implementation. If anything is missing, trigger a `CHANGE_REQUEST` to the developer responsible for the implementation. This ruling includes code and test changes.

## 7. Handoff (execution-ready)

Phase 1, dev-only session (application code only; test files are not edited in this phase):
1. `internal/config/config.go`: add the operational blocks per the decided Q1-Q6 shapes; add the layered loader (global path, then `<worktree>/.hands/config.yaml` when present) with per-knob merge, strict decode per layer, and the Q5 credential rule; keep `DefaultPath` for the global layer and add the project-path resolver. Apply the Q3 logging decision to `internal/logging/logging.go` (move init-time construction behind an explicit setup the composition roots call after config load, if C won).
2. `cmd/hands/round.go` and `cmd/hands/serve.go`: thread the worktree through `loadConfig`; add the Q6 flags to the override struct and `applyOverrides`; pass the decided store path and socket path through to `session.Open` / `serve.Listen` call sites.
3. `cmd/hands/configcmd.go`: apply the Q7 decision.
4. `USAGE.md` and `main.go` usage text: document the two layers, the precedence chain, and the new knobs; add the 001 §4 scope-amendment note to `specs/001-bootstrap.md` §4 (a one-line pointer to this spec) if Q1 landed as an amendment. If any step breaks an existing test, do not edit test files; record the breakage (file, what failed, why expected) for phase 2.

Phase 2, test-only session (test files and the full suite only):
5. Test round: write the coverage named in acceptance criterion 7 — merge table in `internal/config/config_test.go`, precedence test in `cmd/hands/round_test.go`, logging setup test, store/socket path tests in the existing `session_test.go` / `serve_test.go` patterns; rewrite any test phase 1 invalidated; run `go build -o /dev/null ./...` and `go test ./...` to green.
6. Bookkeeping: flip this spec's `Status:` to `implemented (<YYYY-MM-DD>)`.
7. Bookkeeping: update this spec's index row in `specs/spec-index.md` after the work is done, carrying the completion datetime (`YYYY-MM-DD HH:MM`); never leave the row at its pre-work status.

Verification: `go build -o /dev/null ./... && go test ./...`; a manual pass running `hands round` in a scratch worktree with both layers present, a flag override, and `HANDS_LOG` unset.
