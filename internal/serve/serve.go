// Package serve is the WebSocket transport (§5.1, step 10, R9/R10): the
// same loop module consumers call in-process, behind `hands serve`, for
// process-separated and remote callers. One JSON envelope rides both
// directions of a connection — the caller's `start`/`cancel`/`attach` and
// hands's `event` frames, the latter wrapping the exact protocol.Event the
// CLI's --format json face speaks (D9).
//
// Every round's events are buffered in memory (index == seq) for the serve
// process's lifetime, terminal included. attach(round_id, after_seq)
// replays the gap and then rides live; a consumer too slow for its own
// bounded queue is disconnected — never blocking the round — and reattaches
// with its cursor. A consumer reattaching after a serve restart finds no
// buffer and re-drives through its session UUID instead (§5.3).
//
// Liveness is two layers: WS ping/pong per connection here, stream-silence
// per round unchanged in the loop (§2.8). Auth is the socket's filesystem
// permissions (R10): mode 0600 on ~/.config/hands/hands.sock — no token,
// no TCP; remote transports would bring their own.
//
// Control-plane mistakes (unknown round, cursor past the end, reused or
// missing round_id, unknown op) are answered with a connection-local
// failed event carrying seq -1: typed, never buffered, never part of any
// round's history.
package serve

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	hctx "github.com/daedalus-automaton/hands/internal/context"
	"github.com/daedalus-automaton/hands/internal/loop"
	"github.com/daedalus-automaton/hands/internal/provider"
	"github.com/daedalus-automaton/hands/internal/session"
	"github.com/daedalus-automaton/hands/internal/tools"
	"github.com/daedalus-automaton/hands/protocol"
)

// SocketPath is the serve socket's fixed home (§5.1, R9).
func SocketPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "hands", "hands.sock"), nil
}

// Listen opens the serve socket (§5.1, R9). A socket a live process still
// answers is refused — probe-dialed, never assumed stale — and a stale one
// from a dead process is removed. The fresh socket binds beside its final
// name, is chmod 0600, and is renamed into place, so it is never
// reachable at a permissive mode: the permission is the auth (R10) and
// must not ride the process umask.
// ponytail: probe-then-bind has a TOCTOU window a lock file would close;
// nothing has asked for one yet.
func Listen() (net.Listener, error) {
	path, err := SocketPath()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		if live(path) {
			return nil, fmt.Errorf("serve: %s is already served by another hands process", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	bind := path + ".bind"
	if err := os.Remove(bind); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.Listen("unix", bind)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(bind, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	if err := os.Rename(bind, path); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// live reports whether something answers on the socket — a running
// server, not the stale file a dead process left behind.
func live(path string) bool {
	conn, err := net.Dial("unix", path)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// Server is the serve transport: one provider, one store, and the round
// registry every connection multiplexes against (§5.1). Round ids are
// never reused: a round's buffer is the attach key (§5.3) and lives for
// the process lifetime.
type Server struct {
	ctx      context.Context
	provider provider.Provider
	store    *session.Store
	knobs    loop.Knobs

	mu       sync.Mutex
	rounds   map[string]*round
	stopping bool           // set under mu before shutdown waits; start refuses past it
	wg       sync.WaitGroup // one tick per round goroutine; Serve waits for them all
}

// New builds a Server on ctx. The context is the server's lifetime: its
// cancellation kills every live round cooperatively, each routing through
// its own terminal event (§2.8, §5.3).
func New(ctx context.Context, p provider.Provider, store *session.Store, knobs loop.Knobs) *Server {
	return &Server{ctx: ctx, provider: p, store: store, knobs: knobs, rounds: map[string]*round{}}
}

// Serve accepts connections on l until the server's lifetime context is
// canceled or l closes. It then waits for every round to route its
// terminal event — a braked round runs out its own closing window (§2.5)
// — and flushes every riding connection's queue, so the caller may tear
// the process down (and close the store) the moment Serve returns
// without cutting a rider's tail.
func (s *Server) Serve(l net.Listener) error {
	hs := &http.Server{Handler: http.HandlerFunc(s.handle)}
	go func() {
		<-s.ctx.Done()
		s.mu.Lock()
		s.stopping = true
		s.mu.Unlock()
		hs.Close()
	}()
	err := hs.Serve(l)
	s.wg.Wait()
	s.flushRiders()
	return err
}

// flushRiders drains every connection still riding a round — the terminal
// events cancellation just routed — and then drops it. Bounded: a consumer
// that cannot read loses its tail at the deadline and reattaches for the
// gap (§5.1). Connections attached to no round have nothing queued.
func (s *Server) flushRiders() {
	var riders []*client
	s.mu.Lock()
	for _, r := range s.rounds {
		riders = append(riders, r.riders()...)
	}
	s.mu.Unlock()
	deadline := time.Now().Add(flushGrace)
	seen := map[*client]bool{}
	for _, c := range riders {
		if seen[c] {
			continue
		}
		seen[c] = true
		for len(c.out) > 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(10 * time.Millisecond) // the pump's final frame may be mid-write
		c.drop()
	}
}

// start answers a start frame: register the round, ride it from the first
// event on the connection that asked, and run it as a ctx-scoped
// goroutine (§5.3 — it cannot outlive the server). Once shutdown has
// begun, start is refused: Serve waits on the round goroutines, so none
// may spawn past it.
func (s *Server) start(c *client, req protocol.Request) {
	if req.RoundID == "" {
		c.reject("", "serve: request.round_id is required")
		return
	}
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		c.reject(req.RoundID, "serve: server is shutting down")
		return
	}
	if _, dup := s.rounds[req.RoundID]; dup {
		s.mu.Unlock()
		c.reject(req.RoundID, "serve: round_id already used: "+req.RoundID)
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	r := &round{srv: s, id: req.RoundID, cancel: cancel, conns: map[*client]bool{}}
	s.rounds[req.RoundID] = r
	s.wg.Add(1)
	s.mu.Unlock()
	_ = r.attach(c, -1) // a fresh round has no events; this cannot fail
	go r.run(ctx, req)
}

// attach answers an attach frame: replay from the caller's cursor.
func (s *Server) attach(c *client, id string, after int64) {
	if c.attached[id] != nil {
		c.reject(id, "serve: already attached to round "+id)
		return
	}
	s.mu.Lock()
	r := s.rounds[id]
	s.mu.Unlock()
	if r == nil {
		c.reject(id, "serve: no such round: "+id)
		return
	}
	if err := r.attach(c, after); err != nil {
		c.reject(id, err.Error())
	}
}

// cancel answers a cancel frame: a cooperative kill whose answer is the
// round's own terminal event — the vocabulary has no ack frames (§5.1).
func (s *Server) cancel(c *client, id string) {
	s.mu.Lock()
	r := s.rounds[id]
	s.mu.Unlock()
	if r == nil {
		c.reject(id, "serve: no such round: "+id)
		return
	}
	r.cancelIfLive()
}

// round is one running or finished round: the event buffer that attach
// replays (§5.3) and the connections riding it live.
type round struct {
	srv    *Server
	id     string
	cancel context.CancelFunc

	mu     sync.Mutex
	events []protocol.Event // the full round, terminal included; index == Seq
	conns  map[*client]bool // connections receiving live events; dead once done
	done   bool             // the terminal is buffered; nothing more comes
}

// emit is the loop's emit callback: buffer the event, then fan it out.
// Non-blocking end to end — a slow consumer fills its own queue and is
// dropped, never delaying the round (§5.1).
func (r *round) emit(ev protocol.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	for c := range r.conns {
		c.offer(ev)
	}
}

// attach subscribes c at its cursor: replay every event after after_seq,
// then ride live. Replay and fan-out hold the same lock, so they cannot
// interleave — no event is lost or doubled. after_seq is the caller's
// cursor (-1 = from the first event); at or past the end is a mistake.
func (r *round) attach(c *client, after int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if after < -1 || after >= int64(len(r.events)) {
		return fmt.Errorf("serve: after_seq %d is outside round %s (last seq %d)", after, r.id, len(r.events)-1)
	}
	for i := after + 1; i < int64(len(r.events)); i++ {
		c.offer(r.events[i])
	}
	if !r.done {
		r.conns[c] = true
		c.attached[r.id] = r
	}
	return nil
}

// dropConn removes a connection that hung up or was dropped.
func (r *round) dropConn(c *client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.conns, c)
}

// cancelIfLive cancels the round's context — the loop routes the death
// through its terminal event (§2.8). A finished round is already in the
// state the caller asked for, so canceling it is a silent no-op.
func (r *round) cancelIfLive() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return false
	}
	r.cancel()
	return true
}

// finish closes the buffer behind the terminal event: live riding ends,
// late attaches replay only. The rider set stays — the shutdown flush
// walks it to deliver the last frames.
func (r *round) finish() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.done = true
}

// riders snapshots the connections riding the round.
func (r *round) riders() []*client {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*client, 0, len(r.conns))
	for c := range r.conns {
		out = append(out, c)
	}
	return out
}

// run drives the round: the tool set jails to the request's worktree
// (§2.3 — resolution happened caller-side), the loop runs to its terminal,
// and the buffer closes. A death before the loop's first event — a bad
// worktree, a store failure — is declared here, so every round has exactly
// one terminal event in its buffer.
func (r *round) run(ctx context.Context, req protocol.Request) {
	defer r.srv.wg.Done()
	set, err := tools.New(req.Worktree, req.Delivery, hctx.SkillsDirs(req.Worktree)...)
	if err == nil {
		var term protocol.Event
		term, err = loop.Run(ctx, r.srv.provider, r.srv.store, set, req, r.srv.knobs, r.emit)
		if term.Kind != "" {
			err = nil // the loop emitted its own terminal; nothing to add
		}
	}
	if err != nil {
		r.emit(protocol.Event{
			RoundID: req.RoundID,
			Seq:     int64(len(r.events)), // nothing was emitted: this is the first
			Kind:    protocol.EventFailed,
			Payload: protocol.FailedPayload{Class: protocol.ClassOf(err), Reason: err.Error()},
		})
	}
	r.finish()
}
