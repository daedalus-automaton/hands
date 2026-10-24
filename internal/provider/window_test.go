package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/daedalus-automaton/hands/internal/config"
	"github.com/daedalus-automaton/hands/protocol"
)

// Window exposes the loop's preflight inputs (§2.4): the context window
// and the configured output ceiling, each defaulted when config left it
// unset — a preflight without a window would refuse nothing.
func TestWindowDefaults(t *testing.T) {
	tests := []struct {
		name       string
		cfg        config.Provider
		wantWindow int64
		wantMaxOut int64
	}{
		{"zero config takes the declared defaults", config.Provider{}, 200_000, 16384},
		{"configured values pass through", config.Provider{ContextTokens: 128_000, MaxOutputTokens: 4096}, 128_000, 4096},
		{"negative window still defaults", config.Provider{ContextTokens: -1}, 200_000, 16384},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := wire{cfg: tt.cfg}
			window, maxOut := w.Window()
			if window != tt.wantWindow {
				t.Errorf("window = %d, want %d", window, tt.wantWindow)
			}
			if maxOut != tt.wantMaxOut {
				t.Errorf("maxOutput = %d, want %d", maxOut, tt.wantMaxOut)
			}
		})
	}
}

// A CallOption clamps the request's output ceiling without touching the
// provider's config, on each wire's own parameter (§2.4).
func TestWithMaxOutputClampsRequest(t *testing.T) {
	tests := []struct {
		name     string
		cfg      config.Provider
		stopBody string
		field    string
	}{
		{"anthropic max_tokens", anthropicCfg(nil), sseEvent("message_stop", `{}`), "max_tokens"},
		{"openai max_completion_tokens", openaiCfg(nil),
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", "max_completion_tokens"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				var m map[string]any
				_ = json.Unmarshal(b, &m)
				mu.Lock()
				bodies = append(bodies, m)
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tt.stopBody)
			}))
			defer srv.Close()

			p, err := New(tt.cfg, nil)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			setURL(t, p, srv.URL)
			conv := []protocol.Message{{Kind: protocol.MessageUser, Text: "hi"}}

			ch, err := p.Stream(context.Background(), conv, nil, "", WithMaxOutput(512))
			if err != nil {
				t.Fatalf("Stream with clamp: %v", err)
			}
			collect(t, ch)
			ch, err = p.Stream(context.Background(), conv, nil, "")
			if err != nil {
				t.Fatalf("Stream without clamp: %v", err)
			}
			collect(t, ch)

			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 2 {
				t.Fatalf("%d requests reached the server, want 2", len(bodies))
			}
			if got := bodies[0][tt.field]; got != float64(512) {
				t.Errorf("clamped %s = %v, want 512", tt.field, got)
			}
			if got := bodies[1][tt.field]; got != float64(16384) {
				t.Errorf("unclamped %s = %v, want the configured default 16384", tt.field, got)
			}
		})
	}
}

// A base URL that already spells the wire's tail is used verbatim:
// OpenAI-compatible providers in the wild do not share one version prefix
// (§4). A base that merely ends at a version segment still gets the wire
// path appended.
func TestEndpointVerbatimTail(t *testing.T) {
	tests := []struct {
		name string
		base string
		path string
		want string
	}{
		{"default when unset", "", "/v1/messages", "https://default.example/v1/messages"},
		{"plain base gets the path", "https://gw.example", "/v1/messages", "https://gw.example/v1/messages"},
		{"version-only base gets the path", "https://gw.example/v1", "/v1/chat/completions", "https://gw.example/v1/v1/chat/completions"},
		{"fully spelled openai endpoint verbatim", "https://gw.example/v4/chat/completions", "/v1/chat/completions", "https://gw.example/v4/chat/completions"},
		{"fully spelled endpoint with trailing slash", "https://gw.example/v4/chat/completions/", "/v1/chat/completions", "https://gw.example/v4/chat/completions"},
		{"fully spelled anthropic endpoint verbatim", "https://gw.example/v1/messages", "/v1/messages", "https://gw.example/v1/messages"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := endpoint(tt.base, "https://default.example", tt.path); got != tt.want {
				t.Errorf("endpoint(%q, _, %q) = %q, want %q", tt.base, tt.path, got, tt.want)
			}
		})
	}
}

func TestWireTail(t *testing.T) {
	tests := map[string]string{
		"/v1/chat/completions": "/chat/completions",
		"/v1/messages":         "/messages",
		"/messages":            "",
	}
	for path, want := range tests {
		if got := wireTail(path); got != want {
			t.Errorf("wireTail(%q) = %q, want %q", path, got, want)
		}
	}
}

// A verbatim endpoint survives New on each wire face — the config value is
// the URL, not a prefix to append to (§4).
func TestNewKeepsVerbatimEndpoint(t *testing.T) {
	p, err := New(config.Provider{Type: "openai", Model: "m", URL: "https://gw.example/v4/chat/completions"}, nil)
	if err != nil {
		t.Fatalf("New openai: %v", err)
	}
	if got := p.(*openaiWire).url; got != "https://gw.example/v4/chat/completions" {
		t.Errorf("openai url %q, want the configured endpoint verbatim", got)
	}
	p, err = New(config.Provider{Type: "anthropic", Model: "m", URL: "https://gw.example/v1/messages"}, nil)
	if err != nil {
		t.Fatalf("New anthropic: %v", err)
	}
	if got := p.(*anthropicWire).url; got != "https://gw.example/v1/messages" {
		t.Errorf("anthropic url %q, want the configured endpoint verbatim", got)
	}
}

// A mid-stream read failure's cause rides the wrap, so a closing window's
// expiry stays classifiable by errors.Is instead of dissolving into the
// message text (§3.4).
func TestStreamErrCarriesCause(t *testing.T) {
	cause := io.ErrUnexpectedEOF
	got := streamErr(cause)
	if !errors.Is(got, cause) {
		t.Fatalf("streamErr(%v) does not wrap its cause", cause)
	}
	assertClass(t, got, protocol.ErrRetriable)
	var we *WireError
	if !errors.As(got, &we) || we.Err == nil {
		t.Fatalf("streamErr(%v) lost the WireError form or its cause", cause)
	}
}
