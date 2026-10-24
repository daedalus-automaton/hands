package provider

// CostSource says where a usage event's cost figure came from (§3.4).
// Money is never a silent guess: every cost names its source, and
// tokens_only means no dollars figure exists at all.
type CostSource string

const (
	CostReported   CostSource = "reported"    // the provider stated the cost itself
	CostPriceTable CostSource = "price_table" // computed from the caller's price table
	CostTokensOnly CostSource = "tokens_only" // no rate known; tokens are the only account
)

// Price is a model's rates in USD per million tokens. Cache rates are the
// real ones (§2.1): reads bill below input, writes above.
type Price struct {
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
}

// Prices keys rates by model name; caller-supplied (D2, §3.4).
type Prices map[string]Price

// Usage is one request's raw token totals (§2.1). Both faces emit exactly
// one per request; summing across a round is the caller's job.
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostDollars      float64
	CostSource       CostSource
}

// withCost applies the §3.4 chain: provider-reported wins, then the price
// table for this model, then tokens-only. reported is nil unless the wire
// carried a provider-stated cost. Token buckets bill disjointly — input
// excludes cache reads and writes — so a wire whose totals overlap
// (OpenAI's prompt_tokens contains the cached subset) subtracts before
// calling; Anthropic's totals are already disjoint.
func (u Usage) withCost(model string, prices Prices, reported *float64) Usage {
	if reported != nil {
		u.CostDollars, u.CostSource = *reported, CostReported
		return u
	}
	if p, ok := prices[model]; ok {
		u.CostDollars = (float64(u.InputTokens)*p.Input +
			float64(u.OutputTokens)*p.Output +
			float64(u.CacheReadTokens)*p.CacheRead +
			float64(u.CacheWriteTokens)*p.CacheWrite) / 1e6
		u.CostSource = CostPriceTable
		return u
	}
	u.CostSource = CostTokensOnly
	return u
}
