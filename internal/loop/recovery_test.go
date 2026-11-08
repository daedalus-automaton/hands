package loop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/daedalus-automaton/hands/internal/provider"
	"github.com/daedalus-automaton/hands/protocol"
)

// The recovery seat (deliver-recovery): a no-tool-call reply carrying
// substantive prose is transcribed into the delivery payload by a second
// model on the first strike, instead of riding the same-model reminder to
// the no-delivery terminal — a greedy decode reproduces its own answer, so
// only a different model can change the outcome. The tests pin the
// observable contract: the seat's request shape (the stranded reply alone,
// the delivery tool forced), the same normalization and schema validation
// a delivery call gets, the ephemeral exchange (no store rows, no usage),
// one seat attempt per no-tool-call streak, the unchanged strike terminal,
// the braked round's partial, and the killed terminal for a caller kill
// inside the seat's round-trip.

// recoveryProse is a stranded reply worth a seat round: well over
// proseFloor trimmed runes once lines and sentences are collapsed.
func recoveryProse() string {
	lines := []string{
		"I read the notes file at the worktree root and found two lines inside it.",
		"The first line says alpha line and the second one says beta line.",
		"No file in the worktree was created or edited during this round.",
		"A grep over the folder turns up no other mention of alpha anywhere.",
		"The task asked for a summary and that summary is ready for the delivery call.",
		"Both lines are plain text and neither one was modified by this round.",
	}
	return strings.Join(lines, "\n")
}

// loopingProse is the greedy-degeneration shape: raw length far past the
// floor that collapses to one repeated sentence underneath it.
func loopingProse() string { return strings.Repeat("All work is done now. ", 40) }

// seatStub scripts a seat provider behind Knobs.Seat; the returned func
// counts factory invocations — how the tests tell a seat attempt from a
// seat that was never asked.
func seatStub(t *testing.T, turns ...fakeTurn) (Knobs, *fakeProvider, func() int) {
	t.Helper()
	seat := newFakeProvider(0, 0, turns...)
	engaged := 0
	knobs := Knobs{Seat: func(model string) (provider.Provider, error) {
		engaged++
		return seat, nil
	}}
	return knobs, seat, func() int { return engaged }
}

// warningTexts collects the round's warning messages.
func warningTexts(t *testing.T, res *result) []string {
	t.Helper()
	var out []string
	for _, ev := range res.events {
		if p, ok := ev.Payload.(protocol.WarningPayload); ok {
			out = append(out, p.Message)
		}
	}
	return out
}

// The core property: the stranded prose turn is re-asked on the seat's
// model — never re-decoded on the round's own — and the seat's forced
// delivery call delivers the round. The request the seat sees is the
// transcription instruction and the reply alone (R3: the caller's prompts
// stay out of hands' internal wiring), the seat's usage never bills the
// round, and the exchange leaves no store rows.
func TestRunRecoverySeatTranscribesProseIntoDelivery(t *testing.T) {
	h := newHarness(t)
	prompt := "summarize the notes"
	knobs, seat, engaged := seatStub(t, fakeTurn{
		Calls: []protocol.ToolCall{deliverCall("s1", `{"summary": "transcribed from the prose"}`)},
		// A seat run must not bill the round: nine million input tokens
		// ride this turn, and the round carries no usage events at all.
		Usage: &provider.Usage{InputTokens: 9_000_000, CostSource: provider.CostTokensOnly},
	})
	p := newFakeProvider(0, 0, fakeTurn{Text: recoveryProse()})
	req := testRequest(h.worktree, prompt)
	req.RecoveryModel = "seat-model"
	res := runRound(h, nil, p, req, knobs)

	session := assertStream(t, res, req.RoundID)
	term := terminalOf(t, res)
	if term.Kind != protocol.EventDelivered {
		t.Fatalf("terminal %s (err %v), want delivered through the seat", term.Kind, res.err)
	}
	payload, ok := term.Payload.(protocol.DeliveredPayload)
	if !ok || !strings.Contains(string(payload.Payload), "transcribed from the prose") {
		t.Fatalf("delivered payload %#v, want the seat's transcription", term.Payload)
	}
	wantKinds(t, res, "started", "text", "warning", "delivered")

	// The recovery is declared as a warning naming the seat's model.
	warnings := warningTexts(t, res)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "recovered through the recovery seat") ||
		!strings.Contains(warnings[0], "seat-model") {
		t.Fatalf("recovery warnings %v, want one naming the seat's model", warnings)
	}

	// The stranded turn was never re-asked on the round's own model: the
	// main provider saw exactly one request, and the seat's factory exactly
	// one engagement for the recovery model.
	if got := len(p.recorded()); got != 1 {
		t.Fatalf("%d requests to the round's provider, want 1 — recovery never re-decodes on the same model", got)
	}
	if engaged() != 1 {
		t.Fatalf("seat factory engaged %d times, want 1", engaged())
	}

	// The seat's request: one user turn — the transcription instruction and
	// the stranded reply verbatim, the round's own prompt nowhere in it —
	// with the delivery tool alone and the call forced.
	calls := seat.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d seat requests, want 1", len(calls))
	}
	call := calls[0]
	if len(call.Conv) != 1 || call.Conv[0].Kind != protocol.MessageUser {
		t.Fatalf("seat conversation %+v, want a single user turn", call.Conv)
	}
	text := call.Conv[0].Text
	for _, want := range []string{"[hands]:", "Call deliver now", recoveryProse()} {
		if !strings.Contains(text, want) {
			t.Errorf("seat prompt %q lacks %q", text, want)
		}
	}
	if strings.Contains(text, prompt) {
		t.Errorf("seat prompt leaks the round's own prompt (R3): %q", text)
	}
	if len(call.Tool) != 1 || call.Tool[0] != "deliver" || call.Force != "deliver" {
		t.Fatalf("seat offered %v forced %q, want the delivery tool alone, forced", call.Tool, call.Force)
	}
	if call.OptsSent != 1 {
		t.Errorf("seat request carried %d CallOptions, want the output clamp", call.OptsSent)
	}

	// The seat's exchange is ephemeral: its nine-million-token usage never
	// surfaced, and the store holds only the round's own rows — no
	// reminder, no seat conversation.
	for _, ev := range res.events {
		if _, ok := ev.Payload.(protocol.UsagePayload); ok {
			t.Error("the seat's usage crossed as a usage event; the seat's exchange must not bill the round")
		}
	}
	replay, err := h.store.Replay(context.Background(), session)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	want := []protocol.MessageKind{protocol.MessageSystem, protocol.MessageUser, protocol.MessageAssistant}
	if len(replay) != len(want) {
		t.Fatalf("store holds %d rows, want %d — the seat's exchange must leave no rows", len(replay), len(want))
	}
	for i := range want {
		if replay[i].Kind != want[i] {
			t.Errorf("store row %d is %s, want %s", i, replay[i].Kind, want[i])
		}
	}
}

// The seat's arguments ride the same normalization a delivery call's do
// (§2.3): a single-field object wrapping JSON-in-a-string, or a bare JSON
// string holding the payload, unwraps to the payload — one normalization
// for every producer of delivery arguments.
func TestRunRecoverySeatNormalizesTheSeatsArguments(t *testing.T) {
	tests := []struct {
		name string
		args string
	}{
		{"wrapped single-field object", `{"payload": "{\"summary\": \"unwrapped\"}"}`},
		{"bare JSON string", `"{\"summary\": \"unwrapped\"}"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			knobs, _, _ := seatStub(t, fakeTurn{Calls: []protocol.ToolCall{toolCall("s1", "deliver", tt.args)}})
			p := newFakeProvider(0, 0, fakeTurn{Text: recoveryProse()})
			req := testRequest(h.worktree, "work")
			req.RecoveryModel = "seat-model"
			res := runRound(h, nil, p, req, knobs)

			term := terminalOf(t, res)
			if term.Kind != protocol.EventDelivered {
				t.Fatalf("terminal %s (err %v), want delivered with the unwrapped payload", term.Kind, res.err)
			}
			payload, ok := term.Payload.(protocol.DeliveredPayload)
			if !ok || !strings.Contains(string(payload.Payload), "unwrapped") {
				t.Fatalf("delivered payload %#v, want the unwrapped transcription", term.Payload)
			}
		})
	}
}

// The seat only ever recovers, never wedges: an unreachable or unusable
// seat announces itself as a warning and the historical reminder runs, and
// the round carries on to a normal delivery.
func TestRunUnusableSeatDegradesToTheReminder(t *testing.T) {
	const model = "seat-model"

	assertDegraded := func(t *testing.T, res *result, p *fakeProvider, wantInWarning string) {
		t.Helper()
		term := terminalOf(t, res)
		if term.Kind != protocol.EventDelivered {
			t.Fatalf("terminal %s (err %v), want delivered after the seat's failure degraded", term.Kind, res.err)
		}
		warnings := warningTexts(t, res)
		if len(warnings) != 1 || !strings.Contains(warnings[0], "could not recover the reply") ||
			!strings.Contains(warnings[0], model) || !strings.Contains(warnings[0], wantInWarning) {
			t.Fatalf("recovery warnings %v, want one naming %q, the model, and %q", warnings, model, wantInWarning)
		}
		calls := p.recorded()
		if len(calls) != 2 {
			t.Fatalf("%d requests to the round's provider, want 2", len(calls))
		}
		reminder := calls[1].Conv[len(calls[1].Conv)-1]
		if reminder.Kind != protocol.MessageUser || !strings.Contains(reminder.Text, "made no tool call") {
			t.Errorf("the historical reminder did not ride the second request: %+v", reminder)
		}
	}

	proseThenDeliver := func(t *testing.T) (*harness, *fakeProvider) {
		t.Helper()
		h := newHarness(t)
		p := newFakeProvider(0, 0,
			fakeTurn{Text: recoveryProse()},
			fakeTurn{Calls: []protocol.ToolCall{deliverCall("c2", `{"summary": "reminder worked"}`)}},
		)
		return h, p
	}

	t.Run("seat factory fails", func(t *testing.T) {
		h, p := proseThenDeliver(t)
		engaged := 0
		knobs := Knobs{Seat: func(string) (provider.Provider, error) {
			engaged++
			return nil, errors.New("no such model")
		}}
		req := testRequest(h.worktree, "work")
		req.RecoveryModel = model
		res := runRound(h, nil, p, req, knobs)
		assertDegraded(t, res, p, "no such model")
		if engaged != 1 {
			t.Errorf("seat factory engaged %d times, want 1", engaged)
		}
	})

	t.Run("seat stream fails", func(t *testing.T) {
		h, p := proseThenDeliver(t)
		knobs, seat, engaged := seatStub(t, fakeTurn{Fail: errors.New("connection refused")})
		req := testRequest(h.worktree, "work")
		req.RecoveryModel = model
		res := runRound(h, nil, p, req, knobs)
		assertDegraded(t, res, p, "connection refused")
		if engaged() != 1 || len(seat.recorded()) != 1 {
			t.Errorf("seat engaged %d times with %d stream calls, want one attempt", engaged(), len(seat.recorded()))
		}
	})

	t.Run("seat makes no delivery call", func(t *testing.T) {
		h, p := proseThenDeliver(t)
		knobs, _, _ := seatStub(t, fakeTurn{Text: "the seat answered in prose too"})
		req := testRequest(h.worktree, "work")
		req.RecoveryModel = model
		res := runRound(h, nil, p, req, knobs)
		assertDegraded(t, res, p, "the seat made no deliver call")
	})

	t.Run("seat calls another tool", func(t *testing.T) {
		h, p := proseThenDeliver(t)
		knobs, _, _ := seatStub(t, fakeTurn{Calls: []protocol.ToolCall{toolCall("s1", "read", `{"path": "notes.txt"}`)}})
		req := testRequest(h.worktree, "work")
		req.RecoveryModel = model
		res := runRound(h, nil, p, req, knobs)
		assertDegraded(t, res, p, "the seat made no deliver call")
	})
}

// The transcribed payload passes the same schema validation a delivery
// call's does (§2.6) — but with the directionality flipped: a violating
// transcription is not a correction round, it degrades to the historical
// reminder, and the working phase never accepts violations.
func TestRunSeatViolatingPayloadDegradesToTheReminder(t *testing.T) {
	h := newHarness(t)
	knobs, _, engaged := seatStub(t, fakeTurn{Calls: []protocol.ToolCall{deliverCall("s1", `{"summary": 123}`)}})
	p := newFakeProvider(0, 0,
		fakeTurn{Text: recoveryProse()},
		fakeTurn{Calls: []protocol.ToolCall{deliverCall("c2", `{"summary": "delivered properly"}`)}},
	)
	req := testRequest(h.worktree, "work")
	req.RecoveryModel = "seat-model"
	res := runRound(h, nil, p, req, knobs)

	term := terminalOf(t, res)
	if term.Kind != protocol.EventDelivered {
		t.Fatalf("terminal %s (err %v), want delivered after the degraded transcription", term.Kind, res.err)
	}
	warnings := warningTexts(t, res)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "could not recover the reply") ||
		!strings.Contains(warnings[0], "violates the schema") {
		t.Fatalf("recovery warnings %v, want the schema violation announced once", warnings)
	}
	if engaged() != 1 {
		t.Errorf("seat engaged %d times, want 1", engaged())
	}
	calls := p.recorded()
	reminder := calls[1].Conv[len(calls[1].Conv)-1]
	if reminder.Kind != protocol.MessageUser || !strings.Contains(reminder.Text, "made no tool call") {
		t.Errorf("the historical reminder did not ride the second request: %+v", reminder)
	}
}

// The strike terminal never moves: after a spent seat attempt the second
// consecutive no-tool-call turn still fails no-delivery with the
// historical wording — the seat earns one attempt per streak, not per
// strike.
func TestRunSecondStrikeAlwaysTerminatesEvenWithASeat(t *testing.T) {
	h := newHarness(t)
	knobs, _, engaged := seatStub(t, fakeTurn{Text: "the seat answered in prose too"})
	p := newFakeProvider(0, 0,
		fakeTurn{Text: recoveryProse()},
		fakeTurn{Text: "and the round's model kept going in prose"},
	)
	req := testRequest(h.worktree, "work")
	req.RecoveryModel = "seat-model"
	res := runRound(h, nil, p, req, knobs)

	assertStream(t, res, req.RoundID)
	term := terminalOf(t, res)
	if term.Kind != protocol.EventFailed {
		t.Fatalf("terminal %s, want failed at the second strike", term.Kind)
	}
	payload := failedPayload(t, term)
	if payload.Class != protocol.ClassNoDelivery || !strings.Contains(payload.Reason, "2 consecutive turns") {
		t.Fatalf("failure %s/%q, want no-delivery with the historical wording", payload.Class, payload.Reason)
	}
	if engaged() != 1 {
		t.Errorf("seat engaged %d times, want exactly the first strike's one attempt", engaged())
	}
}

// Strikes reset when tool calls resume, and a later streak earns a fresh
// seat attempt: two streaks in one round ask the seat twice.
func TestRunRecoveryEarnsOneAttemptPerStreak(t *testing.T) {
	h := newHarness(t)
	knobs, _, engaged := seatStub(t,
		fakeTurn{Fail: errors.New("first streak: seat down")},
		fakeTurn{Calls: []protocol.ToolCall{deliverCall("s2", `{"summary": "second streak recovered"}`)}},
	)
	p := newFakeProvider(0, 0,
		fakeTurn{Text: recoveryProse()},
		fakeTurn{Calls: []protocol.ToolCall{toolCall("c1", "read", `{"path": "notes.txt"}`)}},
		fakeTurn{Text: recoveryProse()},
	)
	req := testRequest(h.worktree, "work")
	req.RecoveryModel = "seat-model"
	res := runRound(h, nil, p, req, knobs)

	term := terminalOf(t, res)
	if term.Kind != protocol.EventDelivered {
		t.Fatalf("terminal %s (err %v), want delivered on the second streak's seat attempt", term.Kind, res.err)
	}
	payload, ok := term.Payload.(protocol.DeliveredPayload)
	if !ok || !strings.Contains(string(payload.Payload), "second streak recovered") {
		t.Fatalf("delivered payload %#v, want the second streak's transcription", term.Payload)
	}
	if engaged() != 2 {
		t.Errorf("seat engaged %d times, want one attempt per streak (2)", engaged())
	}
}

// The seat is opt-in twice over: without the request's model it is never
// built, without the wiring it is simply absent — and in both shapes the
// historical reminder path runs with no seat events of its own. A round
// that calls tools normally never engages a wired seat either.
func TestRunSeatStaysIdleWithoutModelOrWiring(t *testing.T) {
	proseTurn := func() fakeTurn { return fakeTurn{Text: recoveryProse()} }
	deliverTurn := func() fakeTurn {
		return fakeTurn{Calls: []protocol.ToolCall{deliverCall("cd", `{"summary": "reminder worked"}`)}}
	}

	t.Run("model named, no seat wired: the historical path with no seat events", func(t *testing.T) {
		h := newHarness(t)
		p := newFakeProvider(0, 0, proseTurn(), deliverTurn())
		req := testRequest(h.worktree, "work")
		req.RecoveryModel = "seat-model"
		res := runRound(h, nil, p, req, Knobs{})

		term := terminalOf(t, res)
		if term.Kind != protocol.EventDelivered {
			t.Fatalf("terminal %s (err %v), want delivered on the historical path", term.Kind, res.err)
		}
		if warnings := warningTexts(t, res); len(warnings) != 0 {
			t.Errorf("unwired seat announced %v, want no events of its own", warnings)
		}
	})

	t.Run("seat wired, no model named: the factory is never called", func(t *testing.T) {
		h := newHarness(t)
		knobs, _, engaged := seatStub(t, fakeTurn{Calls: []protocol.ToolCall{deliverCall("s1", `{"summary": "asked"}`)}})
		p := newFakeProvider(0, 0, proseTurn(), deliverTurn())
		req := testRequest(h.worktree, "work") // RecoveryModel stays empty — the default
		res := runRound(h, nil, p, req, knobs)

		term := terminalOf(t, res)
		if term.Kind != protocol.EventDelivered {
			t.Fatalf("terminal %s (err %v), want delivered on the historical path", term.Kind, res.err)
		}
		if engaged() != 0 {
			t.Errorf("seat factory engaged %d times with no model named, want 0", engaged())
		}
	})

	t.Run("wired seat never engages on a tool-calling round", func(t *testing.T) {
		h := newHarness(t)
		knobs, _, engaged := seatStub(t, fakeTurn{Calls: []protocol.ToolCall{deliverCall("s1", `{"summary": "asked"}`)}})
		p := newFakeProvider(0, 0,
			fakeTurn{Calls: []protocol.ToolCall{toolCall("c1", "read", `{"path": "notes.txt"}`)}},
			deliverTurn(),
		)
		req := testRequest(h.worktree, "work")
		req.RecoveryModel = "seat-model"
		res := runRound(h, nil, p, req, knobs)

		term := terminalOf(t, res)
		if term.Kind != protocol.EventDelivered {
			t.Fatalf("terminal %s (err %v), want delivered", term.Kind, res.err)
		}
		if engaged() != 0 {
			t.Errorf("seat engaged %d times on a round that never lacked a tool call, want 0", engaged())
		}
	})
}

// A braked round's stranded closing turn recovers through the seat too,
// and ends partial naming the brake — with violations accepted and
// declared, like any closing delivery (§2.5, §2.6).
func TestRunBrakedRoundRecoversThroughTheSeatAsPartial(t *testing.T) {
	brakedProseRound := func(t *testing.T, seatTurn fakeTurn) (*harness, *fakeProvider, protocol.Request, Knobs) {
		t.Helper()
		h := newHarness(t)
		knobs, _, _ := seatStub(t, seatTurn)
		p := newFakeProvider(0, 0,
			fakeTurn{
				Calls: []protocol.ToolCall{toolCall("c1", "note", `{"text": "progress"}`)},
				Usage: &provider.Usage{InputTokens: 150, CostSource: provider.CostTokensOnly},
			},
			fakeTurn{Text: recoveryProse()},
		)
		req := testRequest(h.worktree, "work")
		req.Budget.MaxTokens = 100
		req.RecoveryModel = "seat-model"
		return h, p, req, knobs
	}

	t.Run("clean transcription", func(t *testing.T) {
		h, p, req, knobs := brakedProseRound(t,
			fakeTurn{Calls: []protocol.ToolCall{deliverCall("s1", `{"summary": "transcribed under the brake"}`)}})
		res := runRound(h, nil, p, req, knobs)

		assertStream(t, res, req.RoundID)
		term := terminalOf(t, res)
		if term.Kind != protocol.EventPartial {
			t.Fatalf("terminal %s (err %v), want partial — a braked round cannot deliver", term.Kind, res.err)
		}
		payload, ok := term.Payload.(protocol.PartialPayload)
		if !ok || !strings.Contains(string(payload.Payload), "transcribed under the brake") {
			t.Fatalf("partial payload %#v, want the seat's transcription", term.Payload)
		}
		if !strings.Contains(payload.Reason, "token budget exhausted") {
			t.Errorf("partial reason %q does not name the brake", payload.Reason)
		}
		warnings := strings.Join(warningTexts(t, res), "\n")
		if !strings.Contains(warnings, "recovered through the recovery seat") || !strings.Contains(warnings, "seat-model") {
			t.Errorf("warnings %q do not declare the recovery", warnings)
		}
	})

	t.Run("violating transcription is accepted with a declared warning", func(t *testing.T) {
		h, p, req, knobs := brakedProseRound(t, fakeTurn{Calls: []protocol.ToolCall{deliverCall("s1", `{"summary": 7}`)}})
		res := runRound(h, nil, p, req, knobs)

		term := terminalOf(t, res)
		if term.Kind != protocol.EventPartial {
			t.Fatalf("terminal %s (err %v), want partial with the violating transcription accepted", term.Kind, res.err)
		}
		payload, ok := term.Payload.(protocol.PartialPayload)
		if !ok || !strings.Contains(string(payload.Payload), "7") {
			t.Fatalf("partial payload %#v, want the violating transcription kept", term.Payload)
		}
		warnings := strings.Join(warningTexts(t, res), "\n")
		if !strings.Contains(warnings, "accepted with violations") {
			t.Errorf("warnings %q do not declare the violations", warnings)
		}
	})
}

// A caller kill landing inside the seat's round-trip dies declared killed —
// the seat's wedged stream must not outlive the caller's kill switch
// (§2.8), and the reminder must not be recorded under a dead context.
func TestRunKillInsideTheSeatRoundTripFailsKilled(t *testing.T) {
	h := newHarness(t)
	knobs, seat, engaged := seatStub(t, fakeTurn{Block: true}) // the seat wedges: silent, closes only on ctx done
	p := newFakeProvider(0, 0, fakeTurn{Text: recoveryProse()})
	req := testRequest(h.worktree, "work")
	req.RecoveryModel = "seat-model"
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	res := runRound(h, ctx, p, req, knobs)

	assertStream(t, res, req.RoundID)
	term := terminalOf(t, res)
	if term.Kind != protocol.EventFailed {
		t.Fatalf("terminal %s, want failed killed", term.Kind)
	}
	payload := failedPayload(t, term)
	if payload.Class != protocol.ClassKilled {
		t.Fatalf("failure class %q, want killed", payload.Class)
	}
	if res.err == nil || !errors.Is(res.err, context.Canceled) {
		t.Errorf("error %v does not carry the cancellation", res.err)
	}
	if engaged() != 1 || len(seat.recorded()) != 1 {
		t.Errorf("seat engaged %d times with %d stream calls, want the kill to land inside its round-trip",
			engaged(), len(seat.recorded()))
	}
}

// Empty, stuttering, or looping turns are genuinely stuck: they collapse
// below the prose floor, never reach the seat, and take the historical
// strikes to the unchanged terminal.
func TestRunDegenerateProseNeverReachesTheSeat(t *testing.T) {
	t.Run("looping prose collapses below the floor", func(t *testing.T) {
		h := newHarness(t)
		knobs, _, engaged := seatStub(t, fakeTurn{Calls: []protocol.ToolCall{deliverCall("s1", `{"summary": "asked"}`)}})
		p := newFakeProvider(0, 0, fakeTurn{Text: loopingProse()}, fakeTurn{Text: loopingProse()})
		req := testRequest(h.worktree, "work")
		req.RecoveryModel = "seat-model"
		res := runRound(h, nil, p, req, knobs)

		term := terminalOf(t, res)
		if term.Kind != protocol.EventFailed {
			t.Fatalf("terminal %s, want failed at the second strike", term.Kind)
		}
		payload := failedPayload(t, term)
		if payload.Class != protocol.ClassNoDelivery || !strings.Contains(payload.Reason, "2 consecutive turns") {
			t.Fatalf("failure %s/%q, want no-delivery with the historical wording", payload.Class, payload.Reason)
		}
		if engaged() != 0 {
			t.Errorf("a looping reply engaged the seat %d times, want 0", engaged())
		}
	})

	t.Run("empty turns take the historical strikes", func(t *testing.T) {
		h := newHarness(t)
		knobs, _, engaged := seatStub(t, fakeTurn{Calls: []protocol.ToolCall{deliverCall("s1", `{"summary": "asked"}`)}})
		p := newFakeProvider(0, 0, fakeTurn{}, fakeTurn{})
		req := testRequest(h.worktree, "work")
		req.RecoveryModel = "seat-model"
		res := runRound(h, nil, p, req, knobs)

		term := terminalOf(t, res)
		if term.Kind != protocol.EventFailed {
			t.Fatalf("terminal %s, want failed at the second strike", term.Kind)
		}
		if failedPayload(t, term).Class != protocol.ClassNoDelivery {
			t.Fatalf("failure class %q, want no-delivery", failedPayload(t, term).Class)
		}
		if engaged() != 0 {
			t.Errorf("an empty reply engaged the seat %d times, want 0", engaged())
		}
	})
}

// The prose floor: at or above proseFloor trimmed runes once repeated
// lines and sentences are collapsed — repetition cannot dress a loop up to
// the floor, and over-collapse can only demote a round to the reminder
// path, never fail one.
func TestSubstantiveProseFloor(t *testing.T) {
	tests := []struct {
		name  string
		prose string
		want  bool
	}{
		{"empty", "", false},
		{"short unique", "Work is done. Files changed: two.", false},
		{"one rune below the floor", strings.Repeat("a", proseFloor-1), false},
		{"exactly at the floor", strings.Repeat("a", proseFloor), true},
		{"unique prose above the floor", recoveryProse(), true},
		{"repeated sentences collapse below it", loopingProse(), false},
		{"repeated lines cannot dress up to the floor", strings.Repeat(strings.Repeat("x", proseFloor-50)+"\n", 5), false},
		// Load-bearing split: without the CJK terminators in the splitter,
		// the whole string is one 270-rune fragment and passes the floor.
		{"cjk sentence repetition collapses too", strings.Repeat("句子內容完全重複。", 30), false},
		{"cjk prose above the floor", strings.Repeat("內", proseFloor+5), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := substantive(tt.prose); got != tt.want {
				t.Fatalf("substantive(%d raw runes) = %v, want %v", len([]rune(tt.prose)), got, tt.want)
			}
		})
	}
}

// shrinkStreamSilence points the stream-silence watchdog (§2.8) at a
// suite-scale window; streamSilence is a var beside closingWindow for
// exactly this. Restored by cleanup.
func shrinkStreamSilence(t *testing.T, d time.Duration) {
	t.Helper()
	old := streamSilence
	streamSilence = d
	t.Cleanup(func() { streamSilence = old })
}

// A caller kill lands inside a wedged seat's round-trip — a stream that
// emits nothing and ignores its context, never closing on cancellation —
// and must die declared killed promptly: the drain watches the kill
// directly, exactly as once() does, instead of delegating to the stream
// closing. With the window shrunk past the assertion bound, a regression
// to the silence route (still killed, but waited out on the clock) fails
// here fast instead of hanging on the real 20-minute default.
func TestRunKillInsideAWedgedSeatRoundTripSurfacesPromptly(t *testing.T) {
	shrinkStreamSilence(t, 2*time.Second)
	h := newHarness(t)
	knobs, seat, engaged := seatStub(t, fakeTurn{Wedged: true})
	p := newFakeProvider(0, 0, fakeTurn{Text: recoveryProse()})
	req := testRequest(h.worktree, "work")
	req.RecoveryModel = "seat-model"
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	res := runRound(h, ctx, p, req, knobs)
	elapsed := time.Since(start)

	assertStream(t, res, req.RoundID)
	term := terminalOf(t, res)
	if term.Kind != protocol.EventFailed {
		t.Fatalf("terminal %s, want failed killed", term.Kind)
	}
	payload := failedPayload(t, term)
	if payload.Class != protocol.ClassKilled {
		t.Fatalf("failure class %q, want killed", payload.Class)
	}
	if res.err == nil || !errors.Is(res.err, context.Canceled) {
		t.Errorf("error %v does not carry the cancellation", res.err)
	}
	if engaged() != 1 || len(seat.recorded()) != 1 {
		t.Errorf("seat engaged %d times with %d stream calls, want the kill to land inside its round-trip",
			engaged(), len(seat.recorded()))
	}
	if elapsed > time.Second {
		t.Fatalf("kill surfaced after %s, want it well inside the %s silence window — the kill must be watched directly, not waited out on the clock", elapsed, 2*time.Second)
	}
}

// The seat drain re-arms the silence clock on every received event: a
// byte-alive round-trip — keep-alives dripping under the window, the whole
// exchange outlasting it — survives to deliver its transcription, where a
// pre-armed total would have declared silence and degraded to the
// reminder (the filed bug's byte-alive facet).
func TestRunByteAliveSeatOutlastsTheWatchdogWindow(t *testing.T) {
	shrinkStreamSilence(t, 500*time.Millisecond)
	h := newHarness(t)
	knobs, _, _ := seatStub(t, fakeTurn{
		Alive:    8,
		AliveGap: 150 * time.Millisecond, // every gap under the window; 8×150ms outlasts it
		Calls:    []protocol.ToolCall{deliverCall("s1", `{"summary": "alive throughout"}`)},
	})
	p := newFakeProvider(0, 0, fakeTurn{Text: recoveryProse()})
	req := testRequest(h.worktree, "work")
	req.RecoveryModel = "seat-model"
	res := runRound(h, nil, p, req, knobs)

	assertStream(t, res, req.RoundID)
	term := terminalOf(t, res)
	if term.Kind != protocol.EventDelivered {
		t.Fatalf("terminal %s (err %v), want delivered — keep-alives must re-arm the seat's silence clock", term.Kind, res.err)
	}
	payload, ok := term.Payload.(protocol.DeliveredPayload)
	if !ok || !strings.Contains(string(payload.Payload), "alive throughout") {
		t.Fatalf("delivered payload %#v, want the seat's transcription", term.Payload)
	}
	for _, w := range warningTexts(t, res) {
		if strings.Contains(w, "could not recover the reply") {
			t.Errorf("a byte-alive seat degraded to the reminder: %q", w)
		}
	}
}

// A dead seat — silent, never closing, no kill in flight — trips the
// drain's silence branch within the shrunk window and degrades to the
// historical reminder: one warning naming the model and the silence, then
// a normal delivery. The mid-stream twin of the factory-fail and no-call
// degradation tests.
func TestRunSilentSeatDegradesWithinTheWindow(t *testing.T) {
	shrinkStreamSilence(t, 500*time.Millisecond)
	h := newHarness(t)
	knobs, seat, engaged := seatStub(t, fakeTurn{Wedged: true})
	p := newFakeProvider(0, 0,
		fakeTurn{Text: recoveryProse()},
		fakeTurn{Calls: []protocol.ToolCall{deliverCall("c2", `{"summary": "reminder worked"}`)}},
	)
	req := testRequest(h.worktree, "work")
	req.RecoveryModel = "seat-model"
	res := runRound(h, nil, p, req, knobs)

	term := terminalOf(t, res)
	if term.Kind != protocol.EventDelivered {
		t.Fatalf("terminal %s (err %v), want delivered after the silent seat degraded", term.Kind, res.err)
	}
	warnings := warningTexts(t, res)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "could not recover the reply") ||
		!strings.Contains(warnings[0], "seat-model") || !strings.Contains(warnings[0], "went silent") {
		t.Fatalf("recovery warnings %v, want the silence announced once, naming the model", warnings)
	}
	calls := p.recorded()
	if len(calls) != 2 {
		t.Fatalf("%d requests to the round's provider, want 2", len(calls))
	}
	reminder := calls[1].Conv[len(calls[1].Conv)-1]
	if reminder.Kind != protocol.MessageUser || !strings.Contains(reminder.Text, "made no tool call") {
		t.Errorf("the historical reminder did not ride the second request: %+v", reminder)
	}
	if engaged() != 1 || len(seat.recorded()) != 1 {
		t.Errorf("seat engaged %d times with %d stream calls, want one attempt", engaged(), len(seat.recorded()))
	}
}
