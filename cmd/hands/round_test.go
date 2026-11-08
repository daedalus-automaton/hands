package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/daedalus-automaton/hands/internal/config"
	"github.com/daedalus-automaton/hands/internal/session"
)

// capture runs fn with the process's stdout and stderr redirected, so the
// CLI's output faces can be asserted. The loop runs inside fn, so the
// pipes are drained after it returns.
func capture(t *testing.T, fn func() error) (string, string, error) {
	t.Helper()
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	err := fn()
	os.Stdout, os.Stderr = oldOut, oldErr
	outW.Close()
	errW.Close()
	out, _ := io.ReadAll(outR)
	errText, _ := io.ReadAll(errR)
	return string(out), string(errText), err
}

// sseDeliverReply is the smallest Anthropic stream that closes a round:
// one usage-carrying reply whose only act is a valid delivery call.
func sseDeliverReply(payload string) string {
	ev := func(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }
	return ev("message_start", `{"message":{"usage":{"input_tokens":12,"output_tokens":1}}}`) +
		ev("content_block_start", `{"index":0,"content_block":{"type":"tool_use","id":"t1","name":"deliver"}}`) +
		ev("content_block_delta", `{"index":0,"delta":{"type":"input_json_delta","partial_json":`+jsonString(payload)+`}}`) +
		ev("content_block_stop", `{"index":0}`) +
		ev("message_delta", `{"usage":{"output_tokens":5}}`) +
		ev("message_stop", `{}`)
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// e2eHome points HOME at a fresh dir so config and the session store live
// inside the test; it returns that dir.
func e2eHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func writeE2EConfig(t *testing.T, url string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".config", "hands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "provider:\n  type: anthropic\n  url: " + url + "\n  key: k-test\n  model: m-test\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

func storedSessions(t *testing.T) []session.SessionRow {
	t.Helper()
	home, _ := os.UserHomeDir()
	store, err := session.Open(filepath.Join(home, ".config", "hands", "hands.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	rows, err := store.List(t.Context())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	return rows
}

// The CLI end-to-end: round and resume drive the same loop over the real
// wire face (against a local SSE server), the store keeps the rows, and
// export and sessions read them back (§5.2, D9).
func TestCLIEndToEnd(t *testing.T) {
	e2eHome(t)

	var hits atomic.Int32
	var mu sync.Mutex
	var secondBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		if hits.Add(1) == 2 {
			secondBody = string(b)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseDeliverReply(`{"summary": "done"}`))
	}))
	defer srv.Close()
	writeE2EConfig(t, srv.URL)

	// round: text mode puts readable progress on stderr and the payload
	// alone on stdout.
	stdout, stderr, err := capture(t, func() error { return run([]string{"round", "build", "the", "thing"}) })
	if err != nil {
		t.Fatalf("hands round: %v\nstderr: %s", err, stderr)
	}
	var payload struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("stdout %q is not the delivery payload: %v", stdout, err)
	}
	if payload.Summary != "done" {
		t.Errorf("payload summary %q, want done", payload.Summary)
	}
	for _, want := range []string{"session ", "▸ deliver", "· tokens in 12"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q lacks %q", stderr, want)
		}
	}

	// The store holds the round; its token is the resume handle.
	rows := storedSessions(t)
	if len(rows) != 1 {
		t.Fatalf("%d sessions stored, want 1", len(rows))
	}
	id := rows[0].UUID

	// resume: a new round replays the stored conversation under a fresh
	// system prompt and appends the new turn.
	stdout, stderr, err = capture(t, func() error { return run([]string{"resume", id, "continue"}) })
	if err != nil {
		t.Fatalf("hands resume: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, `"summary"`) {
		t.Errorf("resume stdout %q lost the payload", stdout)
	}
	mu.Lock()
	if !strings.Contains(secondBody, "continue") || !strings.Contains(secondBody, "build the thing") {
		t.Errorf("resume request %q lacks the replayed history and the new prompt", secondBody)
	}
	mu.Unlock()

	// export: the JSONL lens over the store rows.
	stdout, _, err = capture(t, func() error { return run([]string{"export", id}) })
	if err != nil {
		t.Fatalf("hands export: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) < 6 {
		t.Fatalf("export wrote %d lines, want the session's rows", len(lines))
	}
	for i, line := range lines {
		var row struct {
			Seq  int64  `json:"seq"`
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("export line %d is not JSONL: %v", i, err)
		}
		if row.Seq != int64(i) {
			t.Errorf("export line %d has seq %d", i, row.Seq)
		}
	}

	// sessions: one line per session, newest first.
	stdout, _, err = capture(t, func() error { return run([]string{"sessions"}) })
	if err != nil {
		t.Fatalf("hands sessions: %v", err)
	}
	if !strings.Contains(stdout, id) || !strings.Contains(stdout, "msgs") {
		t.Errorf("sessions output %q lacks the token and count", stdout)
	}
}

// A resume of a token the store never saw fails before anything is sent.
func TestCLIResumeUnknownSessionFails(t *testing.T) {
	e2eHome(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unknown session reached the wire")
	}))
	defer srv.Close()
	writeE2EConfig(t, srv.URL)

	_, _, err := capture(t, func() error { return run([]string{"resume", "no-such-token", "hi"}) })
	if err == nil || !errors.Is(err, session.ErrNoSession) {
		t.Fatalf("resume of an unknown token: err %v, want session.ErrNoSession", err)
	}
}

// config init writes the documented default and never overwrites it.
func TestCLIConfigInit(t *testing.T) {
	home := e2eHome(t)

	stdout, _, err := capture(t, func() error { return run([]string{"config", "init"}) })
	if err != nil {
		t.Fatalf("config init: %v", err)
	}
	if !strings.Contains(stdout, "config.yaml") {
		t.Errorf("init output %q does not name the file", stdout)
	}
	path := filepath.Join(home, ".config", "hands", "config.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("config file: %v", err)
	}
	if !strings.Contains(string(raw), "provider:") || !strings.Contains(string(raw), "type: anthropic") {
		t.Errorf("written config %q lacks the provider block", raw)
	}

	_, _, err = capture(t, func() error { return run([]string{"config", "init"}) })
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second init: err %v, want the overwrite refusal", err)
	}
}

// sessions on an empty store says so instead of printing nothing.
func TestCLISessionsEmptyStore(t *testing.T) {
	e2eHome(t)
	stdout, _, err := capture(t, func() error { return run([]string{"sessions"}) })
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	if !strings.Contains(stdout, "no sessions yet") {
		t.Errorf("empty-store output %q", stdout)
	}
}

// export of an unknown token fails with the store's declared error.
func TestCLIExportUnknownSessionFails(t *testing.T) {
	e2eHome(t)
	_, _, err := capture(t, func() error { return run([]string{"export", "no-such-token"}) })
	if err == nil || !errors.Is(err, session.ErrNoSession) {
		t.Fatalf("export of an unknown token: err %v, want session.ErrNoSession", err)
	}
}

// --recovery-model names the recovery seat's model; absent, it stays empty
// and the seat is off (the default), and the positional prompt still
// parses alongside the flag.
func TestParseRoundRecoveryModelFlag(t *testing.T) {
	prompt, _, ov, err := parseRound([]string{"--recovery-model", "seat-model", "build", "the", "thing"})
	if err != nil {
		t.Fatalf("parseRound: %v", err)
	}
	if prompt != "build the thing" {
		t.Errorf("prompt %q, want the positional words parsed alongside the flag", prompt)
	}
	if ov.recoveryModel != "seat-model" {
		t.Errorf("recovery model %q, want the flag's seat-model", ov.recoveryModel)
	}

	if _, _, ov, err := parseRound([]string{"build", "the", "thing"}); err != nil || ov.recoveryModel != "" {
		t.Fatalf("default parse: recovery model %q (err %v), want empty — the seat is off by default", ov.recoveryModel, err)
	}
}

// sseProseReply is the smallest Anthropic stream that strands its content:
// a settled text reply with no tool call — the turn shape the recovery
// seat exists for.
func sseProseReply(text string) string {
	ev := func(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }
	return ev("message_start", `{"message":{"usage":{"input_tokens":20,"output_tokens":1}}}`) +
		ev("content_block_start", `{"index":0,"content_block":{"type":"text"}}`) +
		ev("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":`+jsonString(text)+`}}`) +
		ev("content_block_stop", `{"index":0}`) +
		ev("message_delta", `{"usage":{"output_tokens":9}}`) +
		ev("message_stop", `{}`)
}

// The CLI recovery seat end to end: --recovery-model wires the seat from
// the same provider config with the model swapped, the stranded prose turn
// is transcribed by that seat model on the wire, and the round delivers
// the seat's payload instead of riding the reminder to no-delivery.
func TestCLIRecoverySeatEndToEnd(t *testing.T) {
	e2eHome(t)
	prose := strings.Join([]string{
		"I read the notes file at the worktree root and found two lines inside it.",
		"The first line says alpha line and the second one says beta line.",
		"No file in the worktree was created or edited during this round.",
		"A grep over the folder turns up no other mention of alpha anywhere.",
		"The task asked for a summary and that summary is ready for the delivery call.",
		"Both lines are plain text and neither one was modified by this round.",
	}, "\n")

	var mu sync.Mutex
	hits := 0
	var seatBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits++
		seatHit := hits >= 2
		if hits == 2 {
			seatBody = b
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if seatHit {
			io.WriteString(w, sseDeliverReply(`{"summary": "transcribed by the seat"}`))
			return
		}
		io.WriteString(w, sseProseReply(prose))
	}))
	defer srv.Close()
	writeE2EConfig(t, srv.URL)

	stdout, stderr, err := capture(t, func() error {
		return run([]string{"round", "--recovery-model", "seat-model", "summarize", "the", "notes"})
	})
	if err != nil {
		t.Fatalf("hands round: %v\nstderr: %s", err, stderr)
	}
	var payload struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("stdout %q is not the delivery payload: %v", stdout, err)
	}
	if payload.Summary != "transcribed by the seat" {
		t.Errorf("payload summary %q, want the seat's transcription", payload.Summary)
	}

	// The seat's request named the seat's model and carried only the
	// transcription instruction and the stranded reply — the round's own
	// prompt stays out of hands' internal wiring.
	mu.Lock()
	defer mu.Unlock()
	if hits != 2 {
		t.Errorf("%d wire requests, want the stranded turn and the seat's only", hits)
	}
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(seatBody, &body); err != nil {
		t.Fatalf("seat request %q is not JSON: %v", seatBody, err)
	}
	if body.Model != "seat-model" {
		t.Errorf("seat request model %q, want the --recovery-model value, not the config's", body.Model)
	}
	if len(body.Messages) != 1 || body.Messages[0].Role != "user" {
		t.Errorf("seat request carries %d messages (%+v), want the single user turn", len(body.Messages), body.Messages)
	}
	var seatText strings.Builder
	for _, block := range body.Messages[0].Content {
		seatText.WriteString(block.Text)
	}
	for _, want := range []string{"[hands]:", "Call deliver now", prose} {
		if !strings.Contains(seatText.String(), want) {
			t.Errorf("seat request lacks %q", want)
		}
	}
	if strings.Contains(seatText.String(), "summarize the notes") {
		t.Errorf("seat request leaks the round's own prompt: %q", seatText.String())
	}
}

// The override fold (§4): CLI set-flags win over the config file, absent
// flags leave it untouched, and kwarg values ride as JSON when they parse —
// templates compare booleans, so enable_thinking=false must not land as
// "false". The openai-face rule for a mismatched wire is provider.New's.
func TestApplyOverrides(t *testing.T) {
	base := func() *config.Provider {
		tr := true
		return &config.Provider{
			Type:               "openai",
			ReasoningEffort:    "medium",
			EnableThinking:     &tr,
			ChatTemplateKwargs: map[string]any{"num_beams": 4},
		}
	}

	t.Run("set flags win over config", func(t *testing.T) {
		p := base()
		ov := roundOverrides{reasoningEffort: "high", enableThinking: "false"}
		if err := applyOverrides(p, ov); err != nil {
			t.Fatalf("applyOverrides: %v", err)
		}
		if p.ReasoningEffort != "high" {
			t.Errorf("reasoning_effort = %q, want the flag's high", p.ReasoningEffort)
		}
		if p.EnableThinking == nil || *p.EnableThinking {
			t.Errorf("enable_thinking = %v, want the flag's false", p.EnableThinking)
		}
	})

	t.Run("absent flags leave the config values", func(t *testing.T) {
		p := base()
		if err := applyOverrides(p, roundOverrides{}); err != nil {
			t.Fatalf("applyOverrides: %v", err)
		}
		if p.ReasoningEffort != "medium" {
			t.Errorf("reasoning_effort = %q, want the config's medium", p.ReasoningEffort)
		}
		if p.EnableThinking == nil || !*p.EnableThinking {
			t.Errorf("enable_thinking = %v, want the config's true", p.EnableThinking)
		}
		if got := p.ChatTemplateKwargs["num_beams"]; got != 4 {
			t.Errorf("num_beams = %#v, want the config's untouched 4", got)
		}
	})

	t.Run("kwarg values decode as JSON when they parse", func(t *testing.T) {
		p := base()
		ov := roundOverrides{templateKwargs: kwargArgs{
			"enable_thinking=false", "num_beams=512", `stop=["END"]`, `sampling={"top_p":0.9}`, "label=plain",
		}}
		if err := applyOverrides(p, ov); err != nil {
			t.Fatalf("applyOverrides: %v", err)
		}
		if got := p.ChatTemplateKwargs["enable_thinking"]; got != false {
			t.Errorf("enable_thinking = %#v, want the boolean false", got)
		}
		if got := p.ChatTemplateKwargs["num_beams"]; got != float64(512) {
			t.Errorf("num_beams = %#v, want the JSON number", got)
		}
		if got := p.ChatTemplateKwargs["stop"]; !reflect.DeepEqual(got, []any{"END"}) {
			t.Errorf("stop = %#v, want the JSON array", got)
		}
		if got := p.ChatTemplateKwargs["sampling"]; !reflect.DeepEqual(got, map[string]any{"top_p": 0.9}) {
			t.Errorf("sampling = %#v, want the JSON object", got)
		}
		if got := p.ChatTemplateKwargs["label"]; got != "plain" {
			t.Errorf("label = %#v, want the bare string", got)
		}
	})

	t.Run("duplicate kwarg keys: last flag wins", func(t *testing.T) {
		p := base()
		ov := roundOverrides{templateKwargs: kwargArgs{"num_beams=1", "num_beams=9"}}
		if err := applyOverrides(p, ov); err != nil {
			t.Fatalf("applyOverrides: %v", err)
		}
		if got := p.ChatTemplateKwargs["num_beams"]; got != float64(9) {
			t.Errorf("num_beams = %#v, want the last flag's 9", got)
		}
	})

	t.Run("malformed kwargs are refused", func(t *testing.T) {
		for _, kv := range []string{"novalue", "=x"} {
			p := base()
			err := applyOverrides(p, roundOverrides{templateKwargs: kwargArgs{kv}})
			if err == nil || !strings.Contains(err.Error(), kv) {
				t.Errorf("kwarg %q: err %v, want a k=v refusal naming it", kv, err)
			}
		}
	})

	t.Run("an invalid enable-thinking value is refused", func(t *testing.T) {
		p := base()
		err := applyOverrides(p, roundOverrides{enableThinking: "maybe"})
		if err == nil || !strings.Contains(err.Error(), "must be true or false") {
			t.Errorf("enable-thinking maybe: err %v, want the true/false refusal", err)
		}
	})
}
