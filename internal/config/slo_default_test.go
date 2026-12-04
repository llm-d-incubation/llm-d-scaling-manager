package config

import (
	"testing"
	"time"
)

// WithDefaultSLO sets the targets on a policy with none and lists the slo
// analyzer that reads them, saturation kept as the one an empty list runs.
// A policy with its own SLO, or no targets given, is left as it is, and a
// disabled slo analyzer stays disabled. The policy's own list is never
// written.
func TestWithDefaultSLO(t *testing.T) {
	tpot := &SLOPolicy{TPOT: &SLOObjective{Target: SLODuration{Duration: 20 * time.Millisecond}}}

	got := ScalingPolicy{}.WithDefaultSLO(tpot)
	if got.SLO == nil || got.SLO.TPOT == nil || got.SLO.TPOT.Target.Duration != 20*time.Millisecond {
		t.Fatalf("no SLO: got %+v, want TPOT 20ms", got.SLO)
	}
	if got.SLO == tpot || got.SLO.TPOT == tpot.TPOT {
		t.Fatal("the targets are copied, not shared")
	}
	if !got.SLOAnalyzerListed() || !got.SaturationListed() || len(got.Analyzers) != 2 {
		t.Fatalf("an empty list: %+v, want saturation and slo", got.Analyzers)
	}

	off := false
	own := []AnalyzerScoreConfig{{Name: "saturation"}, {Name: "throughput"}}
	listed := ScalingPolicy{Analyzers: own}.WithDefaultSLO(tpot)
	if len(own) != 2 || len(listed.Analyzers) != 3 || !listed.SLOAnalyzerListed() || !listed.AnalyzerEnabled("throughput") {
		t.Fatalf("a list of its own: %+v (the policy's: %+v), want slo appended to a copy", listed.Analyzers, own)
	}

	disabled := ScalingPolicy{Analyzers: []AnalyzerScoreConfig{{Name: "slo", Enabled: &off}}}.WithDefaultSLO(tpot)
	if disabled.SLOAnalyzerListed() || len(disabled.Analyzers) != 1 {
		t.Fatalf("slo disabled: %+v, want it left disabled", disabled.Analyzers)
	}

	mine := &SLOPolicy{TPOT: &SLOObjective{Target: SLODuration{Duration: 50 * time.Millisecond}}}
	if kept := (ScalingPolicy{SLO: mine}).WithDefaultSLO(tpot); kept.SLO != mine || len(kept.Analyzers) != 0 {
		t.Fatalf("a policy with its own SLO: %+v %+v, want it as it is", kept.SLO, kept.Analyzers)
	}
	if none := (ScalingPolicy{}).WithDefaultSLO(nil); none.SLO != nil || len(none.Analyzers) != 0 {
		t.Fatalf("no targets given: %+v %+v, want the policy as it is", none.SLO, none.Analyzers)
	}
	if none := (ScalingPolicy{}).WithDefaultSLO(&SLOPolicy{}); none.SLO != nil {
		t.Fatalf("empty targets given: %+v, want the policy as it is", none.SLO)
	}
}

// WithSLO puts the targets given in place of a policy's own, as someone
// editing the policy's SLO would: a target given replaces the policy's, one
// not given keeps it, the flow control stays, and the policy's own SLO is
// never written. A policy with none is configured as WithDefaultSLO does.
func TestWithSLO(t *testing.T) {
	ttft := &SLOPolicy{TTFT: &SLOObjective{Target: SLODuration{Duration: 2 * time.Second}, Percentile: 90}}
	mine := &SLOPolicy{FlowControl: SLOFlowControlEnabled,
		TPOT: &SLOObjective{Target: SLODuration{Duration: 50 * time.Millisecond}},
		TTFT: &SLOObjective{Target: SLODuration{Duration: time.Second}, Percentile: 90}}
	got := ScalingPolicy{SLO: mine, Analyzers: []AnalyzerScoreConfig{{Name: "saturation"}, {Name: "slo"}}}.WithSLO(ttft)
	if got.SLO == mine || got.SLO.TTFT == nil || got.SLO.TTFT.Target.Duration != 2*time.Second {
		t.Fatalf("the policy's TTFT: got %+v, want the given 2s on a copy", got.SLO)
	}
	if got.SLO.TPOT == nil || got.SLO.TPOT.Target.Duration != 50*time.Millisecond || got.SLO.FlowControl != SLOFlowControlEnabled {
		t.Fatalf("a target not given and the flow control: got %+v, want the policy's 50ms TPOT and its flow control", got.SLO)
	}
	if mine.TTFT.Target.Duration != time.Second || len(got.Analyzers) != 2 {
		t.Fatalf("the policy's own SLO was written (%v) or its list grew (%+v)", mine.TTFT.Target.Duration, got.Analyzers)
	}
	none := ScalingPolicy{}.WithSLO(ttft)
	if none.SLO == nil || none.SLO.TTFT == nil || !none.SLOAnalyzerListed() {
		t.Fatalf("a policy with no SLO: %+v %+v, want the target set and slo listed", none.SLO, none.Analyzers)
	}
	if kept := (ScalingPolicy{SLO: mine}).WithSLO(nil); kept.SLO != mine {
		t.Fatalf("no targets given: %+v, want the policy as it is", kept.SLO)
	}
}
