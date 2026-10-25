package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/daedalus-automaton/hands/internal/loop"
	"github.com/daedalus-automaton/hands/internal/provider"
	"github.com/daedalus-automaton/hands/internal/serve"
	"github.com/daedalus-automaton/hands/internal/session"
)

// cmdServe runs the WebSocket transport (verb `serve`, §5.1): the same
// loop module consumers call in-process, hosted on the unix socket for
// process-separated callers. The socket's filesystem permissions are the
// auth (R10); a socket a live process still answers is refused, a stale
// one is replaced. Shutdown on SIGINT/SIGTERM cancels live rounds through
// their terminal events and waits for them — a braked round runs out its
// closing window — then flushes every rider's queue and removes the
// socket; sessions persist in the store, so callers resume by UUID (§5.3).
func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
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
	path, err := session.DefaultPath()
	if err != nil {
		return err
	}
	store, err := session.Open(path)
	if err != nil {
		return err
	}
	defer store.Close()
	sock, err := serve.SocketPath()
	if err != nil {
		return err
	}
	l, err := serve.Listen()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(os.Stderr, "hands serve on %s\n", sock)
	err = serve.New(ctx, p, store, loop.Knobs{
		WarnFrac:        cfg.Run.WarnFrac,
		DefaultUSDCents: cfg.Run.BudgetUSDCents,
		Imports:         cfg.Context.Import,
	}).Serve(l)
	os.Remove(sock)
	if ctx.Err() != nil {
		return nil // the signal asked for this shutdown
	}
	return err
}
