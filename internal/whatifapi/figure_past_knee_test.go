package whatifapi

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A TPOT answered past the knee is a lower bound standing in for a
// Saturated refusal: the backtest never scores it against a measurement,
// and counts it as answered, not refused.
func TestFigurePastKneeIsNeverScored(t *testing.T) {
	past := figureOf(whatif.Answer{Value: 0.03, Flags: whatif.PastKneeFlags()}, unitSeconds, true)
	for _, c := range []struct {
		name string
		f    Figure
		past bool
	}{
		{"answered past the knee", past, true},
		{"refused saturated", Figure{Refused: &Refusal{Reason: string(whatif.Saturated)}}, true},
		{"refused, another reason", Figure{Refused: &Refusal{Reason: string(whatif.NoLine)}}, false},
		{"answered", figureOf(whatif.Answer{Value: 0.02}, unitSeconds, true), false},
	} {
		if got := c.f.PastKnee(); got != c.past {
			t.Errorf("%s: PastKnee %v, want %v", c.name, got, c.past)
		}
	}
	meas := 0.025
	p := scoredPoint(predictedPoint(0.9, past, nil), &meas, 1e6, 10, "", nil)
	if p.Ratio != nil || p.Unscored != UnscoredPastKnee {
		t.Errorf("past the knee: ratio %v unscored %q, want unscored %q", p.Ratio, p.Unscored, UnscoredPastKnee)
	}
}
