package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A bucket whose TPOT target is under the measured TPOT floor within the
// decode line's error (whatif.TargetWithinFloorError) says so in plain
// words beside its need: the floor priced against the target, and that the
// target is not met as priced. It is never reported as meeting the target.
// With prefill priced and with decode sized alone. The
// negative control is the parent, 8fdd01aab, where the flag was one raw
// code among the bucket's flags and nothing gave the floor or the target:
// with the two markTPOTFloor calls taken out, no bucket carries the note.
func TestDayPlanSaysATPOTTargetUnderTheMeasuredFloorInWords(t *testing.T) {
	for _, flag := range []whatif.Flag{whatif.TargetWithinFloorError} {
		for name, r := range map[string]*stubResolver{
			"ttft and tpot":      {},
			"prefill not priced": {refusePrefill: true},
		} {
			t.Run(string(flag)+"/"+name, func(t *testing.T) {
				r.tpotUnderFloor, r.tpotFloorAt = flag, 0.01212
				p := stubDay(t, r, 20, 6, FleetCounts{Prefill: 2, Decode: 4})
				require.Len(t, p.Buckets, 1)
				b := p.Buckets[0]
				require.Equal(t, BucketSized, b.Status)
				require.NotNil(t, b.TPOTFloor, "the bucket says its TPOT target is under the floor")
				f := b.TPOTFloor
				assert.InDelta(t, 0.012, f.Target, 1e-12, "the policy's 12 ms")
				assert.InDelta(t, 0.01212, f.Floor, 1e-12)
				assert.Contains(t, f.Words, "measured at is 12.12 ms; adding decode will not lower it")
				assert.Contains(t, f.Words, "The 12.00 ms target")
				assert.Contains(t, f.Words, "not met as priced")
				assert.NotContains(t, f.Words, " meets")
			})
		}
	}
	// Over the floor: no note.
	p := stubDay(t, &stubResolver{}, 20, 6, FleetCounts{Prefill: 2, Decode: 4})
	assert.Nil(t, p.Buckets[0].TPOTFloor)
}
