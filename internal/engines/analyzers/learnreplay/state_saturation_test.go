package learnreplay

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The planner's saturation events on the pd-restart golden, a P/D run whose
// decode queue stood past the threshold for 255 Ready rows: every one of the
// model's events is counted under some variant, each by the resource it
// names, and a recording that never queued (ols-sweep, a queue of 3 at most
// against 5) counts none rather than inventing one.
func TestStateFrom_SaturationEvents(t *testing.T) {
	for _, tc := range []struct {
		golden string
		events int
	}{{"pd-restart", 255}, {"ols-sweep", 0}} {
		t.Run(tc.golden, func(t *testing.T) {
			raw := readGoldenRecording(t, tc.golden)
			require.Equal(t, tc.events, queuedReadyRows(t, raw), "the golden's own queue count moved")
			st, err := StateFrom(context.Background(), BytesSource(raw), Options{}, StateQuery{})
			require.NoError(t, err)
			require.Equal(t, st.Cycles, st.Cycle, "the state is the last cycle's")
			total := 0
			for _, v := range st.Variants {
				for _, c := range v.SaturationEvents {
					assert.Positive(t, c.Events, "%s: a resource with no event is left out", v.Variant)
					assert.Contains(t, whatif.SaturationResources, c.Resource)
					total += c.Events
				}
				t.Logf("%s (%s): %+v", v.Variant, v.Role, v.SaturationEvents)
			}
			assert.Equal(t, tc.events, total, "every event counted once")
		})
	}
}

// queuedReadyRows is the rows of raw that are saturation events by the queue
// test alone, counted from the recording directly.
func queuedReadyRows(t *testing.T, raw []byte) int {
	t.Helper()
	n := 0
	require.NoError(t, scan(BytesSource(raw), func(ev learnrec.RawEvent) (bool, error) {
		if ev.Kind != saturation.KindAnalyze {
			return true, nil
		}
		var d saturation.AnalyzeEvent
		if err := decodeData(ev, &d); err != nil {
			return false, err
		}
		in, err := decodeInput(d.Input)
		if err != nil {
			return false, err
		}
		p, _ := in.Config.(*config.ScalingPolicy)
		for _, rm := range in.ReplicaMetrics {
			if p != nil && rm.Ready && float64(rm.BusiestRankQueue()) >= p.QueueLengthThreshold {
				n++
			}
		}
		return true, nil
	}))
	return n
}
