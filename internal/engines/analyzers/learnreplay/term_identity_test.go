package learnreplay

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// termCycles folds count cycles into s from cycle `from`, each under args, a
// router window over one prefill and one decode pod that teaches a hop
// (TestTerm_TheHopUnqueuedSwitch's rows with no queue).
func termCycles(s *ttftSamples, from, count int, args func(string) string) {
	for i := from; i < from+count; i++ {
		pre := prefillRow("p0", 8000, 1)
		pre.AvgTTFT, pre.AvgTTFTKnown, pre.AvgInputTokens, pre.AvgInputTokensRecent = 2, true, 8000, 8000
		in := pdInput(pre, decodeRow("d0", 0.05, 1))
		in.RouterLatency = &domain.RouterLatency{WindowSeconds: 300, TTFTSumRate: 2.4, TTFTCountRate: 1}
		s.noteTerm(in, time.Unix(int64(15*i), 0), args)
	}
}

// The decode term's readings are taken under the prefill engine's arguments
// too: a prefill variant restarted with other arguments starts the window
// over, as a decode one does, where the decode variant's arguments alone
// (the negative control) kept the old engine's hop. A prefill variant whose
// arguments go unknown changes nothing.
func TestTerm_APrefillConfigChangeStartsTheWindowOver(t *testing.T) {
	under := func(pre string) func(string) string {
		return func(v string) string {
			if v == "pre" {
				return pre
			}
			return "--decode-args"
		}
	}
	s := newTTFTSamples(false)
	termCycles(s, 0, 80, under("--kv-connector=A"))
	before := s.terms["dec"].Estimate().Hop
	require.Empty(t, before.Refused)
	assert.InDelta(t, 0.35, before.Base, 1e-9)

	termCycles(s, 80, 1, under(""))
	assert.Empty(t, s.terms["dec"].Estimate().Hop.Refused, "unknown prefill arguments change nothing")

	termCycles(s, 81, 1, under("--kv-connector=B"))
	assert.Equal(t, prefill.TooFewHopWindows, s.terms["dec"].Estimate().Hop.Refused,
		"the hop learned under connector A is not held as B's")

	assert.Equal(t, "--decode-args", newTTFTSamples(false).termArgs(map[string]string{"dec": domain.RoleDecode}, under("x"), "dec"),
		"no prefill variant: the decode arguments alone")
	assert.Empty(t, newTTFTSamples(false).termArgs(rolesOf(pdInput()), func(string) string { return "" }, "dec"), "none known")
}
