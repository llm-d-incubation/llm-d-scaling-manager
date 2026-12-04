package whatifapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A TTFT carries its steps on the wire, a rate its fixed steps' sum, and a
// refusal under them the steps and the band; none of the keys where the
// figure has none.
func TestFigureOf_TTFTSteps(t *testing.T) {
	steps := []whatif.TTFTStep{
		{Step: whatif.StepRender, Component: "epp", Resource: "cpu", Driver: "the prompt", Seconds: 0.3, Shift: true, Source: whatif.StepMeasured},
		{Step: whatif.StepPrefillQueue, Component: "engine", Role: domain.RolePrefill, Driver: "load", Seconds: 0.5,
			Replicas: domain.RolePrefill, Source: whatif.StepPriced},
	}
	f := figureOf(whatif.TTFT{Seconds: 1, Steps: steps}, unitSeconds, true)
	if len(f.Steps) != 2 || f.Steps[0].Step != whatif.StepRender || f.Steps[0].Resource != "cpu" || !f.Steps[0].Shift ||
		f.Steps[1].Replicas != domain.RolePrefill || f.Steps[1].Seconds != 0.5 {
		t.Fatalf("steps %+v", f.Steps)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"steps":[{"step":"render","component":"epp","resource":"cpu"`) {
		t.Errorf("wire %s", b)
	}
	a := figureOf(whatif.Answer{Value: 3, Basis: whatif.Basis{TTFT: &whatif.TTFTBasis{FixedSeconds: 0.3}}}, unitRate, false)
	if a.FixedSeconds == nil || *a.FixedSeconds != 0.3 {
		t.Errorf("fixed %v", a.FixedSeconds)
	}
	u := whatif.Unanswerable{Reason: whatif.TargetBelowFloor, FixedSteps: steps[:1], Band: &whatif.Interval{Lo: 0.3, Hi: 0.8}}
	r := figureOf(u, unitRate, false).Refused
	if r == nil || len(r.FixedSteps) != 1 || r.Band == nil || r.Band.Lo != 0.3 || r.Band.Hi != 0.8 {
		t.Errorf("refusal %+v", r)
	}
	b, err = json.Marshal(figureOf(whatif.TTFT{Seconds: 1}, unitSeconds, true))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "steps") || strings.Contains(string(b), "fixedSeconds") {
		t.Errorf("wire %s, want no steps", b)
	}
}
