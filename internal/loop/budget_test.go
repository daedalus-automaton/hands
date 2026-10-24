package loop

import (
	"strings"
	"testing"
	"time"

	"github.com/daedalus-automaton/hands/protocol"
)

// The budget tracker (§2.5): independent caps with 70% warnings, zero
// meaning "the default" — never unlimited.

func TestNewTrackerResolvesCaps(t *testing.T) {
	tests := []struct {
		name        string
		b           protocol.BudgetSpec
		defUSDCents int64
		warnFrac    float64
		wantUSD     int64
		wantTokens  int64
		wantCalls   int64
		wantFrac    float64
		wantWall    time.Duration
	}{
		{"everything defaults", protocol.BudgetSpec{}, 0, 0, DefaultUSDCents, DefaultMaxTokens, DefaultMaxCalls, DefaultWarnFrac, DefaultWall},
		{"configured default fills the gaps", protocol.BudgetSpec{}, 900, 0.5, 900, DefaultMaxTokens, DefaultMaxCalls, 0.5, DefaultWall},
		{"request wins over config", protocol.BudgetSpec{USDCents: 100, MaxTokens: 50, MaxCalls: 2, Wall: time.Second}, 900, 0, 100, 50, 2, DefaultWarnFrac, time.Second},
		{"invalid warn fraction falls back", protocol.BudgetSpec{}, 0, 1.5, DefaultUSDCents, DefaultMaxTokens, DefaultMaxCalls, DefaultWarnFrac, DefaultWall},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newTracker(tt.b, tt.defUSDCents, tt.warnFrac)
			if tr.usdCents != tt.wantUSD {
				t.Errorf("usdCents = %d, want %d", tr.usdCents, tt.wantUSD)
			}
			if tr.tokensCap != tt.wantTokens {
				t.Errorf("tokensCap = %d, want %d", tr.tokensCap, tt.wantTokens)
			}
			if tr.callsCap != tt.wantCalls {
				t.Errorf("callsCap = %d, want %d", tr.callsCap, tt.wantCalls)
			}
			if tr.warnFrac != tt.wantFrac {
				t.Errorf("warnFrac = %v, want %v", tr.warnFrac, tt.wantFrac)
			}
			if wall := tr.deadline.Sub(tr.start); wall != tt.wantWall {
				t.Errorf("wall = %s, want %s", wall, tt.wantWall)
			}
		})
	}
}

func TestTrackerWarningsFireOnce(t *testing.T) {
	tr := newTracker(protocol.BudgetSpec{MaxTokens: 100}, 0, 0.70)

	if msgs := tr.addUsage(protocol.UsagePayload{InputTokens: 75}); len(msgs) != 1 || !strings.Contains(msgs[0], "70% of the budget reached") {
		t.Fatalf("first crossing = %v, want one 70%% warning", msgs)
	}
	// Crossing again — even harder — adds nothing: each brake warns once.
	if msgs := tr.addUsage(protocol.UsagePayload{InputTokens: 24}); len(msgs) != 0 {
		t.Fatalf("second crossing = %v, want none", msgs)
	}
	if reason := tr.brake(); reason != "" {
		t.Fatalf("brake = %q below the cap, want empty", reason)
	}

	if msgs := tr.addUsage(protocol.UsagePayload{InputTokens: 2}); len(msgs) != 0 {
		t.Fatalf("post-warning usage = %v, want none", msgs)
	}
	if reason := tr.brake(); !strings.Contains(reason, "token budget exhausted (101 of 100 tokens)") {
		t.Fatalf("brake = %q, want the token brake with both numbers", reason)
	}
}

func TestTrackerBrakeReasons(t *testing.T) {
	t.Run("usd", func(t *testing.T) {
		tr := newTracker(protocol.BudgetSpec{USDCents: 100}, 0, 0)
		tr.addUsage(protocol.UsagePayload{CostDollars: 2.0, CostSource: "reported"})
		if reason := tr.brake(); !strings.Contains(reason, "USD budget exhausted (spent $2.00 of $1.00)") {
			t.Fatalf("brake = %q, want the money brake with both figures", reason)
		}
	})
	t.Run("calls", func(t *testing.T) {
		tr := newTracker(protocol.BudgetSpec{MaxCalls: 2}, 0, 0)
		tr.addCall()
		if reason := tr.brake(); reason != "" {
			t.Fatalf("brake below the call cap = %q", reason)
		}
		tr.addCall()
		if reason := tr.brake(); !strings.Contains(reason, "tool-call budget exhausted (2 of 2 calls)") {
			t.Fatalf("brake = %q, want the call brake", reason)
		}
	})
	t.Run("wall", func(t *testing.T) {
		tr := newTracker(protocol.BudgetSpec{Wall: time.Nanosecond}, 0, 0)
		time.Sleep(2 * time.Millisecond)
		if reason := tr.brake(); !strings.Contains(reason, "wall clock budget elapsed") {
			t.Fatalf("brake = %q, want the wall brake", reason)
		}
	})
}

// The call warning rides addCall, not addUsage (§2.5).
func TestTrackerCallWarnings(t *testing.T) {
	tr := newTracker(protocol.BudgetSpec{MaxCalls: 10}, 0, 0.5)
	for i := 0; i < 4; i++ {
		if msgs := tr.addCall(); len(msgs) != 0 {
			t.Fatalf("call %d warned early: %v", i+1, msgs)
		}
	}
	if msgs := tr.addCall(); len(msgs) != 1 || !strings.Contains(msgs[0], "tool calls") {
		t.Fatalf("calls at 50%% = %v, want one warning", msgs)
	}
}

func TestFirstNonZero(t *testing.T) {
	if got := firstNonZero(0, 0, 3, 4); got != 3 {
		t.Errorf("firstNonZero = %d, want 3", got)
	}
	if got := firstNonZero(); got != 0 {
		t.Errorf("firstNonZero of nothing = %d, want 0", got)
	}
}

func TestMoneyRendering(t *testing.T) {
	if got := money(2_000_000); got != "$2.00" {
		t.Errorf("money = %q, want $2.00", got)
	}
	if got := money(0); got != "$0.00" {
		t.Errorf("money = %q, want $0.00", got)
	}
}
