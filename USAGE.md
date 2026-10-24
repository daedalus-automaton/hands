# hands — usage

hands is consumed by linking the Go module and calling `loop.Run` in-process (typed request and events from the top-level `protocol` package — the embedder-facing stability contract), or by driving the standalone `hands` CLI. Both surfaces are under construction; this file grows as they land.

- Configuration: `~/.config/hands/config.yaml` — provider-only YAML (design §4): wire knobs on `provider`, plus `context.import` and `run` defaults. The loader lives in `internal/config`; unknown fields, a missing `provider.type`, and one-wire knobs on the wrong wire are load errors.
- Tools: `tools.New(worktree, delivery)` builds the model's jailed surface (design §2.3) — `list`, `read`, `grep`, `glob`, `note`, `edit`, `write`, `webfetch`, and the delivery tool. Paths are relative to the worktree root, never leave it (symlinks resolved), and refusals come back as plain-language text from the closed vocabulary (secret files, binaries, oversized, non-regular) — never as program errors.
- CLI verbs (`round`, `resume`, `export`, `sessions`, `config init`): TODO.
- `hands serve` — WebSocket transport over the unix socket: TODO.
