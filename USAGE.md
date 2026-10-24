# hands — usage

hands is consumed by linking the Go module and calling `loop.Run` in-process (typed request and events from the top-level `protocol` package — the embedder-facing stability contract), or by driving the standalone `hands` CLI. Both surfaces are under construction; this file grows as they land.

- Configuration: `~/.config/hands/config.yaml` — provider-only YAML (design §4): wire knobs on `provider`, plus `context.import` and `run` defaults. The loader lives in `internal/config`; unknown fields, a missing `provider.type`, and one-wire knobs on the wrong wire are load errors.
- CLI verbs (`round`, `resume`, `export`, `sessions`, `config init`): TODO.
- `hands serve` — WebSocket transport over the unix socket: TODO.
