// Package provider is hands's wire client (§2.1, D12): the native
// Anthropic Messages face and the OpenAI-compatible /chat/completions
// face, both with function calling, selected by provider.type. Stdlib
// net/http + encoding/json only — the wire formats are fully owned (§6).
// Both faces stream SSE into one WireEvent vocabulary and hide per-wire
// chunking: tool-call argument fragments accumulate before a call is ever
// emitted, so the loop never sees a shard (§3.4).
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/daedalus-automaton/hands/internal/config"
	"github.com/daedalus-automaton/hands/protocol"
)

// Tool is one function offered to the model; Schema is its JSON Schema,
// passed through to the wire as-is (empty degrades to a bare object).
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// WireEventKind enumerates the one internal event vocabulary both wires
// stream into (§2.1): text delta, thinking block, complete tool call,
// per-request usage, typed failure.
type WireEventKind int

const (
	WireText     WireEventKind = iota // Text: an incremental text delta
	WireThinking                      // Text: an incremental thinking delta
	WireToolCall                      // Call: a complete call — arguments accumulated across chunks
	WireUsage                         // Usage: the request's final token totals
	WireFail                          // Err: a typed failure; the stream closes right after
)

// WireEvent is one fact of a streaming completion; the fields beyond Kind
// stay zero.
type WireEvent struct {
	Kind  WireEventKind
	Text  string            // WireText, WireThinking
	Call  protocol.ToolCall // WireToolCall
	Usage Usage             // WireUsage
	Err   error             // WireError
}

// Provider is one wire face (§3.2). force names the tool that tool_choice
// pins to ("" = the model chooses). opts carries the loop's per-request
// overrides — the window preflight's output clamp (§2.4) rides there, not
// in config. The returned error covers request setup and pre-stream
// failures after retries; once the channel exists, failures arrive as
// WireError events and the channel always closes.
type Provider interface {
	Stream(ctx context.Context, conv []protocol.Message, tools []Tool, force string, opts ...CallOption) (<-chan WireEvent, error)
	// Window returns the provider's context-window size and configured
	// output ceiling — the loop's preflight inputs (§2.4). The window
	// defaults when config leaves it unset, because preflight without a
	// window would silently refuse nothing.
	Window() (contextTokens, maxOutput int64)
}

// callOpts is the per-request override set applied by CallOptions.
type callOpts struct {
	maxOutput int64 // 0 = the configured default
}

// CallOption overrides one request without touching the provider's config.
type CallOption func(*callOpts)

// WithMaxOutput clamps this request's output ceiling — the loop's window
// preflight (§2.4) uses it so an outgoing prompt always leaves room for
// the reply.
func WithMaxOutput(n int64) CallOption {
	return func(o *callOpts) { o.maxOutput = n }
}

// applyOpts folds options over the defaults.
func applyOpts(opts []CallOption) callOpts {
	var o callOpts
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// The bounded retry posture (§2.1): few attempts, exponential backoff, and
// a Retry-After honored only up to the same ceiling.
const (
	maxAttempts = 4
	backoffBase = 500 * time.Millisecond
	waitCeiling = 30 * time.Second
)

// wire is the plumbing both faces share: resolved knobs, one HTTP client
// carrying the per-request timeout (§2.1), and the price table.
type wire struct {
	cfg    config.Provider
	client *http.Client
	prices Prices
}

// New builds the wire face cfg.Type names (D12). cfg carries resolved
// values — it need not have come from config.Load, so the model and type
// rules are re-checked here; enum knobs like thinking stay config.Load's
// job. prices is the caller's optional cost table (§3.4); nil means
// report-or-tokens-only.
func New(cfg config.Provider, prices Prices) (Provider, error) {
	if cfg.Model == "" {
		return nil, fmt.Errorf("provider: model is required")
	}
	w := wire{
		cfg:    cfg,
		client: &http.Client{Timeout: requestTimeout(cfg.TimeoutMS)},
		prices: prices,
	}
	switch cfg.Type {
	case "anthropic":
		return &anthropicWire{wire: w, url: endpoint(cfg.URL, "https://api.anthropic.com", "/v1/messages")}, nil
	case "openai":
		return &openaiWire{wire: w, url: endpoint(cfg.URL, "https://api.openai.com", "/v1/chat/completions")}, nil
	case "":
		return nil, fmt.Errorf("provider: type is required (anthropic or openai)")
	default:
		return nil, fmt.Errorf("provider: unknown type %q (want anthropic or openai)", cfg.Type)
	}
}

// endpoint joins a base URL (defaulting when unset) with the wire's path.
// A base that already spells the wire's tail is used verbatim:
// OpenAI-compatible providers in the wild do not share one version prefix
// (…/v1, …/v4, …/openai/v1), so a base naming the full endpoint means
// exactly that, not a prefix to append to.
func endpoint(base, fallback, path string) string {
	if base == "" {
		base = fallback
	}
	base = strings.TrimSuffix(base, "/")
	if tail := wireTail(path); tail != "" && strings.HasSuffix(base, tail) {
		return base
	}
	return base + path
}

// wireTail is the wire path without its leading version segment — the
// part a fully-spelled endpoint URL ends with ("/chat/completions",
// "/messages").
func wireTail(path string) string {
	rest := path[1:]
	if i := strings.Index(rest, "/"); i >= 0 {
		return rest[i:]
	}
	return ""
}

// requestTimeout defaults the per-request ceiling: zero config must still
// mean "a stuck read can never hang a round" (§2.1), never unlimited.
func requestTimeout(ms int64) time.Duration {
	if ms <= 0 {
		return 10 * time.Minute
	}
	return time.Duration(ms) * time.Millisecond
}

// defaultWindowTokens is the preflight window when config leaves
// context_tokens unset: refuse-nothing preflight would be worse than a
// declared default (§2.4).
const defaultWindowTokens = 200_000

// maxOutput defaults the output ceiling both wires require.
func (w *wire) maxOutput() int64 {
	if w.cfg.MaxOutputTokens <= 0 {
		return 16384
	}
	return w.cfg.MaxOutputTokens
}

// Window implements Provider: the sizing knobs the loop's preflight reads
// (§2.4), each defaulted when config left it at zero.
func (w *wire) Window() (int64, int64) {
	ct := w.cfg.ContextTokens
	if ct <= 0 {
		ct = defaultWindowTokens
	}
	return ct, w.maxOutput()
}

// do issues the request with bounded exponential backoff (§2.1):
// retriable failures — transport and classified statuses — retry,
// honoring Retry-After up to waitCeiling; everything else returns typed
// at once. newReq builds a fresh request per attempt, since an attempt
// consumes its body reader. parseErr classifies a non-2xx body.
func (w *wire) do(ctx context.Context, newReq func() (*http.Request, error), parseErr func(status int, body []byte) *WireError) (*http.Response, error) {
	var last *WireError
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if last != nil {
			if err := waitRetry(ctx, last.After, backoffDelay(attempt)); err != nil {
				return nil, err
			}
		}
		req, err := newReq()
		if err != nil {
			return nil, wireErr(protocol.ErrTerminal, 0, "request", err.Error())
		}
		resp, err := w.client.Do(req)
		if err != nil {
			last = &WireError{Class: protocol.ErrRetriable, Msg: err.Error(), Err: err}
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		last = classifyResponse(resp, parseErr)
		if last.Class != protocol.ErrRetriable {
			return nil, last
		}
	}
	return nil, last
}

// classifyResponse drains and closes a non-2xx response into a typed
// error carrying its Retry-After, if the provider stated one.
func classifyResponse(resp *http.Response, parseErr func(status int, body []byte) *WireError) *WireError {
	body := readErrorBody(resp.Body)
	resp.Body.Close()
	we := parseErr(resp.StatusCode, body)
	we.After = retryAfter(resp.Header)
	return we
}

// backoffDelay is the wait before attempt n (2-based): 500ms doubling,
// capped at waitCeiling.
func backoffDelay(attempt int) time.Duration {
	if attempt <= 1 {
		return 0
	}
	if d := backoffBase << uint(attempt-2); d > 0 && d <= waitCeiling {
		return d
	}
	return waitCeiling
}

// waitRetry sleeps out one retry: the provider's Retry-After when stated,
// else the exponential backoff — never past waitCeiling (§2.1).
func waitRetry(ctx context.Context, after, backoff time.Duration) error {
	d := backoff
	if after > d {
		d = after
	}
	if d > waitCeiling {
		d = waitCeiling
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return &WireError{Class: protocol.ErrTerminal, Err: ctx.Err(), Msg: "canceled during retry backoff"}
	case <-t.C:
		return nil
	}
}

// retryAfter parses the Retry-After header (delta-seconds or HTTP-date);
// 0 when absent or malformed. waitRetry applies the ceiling.
func retryAfter(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// readErrorBody drains a non-2xx body, capped, for classification.
func readErrorBody(r io.Reader) []byte {
	b, _ := io.ReadAll(io.LimitReader(r, 64<<10))
	return b
}

// checkStream enforces the shared Stream preconditions: a conversation to
// send, and a forced tool that was actually offered.
func checkStream(conv []protocol.Message, tools []Tool, force string) error {
	if len(conv) == 0 {
		return fmt.Errorf("provider: empty conversation")
	}
	if force == "" {
		return nil
	}
	for _, t := range tools {
		if t.Name == force {
			return nil
		}
	}
	return fmt.Errorf("provider: forced tool %q is not among the offered tools", force)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
