package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The controller holds the decode its TTFT is priced against to the rate
// the decode pods serve stably at the cycle, as the planner holds a
// bucket's: 2 pods serving 7.5 r/s, every request, none preempted, the
// router's mean TPOT under a mean target. Any sign of the contrary holds
// none: a preemption, preemptions unread, under 98% served, the mean TPOT
// over its target, or a percentile target, which the mean does not judge.
func TestDecodeServed_OnlyWhereTheCycleServesStably(t *testing.T) {
	base := func() (domain.AnalyzerInput, *config.SLOPolicy, *domain.RouterLatency, []domain.ReplicaMetrics) {
		in := domain.AnalyzerInput{ArrivalRate: 7.5}
		pol := &config.SLOPolicy{TPOT: &config.SLOObjective{Target: config.SLODuration{Duration: 20 * time.Millisecond}}}
		router := &domain.RouterLatency{TPOTCountRate: 7, TPOTSumRate: 7 * 0.015}
		rows := []domain.ReplicaMetrics{
			{VariantName: "d", RequestRate: 3.8, RequestRateKnown: true, PreemptionRateKnown: true},
			{VariantName: "d", RequestRate: 3.7, RequestRateKnown: true, PreemptionRateKnown: true},
		}
		return in, pol, router, rows
	}
	in, pol, router, rows := base()
	assert.Equal(t, whatif.ServedRate{Replicas: 2, Rate: 7.5}, decodeServed(in, pol, router, rows, 2))

	for name, mut := range map[string]func(*config.SLOPolicy, *domain.RouterLatency, []domain.ReplicaMetrics){
		"preempted": func(_ *config.SLOPolicy, _ *domain.RouterLatency, r []domain.ReplicaMetrics) {
			r[1].PreemptionRate = 0.1
		},
		"preemption unread": func(_ *config.SLOPolicy, _ *domain.RouterLatency, r []domain.ReplicaMetrics) {
			r[0].PreemptionRateKnown = false
		},
		"under 98% served": func(_ *config.SLOPolicy, _ *domain.RouterLatency, r []domain.ReplicaMetrics) { r[0].RequestRate = 3.4 },
		"TPOT over target": func(_ *config.SLOPolicy, l *domain.RouterLatency, _ []domain.ReplicaMetrics) {
			l.TPOTSumRate = 7 * 0.021
		},
		"percentile target": func(p *config.SLOPolicy, _ *domain.RouterLatency, _ []domain.ReplicaMetrics) { p.TPOT.Percentile = 90 },
	} {
		in, pol, router, rows := base()
		mut(pol, router, rows)
		assert.Zero(t, decodeServed(in, pol, router, rows, 2), name)
	}
	in, pol, _, rows = base()
	assert.Zero(t, decodeServed(in, pol, nil, rows, 2), "no router")
}
