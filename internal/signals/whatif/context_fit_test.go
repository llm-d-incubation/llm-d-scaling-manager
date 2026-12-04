package whatif

import (
	"math"
	"strings"
	"testing"
)

// A rank whose KV cannot hold one request at max_model_len is refused
// (KVBelowContext, issue #634), and the refusal names both figures. The same
// engine at a larger memory fraction under the same max_model_len is priced.
// olsSweep's replica runs one rank of 131,072 tokens; a 0.9 and a 0.2 memory
// fraction stand for that cache and one under a 32,768-token window.
func TestContextFit_ASmallerMemoryFractionUnderTheSameWindowIsRefused(t *testing.T) {
	const window = 32768
	full := olsSweep()
	full.Context = ContextFitOf(full.CapacityTokens, 1, window)
	mustAnswer(t, KneeRate(full))

	small := olsSweep()
	small.CapacityTokens = full.CapacityTokens * 0.2 / 0.9
	small.Context = ContextFitOf(small.CapacityTokens, 1, window)
	u, ok := KneeRate(small).(Unanswerable)
	if !ok || u.Reason != KVBelowContext {
		t.Fatalf("a rank of %g tokens under a %d-token window: got %#v, want KVBelowContext", small.CapacityTokens, window, KneeRate(small))
	}
	for _, want := range []string{"29127 tokens an engine rank", "max_model_len 32768"} {
		if !strings.Contains(u.Detail, want) {
			t.Errorf("the refusal %q does not name %q", u.Detail, want)
		}
	}

	// The figure without the check, as the controller prices: answered, a
	// figure of an engine vLLM would not start.
	small.Context = ContextFit{}
	mustAnswer(t, KneeRate(small))
}

// The capacity is the replica's, over its engine ranks: two ranks of the
// same total each hold half.
func TestContextFit_PerRank(t *testing.T) {
	f := ContextFitOf(65536, 2, 32768)
	if f.KVTokensPerRank != 32768 || f.Refused() || !f.Few() || f.Requests() != 1 {
		t.Errorf("two ranks of 65,536 tokens under a 32,768-token window: %+v, refused %v, few %v, requests %g",
			f, f.Refused(), f.Few(), f.Requests())
	}
	if f := ContextFitOf(65536, 4, 32768); !f.Refused() {
		t.Errorf("four ranks of 16,384 tokens each under a 32,768-token window are not refused: %+v", f)
	}
	if f := ContextFitOf(65536, 1, 32768); f.Refused() || f.Few() {
		t.Errorf("one rank holding two full contexts is refused or flagged: %+v", f)
	}
}

// An unknown figure checks nothing.
func TestContextFit_UnknownChecksNothing(t *testing.T) {
	for _, f := range []ContextFit{
		ContextFitOf(0, 1, 32768), ContextFitOf(65536, 1, 0), ContextFitOf(math.Inf(1), 1, 32768),
		ContextFitOf(math.NaN(), 1, 32768), {},
	} {
		if f.Known() || f.Refused() || f.Few() || f.Requests() != 0 {
			t.Errorf("an unknown fit %+v checks something", f)
		}
	}
}
