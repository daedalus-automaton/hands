package loop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daedalus-automaton/hands/internal/provider"
	"github.com/daedalus-automaton/hands/internal/tools"
	"github.com/daedalus-automaton/hands/protocol"
)

// Tool-side behavior (§2.3, §2.5, §2.6): execution, refusal-aware
// livelock detection, the stalled strike cap, delivery validation with one
// free correction, the notebook re-injection, and the no-tool-call
// tolerance.

// runCalls executes one turn's tool calls in order. The delivery call is
// the round's possible exit; the rest record results and may trip the
// livelock brake. Every error path returns the already-emitted terminal
// event beside its error — drive's invariant.
func (r *runner) runCalls(calls []protocol.ToolCall) (*protocol.Event, error) {
	worked := false
	for _, call := range calls {
		result, term, err := r.execute(call)
		if term != nil || err != nil {
			return term, err
		}
		if call.Name == r.deliverName {
			if term, derr := r.afterDelivery(result); term != nil || derr != nil {
				return term, derr
			}
			continue
		}
		worked = true
	}
	if err := r.reinjectPad(); err != nil {
		ev, ferr := r.fail(protocol.ClassTerminal, storeFail(err), err)
		return ev, ferr
	}
	if worked {
		r.noTool = 0
	}
	return nil, nil
}

// execute runs one call: event in, tool ran, result message appended and
// stored, result event out (truncated per §2.7), livelock watched. A
// non-nil term carries the round's emitted Failed event for livelock.
func (r *runner) execute(call protocol.ToolCall) (string, *protocol.Event, error) {
	r.emit(r.event(protocol.EventToolCall, protocol.ToolCallPayload{Call: call}))
	result := r.invoke(call)
	full := result
	if r.pendingWarn != "" {
		full += "\n\n" + strings.TrimSpace(r.pendingWarn)
		r.pendingWarn = ""
	}
	kind := protocol.MessageToolResult
	msg := protocol.Message{Kind: kind, CallID: call.ID, Text: full}
	if err := r.record(msg); err != nil {
		ev, ferr := r.fail(protocol.ClassTerminal, storeFail(err), err)
		return "", ev, ferr
	}
	payload := protocol.ToolResultPayload{CallID: call.ID, Name: call.Name, Text: full}
	if len(payload.Text) > eventTextCap {
		payload.Text = clipRunes(payload.Text, eventTextCap)
		payload.Truncated = true
	}
	r.emit(r.event(protocol.EventToolResult, payload))
	if term, serr := r.stalled(call, result); term != nil || serr != nil {
		return "", term, serr
	}
	if call.Name != r.deliverName {
		if term, lerr := r.livelock(call, result); term != nil || lerr != nil {
			return "", term, lerr
		}
	}
	return result, nil, nil
}

// invoke calls the named tool from the phase's tool set — the closing
// phase offers the delivery tool only (§2.5). A tool the round's allowlist
// scoped out refuses from the closed vocabulary (spec 002, §6 step 5); an
// unknown name is plain-language result text the model can correct (§2.3);
// neither is ever a program error.
func (r *runner) invoke(call protocol.ToolCall) string {
	for _, t := range r.phaseTools() {
		if name, _ := t.Def(); name == call.Name {
			return t.Call(r.execCtx(), call.Args)
		}
	}
	if r.set.Denies(call.Name) {
		return tools.NotAllowed(call.Name)
	}
	return "error: unknown tool " + strconv.Quote(call.Name) + " — use one of the tools offered this turn"
}

// livelock hashes the normalized call (§2.4) and kills the round on the
// third identical successful call in a row — stream liveness proves
// nothing about progress (§7). Refusals and errors break the pattern:
// a failing call is not a livelock, it is the model being told why — the
// stalled cap bounds how often that can repeat.
func (r *runner) livelock(call protocol.ToolCall, result string) (*protocol.Event, error) {
	if !callSucceeded(result) {
		r.lockKey, r.lockRun = "", 0
		return nil, nil
	}
	key := callHash(call)
	if key != r.lockKey {
		r.lockKey, r.lockRun = key, 1
		return nil, nil
	}
	r.lockRun++
	if r.lockRun < 3 {
		return nil, nil
	}
	reason := "livelock: the same successful call ran three times in a row (" + call.Name + ")"
	return r.fail(protocol.ClassLivelock, reason, fmt.Errorf("%s: %w", reason, protocol.ErrTerminal))
}

// callSucceeded applies the closed result vocabulary: refusals and errors
// are declared prefixes on the result text (§2.3).
func callSucceeded(result string) bool {
	return !strings.HasPrefix(result, "error:") && !strings.HasPrefix(result, "refused (")
}

// stalled strikes the round out on failCap consecutive failed or refused
// calls (§2.6): the model is told why each time, but a regenerated call —
// even one token different in the args — escapes the byte-identical
// livelock brake, so without a strike of its own the round burns the wire
// until the caller kills it. Any success resets the run, and so does a
// call-free turn (noToolTurn).
func (r *runner) stalled(call protocol.ToolCall, result string) (*protocol.Event, error) {
	if callSucceeded(result) {
		r.failRun = 0
		return nil, nil
	}
	r.failRun++
	if r.failRun < failCap {
		return nil, nil
	}
	reason := "stalled: " + strconv.Itoa(r.failRun) + " tool calls in a row all failed (" + call.Name + ")"
	return r.fail(protocol.ClassStalled, reason, fmt.Errorf("%s: %w", reason, protocol.ErrTerminal))
}

// callHash is the normalized call identity: name plus canonicalized
// arguments (map keys sorted by re-decode), hashed.
func callHash(call protocol.ToolCall) string {
	var canon any
	if len(call.Args) > 0 {
		_ = json.Unmarshal(call.Args, &canon)
	}
	encoded, err := json.Marshal(canon)
	if err != nil {
		encoded = call.Args
	}
	sum := sha256.Sum256(append([]byte(call.Name+"\x00"), encoded...))
	return hex.EncodeToString(sum[:])
}

// afterDelivery decides the round's exit for a delivery call (§2.6): the
// payload is validated against the caller's schema, with one free
// correction round listing the violations; the second violation fails the
// round. A braked round takes what it can get — a closing delivery is
// accepted with a declared warning when it still violates.
func (r *runner) afterDelivery(result string) (*protocol.Event, error) {
	if !strings.HasPrefix(result, "delivered") {
		// The delivery tool refused the arguments; its reason rode the
		// result. One free retry, then the round fails declared.
		if r.deliveryUsed {
			return r.fail(protocol.ClassDelivery, "the delivery arguments were rejected twice ("+result+")",
				fmt.Errorf("delivery rejected twice: %w", protocol.ErrTerminal))
		}
		r.deliveryUsed = true
		return nil, nil
	}
	payload, _ := r.set.Delivery.Payload()
	violations := validatePayload(payload, r.req.Delivery.Schema)
	if r.closing != "" {
		if len(violations) > 0 {
			msg := "[hands]: delivery accepted with violations: " + strings.Join(violations, "; ")
			r.emit(r.event(protocol.EventWarning, protocol.WarningPayload{Message: msg}))
		}
		return r.partial(protocol.PartialPayload{Payload: payload, Reason: r.closing}), nil
	}
	if len(violations) == 0 {
		return r.delivered(protocol.DeliveredPayload{Payload: payload}), nil
	}
	if r.deliveryUsed {
		return r.fail(protocol.ClassDelivery, "the delivery violates the schema again: "+strings.Join(violations, "; "),
			fmt.Errorf("delivery invalid twice: %w", protocol.ErrTerminal))
	}
	r.deliveryUsed = true
	correction := "[hands]: the delivery payload does not match the schema:\n- " +
		strings.Join(violations, "\n- ") + "\nCall " + r.deliverName + " again with a corrected payload."
	if err := r.record(protocol.Message{Kind: protocol.MessageUser, Text: correction}); err != nil {
		ev, ferr := r.fail(protocol.ClassTerminal, storeFail(err), err)
		return ev, ferr
	}
	return nil, nil
}

// reinjectPad re-injects the notebook after any bump (§2.3): the previous
// pad message stubs, the fresh pad rides as a user message, findings
// survive pruning. ponytail: the pad restarts empty on a resume — its
// latest text survives in the replayed history, but entries are not
// re-parsed into the live notebook.
func (r *runner) reinjectPad() error {
	version, text := r.set.Notebook.Snapshot()
	if version == 0 || version == r.padVersion {
		return nil
	}
	if r.padMsg >= 0 && r.padMsg < len(r.conv) {
		r.conv[r.padMsg].Text = "[notebook v" + strconv.Itoa(r.padVersion) + " superseded by v" + strconv.Itoa(version) + "]"
	}
	msg := protocol.Message{Kind: protocol.MessageUser,
		Text: "[hands notebook v" + strconv.Itoa(version) + "]\n\n" + text}
	if err := r.record(msg); err != nil {
		return err
	}
	r.padMsg = len(r.conv) - 1
	r.padVersion = version
	r.emit(r.event(protocol.EventNote, protocol.NotePayload{
		Version: version,
		Entries: r.set.Notebook.Len(),
	}))
	return nil
}

// noToolTurn applies the tolerance (§2.6): the first turn without a tool
// call earns a reminder; the second consecutive one fails the round
// declared. On the first strike, a content-bearing reply recovers through
// the seat instead of being re-asked on the same model — a greedy decode
// reproduces its own answer, so the same-model reminder cannot change the
// outcome (deliver-recovery).
func (r *runner) noToolTurn(prose string) (*protocol.Event, error) {
	r.failRun = 0 // a call-free turn ends any run of failing calls
	r.noTool++
	if r.noTool < 2 {
		if term, ferr := r.recoverProse(prose); term != nil || ferr != nil {
			return term, ferr
		}
		msg := protocol.Message{Kind: protocol.MessageUser,
			Text: "[hands]: that turn made no tool call. Continue with the tools, or call " + r.deliverName + " to finish."}
		if err := r.record(msg); err != nil {
			ev, ferr := r.fail(protocol.ClassTerminal, storeFail(err), err)
			return ev, ferr
		}
		return nil, nil
	}
	reason := "no tool call in " + strconv.Itoa(r.noTool) + " consecutive turns and nothing delivered"
	return r.fail(protocol.ClassNoDelivery, reason, fmt.Errorf("%s: %w", reason, protocol.ErrTerminal))
}

// recoverProse runs the recovery seat on a stranded no-tool-call reply and
// returns the round's terminal event when it lands, with its error set
// exactly when the terminal is Failed. The seat — a different model, built
// by the caller's Knobs.Seat for Request.RecoveryModel — transcribes the
// prose into the delivery payload, which then passes the same
// normalization and schema validation as a delivery call, and, on a braked
// round, the same accept-with-violations rule. Anything short of a usable
// payload — no seat wired, degenerate prose, an unreachable or unusable
// seat — announces itself as a warning and returns nil, and the historical
// reminder runs. A caller kill landing inside the seat's round-trip routes
// to the declared killed terminal instead — degrading would record the
// reminder under a dead context and blame the seat for the caller's own
// cancellation. The seat only ever replaces the first strike's reminder;
// the second strike is always this method's caller's terminal.
func (r *runner) recoverProse(prose string) (*protocol.Event, error) {
	if r.req.RecoveryModel == "" || r.knobs.Seat == nil || !substantive(prose) {
		return nil, nil
	}
	payload, err := r.seatPayload(prose)
	violations := validatePayload(payload, r.req.Delivery.Schema)
	if err == nil && len(violations) > 0 && r.closing == "" {
		err = fmt.Errorf("the transcribed payload violates the schema: %s", strings.Join(violations, "; "))
	}
	if err == nil && len(violations) > 0 {
		// A braked round takes what it can get (§2.6): the closing delivery
		// rule accepts the violations with a declared warning.
		r.emit(r.event(protocol.EventWarning, protocol.WarningPayload{Message: "[hands]: delivery accepted with violations: " + strings.Join(violations, "; ")}))
	}
	if err != nil {
		// A kill landing inside the seat's round-trip — before the request
		// (surfacing as a wire error off the dead context, never wrapping
		// errKilled) or mid-stream (the drain's killed wrap) — must die
		// declared killed, exactly as a kill anywhere else in the turn.
		if errors.Is(err, errKilled) {
			return r.failErr(err)
		}
		if kerr := r.execCtx().Err(); kerr != nil {
			return r.failErr(fmt.Errorf("%w: %w", errKilled, kerr))
		}
		r.emit(r.event(protocol.EventWarning, protocol.WarningPayload{Message: "[hands]: the recovery seat (" + r.req.RecoveryModel + ") could not recover the reply: " + err.Error()}))
		return nil, nil
	}
	r.emit(r.event(protocol.EventWarning, protocol.WarningPayload{Message: "[hands]: no tool call this turn — the reply's content was recovered through the recovery seat (" + r.req.RecoveryModel + ")"}))
	if r.closing != "" {
		return r.partial(protocol.PartialPayload{Payload: payload, Reason: r.closing}), nil
	}
	return r.delivered(protocol.DeliveredPayload{Payload: payload}), nil
}

// seatPayload asks the seat to transcribe the stranded prose into the
// delivery payload and returns the normalized bytes: a provider on the
// caller's factory, the delivery tool as the seat's only tool with the
// call forced, and the prose as the seat's whole conversation. The seat's
// exchange is ephemeral — nothing is recorded, its usage never touches
// the round's budget — and its stream carries the round's own watchdog
// posture (§2.8): the stream-silence clock re-arms on every received wire
// event, bare keep-alive liveness included, and the caller's kill is
// watched directly, so a byte-alive seat runs as long as the work needs
// while a dead or wedged one errors out instead of hanging the round.
func (r *runner) seatPayload(prose string) (json.RawMessage, error) {
	seat, err := r.knobs.Seat(r.req.RecoveryModel)
	if err != nil {
		return nil, fmt.Errorf("seat provider: %w", err)
	}
	name, schema := r.set.Delivery.Def()
	sctx, cancel := context.WithCancel(r.execCtx())
	defer cancel()
	ch, err := seat.Stream(sctx,
		[]protocol.Message{{Kind: protocol.MessageUser, Text: seatPrompt(name, prose)}},
		[]provider.Tool{{Name: name, Schema: schema}}, name,
		provider.WithMaxOutput(r.maxOut))
	if err != nil {
		return nil, fmt.Errorf("seat request: %w", err)
	}
	var call *protocol.ToolCall
	// once()'s watchdog shape exactly: the timer is rebuilt every
	// iteration, so a received event — a keep-alive comment or a line the
	// face drops — re-arms the clock, and a slow seat prefill outlasting
	// any fixed total survives as long as bytes keep arriving. The kill is
	// watched directly, because a Provider implementation may not close
	// its channel on cancellation; the closing phase detaches (nil: blocks
	// forever), exactly as the main loop's turn does.
	var kill <-chan struct{}
	if r.closing == "" {
		kill = r.ctx.Done()
	}
	for call == nil {
		select {
		case <-time.After(streamSilence):
			cancel()
			return nil, fmt.Errorf("the seat stream went silent for %s", streamSilence)
		case <-kill:
			cancel()
			return nil, fmt.Errorf("%w: %w", errKilled, r.ctx.Err())
		case ev, ok := <-ch:
			if !ok {
				// A cancelled request closes quietly — the drain cannot
				// tell that from a genuine no-call close, so recognize
				// the kill here exactly as once() does.
				if kerr := r.execCtx().Err(); kerr != nil {
					return nil, fmt.Errorf("%w: %w", errKilled, kerr)
				}
				return nil, fmt.Errorf("the seat made no %s call", name)
			}
			switch ev.Kind {
			case provider.WireToolCall:
				if ev.Call.Name == name {
					call = &ev.Call
				}
			case provider.WireFail:
				return nil, fmt.Errorf("the seat stream failed: %w", ev.Err)
			}
		}
	}
	payload, err := tools.NormalizeDelivery(call.Args)
	if err != nil {
		return nil, fmt.Errorf("the seat's %s arguments are unusable: %w", name, err)
	}
	return payload, nil
}

// seatPrompt is the seat's whole conversation: the transcription
// instruction and the stranded reply. hands-internal wiring, not a task
// prompt (R3) — the caller's prompts stay out of it.
func seatPrompt(name, prose string) string {
	return "[hands]: the round's model produced the reply below without calling " + name + ". Transcribe the reply's substance into a " + name + " tool call — the payload fields the tool's schema describes, the same material, nothing invented. Call " + name + " now.\n\n<reply>\n" + prose + "\n</reply>"
}

// substantive reports whether a no-tool-call reply carries content worth a
// seat round: at or above proseFloor trimmed runes once repeated lines and
// sentences are collapsed. Greedy degeneration on local backends loops a
// phrase or a line to unbounded length, so raw length cannot tell a loop
// from work; the collapse is purely structural — split on newline and on
// sentence terminators, count each distinct fragment once, case-folded so
// case-alternating repetition cannot dress a loop up to the floor.
// Over-collapse is safe by construction: it can only demote a round to the
// historical reminder path, never fail one.
func substantive(prose string) bool {
	seen := map[string]bool{}
	unique := 0
	for _, s := range strings.FieldsFunc(prose, func(r rune) bool {
		return r == '\n' || r == '.' || r == '!' || r == '?' || r == '。' || r == '！' || r == '？'
	}) {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		unique += utf8.RuneCountInString(s)
	}
	return unique >= proseFloor
}

// clipRunes cuts s to at most n runes without splitting one.
func clipRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}
