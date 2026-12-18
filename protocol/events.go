// Event payloads (§2.7). Every Kind carries exactly one typed payload;
// these structs are the contract callers switch on, so they live beside
// the event vocabulary in protocol and import nothing internal.
package protocol

import (
	"encoding/json"
	"errors"
)

// StartedPayload rides EventStarted: the session UUID, emitted first so
// the caller can record it before the round completes (§5.3).
type StartedPayload struct {
	Session string `json:"session"`
}

// ToolCallPayload rides EventToolCall: the call the model issued, verbatim.
type ToolCallPayload struct {
	Call ToolCall `json:"call"`
}

// ToolResultPayload rides EventToolResult: the result text, truncated to
// the harness's event cap (the store keeps the full text).
type ToolResultPayload struct {
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// TextPayload rides EventText: one settled assistant turn's reply text,
// verbatim and uncapped — the round's model output crossing to the caller.
// A turn that replies without calling deliver still crosses here, so the
// deliver payload alone is not the round's caller-visible output.
type TextPayload struct {
	Text string `json:"text"`
}

// UsagePayload rides EventUsage: one request's raw token totals (§2.1).
// CostSource names where the cost figure came from — reported,
// price_table, or tokens_only (no dollars figure exists).
type UsagePayload struct {
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CostDollars      float64 `json:"cost_dollars"`
	CostSource       string  `json:"cost_source"`
}

// NotePayload rides EventNote: the notebook bumped (§2.3).
type NotePayload struct {
	Version int `json:"version"`
	Entries int `json:"entries"`
}

// WarningPayload rides EventWarning: budget warnings and the
// accepted-with-violations notice reach the caller here (§2.5, §2.6).
type WarningPayload struct {
	Message string `json:"message"`
}

// DeliveredPayload rides EventDelivered: the delivery tool's payload,
// normalized and structurally valid.
type DeliveredPayload struct {
	Payload json.RawMessage `json:"payload"`
}

// PartialPayload rides EventPartial: a braked round's delivery plus the
// brake that forced the close (§2.5).
type PartialPayload struct {
	Payload json.RawMessage `json:"payload"`
	Reason  string          `json:"reason"`
}

// FailedPayload rides EventFailed: the declared class and why.
type FailedPayload struct {
	Class  string `json:"class"`
	Reason string `json:"reason"`
}

// StatusRound is one serve-registry row in a StatusPayload: the round's
// id, whether it is still live (false = its terminal is buffered), and
// how many events its buffer holds.
type StatusRound struct {
	ID     string `json:"id"`
	Live   bool   `json:"live"`
	Events int64  `json:"events"`
}

// StatusPayload rides EventStatus: the serve registry's snapshot (§5.1).
// It answers a `status` frame with one connection-local event — seq -1,
// never buffered into any round's history — listing every registered
// round; rounds whose buffers were evicted are not listed.
type StatusPayload struct {
	Rounds []StatusRound `json:"rounds"`
}

// The failure classes a FailedPayload may carry. Provider deaths use the
// taxonomy names (§2.1); loop deaths use the loop's own declared classes.
const (
	ClassTerminal      = "terminal"
	ClassRetriable     = "retriable"
	ClassAPIExhausted  = "api-exhausted"
	ClassContextWindow = "context-window"
	ClassKilled        = "killed"
	ClassLivelock      = "livelock"
	ClassNoDelivery    = "no-delivery"
	ClassBudget        = "budget"
	ClassStuck         = "stuck"
	ClassDelivery      = "delivery-invalid"
	ClassStalled       = "stalled"
)

// ClassOf names the taxonomy class of a provider or store error, decided
// on type with errors.Is, never on strings (§2.1).
func ClassOf(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrAPIExhausted):
		return ClassAPIExhausted
	case errors.Is(err, ErrContextWindow):
		return ClassContextWindow
	case errors.Is(err, ErrRetriable):
		return ClassRetriable
	default:
		return ClassTerminal
	}
}
