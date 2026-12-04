package whatif

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// coordinatorTruth is the coordinator steps the synthetic window is laid out
// with, seconds and seconds a prompt token: a coordinator of 0.30 s plus
// its render call's 2e-6 s a token, a prefill return of 0.15 s, a decode
// routing of 0.18 s and a KV transfer of 0.014 s plus 1e-7 s a token.
var coordinatorTruth = struct{ coordA, coordB, prefillReturn, decodeRouting, kvA, kvB float64 }{
	0.30, 2e-6, 0.15, 0.18, 0.014, 1e-7}

// coordinatedSteps is the NL fit's synthetic window behind a coordinator:
// each step's phases laid out by coordinatorTruth, and its measured
// end-to-end TTFT their sum, as the collector combines it.
func coordinatedSteps(t *testing.T) []MixtureStep {
	t.Helper()
	truth := RankMixture{S0: 0.1, V: 8000, Shares: []float64{0.3, 0.25, 0.25, 0.2}, Spread: 1, Slots: 4,
		BetaOverhead: 3e-6, BetaDecode: 2e-6, Beta: 5e-6}
	steps := syntheticSteps(t, truth, 48)
	c := coordinatorTruth
	for i := range steps {
		st := &steps[i]
		l := st.PromptMean
		p := &CoordinatorParts{Overhead: c.coordA + c.coordB*l, PrefillPhase: st.PrefillTTFT + c.prefillReturn,
			DecodePhase: st.DecodeTTFT + c.decodeRouting, KVTransfer: c.kvA + c.kvB*l, KVKnown: true}
		end := p.Overhead + p.PrefillPhase + p.DecodePhase
		st.RouterP90 += end - st.RouterMean
		st.RouterMean = end
		st.Coordinator = p
	}
	return steps
}

// Behind a coordinator each step is its own line on its own series, the
// remainder is the sum of its three and the decode part of its two, each
// part is reported with its prediction and its measured median, and the
// model prices the window's end-to-end TTFT.
func TestFitRankMixtureNL_CoordinatorParts(t *testing.T) {
	steps := coordinatedSteps(t)
	o := RankMixtureOptions{Slots: 4, MinSpreadSpan: MinSpreadFitWindow, CoordinatorParts: true}
	m, diag, err := FitRankMixtureNL(steps, o)
	require.NoError(t, err)
	require.NotNil(t, m.Parts)
	c := m.Parts.Coordinator
	require.NotNil(t, c, "a window wholly behind a coordinator")
	tr := coordinatorTruth
	assert.InDelta(t, tr.coordA, c.Coordinator.A, 1e-9)
	assert.InDelta(t, tr.coordB, c.Coordinator.B, 1e-14)
	assert.InDelta(t, tr.prefillReturn, c.PrefillReturn.A, 1e-9)
	assert.InDelta(t, tr.decodeRouting, c.DecodeRouting.A, 1e-9)
	require.True(t, c.KVKnown)
	assert.InDelta(t, tr.kvA, c.KVTransfer.A, 1e-9)
	assert.InDelta(t, tr.kvB, c.KVTransfer.B, 1e-15)
	assert.InDelta(t, c.Coordinator.A+c.PrefillReturn.A+c.DecodeRouting.A, m.Parts.Remainder.A, 1e-12)
	assert.InDelta(t, c.Coordinator.B+c.PrefillReturn.B+c.DecodeRouting.B, m.Parts.Remainder.B, 1e-18)
	assert.InDelta(t, c.KVTransfer.A+c.DecodeFirst.A, m.Parts.Decode.A, 1e-12)
	assert.InDelta(t, m.Parts.Overhead.A+m.Parts.Decode.A+m.Parts.Remainder.A, m.A0, 1e-12)
	assert.InDelta(t, 1, diag.FitMean, 0.1, "the sum prices the measured end-to-end TTFT")

	r := c.report()
	require.Len(t, r.Parts, 5)
	assert.Equal(t, "coordinator", r.Parts[0].Name)
	assert.Equal(t, "decode first step", r.Parts[4].Name)
	for _, p := range r.Parts {
		assert.InDelta(t, p.Measured, p.Predicted, 0.05*p.Measured+1e-3, "%s: the line reads its own median", p.Name)
	}
	assert.Positive(t, r.EndToEnd)

	// Off, the remainder is the one line it was.
	off, _, err := FitRankMixtureNL(steps, RankMixtureOptions{Slots: 4, MinSpreadSpan: MinSpreadFitWindow})
	require.NoError(t, err)
	assert.Nil(t, off.Parts.Coordinator)
}

// The negative control: a window with no coordinator phases, or with one
// step outside them, fits byte for byte the same with the switch on.
func TestFitRankMixtureNL_CoordinatorPartsLeaveOtherWindowsAlone(t *testing.T) {
	truth := RankMixture{S0: 0.1, V: 8000, Shares: []float64{0.3, 0.25, 0.25, 0.2}, Spread: 1, Slots: 4,
		BetaOverhead: 3e-6, BetaDecode: 2e-6, Beta: 5e-6}
	single := syntheticSteps(t, truth, 48)
	mixed := coordinatedSteps(t)
	mixed[len(mixed)/2].Coordinator = nil
	for name, steps := range map[string][]MixtureStep{"single EPP": single, "one step outside": mixed} {
		off, offDiag, err := FitRankMixtureNL(steps, RankMixtureOptions{Slots: 4, MinSpreadSpan: MinSpreadFitWindow})
		require.NoError(t, err, name)
		on, onDiag, err := FitRankMixtureNL(steps, RankMixtureOptions{Slots: 4, MinSpreadSpan: MinSpreadFitWindow, CoordinatorParts: true})
		require.NoError(t, err, name)
		assert.Nil(t, on.Parts.Coordinator, name)
		bOff, err := json.Marshal(struct {
			M RankMixture
			D RankMixtureFit
		}{off, offDiag})
		require.NoError(t, err)
		bOn, err := json.Marshal(struct {
			M RankMixture
			D RankMixtureFit
		}{on, onDiag})
		require.NoError(t, err)
		assert.Equal(t, string(bOff), string(bOn), "%s: byte for byte", name)
	}
}

// A cycle's phases are the router's combined TTFT's and its decode pods'
// KV transfer; a step's are its last cycle's, with the KV transfer
// averaged. A router reading of any other source carries none.
func TestCoordinatorPartsOf(t *testing.T) {
	rl := &domain.RouterLatency{TTFTSource: domain.TTFTSourceCombinedPhases, PrefillPhaseSumRate: 17.5, PrefillPhaseCountRate: 10,
		DecodePhaseTTFTSumRate: 4.5, DecodePhaseTTFTCountRate: 10, CoordinatorOverhead: 0.37, CoordinatorOverheadKnown: true}
	p := coordinatorPartsOf(rl, 0.014, true)
	require.NotNil(t, p)
	assert.Equal(t, CoordinatorParts{Overhead: 0.37, PrefillPhase: 1.75, DecodePhase: 0.45, KVTransfer: 0.014, KVKnown: true}, *p)
	for _, src := range []string{"", domain.TTFTSourceCoordinator, domain.TTFTSourceDecodePhase} {
		r := *rl
		r.TTFTSource = src
		assert.Nil(t, coordinatorPartsOf(&r, 0.014, true), "source %q", src)
	}
	assert.Nil(t, coordinatorPartsOf(nil, 0, false))

	in := domain.AnalyzerInput{RouterLatency: rl, ReplicaMetrics: []domain.ReplicaMetrics{
		{VariantName: "d", PodName: "d-0", Ready: true, RequestRate: 2, RequestRateKnown: true, AvgKVTransferTime: 0.01, AvgKVTransferTimeKnown: true,
			KvCacheUsage: 0.5, AvgTTFT: 0.3, AvgTTFTKnown: true},
		{VariantName: "d", PodName: "d-1", Ready: true, RequestRate: 2, RequestRateKnown: true, AvgKVTransferTime: 0.03, AvgKVTransferTimeKnown: true,
			KvCacheUsage: 0.5, AvgTTFT: 0.3, AvgTTFTKnown: true},
	}, VariantStates: []domain.VariantReplicaState{{VariantName: "d", Role: domain.RoleDecode}}}
	c := MixtureCycleOf(in, time.Unix(0, 0), "", "d")
	require.NotNil(t, c.Coordinator)
	require.True(t, c.Coordinator.KVKnown)
	assert.InDelta(t, 0.02, c.Coordinator.KVTransfer, 1e-12, "the decode pods' rate-weighted mean")

	a, b := *p, *p
	a.KVTransfer, b.KVTransfer, b.Overhead = 0.01, 0.03, 0.5
	got := poolCoordinatorParts([]MixtureCycle{{Coordinator: &a}, {}, {Coordinator: &b}})
	require.NotNil(t, got)
	assert.Equal(t, 0.5, got.Overhead, "the last cycle's router phases")
	assert.InDelta(t, 0.02, got.KVTransfer, 1e-12, "the KV transfer over the cycles that read it")
	assert.Nil(t, poolCoordinatorParts([]MixtureCycle{{Coordinator: &a}, {}}), "no phases on the last cycle")
}

// A window with no coordinator phases is encoded as v2w2, byte for byte as
// before; one with them as v2w3, and each reads back what it kept.
func TestFitWindowEvidence_CoordinatorParts(t *testing.T) {
	st := FitStep{Mixture: MixtureStep{At: time.Unix(100, 0).UTC(), Rate: 1}}
	plain := encodeFitWindow([]FitStep{st}, nil)
	assert.Equal(t, "v2w2", string(plain[:4]))
	st.Mixture.Coordinator = &CoordinatorParts{Overhead: 0.37, PrefillPhase: 1.75, DecodePhase: 0.45, KVTransfer: 0.014, KVKnown: true}
	cyc := FitCycle{At: time.Unix(90, 0).UTC(), Mixture: MixtureCycle{Coordinator: st.Mixture.Coordinator}}
	coord := encodeFitWindow([]FitStep{st}, []FitCycle{cyc, {At: time.Unix(95, 0).UTC()}})
	assert.Equal(t, "v2w3", string(coord[:4]))
	steps, cycles, err := decodeFitWindow(coord)
	require.NoError(t, err)
	require.Len(t, steps, 1)
	require.Len(t, cycles, 2)
	assert.Equal(t, *st.Mixture.Coordinator, *steps[0].Mixture.Coordinator)
	assert.Equal(t, *st.Mixture.Coordinator, *cycles[0].Mixture.Coordinator)
	assert.Nil(t, cycles[1].Mixture.Coordinator)
	steps, _, err = decodeFitWindow(plain)
	require.NoError(t, err)
	assert.Nil(t, steps[0].Mixture.Coordinator)
}
