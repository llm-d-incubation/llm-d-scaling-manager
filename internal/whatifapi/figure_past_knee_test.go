package whatifapi

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A TPOT answered past the knee stands for the Saturated refusal it replaced:
// the backtest scores it as that refusal, never against a measurement.
func TestFigurePastKneeIsTheRefusal(t *testing.T) {
	past := figureOf(whatif.Answer{Value: 0.03, Flags: whatif.PastKneeFlags()}, unitSeconds, true)
	refused := Figure{Refused: &Refusal{Reason: string(whatif.Saturated)}}
	other := Figure{Refused: &Refusal{Reason: string(whatif.NoLine)}}
	plain := figureOf(whatif.Answer{Value: 0.02}, unitSeconds, true)
	for _, c := range []struct {
		name   string
		f      Figure
		past   bool
		reason string
	}{
		{"answered past the knee", past, true, string(whatif.Saturated)},
		{"refused saturated", refused, true, string(whatif.Saturated)},
		{"refused, another reason", other, false, string(whatif.NoLine)},
		{"answered", plain, false, ""},
	} {
		if got := c.f.PastKnee(); got != c.past {
			t.Errorf("%s: PastKnee %v, want %v", c.name, got, c.past)
		}
		if r, ok := refusedReason(c.f); r != c.reason || ok != (c.reason != "") {
			t.Errorf("%s: refused reason %q %v, want %q", c.name, r, ok, c.reason)
		}
	}
	meas := 0.025
	p := scoredPoint(predictedPoint(0.9, past, nil), &meas, 1e6, 10, "", nil)
	if p.Ratio != nil || p.Unscored != UnscoredRefused {
		t.Errorf("past the knee: ratio %v unscored %q, want unscored %q", p.Ratio, p.Unscored, UnscoredRefused)
	}
}
