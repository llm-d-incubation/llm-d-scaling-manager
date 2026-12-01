package main

import (
	"flag"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// --experimental-ttft=v2agg sets v2 and the aggregated model where the flag
// takes it, clears the variant, and round-trips; every other value clears
// it. Without the field it is refused and v2 is left as it was.
func TestExperimentalTTFTValue_V2Agg(t *testing.T) {
	var sw, v2, line, agg bool
	v := experimentalTTFTValue{switches: &sw, v2: &v2, nlLine: &line, agg: &agg}
	require.NoError(t, v.Set(experimentalTTFTV2Agg))
	assert.True(t, v2)
	assert.True(t, agg)
	assert.False(t, line)
	assert.False(t, sw)
	assert.Equal(t, experimentalTTFTV2Agg, v.String())
	require.NoError(t, v.Set(experimentalTTFTV2NLLine))
	assert.False(t, agg)
	assert.True(t, line)
	assert.Equal(t, experimentalTTFTV2NLLine, v.String())
	require.NoError(t, v.Set(experimentalTTFTV2Agg))
	require.NoError(t, v.Set(experimentalTTFTV2))
	assert.False(t, agg)
	assert.Equal(t, experimentalTTFTV2, v.String())
	require.NoError(t, v.Set(experimentalTTFTV2Agg))
	require.NoError(t, v.Set("false"))
	assert.False(t, v2)
	assert.False(t, agg)
	assert.Equal(t, "false", v.String())

	var sw2, v22 bool
	w := experimentalTTFTValue{switches: &sw2, v2: &v22}
	require.Error(t, w.Set(experimentalTTFTV2Agg))
	assert.False(t, v22)
}

// The model each flag state asks for: =v2agg wins over =v2nl-line, which
// wins over =v2.
func TestRankMixtureModel(t *testing.T) {
	assert.Equal(t, string(whatif.QueueRankMixture), rankMixtureModel(false, false))
	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), rankMixtureModel(true, false))
	assert.Equal(t, string(whatif.QueueRankMixtureAgg), rankMixtureModel(false, true))
	assert.Equal(t, string(whatif.QueueRankMixtureAgg), rankMixtureModel(true, true))
}

// backtest and at-replicas read =v2agg into their flags.
func TestExperimentalTTFTV2Agg_ReachesTheFlags(t *testing.T) {
	var b backtestFlags
	fs := flag.NewFlagSet("backtest", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	b.registerAssume(fs)
	require.NoError(t, fs.Parse([]string{"--" + experimentalTTFTFlag + "=" + experimentalTTFTV2Agg}))
	assert.True(t, b.rankMixtureTTFT)
	assert.True(t, b.rankMixtureAgg)
	assert.False(t, b.rankMixtureNLLine)

	var a answerFlags
	fs = flag.NewFlagSet("at-replicas", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	a.register(fs)
	require.NoError(t, fs.Parse([]string{"--" + experimentalTTFTFlag + "=" + experimentalTTFTV2Agg}))
	assert.True(t, a.rankMixtureTTFT)
	assert.True(t, a.rankMixtureAgg)
	assert.Equal(t, experimentalTTFTV2Agg, a.rankMixtureValue())
}

// aggEngineOf reads the aggregated pods' flags only where the recording
// states K or the step budget: none stated (or no params, or no recorded
// state) is nil, and the fit then reads K and the budget itself.
func TestAggEngineOf(t *testing.T) {
	res := func(p *capacity.EngineParams) *whatifapi.Resolved {
		st := &learnreplay.State{Variants: []learnreplay.VariantState{{Variant: "agg", Role: "both", Params: p}}}
		r := &whatifapi.Resolved{Pricer: &servedState{st: st, decodeVariant: "agg"}}
		r.Inputs.Fleet.Decode.Variant = "agg"
		return r
	}
	assert.Nil(t, aggEngineOf(&whatifapi.Resolved{}), "no recorded state")
	assert.Nil(t, aggEngineOf(res(nil)), "no params")
	assert.Nil(t, aggEngineOf(res(&capacity.EngineParams{MaxNumSeqs: 256, ChunkedPrefillEnabled: true})),
		"a default the flags did not state")

	got := aggEngineOf(res(&capacity.EngineParams{MaxNumSeqs: 128, MaxNumSeqsSet: true, ChunkedPrefillEnabled: true,
		DataParallelSize: 8, ExpertParallel: true}))
	require.NotNil(t, got)
	assert.Equal(t, whatif.AggEngine{Read: true, Slots: 128, Chunked: true, DataParallel: 8, ExpertParallel: true}, *got,
		"K stated, the budget not")

	got = aggEngineOf(res(&capacity.EngineParams{MaxNumSeqs: 256, MaxNumBatchedTokens: 8192, ChunkedPrefillEnabled: true}))
	require.NotNil(t, got)
	assert.Equal(t, whatif.AggEngine{Read: true, Chunked: true, Budget: 8192}, *got, "the budget stated, K not: K is the fit's")
}
