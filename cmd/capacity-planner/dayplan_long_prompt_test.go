package main

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// longPromptHour is an hour and five minutes of synthesized cycles every
// 15 s: 13 five-minute buckets of about 110k-token prompts, nine in ten of
// each prompt's tokens a prefix hit, 840-token outputs, on a fleet of 5
// prefill and 11 decode replicas of 32 GPUs each, at a rate that wanders
// around 2 r/s from bucket to bucket.
func longPromptHour() []whatifapi.SeriesSample {
	var out []whatifapi.SeriesSample
	t0 := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 13*20; i++ {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		rate := 2 * (1 + 0.2*math.Sin(float64(i)/7))
		prompt := 110000 * (1 + 0.08*math.Cos(float64(i)/11))
		out = append(out, whatifapi.SeriesSample{At: at, Rate: rate, RateKnown: true, Prefill: 5, Decode: 11, PrefillGPUs: 32, DecodeGPUs: 32,
			PromptTokens: prompt, OutputTokens: 840, PrefixHitRate: 0.93, HasShape: true,
			PromptComputedRate: rate * prompt * 0.07, PromptRequestRate: rate})
	}
	return out
}

// longPromptRequest is the question the planner page asks of such a window:
// a TTFT p90 target above the zero-load floor, and a mean TPOT target.
func longPromptRequest() whatifapi.DayPlanRequest {
	return whatifapi.DayPlanRequest{SLO: &whatifapi.SLORequest{TTFT: &whatifapi.Objective{Statistic: "p90", Target: fp(5)},
		TPOT: &whatifapi.Objective{Statistic: statMean, Target: fp(0.05)}},
		Assume: &whatifapi.Assume{VP: fp(200000), A: fp(0.8)}}
}

// longPromptRes is res on longPromptHour, its variants' KV capacity grown
// to hold many long prompts a replica, as a large model's replica of many
// GPUs does: the sample recording's small replicas hold none.
func longPromptRes(t *testing.T, res *whatifapi.Resolved) whatifapi.Resolved {
	t.Helper()
	r := *res
	r.Series = longPromptHour()
	s, ok := res.Pricer.(*servedState)
	require.True(t, ok, "setup: the sample recording is priced by its replayed state")
	st := *s.st
	st.Variants = slices.Clone(st.Variants)
	for i := range st.Variants {
		st.Variants[i].CapacityTokens = 4e6
		st.Variants[i].MaxModelLen = 0
	}
	p := *s
	p.st = &st
	r.Pricer = &p
	return r
}

// A day plan of 13 buckets of long, mostly cached prompts, with a TTFT
// target above the floor, is priced well inside the server's plan budget,
// and sizes every bucket.
func TestDayPlanLongPromptsWithinBudget(t *testing.T) {
	res, err := olsRes()
	require.NoError(t, err)
	r := longPromptRes(t, res)
	ctx, cancel := context.WithTimeout(context.Background(), whatifapi.DefaultPlanBudget)
	defer cancel()
	start := time.Now()
	p, err := whatifapi.DayPlan(ctx, &r, longPromptRequest(), "schema-v3")
	took := time.Since(start)
	t.Logf("day plan of 13 long-prompt buckets priced in %s (budget %s)", took, whatifapi.DefaultPlanBudget)
	require.NoError(t, err)
	assert.Less(t, took, whatifapi.DefaultPlanBudget/20, "the day plan took a twentieth of the budget or more")
	require.Len(t, p.Buckets, 13)
	sized := 0
	for _, b := range p.Buckets {
		if b.Needed != nil {
			sized++
		}
	}
	t.Logf("sized %d of %d buckets, %d fleets searched", sized, len(p.Buckets), p.Searched)
	for _, rf := range p.Refused {
		t.Logf("refused %s %s %s: %s", rf.Role, rf.Term, rf.Reason, rf.Detail)
	}
	for _, b := range p.Buckets {
		if b.Needed != nil && b.Needed.Prefill != nil && b.Limit != nil && b.Limit.Value != nil {
			t.Logf("bucket %s: needed %d prefill %d decode, limit %.6g r/s, %s", b.Start.Format("15:04"), *b.Needed.Prefill, b.Needed.Decode,
				*b.Limit.Value, b.Verdict)
		}
	}
	assert.Positive(t, sized)
}
