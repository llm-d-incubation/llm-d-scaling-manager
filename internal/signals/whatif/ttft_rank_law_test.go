package whatif

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// A V_P from the per-rank request-time law (prefill.SourceRankLaw) is
// carried with its provenance: every figure priced from it is flagged
// VPFromRankLaw, and VPRankLawUnconfirmed too while the busy ranks have not
// confirmed it. A V_P from any other source carries neither.
func TestRankLaw_FiguresCarryTheirFlags(t *testing.T) {
	est := prefill.Estimate{VP: 20000, VPSource: prefill.SourceRankLaw, VPPromptTokens: 2000, VPRequestSeconds: 0.05, A: 0.05}
	for _, c := range []struct {
		name        string
		source      prefill.Source
		confirmed   bool
		law, unconf bool
	}{
		{"confirmed", prefill.SourceRankLaw, true, true, false},
		{"unconfirmed", prefill.SourceRankLaw, false, true, true},
		{"another source", prefill.SourceServiceLine, false, false, false},
	} {
		e := est
		e.VPSource, e.VPRankLawConfirmed = c.source, c.confirmed
		p, u := PrefillFromEstimate(e)
		if u != nil {
			t.Fatalf("%s: refused %+v", c.name, u)
		}
		if p.VPFromRankLaw != c.law || p.VPRankLawUnconfirmed != c.unconf {
			t.Errorf("%s: VPFromRankLaw %v VPRankLawUnconfirmed %v, want %v %v", c.name, p.VPFromRankLaw, p.VPRankLawUnconfirmed, c.law, c.unconf)
		}
		fl := workedFleet()
		d := *fl.Decode
		fl.Decode = &d
		fl.Prefill.VPAssumed = false
		fl.Prefill.VPFromRankLaw, fl.Prefill.VPRankLawUnconfirmed = p.VPFromRankLaw, p.VPRankLawUnconfirmed
		v := mustTTFT(t, ttftAt(t, fl, 0.5, 0.9))
		if v.HasFlag(VPFromRankLaw) != c.law || v.HasFlag(VPRankLawUnconfirmed) != c.unconf {
			t.Errorf("%s: flags %v, want VPFromRankLaw %v VPRankLawUnconfirmed %v", c.name, v.Flags, c.law, c.unconf)
		}
	}
}
