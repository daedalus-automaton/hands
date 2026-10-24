package loop

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/daedalus-automaton/hands/protocol"
)

// The built-in round defaults (§2.5): a cap of zero — on the request and
// in config — means "use the default", never unlimited. These are policy
// numbers, chosen once and visible here.
const (
	DefaultUSDCents  = 500              // $5 per round
	DefaultMaxTokens = 2_000_000        // total tokens per round
	DefaultMaxCalls  = 200              // tool calls per round
	DefaultWall      = 30 * time.Minute // wall clock per round
	DefaultWarnFrac  = 0.70             // the §2.5 warning threshold
)

// Warn bits: one budget-brake warning each, fired once.
const (
	warnUSD = 1 << iota
	warnTokens
	warnCalls
	warnWall
)

// tracker is one round's budgets (§2.5): independently enforceable caps
// with 70% warnings. Counters are atomics per §3.3; only the loop
// goroutine writes them. ponytail: the USD cap only moves when a cost
// figure exists — a provider accounted tokens_only (no reported cost, no
// price table) never trips it, and the token/call/wall brakes carry the
// round instead; embedding a price table is the caller's lever.
type tracker struct {
	usdCents  int64
	tokensCap int64
	callsCap  int64
	deadline  time.Time
	start     time.Time
	warnFrac  float64

	usdMicro atomic.Int64 // spent micro-dollars: float costs summed without float drift
	tokens   atomic.Int64
	calls    atomic.Int64
	warned   atomic.Int32
}

// newTracker resolves the effective caps: request over configured default
// over built-in (§2.5 — zero means "the default").
func newTracker(b protocol.BudgetSpec, defUSDCents int64, warnFrac float64) *tracker {
	if warnFrac <= 0 || warnFrac > 1 {
		warnFrac = DefaultWarnFrac
	}
	t := &tracker{
		usdCents:  firstNonZero(b.USDCents, defUSDCents, DefaultUSDCents),
		tokensCap: firstNonZero(b.MaxTokens, DefaultMaxTokens),
		callsCap:  firstNonZero(int64(b.MaxCalls), DefaultMaxCalls),
		warnFrac:  warnFrac,
		start:     time.Now(),
	}
	if b.Wall > 0 {
		t.deadline = t.start.Add(b.Wall)
	} else {
		t.deadline = t.start.Add(DefaultWall)
	}
	return t
}

// addUsage records one request's usage and returns the newly crossed
// warnings (§2.5).
func (t *tracker) addUsage(u protocol.UsagePayload) []string {
	t.usdMicro.Add(int64(u.CostDollars * 1e6))
	t.tokens.Add(u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens)
	return t.crossings()
}

// addCall records one executed tool call and returns the newly crossed
// warnings.
func (t *tracker) addCall() []string {
	t.calls.Add(1)
	return t.crossings()
}

// brake names the cap whose budget is spent, "" while every cap holds.
func (t *tracker) brake() string {
	now := time.Now()
	switch {
	case t.usdMicro.Load() > t.usdCents*1e4:
		return fmt.Sprintf("USD budget exhausted (spent %s of %s)", money(t.usdMicro.Load()), money(t.usdCents*1e4))
	case t.tokens.Load() > t.tokensCap:
		return fmt.Sprintf("token budget exhausted (%d of %d tokens)", t.tokens.Load(), t.tokensCap)
	case t.calls.Load() >= t.callsCap:
		return fmt.Sprintf("tool-call budget exhausted (%d of %d calls)", t.calls.Load(), t.callsCap)
	case now.After(t.deadline):
		return fmt.Sprintf("wall clock budget elapsed (%s)", t.deadline.Sub(t.start).Round(time.Second))
	}
	return ""
}

// crossings reports every cap whose 70% line was newly crossed, as the
// warning texts that ride the next tool result and the event stream.
func (t *tracker) crossings() []string {
	var out []string
	warned := t.warned.Load()
	add := func(bit int32, frac float64, msg string) {
		if frac >= t.warnFrac && warned&bit == 0 {
			warned |= bit
			out = append(out, fmt.Sprintf("[hands]: %.0f%% of the budget reached — %s. Start closing.", t.warnFrac*100, msg))
		}
	}
	add(warnUSD, float64(t.usdMicro.Load())/float64(t.usdCents*1e4),
		fmt.Sprintf("%s of %s spent", money(t.usdMicro.Load()), money(t.usdCents*1e4)))
	add(warnTokens, float64(t.tokens.Load())/float64(t.tokensCap),
		fmt.Sprintf("%d of %d tokens", t.tokens.Load(), t.tokensCap))
	add(warnCalls, float64(t.calls.Load())/float64(t.callsCap),
		fmt.Sprintf("%d of %d tool calls", t.calls.Load(), t.callsCap))
	elapsed := time.Since(t.start)
	add(warnWall, float64(elapsed)/float64(t.deadline.Sub(t.start)),
		fmt.Sprintf("%s of %s elapsed", elapsed.Round(time.Second), t.deadline.Sub(t.start).Round(time.Second)))
	t.warned.Store(warned)
	return out
}

// money renders micro-dollars as a dollar figure.
func money(micro int64) string { return fmt.Sprintf("$%.2f", float64(micro)/1e6) }

// firstNonZero returns the first non-zero value: the §2.5 zero-means-
// default chain.
func firstNonZero(vals ...int64) int64 {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}
