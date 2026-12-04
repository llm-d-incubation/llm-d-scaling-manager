package learnreplay

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// The factor is read on a speculating decode only (ownContextFor): the
// switch on and the engine's flags stating num_speculative_tokens. A
// speculative config that states no k, no config, or the switch off reads the
// window's factor, as before the switch.
func TestOwnContextFor_TheSpeculatingClassOnly(t *testing.T) {
	mtp := &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`}
	noK := &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, SpeculativeConfig: `{"method":"mtp"}`}
	dense := &capacity.EngineParams{Engine: inferenceengine.EngineVLLM}
	assert.True(t, ownContextFor(true, mtp))
	assert.False(t, ownContextFor(false, mtp), "the switch off")
	assert.False(t, ownContextFor(true, noK), "a method with no k is not read as speculating")
	assert.False(t, ownContextFor(true, dense), "a dense engine keeps the window's factor")
	assert.False(t, ownContextFor(true, nil), "no flags in the store")
}

// residentRecording is four cycles of alternatingShapes for the variant
// "dec", filed with params: enough cycles for a resident reading
// (minResidentCycles).
func residentRecording(t *testing.T, params capacity.EngineParams) []byte {
	t.Helper()
	f := newFixture(replayAt)
	f.buf.Reset()
	rec := learnrec.New(f.buf, 0)
	f.attach(rec)
	rec.Record(learnrec.KindStart, replayAt, defaultStart())
	in := alternatingShapes()
	in.Namespace, in.ModelID = "ns", "m"
	for i := range in.ReplicaMetrics {
		in.ReplicaMetrics[i].Namespace, in.ReplicaMetrics[i].ModelID = "ns", "m"
		in.ReplicaMetrics[i].PodName = []string{"long", "short"}[i]
	}
	f.store.FileScaleTarget("ns", "m", "dec", "H100", 1, params, false, replayAt)
	for range 4 {
		_, err := f.sat.Analyze(context.Background(), in)
		require.NoError(t, err)
	}
	require.NoError(t, rec.Err())
	return bytes.Clone(f.buf.Bytes())
}

// StateFrom hands each variant its class: the same rows read the factor on
// their own rows where the decode speculates, and none where it does not, so
// the planner keeps the window's factor there (the parent's price).
func TestStateFrom_TheResidentFactorReadsTheSpeculatingDecodeOnly(t *testing.T) {
	residentOfDec := func(raw []byte, opts Options) ResidentKV {
		t.Helper()
		st, err := StateFrom(context.Background(), BytesSource(raw), opts, StateQuery{})
		require.NoError(t, err)
		for _, v := range st.Variants {
			if v.Variant == "dec" {
				return v.Resident
			}
		}
		t.Fatalf("no variant dec in the state")
		return ResidentKV{}
	}
	mtp := residentRecording(t, capacity.EngineParams{Engine: inferenceengine.EngineVLLM, MaxNumSeqs: 256,
		SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`})
	dense := residentRecording(t, capacity.EngineParams{Engine: inferenceengine.EngineVLLM, MaxNumSeqs: 256})

	on := residentOfDec(mtp, Options{})
	require.True(t, on.Read(), "precondition: the in-band pod gives a reading")
	assert.InDelta(t, 1.25, on.Overhead, 1e-9, "speculating, the planner's switches: the rows' own factor")

	off := residentOfDec(mtp, Options{Switches: map[string]map[string]bool{
		PackageSaturation: {saturation.SwitchKVResidentOwnContext: false}}})
	assert.Equal(t, 0.0, off.Overhead, "switched off: the window's factor")
	off.Overhead = on.Overhead
	assert.Equal(t, on, off, "the switch moves Overhead alone")

	d := residentOfDec(dense, Options{})
	require.True(t, d.Read())
	assert.Equal(t, 0.0, d.Overhead, "a dense decode keeps the window's factor with the switch on")
}
