package provider

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/daedalus-automaton/hands/protocol"
)

// MaxResponseBytes is the exported response ceiling (§2.1): every body —
// streamed or not — is read through a cap, so a provider gone flood can
// never hang a round or exhaust memory.
const MaxResponseBytes = 64 << 20

// maxSSELine bounds one SSE line, above any legal event payload (§3.4).
const maxSSELine = 8 << 20

// errSSEStop is the scanSSE handler's clean stop: the wire itself said the
// stream is over ([DONE], message_stop), or the consumer went away.
var errSSEStop = errors.New("sse: stop")

// capReader is r capped at MaxResponseBytes; reading past the ceiling
// fails terminally — retrying a flood cannot help.
type capReader struct {
	r io.Reader
	n int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.n <= 0 {
		return 0, wireErr(protocol.ErrTerminal, 0, "body_cap", "response body exceeds the exported ceiling")
	}
	if int64(len(p)) > c.n {
		p = p[:c.n]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	return n, err
}

// scanSSE reads an SSE stream, calling handle per complete event with the
// event name ("" when the sender omitted it) and the data payload, with
// multiple data lines joined by newline. Tolerant by design: comments are
// skipped, CRLF accepted, unknown fields ignored, and a final event
// without a trailing blank line still dispatches. A handler error ends
// the scan and is returned as-is.
func scanSSE(r io.Reader, handle func(event, data string) error) error {
	sc := bufio.NewScanner(&capReader{r: r, n: MaxResponseBytes})
	sc.Buffer(make([]byte, 0, 64<<10), maxSSELine)
	var st sseState
	for sc.Scan() {
		if err := st.line(strings.TrimSuffix(sc.Text(), "\r"), handle); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return st.dispatch(handle)
}

// sseState is one scan's partial event: the current event name and the
// data fragments joined so far.
type sseState struct {
	event, data string
}

// line folds one physical line into the state, dispatching on the blank
// lines that end an SSE event.
func (s *sseState) line(line string, handle func(event, data string) error) error {
	switch {
	case line == "":
		return s.dispatch(handle)
	case strings.HasPrefix(line, ":"):
		// comment
	case strings.HasPrefix(line, "event:"):
		s.event = strings.TrimSpace(line[len("event:"):])
	case strings.HasPrefix(line, "data:"):
		fragment := strings.TrimPrefix(line[len("data:"):], " ")
		if s.data == "" {
			s.data = fragment
		} else {
			s.data += "\n" + fragment
		}
	}
	return nil
}

// dispatch delivers the pending event, if any, and resets the state.
func (s *sseState) dispatch(handle func(event, data string) error) error {
	if s.event == "" && s.data == "" {
		return nil
	}
	event, data := s.event, s.data
	s.event, s.data = "", ""
	return handle(event, data)
}

// streamErr types a scanner failure: handler-typed errors pass through, an
// oversized line is terminal, and any other read failure is retriable — a
// mid-stream drop must not kill a round the loop can still retry (§3.4).
// The cause rides the wrap, so a closing window's expiry stays classifiable
// by the loop instead of dissolving into the message text.
func streamErr(err error) error {
	var we *WireError
	if errors.As(err, &we) {
		return err
	}
	if errors.Is(err, bufio.ErrTooLong) {
		return wireErr(protocol.ErrTerminal, 0, "sse_line", "stream line exceeds the scanner ceiling")
	}
	we = wireErr(protocol.ErrRetriable, 0, "stream", err.Error())
	we.Err = err
	return we
}

// tolerantArgs applies the §2.1 parsing tolerance to accumulated tool-call
// arguments: accumulated shards count when they form valid JSON (they are
// the normal shape — content_block_start's input starts as a bare {}),
// then a whole-object input from a deviant provider, then empty becomes an
// empty object, and invalid shards degrade to a JSON string — the round
// continues and the tool can refuse in plain language.
func tolerantArgs(whole json.RawMessage, shards string) json.RawMessage {
	if shards != "" && json.Valid([]byte(shards)) {
		return json.RawMessage(shards)
	}
	if len(whole) > 0 && json.Valid(whole) {
		return whole
	}
	if shards == "" {
		return json.RawMessage(`{}`)
	}
	if encoded, err := json.Marshal(shards); err == nil {
		return encoded
	}
	return json.RawMessage(`{}`)
}
