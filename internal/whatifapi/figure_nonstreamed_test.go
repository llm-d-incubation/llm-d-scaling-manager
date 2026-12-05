package whatifapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A TTFT carries its non-streamed requests on the wire beside it: share,
// output, end-to-end figures and the target's verdict; a refusal says why;
// no key where the TTFT has none.
func TestFigureOf_NonStreamed(t *testing.T) {
	ns := &whatif.NonStreamed{Share: 0.05, OutputTokens: 400, MeasuredSeconds: 12, Source: "streaming-label", Generation: 10,
		Mean: 12.2, P50: 12.1, P90: 12.5, P95: 12.9, Target: whatif.E2ETarget{Seconds: 20, Percentile: 0.9}, AtTarget: 12.5, Met: true}
	f := figureOf(whatif.TTFT{Seconds: 2.4, NonStreamed: ns}, unitSeconds, true)
	got := f.NonStreamed
	if got == nil || got.Share != 0.05 || got.OutputTokens != 400 || got.P90 != 12.5 || got.Measured == nil || *got.Measured != 12 {
		t.Fatalf("non-streamed %+v", got)
	}
	if e := got.E2E; e == nil || e.Statistic != defaultTTFTStatistic || e.Target != 20 || e.Value == nil || *e.Value != 12.5 || e.Met == nil || !*e.Met {
		t.Fatalf("verdict %+v", got.E2E)
	}
	if *f.Value != 2.4 {
		t.Errorf("the TTFT moved: %g", *f.Value)
	}
	refused := NonStreamedOf(&whatif.NonStreamed{Target: whatif.E2ETarget{Seconds: 20}, Refused: "no mix"})
	if refused.Refused != "no mix" || refused.E2E == nil || refused.E2E.Statistic != statisticName(0) || refused.E2E.Met != nil || refused.E2E.Value != nil {
		t.Errorf("refused %+v %+v", refused, refused.E2E)
	}
	b, err := json.Marshal(figureOf(whatif.TTFT{Seconds: 2.4}, unitSeconds, true))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "nonStreamed") {
		t.Errorf("a TTFT with none carries the key: %s", b)
	}
}

// The plan's end-to-end objective is the request's alone, p90 by default,
// and reaches the fleet's knobs; none asked is none priced.
func TestScenario_E2E(t *testing.T) {
	var sc Scenario
	if err := sc.e2e(nil); err != nil || sc.E2E != nil {
		t.Fatalf("none: %v %+v", err, sc.E2E)
	}
	target := 20.0
	if err := sc.e2e(&Objective{Target: &target}); err != nil || sc.E2E == nil || sc.E2E.Statistic != defaultTTFTStatistic || sc.E2E.Target != 20 {
		t.Fatalf("default: %v %+v", err, sc.E2E)
	}
	if err := sc.e2e(&Objective{Statistic: "p95"}); err == nil {
		t.Error("no target accepted")
	}
	sc = Scenario{TTFT: ResolvedObjective{Statistic: "p90", Target: 2}, E2E: &ResolvedObjective{Statistic: "p95", Target: 20}}
	k, err := sc.knobs()
	if err != nil || k.E2E != (whatif.E2ETarget{Seconds: 20, Percentile: 0.95}) {
		t.Errorf("knobs %v %+v", err, k.E2E)
	}
}
