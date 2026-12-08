package capacity

import "math"

// The normalised vLLM flags of the prefill chunk cap (issue #672).
const (
	longPrefillThresholdKey  = "long_prefill_token_threshold"
	maxNumPartialPrefillsKey = "max_num_partial_prefills"
)

// PrefillRegime is how one prefill rank schedules prompt tokens
// (docs/plans/engine/model-port-1208.md, component 6; MODEL-SPEC P2).
type PrefillRegime string

const (
	// PrefillTokenFCFS is no chunk cap (L = 0 or L >= B): the backlog drains
	// B tokens a step, first come first served.
	PrefillTokenFCFS PrefillRegime = "token-fcfs"
	// PrefillLPS is a cap L < B with more than one prompt a step: limited
	// processor sharing over Slots prompts.
	PrefillLPS PrefillRegime = "lps"
	// PrefillCappedFCFS is one prompt a step at min(B, L) tokens.
	PrefillCappedFCFS PrefillRegime = "capped-fcfs"
)

// PrefillChunking is the prefill rank law's configuration, read from the
// engine's own arguments rather than defaults.
type PrefillChunking struct {
	// Budget is B, the tokens a step schedules (EffectiveMaxBatchedTokens).
	Budget int64
	// Cap is L, the tokens of one prompt a step schedules; 0 none.
	Cap int64
	// Seqs is K, the sequences a step holds (the batch cap).
	Seqs int64
	// Slots is m = min(K, ceil(B / L)) under a cap, else 0.
	Slots int64
	// TensorParallel and DataParallel are the rank's TP and the pod's DP.
	TensorParallel, DataParallel int
	// Regime is the scheduling law the three select.
	Regime PrefillRegime
}

// PrefillChunking is the prefill configuration p's engine runs: B, L, K,
// TP and DP, and the regime they select.
func (p *EngineParams) PrefillChunking() PrefillChunking {
	c := PrefillChunking{
		Budget:         p.EffectiveMaxBatchedTokens,
		Cap:            p.LongPrefillTokenThreshold,
		Seqs:           p.BatchCap(),
		TensorParallel: max(p.TensorParallelSize, 1),
		DataParallel:   max(p.DataParallelSize, 1),
		Regime:         PrefillTokenFCFS,
	}
	if c.Cap <= 0 || c.Budget <= 0 || c.Cap >= c.Budget {
		return c
	}
	c.Slots = int64(math.Ceil(float64(c.Budget) / float64(c.Cap)))
	if c.Seqs > 0 {
		c.Slots = min(c.Slots, c.Seqs)
	}
	if c.Slots <= 1 {
		c.Slots, c.Regime = 1, PrefillCappedFCFS
		return c
	}
	c.Regime = PrefillLPS
	return c
}
