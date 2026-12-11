package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// --ttft-target and --tpot-target read as a backtest's targets, with the
// page's statistics where none is named, and are the server's.
func TestServeSLO_ReadsTheTargets(t *testing.T) {
	s := serveSLO{ttft: "8s", tpot: "50ms"}
	ttft, tpot, err := s.objectives()
	require.NoError(t, err)
	assert.Equal(t, &whatifapi.PolicyObjective{Statistic: "p90", Seconds: 8, From: whatifapi.PolicyFromServer}, ttft)
	assert.Equal(t, &whatifapi.PolicyObjective{Statistic: "mean", Seconds: 0.05, From: whatifapi.PolicyFromServer}, tpot)

	s = serveSLO{ttft: "500ms@p95"}
	ttft, tpot, err = s.objectives()
	require.NoError(t, err)
	assert.Equal(t, "p95", ttft.Statistic)
	assert.InDelta(t, 0.5, ttft.Seconds, 1e-12)
	assert.Nil(t, tpot, "no flag, no objective: the page's default stands")

	for _, bad := range []serveSLO{{ttft: "fast"}, {ttft: "8s@p100"}, {tpot: "-1s"}, {tpot: "50ms@median"}} {
		_, _, err := bad.objectives()
		assert.Error(t, err, "%+v", bad)
	}
}

// The server's targets fill only what the source's policy leaves unset.
func TestServeSLO_ThePolicyWins(t *testing.T) {
	srv := &whatifapi.PolicyObjective{Statistic: "p90", Seconds: 8, From: whatifapi.PolicyFromServer}
	tp := &whatifapi.PolicyObjective{Statistic: "mean", Seconds: 0.05, From: whatifapi.PolicyFromServer}
	own := &whatifapi.PolicyObjective{Statistic: "p95", Seconds: 2}
	p := withServerSLO(whatifapi.PolicyInfo{TTFT: own, Headroom: 0.85}, srv, tp)
	assert.Equal(t, own, p.TTFT, "the policy's TTFT stays")
	assert.Equal(t, tp, p.TPOT, "the server's TPOT where the policy sets none")
	assert.InDelta(t, 0.85, p.Headroom, 1e-12)
	assert.Equal(t, whatifapi.PolicyInfo{}, withServerSLO(whatifapi.PolicyInfo{}, nil, nil), "no flags, no change")
}

// The replayed controller gets what a controller's policy can state of the
// server's targets: a TPOT mean and a TTFT as a mean or at a whole
// percentile from p50 to p99. A TPOT percentile, or a TTFT one the policy cannot hold, is left
// out, and no target at all is no SLO.
func TestServeSLO_TheControllersTargets(t *testing.T) {
	ttft := &whatifapi.PolicyObjective{Statistic: "p90", Seconds: 8, From: whatifapi.PolicyFromServer}
	tpot := &whatifapi.PolicyObjective{Statistic: "mean", Seconds: 0.02, From: whatifapi.PolicyFromServer}
	s := controllerSLO(ttft, tpot)
	require.NotNil(t, s)
	require.NotNil(t, s.TPOT)
	require.NotNil(t, s.TTFT)
	assert.Equal(t, 20*time.Millisecond, s.TPOT.Target.Duration)
	assert.Equal(t, 8*time.Second, s.TTFT.Target.Duration)
	assert.Equal(t, config.SLOPercentile(90), s.TTFT.Percentile)
	require.NoError(t, s.Validate())

	s = controllerSLO(&whatifapi.PolicyObjective{Statistic: "p99.9", Seconds: 8},
		&whatifapi.PolicyObjective{Statistic: "p90", Seconds: 0.06})
	assert.Nil(t, s, "neither target is one a controller's policy states")
	s = controllerSLO(&whatifapi.PolicyObjective{Statistic: "p40", Seconds: 8}, tpot)
	require.NotNil(t, s)
	assert.Nil(t, s.TTFT, "p40 is under the policy's p50")
	assert.Nil(t, controllerSLO(nil, nil))

	s = controllerSLO(&whatifapi.PolicyObjective{Statistic: "mean", Seconds: 1.9}, tpot)
	require.NotNil(t, s)
	require.NotNil(t, s.TTFT, "a TTFT mean is carried, as the planner prices it")
	assert.True(t, s.TTFT.Mean)
	assert.Equal(t, 1900*time.Millisecond, s.TTFT.Target.Duration)
	assert.Equal(t, 0, s.TTFTPercentile())
	assert.Equal(t, "mean", s.TTFTStatistic())
	require.NoError(t, s.Validate())
}
