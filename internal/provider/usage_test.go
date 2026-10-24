package provider

import (
	"math"
	"testing"
)

// withCost applies the §3.4 chain: provider-reported wins, then the price
// table for this model, then tokens-only. Money is never a silent guess.
func TestWithCostChain(t *testing.T) {
	reported := 0.07
	prices := Prices{
		"priced-model": {Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
	}
	tokens := Usage{InputTokens: 1000, OutputTokens: 2000, CacheReadTokens: 500, CacheWriteTokens: 100}

	t.Run("reported cost wins even with a price table", func(t *testing.T) {
		u := tokens.withCost("priced-model", prices, &reported)
		if u.CostSource != CostReported || u.CostDollars != 0.07 {
			t.Fatalf("got %.4f/%s, want 0.0700/reported", u.CostDollars, u.CostSource)
		}
	})

	t.Run("price table computes at real cache rates", func(t *testing.T) {
		u := tokens.withCost("priced-model", prices, nil)
		// (1000*3 + 2000*15 + 500*0.3 + 100*3.75) / 1e6 = 0.033525
		if u.CostSource != CostPriceTable {
			t.Fatalf("cost source %s, want price_table", u.CostSource)
		}
		if math.Abs(u.CostDollars-0.033525) > 1e-9 {
			t.Fatalf("cost %.9f, want 0.033525", u.CostDollars)
		}
	})

	t.Run("model missing from the table is tokens only", func(t *testing.T) {
		u := tokens.withCost("other-model", prices, nil)
		if u.CostSource != CostTokensOnly || u.CostDollars != 0 {
			t.Fatalf("got %.4f/%s, want 0/tokens_only", u.CostDollars, u.CostSource)
		}
	})

	t.Run("nil table is tokens only", func(t *testing.T) {
		u := tokens.withCost("priced-model", nil, nil)
		if u.CostSource != CostTokensOnly || u.CostDollars != 0 {
			t.Fatalf("got %.4f/%s, want 0/tokens_only", u.CostDollars, u.CostSource)
		}
	})
}
