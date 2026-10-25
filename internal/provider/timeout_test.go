package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/daedalus-automaton/hands/internal/config"
	"github.com/daedalus-automaton/hands/protocol"
)

// The timeout bounds the wait for response headers, never the streamed
// exchange (R3): a generation streaming steadily well past timeout_ms —
// slow tokens, a reasoning model — completes on the one send instead of
// dying mid-stream into a double-billed re-send.
func TestStreamOutlivesHeaderTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		io.WriteString(w, sseEvent("message_start", `{"message":{}}`))
		io.WriteString(w, sseEvent("content_block_start", `{"index":0,"content_block":{"type":"text"}}`))
		fl.Flush()
		for i := 0; i < 15; i++ { // ~750ms of steady liveness, far past the 200ms ceiling
			time.Sleep(50 * time.Millisecond)
			io.WriteString(w, sseEvent("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"x"}}`))
			fl.Flush()
		}
		io.WriteString(w, sseEvent("content_block_stop", `{"index":0}`))
		io.WriteString(w, sseEvent("message_delta", `{"usage":{"output_tokens":15}}`))
		io.WriteString(w, sseEvent("message_stop", `{}`))
	}))
	defer srv.Close()

	p, err := New(anthropicCfg(func(c *config.Provider) { c.TimeoutMS = 200 }), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	setURL(t, p, srv.URL)

	ch, err := p.Stream(context.Background(), []protocol.Message{{Kind: protocol.MessageUser, Text: "hi"}}, nil, "")
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	evs := collect(t, ch)
	for _, ev := range evs {
		if ev.Kind == WireFail {
			t.Fatalf("steady stream died past the header timeout: %v", ev.Err)
		}
	}
	if len(evs) == 0 || evs[len(evs)-1].Kind != WireUsage {
		t.Fatalf("stream ended with %v, want it run through to the trailing usage", evs)
	}
}

// A stream gone silent trips the idle ceiling (R3): the read unblocks as
// an ordinary retriable stream failure the loop can re-send (§3.4) —
// never a caller kill, and the caller's context is left untouched.
func TestIdleStreamSurfacesRetriable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseEvent("message_start", `{"message":{}}`))
		io.WriteString(w, sseEvent("content_block_start", `{"index":0,"content_block":{"type":"text"}}`))
		io.WriteString(w, sseEvent("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"hi"}}`))
		w.(http.Flusher).Flush()
		<-r.Context().Done() // silent from here; the idle trip closes the connection
	}))
	defer srv.Close()

	p, err := New(anthropicCfg(func(c *config.Provider) { c.TimeoutMS = 200 }), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	setURL(t, p, srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := p.Stream(ctx, []protocol.Message{{Kind: protocol.MessageUser, Text: "hi"}}, nil, "")
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	evs := collect(t, ch) // a hang here is the bug: the idle ceiling must trip
	var fails []*WireError
	for _, ev := range evs {
		if ev.Kind != WireFail {
			continue
		}
		var we *WireError
		if !errors.As(ev.Err, &we) {
			t.Fatalf("idle failure %v is not a *WireError", ev.Err)
		}
		fails = append(fails, we)
	}
	if len(fails) != 1 {
		t.Fatalf("stream produced %d failures (%v), want exactly one", len(fails), evs)
	}
	assertClass(t, fails[0], protocol.ErrRetriable)
	if fails[0].Kind != "stream" {
		t.Fatalf("failure kind %q, want the retriable stream class", fails[0].Kind)
	}
	if ctx.Err() != nil {
		t.Fatal("the idle trip canceled the caller's context — only the request context may die (R3)")
	}
}

// The idle ceiling is wired per wire face; the OpenAI face answers a
// silent stream with the same retriable failure and an untouched caller
// context.
func TestIdleStreamSurfacesRetriableOpenAI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"choices":[{"delta":{"role":"assistant","content":"hi"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done() // silent from here; the idle trip closes the connection
	}))
	defer srv.Close()

	p, err := New(openaiCfg(func(c *config.Provider) { c.TimeoutMS = 200 }), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	setURL(t, p, srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := p.Stream(ctx, []protocol.Message{{Kind: protocol.MessageUser, Text: "hi"}}, nil, "")
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	evs := collect(t, ch) // a hang here is the bug: the idle ceiling must trip
	var fails []*WireError
	for _, ev := range evs {
		if ev.Kind != WireFail {
			continue
		}
		var we *WireError
		if !errors.As(ev.Err, &we) {
			t.Fatalf("idle failure %v is not a *WireError", ev.Err)
		}
		fails = append(fails, we)
	}
	if len(fails) != 1 {
		t.Fatalf("stream produced %d failures (%v), want exactly one", len(fails), evs)
	}
	assertClass(t, fails[0], protocol.ErrRetriable)
	if fails[0].Kind != "stream" {
		t.Fatalf("failure kind %q, want the retriable stream class", fails[0].Kind)
	}
	if ctx.Err() != nil {
		t.Fatal("the idle trip canceled the caller's context — only the request context may die (R3)")
	}
}
