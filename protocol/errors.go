package protocol

import "errors"

// The error classes of a round (§2.1). Wire and loop errors wrap one of
// these sentinels; callers decide on class with errors.Is/As, never string
// matching.
var (
	// ErrRetriable marks 429/5xx/network failures: bounded retry with
	// backoff, honoring Retry-After up to a ceiling.
	ErrRetriable = errors.New("retriable")
	// ErrAPIExhausted marks quota/billing exhaustion, its own class: a
	// retry opens a fresh session rather than stacking onto a poisoned
	// one (§7).
	ErrAPIExhausted = errors.New("api exhausted")
	// ErrContextWindow marks a prompt that cannot fit the model window;
	// preflight refuses it before send (§7).
	ErrContextWindow = errors.New("context window")
	// ErrTerminal marks every other non-retriable failure: no retry helps.
	ErrTerminal = errors.New("terminal")
)
