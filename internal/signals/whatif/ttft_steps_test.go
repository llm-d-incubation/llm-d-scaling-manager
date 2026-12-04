package whatif

import (
	"math"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// stepsSum is the steps' means summed, and the step named name (false with
// none).
func stepsSum(steps []TTFTStep) float64 {
	var s float64
	for _, st := range steps {
		s += st.Seconds
	}
	return s
}

func stepNamed(steps []TTFTStep, name string) (TTFTStep, bool) {
	for _, st := range steps {
		if st.Step == name {
			return st, true
		}
	}
	return TTFTStep{}, false
}

// restTerm is a term whose R is the learned rest, read step by step: the
// router's processing 0.3 s at 8000 tokens and 4 us a token, the API
// servers 0.06 and 0.09 s, and share, the non-streamed share behind a
// coordinator when source says so.
func restTerm(level, share float64, source string) DecodeTerm {
	est := prefill.DecodeTermEstimate{Decode: prefill.DecodeFit{Base: 0.002, PerToken: 3e-6, PerStep: 5},
		Hop: prefill.HopFit{Refused: prefill.TooFewHopWindows},
		Rest: prefill.RestFit{Level: level, PerToken: 4e-6, PromptTokens: 8000, Windows: 30, Share: share, OutputTokens: 400,
			Source: source, Steps: prefill.RestSteps{Processing: 0.3, PrefillAPI: 0.06, DecodeAPI: 0.09,
				ProcessingN: 30, PrefillAPIN: 30, DecodeAPIN: 30}}}
	return TermFromEstimate(est)
}

// The steps' means sum to the mean TTFT, with the measured front and queue
// laws: the front is fixed (the whole prompt drives it), the queue the
// prefill replicas'.
func TestTTFTSteps_SumToTheMean(t *testing.T) {
	fl, rate := v2Fleet(t, 0.5, false)
	v := mustTTFT(t, TTFTAt(fl, rate, 0))
	if len(v.Steps) == 0 {
		t.Fatal("no steps")
	}
	nearRel(t, "steps sum", stepsSum(v.Steps), v.Seconds, 1e-9)
	front, ok := stepNamed(v.Steps, StepPrefillFront)
	if !ok || front.Replicas != "" || !(front.Seconds > 0) {
		t.Errorf("front %+v", front)
	}
	queue, ok := stepNamed(v.Steps, StepPrefillQueue)
	if !ok || queue.Replicas != domain.RolePrefill || !(queue.Seconds > 0) {
		t.Errorf("queue %+v", queue)
	}
	nearRel(t, "front and queue", front.Seconds+queue.Seconds, v.Parts.EngineWait, 1e-9)
	// A percentile carries the same steps: they are means.
	p90 := mustTTFT(t, TTFTAt(fl, rate, 0.9))
	nearRel(t, "p90 steps are the means", stepsSum(p90.Steps), v.Seconds, 1e-9)
}

// With the learned rest the hop is its steps at the question's prompt: the
// render moved along its line, the API servers as read, and what no series
// places taking the rest, so they sum to R. The steps sum to the mean.
func TestTTFTSteps_TheRestStepByStep(t *testing.T) {
	term := restTerm(0.9, 0, "")
	fl := termFleet(&term)
	const rate = 8.0
	v := mustTTFT(t, ttftAt(t, fl, rate, 0))
	i := fl.Prefill.PromptTokens
	nearRel(t, "steps sum", stepsSum(v.Steps), v.Seconds, 1e-9)
	render, _ := stepNamed(v.Steps, StepRender)
	nearRel(t, "render on its line", render.Seconds, max(0.3+4e-6*(i-8000), 0), 1e-12)
	var hop float64
	for _, st := range v.Steps {
		if st.Shift {
			hop += st.Seconds
			if st.Replicas != "" {
				t.Errorf("a rest step moves with replicas: %+v", st)
			}
		}
	}
	nearRel(t, "the rest's steps sum to R", hop, v.Parts.RouterHop, 1e-12)
	if render.Component != stepComponentEPP || render.Resource != stepResourceCPU {
		t.Errorf("render keys %+v", render)
	}
	if api, ok := stepNamed(v.Steps, StepDecodeAPI); !ok || api.Seconds != 0.09 || api.Role != domain.RoleDecode {
		t.Errorf("decode API %+v", api)
	}
	ns, ok := stepNamed(v.Steps, StepNonStreamed)
	if !ok || ns.Seconds != 0 || ns.Replicas != "" || ns.Component != stepComponentEPP {
		t.Errorf("non-streamed on the router's streamed TTFT %+v", ns)
	}
}

// Behind a coordinator the non-streamed share is a step: its generation at
// the fill's ITL, which the decode replicas move, and the steps still sum.
func TestTTFTSteps_TheNonStreamedShareBehindACoordinator(t *testing.T) {
	term := restTerm(0.9, 0.05, domain.TTFTSourceCoordinator)
	fl := termFleet(&term)
	v := mustTTFT(t, ttftAt(t, fl, 8, 0))
	nearRel(t, "steps sum", stepsSum(v.Steps), v.Seconds, 1e-9)
	ns, ok := stepNamed(v.Steps, StepNonStreamed)
	if !ok || ns.Replicas != domain.RoleDecode || ns.Component != stepComponentCoordinator {
		t.Fatalf("non-streamed %+v", ns)
	}
	nearRel(t, "non-streamed", ns.Seconds, v.Parts.NonStreamed, 1e-12)
}

// No steps where neither the measured laws nor a learned rest price the
// figure: it reads as before.
func TestTTFTSteps_NoneOtherwise(t *testing.T) {
	v := mustTTFT(t, ttftAt(t, termFleet(stateTerm()), 8, 0))
	if v.Steps != nil {
		t.Errorf("steps %+v", v.Steps)
	}
	v = mustTTFT(t, TTFTAt(queueTailFleet(1, 0), 1, 0))
	if v.Steps != nil {
		t.Errorf("queue tail without the front law: steps %+v", v.Steps)
	}
}

// The fixed steps come off the target first: where they alone reach it the
// refusal names them, with the band any count reaches from their sum to the
// floor; below them the rate's basis carries their sum.
func TestRateForTTFT_TheFixedStepsComeOffFirst(t *testing.T) {
	term := restTerm(2.5, 0, "")
	fl := termFleet(&term)
	v := mustTTFT(t, ttftAt(t, fl, 8, 0.9))
	fixed, sum := FixedSteps(v.Steps, 0.9)
	if len(fixed) == 0 {
		t.Fatal("no fixed steps")
	}
	for _, st := range fixed {
		if !st.Shift || st.Replicas != "" {
			t.Errorf("not fixed: %+v", st)
		}
	}
	nearRel(t, "fixed at a percentile is the rest", sum, v.Parts.RouterHop, 1e-12)
	r := rateForTTFT(t, fl, TTFTTarget{Seconds: 0.9 * sum, Percentile: 0.9})
	u, ok := r.(Unanswerable)
	if !ok || u.Reason != TargetBelowFloor {
		t.Fatalf("got %#v", r)
	}
	if !strings.Contains(u.Detail, "fixed steps alone") || !strings.Contains(u.Detail, StepNetwork) || len(u.FixedSteps) != len(fixed) {
		t.Errorf("refusal %+v", u)
	}
	if u.Band == nil || math.Abs(u.Band.Lo-sum) > 1e-12 || !(u.Band.Hi >= u.Band.Lo) {
		t.Errorf("band %+v", u.Band)
	}
	a := mustAnswer(t, rateForTTFT(t, fl, TTFTTarget{Seconds: sum + 2, Percentile: 0.9}))
	if a.Basis.TTFT == nil || math.Abs(a.Basis.TTFT.FixedSeconds-sum) > 1e-12 {
		t.Errorf("basis %+v", a.Basis.TTFT)
	}
	// The mean takes every fixed step, not only the constant ones.
	meanFixed, mean := FixedSteps(v.Steps, 0)
	if !(mean > sum) {
		t.Errorf("mean's fixed %g not above the percentile's %g", mean, sum)
	}
	for _, st := range meanFixed {
		if st.Replicas != "" {
			t.Errorf("a step replicas move is fixed: %+v", st)
		}
	}
	if _, ok := stepNamed(v.Steps, StepDecodeTTFT); !ok {
		t.Error("no decode step")
	}
}

// The steps name the shared knee's components and resources by value.
func TestTTFTSteps_UseTheSharedKneeKeys(t *testing.T) {
	for got, want := range map[string]string{stepComponentEngine: "engine", stepComponentEPP: "epp",
		stepComponentCoordinator: "coordinator", stepComponentRoutingProxy: "routing-proxy",
		string(stepResourceCPU): "cpu", string(stepResourceCompute): "compute", string(stepResourceKVTransfer): "kv transfer"} {
		if got != want {
			t.Errorf("key %q, want %q", got, want)
		}
	}
}
