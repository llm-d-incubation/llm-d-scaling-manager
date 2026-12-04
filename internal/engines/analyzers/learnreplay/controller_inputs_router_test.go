package learnreplay

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each cycle carries the router latency the controller's slo analyzer was
// served: the answer its Analyze recorded where it asked the router, and the
// cycle input's own collection where the recording holds no answer. In
// ols-sweep-slo the saturation inputs carry no router latency, so every one
// read comes from the slo Analyze after them; in ttft-staircase-c-on both
// hold it. Reading ahead for the answer loses no cycle, no scale target
// filed and no learned state restored (TestControllerInputs_
// EveryCycleOnceWithItsRestores holds those on its fixtures).
func TestControllerInputs_EachCycleCarriesTheRouterItsSLOAnalyzerWasServed(t *testing.T) {
	for _, fixture := range []string{"ols-sweep-slo", "ttft-staircase-c-on"} {
		t.Run(fixture, func(t *testing.T) {
			rec := readGoldenRecording(t, fixture)
			events := sloAnalyzeEvents(t, rec)
			want := make([]bool, 0, len(events))
			answered := 0
			for _, ev := range events {
				got := ev.RouterCalled && ev.RouterLatency != nil
				want = append(want, got)
				if got {
					answered++
				}
			}
			require.Positive(t, answered, "premise: the golden's slo analyzer was served the router's latency")

			c, err := OpenControllerInputs(BytesSource(rec), StateQuery{})
			require.NoError(t, err)
			defer func() { _ = c.Close() }()
			n, carried, fromInput := 0, 0, 0
			for {
				in, ok, err := c.Next()
				require.NoError(t, err)
				if !ok {
					break
				}
				require.Less(t, n, len(want), "more cycles than slo Analyze events")
				if in.Input.RouterLatency != nil {
					fromInput++
				}
				if in.Router != nil {
					carried++
				}
				if want[n] {
					assert.NotNil(t, in.Router, "cycle %d: the slo analyzer was served a latency the cycle does not carry", in.Cycle)
				}
				n++
			}
			assert.Equal(t, len(want), n, "a cycle per slo Analyze")
			assert.GreaterOrEqual(t, carried, answered)
			t.Logf("%s: %d cycles, %d carry the router's latency (%d slo answers, %d inputs carrying one)", fixture, n, carried, answered, fromInput)
		})
	}
}
