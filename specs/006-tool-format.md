# 006 — tool format: max_tokens_field on the openai face

Spec 006 opened 2026-11-09. Status: not implemented — design, Q&A resolved (§5), execution-ready (Handoff). The openai face hardcodes `max_completion_tokens` as the output-token field; older OpenAI-compatible servers (vLLM builds, strict proxies) only accept `max_tokens`, and the resulting 400 lands as a terminal round failure the operator cannot configure away. This spec adds one explicit config knob for the output-token field name, default unchanged (the openai spelling), after surveying how pi-ai and opencode structure wire agnosticism — the per-model compat knob is the only layer hands lacks that a real endpoint hits.

## 1. Problem statement

Hands reaches OpenAI-compatible endpoints (OpenAI, DeepSeek, Qwen, GLM, vLLM, OpenRouter, gateways) through one `openai` wire face, and that face names the output ceiling `max_completion_tokens` in every request (internal/provider/openai.go:83, struct tag openai.go:224). The code comments already know the failure mode: "servers old enough to only know max_tokens fail terminal with a clear body" (openai.go:95). Terminal-with-a-clear-body is the right posture for an unconfigured server, but the operator has no way to fix the configuration — there is no knob. The field name is the one request-shape deviation that real deployments hit; everything else hands already tolerates (argument shards as string or object, content as string or parts, `reasoning_content`/`reasoning`) or exposes as a knob (`reasoning_effort`, `enable_thinking`, `chat_template_kwargs`).

## 2. Verified facts (code survey, 2026-11-09, `0e43a1d`)

| Fact | Evidence |
|---|---|
| Output ceiling hardcoded as `MaxCompletionTokens: out` on the openai face | internal/provider/openai.go:83 |
| Wire struct tag `max_completion_tokens,omitempty`, no alternative field exists | openai.go:224 |
| The breakage posture is known and accepted in-code: old `max_tokens`-only servers fail terminal | openai.go:95 ("ponytail #2" comment) |
| A set field a server rejects 400s operator-owned — the spec'd posture, not a retry path | openai.go:84-86 (stream_options ponytail comment); §2.1 |
| One-wire knobs are refused on the wrong face at `provider.New`, in one guard | internal/provider/provider.go:134-136 |
| Enum knobs are validated in `config.Load`, not at wire build ("enum knobs like thinking stay config.Load's job") | provider.go:127-128 comment; `validate()` in internal/config/config.go |
| Strict config decoding: unknown fields anywhere are load errors | config.go:84 (`KnownFields(true)`) |
| Existing New-guard tests run a mutation table against the anthropic face | internal/provider/provider_test.go:125 |
| Request-shape tests decode the outgoing JSON body and assert `MaxCompletionTokens` | internal/provider/openai_test.go:54, 70-71, 302-306 |
| Closing-phase requests pin the delivery tool via `tool_choice`; the tools array always rides the request | internal/loop/turn.go:26, loop.go:408-431; provider.go:384-396 |
| Provider knob docs live in one USAGE.md paragraph | USAGE.md:65 |

## 3. Related-work survey (pi-ai, opencode)

Both products decompose wire agnosticism the same way: one internal message vocabulary, a small set of wire implementations keyed by protocol (pi's model `api`, opencode's provider `package`), and a per-model compat layer for dialect deviations within one protocol. pi's `OpenAICompletionsCompat` carries `maxTokensField` (`max_completion_tokens` | `max_tokens`, default the former) alongside a `thinkingFormat` with twelve named dialects; opencode exposes generic `settings`/`headers`/`body` merges. The remaining machinery — models.dev catalog, OAuth, dynamic model discovery, cross-provider handoff — serves their consumer-product surface, not the agnosticism mechanism, and hands's subagents (spec 002) already cover multi-model rounds. Mapping that onto hands: layer one exists (`protocol.Message`/`ToolCall`), layer two exists (`provider.type` = pi's `api`), layer three is partially built (three thinking knobs, tolerant decoding) and missing exactly the field-name knob. This spec adds that one knob and nothing else — no new wire face, no generic compat struct, no dialect expansion; each of those waits for a provider a real deployment actually needs (YAGNI).

## 4. Decided design

### 4.1 Auto-detection is ruled out

The wire gives no up-front signal for which output-token field a server accepts, so the code cannot decide the format:

- URL sniffing cannot distinguish vLLM builds behind identical URLs; pi itself keeps `maxTokensField` as an explicit per-model flag with a default, not a detection — its URL auto-detection covers vendor-level quirks only.
- Retry-on-400 fallback violates the spec'd posture (§2.1, openai.go:84-86): a set field a server rejects 400s operator-owned and terminal. A fallback would need brittle error-body text matching (error formats differ per server and version) and adds exactly the fallback-retry path the cascade-audit rule treats as an amplification risk.
- A startup probe buys certainty at the cost of an extra request per provider and nondeterministic config.

The knob is therefore required, explicit, and defaulted to today's behavior (the openai spelling), per the maintainer's ruling (2026-11-09).

### 4.2 Config knob (representation: §Q1)

A new provider knob `max_tokens_field` rides flat on `config.Provider` (internal/config/config.go:39-51), following the established pattern for one-wire knobs: strict decoding keeps it out of the anthropic face's YAML vocabulary at load time only insofar as the struct carries it — the face rule itself is upheld at wire build (§4.3). The value is enum-validated in `config.Load` (`validate()`), matching where the `thinking` enum is checked: empty (the default, `max_completion_tokens`), or one of the two named wire spellings. The form is the string enum decided in §5 Q1 — the value names the exact wire key it selects.

### 4.3 One-wire rule at provider.New

`provider.New` extends its existing anthropic-face guard (provider.go:134-136) to refuse a set `max_tokens_field` when `type` is `anthropic`, with the same error shape as the thinking knobs ("…are openai-face knobs — unset them or switch type to openai"). The anthropic wire is untouched: Anthropic's native Messages schema already spells the field `max_tokens` and takes it unconditionally.

### 4.4 Request shape: two optional fields, exactly one set

`openaiRequest` gains a second field beside the existing one, both `omitempty`, and `buildRequest` sets exactly one from the resolved knob:

```go
MaxCompletionTokens int64 `json:"max_completion_tokens,omitempty"` // existing, openai.go:224
MaxTokens           int64 `json:"max_tokens,omitempty"`           // new
```

No custom `MarshalJSON`, no dynamic struct tags, no `map[string]any` request body — the typed-struct invariant holds, and the default path stays byte-identical to today (only `max_completion_tokens` present). The window preflight and `Window()` are untouched: the knob changes the field's name on the wire, never its value.

### 4.5 Non-goals

No generic compat map (opencode's `body`) — `chat_template_kwargs` already covers the verbatim-merge need; a generic map earns existence only when a second merge need appears. No `system_role` knob — hands sends `system` (openai.go:157) and no known endpoint rejects it. No thinking-dialect expansion beyond the three existing knobs. No new wire face for Google or OpenAI Responses — both are reachable through compatible endpoints, and a face earns existence only when a needed provider lacks one.

## 5. Decisions (Q&A resolved 2026-11-09, Hugo)

### Q1: knob representation on `config.Provider`

Options:
- A. String enum `max_tokens_field`: `""` (default `max_completion_tokens`) | `max_tokens` | `max_completion_tokens`, enum-checked in `validate()`. Trade-off: one more flat knob; self-documenting (the value names the exact wire key) and strongly typed. Recommended — matches the per-wire knob pattern and reads true in the config file.
- B. Boolean `legacy_max_tokens: true` → sends `max_tokens`. Trade-off: shortest config, but names the wire detail obliquely and has no room for a third spelling; the day one matters the shape is wrong.
- C. Free-form string injected verbatim as the JSON key. Trade-off: arbitrary wire keys from config — over-general for one known fork and against the strong-typing invariant.

- Answer: A — string enum `max_tokens_field` (2026-11-09, Hugo).

## Acceptance criteria

1. Default config (knob unset) produces a request body containing `max_completion_tokens` and no `max_tokens` key — byte-identical to today's wire bytes.
2. `max_tokens_field: max_tokens` produces a body with `max_tokens` and no `max_completion_tokens` key; the ceiling value itself is unchanged (window preflight clamp still applies).
3. `max_tokens_field: max_completion_tokens` is accepted and equivalent to the default.
4. Any other value is a config load error naming the field and the allowed values; unknown fields remain load errors (strict decode untouched).
5. `provider.New` refuses a set knob on `type: anthropic` with the openai-face-knobs error; the anthropic request body is unchanged.
6. USAGE.md's provider paragraph documents the knob, its default, and the anthropic refusal.
7. The change lands with the test coverage named in the test handoff, suite green.

## Reviewer note

**Reviewer note:** during the review phase or session, compare the requested task/implementation/change with the current implementation. If anything is missing, trigger a `CHANGE_REQUEST` to the developer responsible for the implementation. This ruling includes code and test changes.

## Round execution constraints

Rounds implementing this spec run jailed inside a worktree sandbox: host-only paths (`~/.local/state/`, other projects' task files, host config, system tooling) are unreachable, and this spec is the round's only brief. Every handoff step is classified at spec time: in-sandbox steps name every file, symbol, and expected shape with paths verified to exist, and their verification is checkable inside the sandbox (tests, build, grep). Repo files are always referenced as repo-root-relative paths (`internal/workflows/run.go`, never `/home/<user>/...`), so they resolve inside the sandbox worktree; host-absolute paths appear only in maintainer-owned steps, where they are host paths by nature. Steps needing host-side evidence or cross-project rulings are maintainer-owned: they carry the exact host-side steps, and the round skips and declares them in its reply — never halts the whole run for them when the rest is completable, and never substitutes a guess for an unanswered probe. Evidence the implementation depends on (wire/payload shapes, sample outputs) is recorded in this spec at spec time, not deferred to the round. This spec is the running record: outcomes and rulings land as new bottom sections, and continuation prompts reference those sections by title.

All handoff steps below are in-sandbox executable: every referenced file exists in the tree at `0e43a1d` (§2), every symbol is named, and verification is `go build` / `go test`. No maintainer-owned steps.

## Handoff (execution-ready)

Phase 1, dev-only session (application code only; test files are not edited in this phase):

1. `internal/config/config.go`: add the knob field to `Provider` (after `ChatTemplateKwargs`, config.go:50) in the form §Q1 resolved; add its enum validation to `validate()` with an error naming the field and the two allowed spellings.
2. `internal/provider/provider.go`: extend the anthropic-face guard (provider.go:134-136) to include the new knob, same error pattern as the thinking knobs.
3. `internal/provider/openai.go`: add `MaxTokens int64` with tag `max_tokens,omitempty` beside `MaxCompletionTokens` (openai.go:224); in `buildRequest` (openai.go:74-88) set exactly one of the two fields from the resolved knob, default unchanged.
4. `USAGE.md`: extend the provider paragraph (USAGE.md:65) with the knob, its default, the enum values, and the anthropic-face refusal.

If any step breaks an existing test, record the breakage (file, what failed, why expected) for phase 2 and move on.

Phase 2, test-only session (test files and the full suite only):

5. `internal/config/config_test.go`: both enum spellings load clean; `max_tokens_field` set on an anthropic-type config is a load error only if §Q1 chose load-time face validation — otherwise it loads and `provider.New` rejects it (match whatever §Q1 decided); an unknown enum value is a load error naming the field.
6. `internal/provider/provider_test.go`: add a case to the mutation table (provider_test.go:125) setting the knob on the anthropic type; `New` returns the openai-face-knobs error.
7. `internal/provider/openai_test.go`: default path — decode the outgoing body and assert `max_completion_tokens` is present with the expected value and the `max_tokens` key is absent (decode into a map for the key-absence proof; the existing typed-struct decoding at openai_test.go:54 cannot see a missing key); flipped path — the reverse assertion, value unchanged.
8. Test round: run the full suite to green — `go test ./...`.
9. Bookkeeping: flip this spec's `Status:` to `implemented (<YYYY-MM-DD>)`.
10. Bookkeeping: update this spec's index row in `specs/spec-index.md` with the completion datetime (`YYYY-MM-DD HH:MM`); never leave the row at its pre-work status.

Test handoff: phase 2 changes `internal/config/config_test.go` (enum acceptance/rejection per §Acceptance criteria 3-4), `internal/provider/provider_test.go` (anthropic-face refusal, criterion 5), and `internal/provider/openai_test.go` (wire-shape default and flipped, criteria 1-2, with map-based key-absence assertions). No other test files change.

Verification: `go build -o /dev/null ./...` then `go test ./...`.
