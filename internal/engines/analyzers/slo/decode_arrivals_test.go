package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// arrivalsMean is the TPOT mean a model observed over 30 cycles publishes
// for its decode variant d1, whose pod runs running(i) sequences at cycle i
// (each holding a fill of 0.005), priced on a decode of 1000 KV tokens a
// request, 200 output tokens, on the line 0.02 k + 0.01, with switches set.
func arrivalsMean(t *testing.T, switches map[string]bool, running func(i int) int) float64 {
	t.Helper()
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	clk := clocktesting.NewFakePassiveClock(t0)
	a := New(nil, nil).WithClock(clk).WithModelRefits(365*24*time.Hour, false)
	require.NoError(t, a.SetSwitchesForReplay(switches))
	in, router := modelInputsCycle()
	in.Config = &config.ScalingPolicy{}
	rm := &in.ReplicaMetrics[1]
	for i := range 30 {
		clk.SetTime(t0.Add(time.Duration(i) * 15 * time.Second))
		rm.RunningRequests = running(i)
		rm.KvUsageInstant, rm.KvUsageInstantKnown = 0.005*float64(rm.RunningRequests), true
		a.beginCycle()
		a.ObserveModelInputs(in, router)
	}
	dec := whatif.Decode{Line: itl.Model{A: 0.02, B: 0.01}, Band: whatif.DefaultBand(), Tier: whatif.TierOLS,
		CapacityTokens: 1e6, KVPerRequest: 1000, OutputTokens: 200, ReplicaCap: 256, Replicas: 1}
	var mean float64
	for _, p := range a.modelPredictions(in, map[string]whatif.Decode{"d1": dec}) {
		if p.Objective == constants.SLOObjectiveTPOT && p.Variant == "d1" && p.Statistic == constants.SLOStatisticMean && p.Learner == learn.SLO {
			mean = p.Seconds
		}
	}
	return mean
}

// SwitchDecodeArrivalMeasured and SwitchDecodeFillSpike are off from the
// constructor, and the controller learns the arrivals online only with one
// on: a pod whose running count spikes one scrape in four reads a spread
// far over the null, so with the spike switch on the TPOT mean it publishes
// is read at the fill a request sees beside the spike, above the mean at the
// fill, where off it is the mean as before. A steady pod prices nothing with
// both on: the negative control. A steady rate reads no modulation, so the
// measured Ca^2 alone moves nothing here.
func TestDecodeArrivals_TheMeanReadsTheSpikeOnlyWithTheSwitch(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.decodeArrivalMeasured, "off from the constructor")
	assert.False(t, a.decodeFillSpike, "off from the constructor")

	spike := func(i int) int {
		if i%4 == 3 {
			return 40
		}
		return 4
	}
	steady := func(int) int { return 8 }
	both := map[string]bool{SwitchDecodeArrivalMeasured: true, SwitchDecodeFillSpike: true}

	off := arrivalsMean(t, nil, spike)
	require.Positive(t, off)
	on := arrivalsMean(t, map[string]bool{SwitchDecodeFillSpike: true}, spike)
	assert.Greater(t, on, off, "the spike's sequences raise the fill a request sees")
	assert.Equal(t, off, arrivalsMean(t, map[string]bool{SwitchDecodeArrivalMeasured: true}, spike), "a steady rate reads no modulation")

	assert.Equal(t, arrivalsMean(t, nil, steady), arrivalsMean(t, both, steady), "a steady pod prices nothing")
}
