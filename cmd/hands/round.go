package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/daedalus-automaton/hands/internal/config"
	hctx "github.com/daedalus-automaton/hands/internal/context"
	"github.com/daedalus-automaton/hands/internal/loop"
	"github.com/daedalus-automaton/hands/internal/provider"
	"github.com/daedalus-automaton/hands/internal/session"
	"github.com/daedalus-automaton/hands/internal/subagents"
	"github.com/daedalus-automaton/hands/internal/tools"
	"github.com/daedalus-automaton/hands/protocol"
)

// cmdRound runs one round (verb `round`, or `resume <uuid>` when session
// is set): worktree from the process cwd (§2.3), prompt by the remaining
// words, -f, or piped stdin, config from the fixed path, events through
// the viewer (D9). The loop is the same one module consumers call
// in-process.
func cmdRound(args []string, resume string) error {
	prompt, format, err := parseRound(args)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	p, err := provider.New(cfg.Provider, nil)
	if err != nil {
		return err
	}
	worktree, err := os.Getwd()
	if err != nil {
		return err
	}
	path, err := session.DefaultPath()
	if err != nil {
		return err
	}
	store, err := session.Open(path)
	if err != nil {
		return err
	}
	defer store.Close()
	set, err := tools.New(worktree, cliDelivery(), hctx.SkillsDirs(worktree)...)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	req := protocol.Request{
		RoundID:  session.NewUUID(),
		Session:  resume,
		Worktree: worktree,
		Prompt:   prompt,
		Delivery: cliDelivery(),
	}
	knobs := loop.Knobs{
		WarnFrac:        cfg.Run.WarnFrac,
		DefaultUSDCents: cfg.Run.BudgetUSDCents,
		Imports:         cfg.Context.Import,
	}
	extra, err := subagentExtras(p, store, knobs, worktree, req.RoundID)
	if err != nil {
		return err
	}
	view := newViewer(format == jsonFormat)
	term, err := loop.Run(ctx, p, store, set, req, knobs, view.event, extra...)
	if err != nil {
		return err
	}
	return view.finish(term)
}

// parseRound parses round's flags and resolves the prompt: the remaining
// words, the -f file, or piped stdin, and a validated --format.
func parseRound(args []string) (prompt, format string, err error) {
	fs := flag.NewFlagSet("round", flag.ContinueOnError)
	promptFile := fs.String("f", "", "read the task prompt from this file")
	formatPtr := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return "", "", err
	}
	if prompt, err = readPrompt(*promptFile, fs.Args()); err != nil {
		return "", "", err
	}
	switch *formatPtr {
	case "text", jsonFormat:
	default:
		return "", "", fmt.Errorf("--format must be text or json, got %q", *formatPtr)
	}
	return prompt, *formatPtr, nil
}

// cliDelivery is the CLI face's delivery shape: a round must deliver
// something, and hands owns no verdicts — embedders bring their own spec
// (§2.6, R4).
func cliDelivery() protocol.DeliverySpec {
	return protocol.DeliverySpec{
		Name: "deliver",
		Schema: json.RawMessage(`{
  "type": "object",
  "required": ["summary"],
  "properties": {
    "summary": {"type": "string", "description": "What this round did and found, for the caller."},
    "files_changed": {"type": "array", "items": {"type": "string"}, "description": "Worktree-relative paths this round created or edited."}
  }
}`),
	}
}

// readPrompt resolves the prompt from its three channels (§5): the
// positional words, the -f file, or piped stdin — in that order; words and
// -f together are a usage error, and stdin counts only when piped, never
// a TTY.
func readPrompt(file string, words []string) (string, error) {
	prompt := strings.TrimSpace(strings.Join(words, " "))
	switch {
	case prompt != "" && file != "":
		return "", fmt.Errorf("the prompt comes from one channel: the words after the flags or -f, not both")
	case prompt != "":
		return prompt, nil
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	if stat, err := os.Stdin.Stat(); err == nil && stat.Mode()&os.ModeCharDevice == 0 {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", err
		}
		if p := strings.TrimSpace(string(raw)); p != "" {
			return p, nil
		}
	}
	return "", fmt.Errorf("a prompt is required: the words after the flags, -f prompt.md, or a piped stdin")
}

// loadConfig reads the fixed config path with a pointer at config init.
func loadConfig() (config.Config, error) {
	path, err := config.DefaultPath()
	if err != nil {
		return config.Config{}, err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return config.Config{}, fmt.Errorf("%w (run `hands config init`, then fill in the provider)", err)
	}
	return cfg, nil
}

// subagentExtras is the CLI's composition-root wiring (spec 002, §6 step
// 6): the roster registers here in Go — none ships built-in (Q1) — so the
// extras carry the task tool only when a definition earns its place.
func subagentExtras(p provider.Provider, store *session.Store, knobs loop.Knobs, worktree, roundID string) ([]tools.Tool, error) {
	reg, err := subagents.NewRegistry()
	if err != nil {
		return nil, err
	}
	runner := &subagents.Runner{
		Reg:       reg,
		Provider:  p,
		Store:     store,
		Knobs:     knobs,
		Worktree:  worktree,
		Delivery:  cliDelivery(),
		ReadRoots: hctx.SkillsDirs(worktree),
	}
	var extra []tools.Tool
	if reg.Len() > 0 {
		extra = append(extra, tools.NewTask(runner.TaskFunc(roundID), reg.Roster()))
	}
	return extra, nil
}
