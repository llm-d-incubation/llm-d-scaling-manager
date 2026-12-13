package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// On the sample recording at 22:30 (2 r/s, a 4,852-token prompt) the p95
// TTFT floor sits just under the 0.5 s target, inside its own band over V_P
// and f: the rate that meets the target barely grows with pods, and the
// bucket read "beyond the bound, raise maxReplicas". It is answered: the
// target is at the prefill TTFT floor for this prompt, and prefill is sized
// at the least target clear of that band, said in the plan's refusals. The
// 22:45 bucket (4,553 tokens, 3 prefill) clears its band and is sized as
// before, with no such flag.
func TestDayPlanTargetAtThePrefillFloorIsAnswered(t *testing.T) {
	p, _ := dayJSON(t, slices.Clone(dayArgs[1:])...)
	at := func(hhmm string) whatifapi.DayBucket {
		for _, b := range p.Buckets {
			if b.Start.UTC().Format("15:04") == hhmm {
				return b
			}
		}
		require.Failf(t, "no bucket", "%s", hhmm)
		return whatifapi.DayBucket{}
	}

	b := at("22:30")
	assert.Equal(t, whatifapi.BucketSized, b.Status, "answered, not beyond the bound: %+v", b.Unmet)
	assert.Nil(t, b.Unmet)
	require.NotNil(t, b.Needed)
	require.NotNil(t, b.Needed.Prefill, "prefill is sized")
	assert.Contains(t, b.Flags, whatifapi.FlagTTFTAtFloor)

	var near *whatifapi.DayRefusal
	for i, r := range p.Refused {
		if r.Reason == string(whatif.TargetNearFloor) {
			near = &p.Refused[i]
		}
	}
	require.NotNil(t, near, "the plan says why: %+v", p.Refused)
	assert.Equal(t, "prefill", near.Role)
	assert.Contains(t, near.Detail, "at the prefill TTFT floor for this prompt")
	assert.Contains(t, near.Effect, "Prefill is sized at a TTFT p95 of")
	assert.NotContains(t, near.Hint+near.Effect+near.Detail, "maxReplicas")
	assert.Equal(t, 1, near.Buckets)

	clear := at("22:45")
	assert.Equal(t, whatifapi.BucketSized, clear.Status)
	require.NotNil(t, clear.Needed)
	require.NotNil(t, clear.Needed.Prefill)
	assert.Equal(t, 3, *clear.Needed.Prefill, "sized as before")
	assert.NotContains(t, clear.Flags, whatifapi.FlagTTFTAtFloor)
}
