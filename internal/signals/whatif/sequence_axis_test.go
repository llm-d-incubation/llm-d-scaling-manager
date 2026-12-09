package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The class is read from the attention, then the batch cap's fill, then the
// fill read; a dense model whose cache fills is AxisFill, whatever else.
func TestSequenceAxisClassOf(t *testing.T) {
	const lo = 0.15
	for _, c := range []struct {
		name    string
		att     capacity.AttentionKind
		cap     int64
		kv, cpt float64
		maxFill float64
		want    SequenceAxisClass
	}{
		{"mla", capacity.AttentionMLA, 256, 4000, 1e5, 0.6, AxisLatentAttention},
		{"hybrid", capacity.AttentionHybrid, 256, 4000, 1e5, 0.6, AxisLatentAttention},
		{"batch cap before KV", capacity.AttentionFull, 64, 1000, 1e6, 0.06, AxisBatchCap},
		{"fill under band", capacity.AttentionUnknown, 0, 1000, 1e6, 0.087, AxisFillUnreached},
		{"dense KV-bound", capacity.AttentionFull, 256, 4000, 1e5, 0.7, AxisFill},
		{"no reading", capacity.AttentionUnknown, 0, 1000, 1e6, 0, AxisFill},
		{"sliding window is not latent", capacity.AttentionSlidingWindow, 256, 4000, 1e5, 0.7, AxisFill},
	} {
		assert.Equal(t, c.want, SequenceAxisClassOf(c.att, c.cap, c.kv, c.cpt, c.maxFill, lo), c.name)
	}
}

// ChooseSequenceAxis: the class first, an identified line second, then the
// collinearity check where both axes varied.
func TestChooseSequenceAxis(t *testing.T) {
	ok := itl.SequenceLine{Line: itl.Model{A: 0.0003, B: 0.008}, Groups: 4, VIF: math.Inf(1), R2Fill: 0.9, R2Sequences: 0.9}
	assert.False(t, ChooseSequenceAxis(AxisFill, ok, false).Use, "a fill class keeps its line")
	bad := itl.SequenceLine{Why: "under 4x"}
	got := ChooseSequenceAxis(AxisFillUnreached, bad, false)
	assert.False(t, got.Use)
	assert.Contains(t, got.Why, "under 4x")
	assert.True(t, ChooseSequenceAxis(AxisFillUnreached, ok, false).Use, "no line by fill")
	assert.True(t, ChooseSequenceAxis(AxisLatentAttention, ok, true).Use, "collinear: the class decides")
	apart := ok
	apart.VIF, apart.R2Fill, apart.R2Sequences = 1.2, 0.28, 0.82
	assert.True(t, ChooseSequenceAxis(AxisBatchCap, apart, true).Use, "apart, sequences explain more")
	apart.R2Fill, apart.R2Sequences = 0.82, 0.28
	got = ChooseSequenceAxis(AxisBatchCap, apart, true)
	assert.False(t, got.Use, "apart, fill explains more")
	assert.Contains(t, got.Why, "fill explains more")
}

// The line by sequences read as a line by fill holds n = k*C/KVreq: the
// ITL at the fill of n sequences is the line's at n, and the closed-form
// fill at a rate is Little's law in sequences, n = lambda*OL*ITL(n).
func TestLineFromSequences_IsTheSequenceLineInFillUnits(t *testing.T) {
	seq := itl.Model{A: 0.0003, B: 0.008}
	const c, kv = 2e6, 5000.0
	line := LineFromSequences(seq, c, kv)
	for _, n := range []float64{1, 10, 40, 100} {
		near(t, "ITL at n", line.ITLAt(n*kv/c), seq.ITLAt(n), 1e-15)
	}
	assert.True(t, LineFromSequences(itl.Model{}, c, kv).IsZero())
	assert.True(t, LineFromSequences(seq, 0, kv).IsZero())

	d := Decode{Line: line, Band: DefaultBand(), CapacityTokens: c, KVPerRequest: kv, OutputTokens: 300, ReplicaCap: 256, Replicas: 2,
		Tier: TierBySequences, BelowBand: BelowBand{Read: true, LeastITL: seq.B}}
	const rate = 5.0
	k := mustAnswer(t, FillAtRate(d, rate)).Value
	n := k * c / kv
	near(t, "Little's law in sequences", n, rate/2*300*seq.ITLAt(n), 1e-9)
	slo := SLOAtReplicas(d, ReplicasQuery{Rate: rate})
	mean := mustAnswer(t, slo.MeanTPOT)
	near(t, "the mean TPOT at the fill below the band is the line's at n", mean.Value, seq.ITLAt(n), 1e-12)
	assert.Contains(t, mean.Flags, BelowFittedBand)
	assert.True(t, MeasuredIntercept(TierBySequences, line))
}

// The prefill share: the TPOT at a rate is the decode line stretched by
// 1/(1 - rho) at that rate's share, the knee is its own fixed point, and the
// zero share prices as before, to the bit.
func TestPrefillShare_StretchesAtTheRateItPrices(t *testing.T) {
	seq := itl.Model{A: 0.0003, B: 0.006}
	const c, kv = 2e6, 5000.0
	base := Decode{Line: LineFromSequences(seq, c, kv), Band: DefaultBand(), CapacityTokens: c, KVPerRequest: kv, OutputTokens: 300,
		ReplicaCap: 256, Replicas: 2, Tier: TierBySequences, BelowBand: BelowBand{Read: true, LeastITL: seq.B}}
	d := base
	d.Prefill = PrefillShare{SecPerToken: 2e-5, TokensPerRequest: 4000} // 80 ms of prefill a request
	// 2 r/s a pod: rho 0.16.
	const rate = 4.0
	rho := d.Prefill.Rho(rate / 2)
	near(t, "rho", rho, 0.16, 1e-12)

	k := mustAnswer(t, FillAtRate(d, rate)).Value
	n := k * c / kv
	near(t, "Little's law at the stretched step", n, rate/2*300*seq.ITLAt(n)/(1-rho), 1e-9)
	mean := mustAnswer(t, SLOAtReplicas(d, ReplicasQuery{Rate: rate}).MeanTPOT)
	near(t, "mean TPOT", mean.Value, seq.ITLAt(n)/(1-rho), 1e-12)
	plain := mustAnswer(t, SLOAtReplicas(base, ReplicasQuery{Rate: rate}).MeanTPOT)
	assert.Greater(t, mean.Value, plain.Value)

	knee := mustAnswer(t, KneeRate(d)).Value
	near(t, "the knee is its own fixed point", d.atRate(knee).kneeRate(), knee, 1e-6*knee)
	assert.Less(t, knee, mustAnswer(t, KneeRate(base)).Value)
	// Past the share's knee the rate is refused and the mean TPOT is the one
	// at saturation, on the line stretched at the knee's share.
	past := SLOAtReplicas(d, ReplicasQuery{Rate: knee * 1.01})
	_, refused := past.Rate.(Unanswerable)
	assert.True(t, refused, "past the share's knee")
	sat := mustAnswer(t, past.MeanTPOT)
	assert.Contains(t, sat.Flags, RefusedReason(Saturated), "past the share's knee")
	assert.GreaterOrEqual(t, sat.Value, mean.Value, "the saturation TPOT is above the one under the knee")

	// RateForTPOT inverts the stretched mean: at the rate it answers, the
	// mean TPOT is the target.
	target := TPOTTarget{Seconds: mean.Value}
	r := mustAnswer(t, RateForTPOT(d, RateQuery{Target: target, Headroom: 1}))
	near(t, "the rate for the TPOT", r.Value, rate, 1e-6*rate)

	adm := DecodeAdmission(d, rate)
	_, ok := adm.(Admission)
	require.True(t, ok, "%#v", adm)

	// No share prices as the controller does: byte for byte the same
	// answers.
	assert.Equal(t, SLOAtReplicas(base, ReplicasQuery{Rate: rate}), SLOAtReplicas(base.withShare(PrefillShare{}), ReplicasQuery{Rate: rate}))
}

// withShare is d with share p.
func (d Decode) withShare(p PrefillShare) Decode {
	d.Prefill = p
	return d
}
