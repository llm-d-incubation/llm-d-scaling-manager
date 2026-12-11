package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A TPOT target refused at one decode replica as at its floor
// (TargetNearFloor, TargetBelowFloor) is a target the line prices and that
// count cannot meet, not one it cannot price: the day plan keeps it and
// sizes decode at the count that meets it, here 4, with or without a TTFT
// target and with prefill priced or not. The negative control is the drop
// the probe at one replica made: TPOT unpriced for the whole group, and
// decode sized on its knee times headroom at 1 replica, under the 4 that
// meet the target, flagged TPOTNotPriced. A live window that ran 11 decode
// pods at its router p90 TPOT was sized at 3 and 5 so.
func TestDayPlan_ATPOTTargetAtItsFloorAtOneReplicaIsStillPriced(t *testing.T) {
	for _, reason := range []whatif.Reason{whatif.TargetNearFloor, whatif.TargetBelowFloor} {
		for name, r := range map[string]*stubResolver{
			"ttft and tpot":      {},
			"prefill not priced": {refusePrefill: true},
			"no ttft target":     {noPolicyTTFT: true},
		} {
			t.Run(string(reason)+"/"+name, func(t *testing.T) {
				r.tpotFloor, r.tpotFloorUnder = reason, 4
				p := stubDay(t, r, 20, 6, FleetCounts{Prefill: 2, Decode: 4})
				require.Len(t, p.Buckets, 1)
				b := p.Buckets[0]
				assert.NotContains(t, b.Flags, FlagTPOTNotPriced)
				require.Equal(t, BucketSized, b.Status)
				require.NotNil(t, b.Needed)
				assert.Equal(t, 4, b.Needed.Decode, "the fewest decode replicas that meet the TPOT target")
				for _, x := range p.Refused {
					assert.NotEqual(t, termTPOT, x.Term, "a target met at 4 replicas is no refusal: %+v", x)
				}
			})
		}
	}
}

// A TPOT target at its floor at every count searched is not met at any:
// the bucket is unmet, saying why, or answered at the largest count searched
// and flagged, never sized on the knee with the target dropped. The negative control sized it at 1 decode
// replica, flagged TPOTNotPriced.
func TestDayPlan_ATPOTTargetAtItsFloorEverywhereSizesNoCount(t *testing.T) {
	for name, r := range map[string]*stubResolver{
		"ttft and tpot":      {},
		"prefill not priced": {refusePrefill: true},
		"no ttft target":     {noPolicyTTFT: true},
	} {
		t.Run(name, func(t *testing.T) {
			r.tpotFloor, r.tpotFloorUnder = whatif.TargetBelowFloor, 1<<20
			p := stubDay(t, r, 20, 6, FleetCounts{Prefill: 2, Decode: 4})
			require.Len(t, p.Buckets, 1)
			b := p.Buckets[0]
			assert.NotContains(t, b.Flags, FlagTPOTNotPriced)
			assert.Contains(t, []string{BucketSized, BucketUnmet}, b.Status, "never refused")
			if b.Status == BucketSized {
				// A refusal the probe at one replica did not see is answered
				// at the largest count searched (answerRefusedBucket).
				require.NotNil(t, b.Needed)
				assert.Equal(t, defaultSizeBound, b.Needed.Decode, "no count meets the target: the bound")
				assert.True(t, b.Needed.AtLeast)
				assert.Contains(t, b.Flags, "Refused"+string(whatif.TargetBelowFloor))
				assert.Contains(t, b.Flags, FlagSLOUnmetAtMax)
			} else {
				assert.Nil(t, b.Needed, "no count meets the target")
			}
			if b.Unmet != nil {
				assert.Equal(t, string(whatif.TargetBelowFloor), b.Unmet.Reason, "the refusal at the bound says why")
			}
		})
	}
}
