package main

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// tpotParityRecording is the recording at path, unzipped.
func tpotParityRecording(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	b, err := gunzipped(raw)
	require.NoError(t, err)
	return b
}

// The controller's TPOT mean is the planner's (issue
// llm-d-incubation/llm-d-scaling-manager#169, item 3). On the committed
// recordings, the slo analyzer replayed with the planner's switches
// (learnreplay.PlannerSwitches, slo.SwitchTPOTBelowBand on) keeps the
// readings below the band by the planner's admission (itl.BelowBandKeeper)
// and reads the same floor below the band, the floor kept by sequence count
// included, as the planner's replay states for its decode (whatif.BelowBand,
// byte for byte); and the reader the controller publishes its mean through
// (whatif.Decode.MeanTPOT) is the one the planner's replicas-to-slo answer
// prices its mean with. With the floor equal, the mean either side reads is
// then equal wherever the rest of the decode is: the line, the band, the
// capacity, the KV per request and the replica cap the floor by count reads
// its count from, and the arrival burst SeenFill reads (the controller's
// decodeOf sets none). Those stay each side's own, separate rows of the
// parity audit: each fits its own line (the slo tracker, saturation's under
// the planner's refit) and reads its own capacity and shape. What is
// compared here is the evidence and the reader, not the line. The
// controller's publishing path itself (tpotMeansLocked, modelPredictions)
// is held by the slo package's unit test, not on these recordings.
//
// The planner's line is read both ways of saturation.SwitchITLLineMeanFillSEGate
// (on in the planner, off in the controller's constructor until #169 carries
// it over): the floor below the band is read off the decode rows' inputs, not
// off the line, so it is the controller's either way, and parity holds with
// the planner's line gated on the slope's error and on the fill's spread.
//
// Negative controls: with the switch off, as the controller's constructor
// has it, the analyzer keeps no reading (and so publishes the line at the
// fill, itl.Model.ITLAt, which on the B-on golden's line gated on the fill's
// spread reads under the planner's mean below the band; gated on the slope's
// error, the line there reads at or over that floor, so the control reads
// the spread gate's line); and with the decode rows' ITL raised
// 10% on the controller side alone, the floor it reads differs from the
// planner's, so the comparison reads the inputs and not only the code.
func TestTPOTMeanParity_TheControllerReadsThePlannersMean(t *testing.T) {
	ctx := context.Background()
	recipe := learnreplay.PlannerSwitches()[learnreplay.PackageSLO]
	require.True(t, recipe[slo.SwitchTPOTBelowBand], "the planner's replay runs the shared mean")
	lineGate := func(seGate bool) learnreplay.Options {
		return learnreplay.Options{Switches: map[string]map[string]bool{
			learnreplay.PackageSaturation: {saturation.SwitchITLLineMeanFillSEGate: seGate}}}
	}
	for name, path := range map[string]string{"ttft-staircase-b-on": stairBOn, "ols-sweep": olsSweep, "q32-warmup": q32Recording} {
		for gate, seGate := range map[string]bool{"se-gate": true, "spread-gate": false} {
			t.Run(name+"/"+gate, func(t *testing.T) {
				rec := tpotParityRecording(t, path)
				st, err := learnreplay.StateAt(ctx, rec, lineGate(seGate), learnreplay.StateQuery{})
				require.NoError(t, err)
				// The controller keeps the readings under its policy's band
				// bottom, the planner's replay under its line's, which the
				// adaptive floor may lower (saturation.SwitchITLAdaptiveBandFloor):
				// on these recordings it adapted none, so both read the policy's.
				require.Zero(t, st.ITLBandFloor, "no adapted band floor")
				f := answerFlags{model: st.ModelID, cycle: "last", window: captureFlags{}, set: map[string]bool{}}
				priced, err := f.decodeVariants(st)
				require.NoError(t, err)
				require.NotEmpty(t, priced)

				got, err := learnreplay.TPOTBelowBandAt(ctx, learnreplay.BytesSource(rec), learnreplay.StateQuery{}, recipe, nil)
				require.NoError(t, err)
				for _, pv := range priced {
					v := pv.state.Variant
					planner := pv.decode
					require.Contains(t, got, v, "the controller reads a floor for every generating variant")
					// The fleet the floor was read on (BelowBand.Replicas) is the
					// planner's alone: it prices counts under that fleet, which the
					// controller, sizing its own fleet, never asks (0 there, the
					// floor held at every count). The floor itself is the same.
					assert.Equal(t, pv.state.Replicas, planner.BelowBand.Replicas, "%s: the planner reads the floor's fleet", v)
					floor := planner.BelowBand
					floor.Replicas = 0
					assert.Equal(t, floor, got[v], "%s: the floor below the band, byte for byte", v)
					t.Logf("%s: planner %+v, controller %+v", v, planner.BelowBand, got[v])

					// The reader: the mean the planner's replicas-to-slo answer
					// prices is MeanTPOT at the fill it answers, the reader the
					// controller publishes through (tpotMeansLocked).
					if a, ok := whatif.SLOAtReplicas(planner, whatif.ReplicasQuery{Headroom: 0.7}).MeanTPOT.(whatif.Answer); ok {
						assert.Equal(t, a.Value, planner.MeanTPOT(a.Basis.Fill), "%s: the planner's answer's mean", v)
						t.Logf("%s: replicas-to-slo mean %.9g s at fill %.6g", v, a.Value, a.Basis.Fill)
					}
				}
			})
		}
	}

	// The negative control, on the golden that reads a floor below the band.
	rec := tpotParityRecording(t, stairBOn)
	st, err := learnreplay.StateAt(ctx, rec, lineGate(false), learnreplay.StateQuery{})
	require.NoError(t, err)
	f := answerFlags{model: st.ModelID, cycle: "last", window: captureFlags{}, set: map[string]bool{}}
	priced, err := f.decodeVariants(st)
	require.NoError(t, err)
	var planner whatif.Decode
	for _, pv := range priced {
		if domain.CanonicalRole(pv.state.Role) == domain.RoleDecode {
			planner = pv.decode
		}
	}
	require.Positive(t, planner.BelowBand.LeastITL, "the golden reads a floor below the band")
	// slo-tpot-below-band is on from the constructor (v0.14.1); the control
	// turns it off.
	off, err := learnreplay.TPOTBelowBandAt(ctx, learnreplay.BytesSource(rec), learnreplay.StateQuery{},
		map[string]bool{slo.SwitchTPOTBelowBand: false}, nil)
	require.NoError(t, err)
	assert.Nil(t, off, "off: no reading kept")
	k := planner.Band.Lo / 4
	assert.NotEqual(t, planner.MeanTPOT(k), planner.Line.ITLAt(k), "off, the controller's mean is the line at the fill")
	assert.Less(t, planner.Line.ITLAt(k), planner.MeanTPOT(k), "the line reads under the floor below the band")
	t.Logf("fill %.4g: planner mean %.9g s, controller off %.9g s", k, planner.MeanTPOT(k), planner.Line.ITLAt(k))

	raised, err := learnreplay.TPOTBelowBandAt(ctx, learnreplay.BytesSource(rec), learnreplay.StateQuery{},
		learnreplay.PlannerSwitches()[learnreplay.PackageSLO], func(in *domain.AnalyzerInput) {
			for i := range in.ReplicaMetrics {
				in.ReplicaMetrics[i].AvgITL *= 1.1
			}
		})
	require.NoError(t, err)
	var decodeVariant string
	for _, pv := range priced {
		if domain.CanonicalRole(pv.state.Role) == domain.RoleDecode {
			decodeVariant = pv.state.Variant
		}
	}
	assert.NotEqual(t, planner.BelowBand, raised[decodeVariant], "an input moved on the controller side alone moves the floor")
}
