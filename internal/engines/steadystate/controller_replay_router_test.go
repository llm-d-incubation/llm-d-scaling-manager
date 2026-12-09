package steadystate

import (
	"bytes"
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
)

// The replayed controller's slo analyzer is served the router's latency the
// recording carries (ControllerReplay.ServeRouter). Before, the replay's
// router source was the engine's collector over a metrics source holding
// nothing: every objective was unjudged, the online learner read no router
// figure, and a TTFT target set on the page moved nothing the analyzer
// computed.

// sloReplayed is what one replay's slo analyzer did, over its cycles.
type sloReplayed struct {
	cycles int
	// judged is the cycles each objective was judged on (an observed figure).
	judged map[string]int
	// live is the cycles the analyzer was live on (a result that sized a
	// variant, inside the liveness window).
	live int
	// prefillAsk is the prefill replicas the analyzer asked for, summed over
	// the cycles it sized prefill; prefillX the replayed X for prefill.
	prefillAsk, prefillX int
}

// replaySLO replays the golden's model at target (nil: the recorded
// policy's), with switches, serving each cycle the router latency it
// carries when serve is set, and reads back what the slo analyzer did from
// its recorder.
func replaySLO(t *testing.T, golden string, switches map[string]map[string]bool, target *config.SLOPolicy, serve bool) sloReplayed {
	t.Helper()
	rec := readRecording(t, filepath.Join(fidelityGoldens, golden, learnreplay.RecordingName))
	in, err := learnreplay.OpenControllerInputs(learnreplay.BytesSource(rec), learnreplay.StateQuery{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	r, err := NewControllerReplay(ControllerReplayOptions{Switches: switches,
		Interval: in.Start().Saturation.BorrowTickGap / 3, SLO: target})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	r.sloAnalyzer().WithRecorder(learnrec.New(&buf, 0))
	out := sloReplayed{judged: map[string]int{}}
	for {
		c, ok, err := in.Next()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		for _, s := range c.Restored {
			r.Restore(s.At, s.State)
		}
		for _, d := range c.Filed {
			r.FileScaleTarget(c.At, d)
		}
		if serve {
			r.ServeRouter(c.Router)
		}
		got, err := r.Step(context.Background(), c.At, c.Input)
		if err != nil {
			t.Fatal(err)
		}
		out.cycles++
		out.prefillX += got.Roles[domain.RolePrefill].Suggested
		key := utils.GetNamespacedKey(c.Input.Namespace, c.Input.ModelID)
		if at, ok := r.e.lastGoodAnalysis[key][domain.SLOAnalyzerName]; ok && c.At.Sub(at) <= r.e.livenessThreshold() {
			out.live++
		}
	}
	for _, ev := range sloEvents(t, buf.Bytes()) {
		if ev.Published != nil {
			for _, o := range ev.Published.Objectives {
				if !math.IsNaN(o.Observed) {
					out.judged[o.Objective]++
				}
			}
		}
		if ev.Result == nil {
			continue
		}
		for _, vc := range ev.Result.VariantCapacities {
			if domain.CanonicalRole(vc.Role) == domain.RolePrefill && vc.Reason != domain.ReasonNoData && vc.PerReplicaCapacity > 0 {
				out.prefillAsk += int(math.Round(vc.TotalDemand / vc.PerReplicaCapacity))
			}
		}
	}
	return out
}

// sloEvents is the slo Analyze events of a recording, decoded.
func sloEvents(t *testing.T, rec []byte) []slo.AnalyzeEvent {
	t.Helper()
	read, err := learnrec.Read(rec)
	if err != nil {
		t.Fatal(err)
	}
	var out []slo.AnalyzeEvent
	for _, ev := range read.Events {
		if ev.Kind != slo.KindAnalyze {
			continue
		}
		var d slo.AnalyzeEvent
		if err := ev.DecodeData(&d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

// recordedJudged is the cycles each objective was judged on by the
// recorded controller's slo analyzer.
func recordedJudged(t *testing.T, golden string) map[string]int {
	t.Helper()
	out := map[string]int{}
	rec := readRecording(t, filepath.Join(fidelityGoldens, golden, learnreplay.RecordingName))
	for _, ev := range sloEvents(t, rec) {
		if ev.Published == nil {
			continue
		}
		for _, o := range ev.Published.Objectives {
			if !math.IsNaN(o.Observed) {
				out[o.Objective]++
			}
		}
	}
	return out
}

// At the recorded SLO the replayed slo analyzer judges every objective on
// exactly the cycles the recorded one did: in ttft-staircase-c-on from the
// latency the cycle's input carries, in ols-sweep-slo, whose inputs carry
// none, from the answer the recorded analyzer was served. Before, it judged
// none.
func TestControllerReplay_TheSLOAnalyzerJudgesWhatTheRecordedOneJudged(t *testing.T) {
	for _, golden := range []string{"ttft-staircase-c-on", "ols-sweep-slo"} {
		t.Run(golden, func(t *testing.T) {
			want := recordedJudged(t, golden)
			if len(want) == 0 {
				t.Fatalf("premise: the recorded slo analyzer of %s judged nothing", golden)
			}
			got := replaySLO(t, golden, nil, nil, true)
			t.Logf("%s: %d cycles, judged %v, the recorded analyzer %v", golden, got.cycles, got.judged, want)
			for objective, n := range want {
				if got.judged[objective] != n {
					t.Errorf("%s judged on %d cycles, the recorded analyzer on %d", objective, got.judged[objective], n)
				}
			}
		})
	}
}

// Served the router's latency, the replayed slo analyzer reads the TTFT
// target: with the planner's switches its online learner sizes prefill
// against it, the analyzer is live on those cycles, and what it asks moves
// with the target. With slo.SwitchSLOSizes on (the default) the composite
// sizes from it beside saturation
// (TestControllerReplay_TheSLOAnalyzerSizesPrefill); off, the analyzer only
// observes (eligibleEntries), so prefill X is the saturation analyzer's at
// every TTFT target.
func TestControllerReplay_TheSLOAnalyzerReadsTheTTFTTarget(t *testing.T) {
	ttft := func(d time.Duration) *config.SLOPolicy {
		return &config.SLOPolicy{TTFT: &config.SLOObjective{Target: config.SLODuration{Duration: d}, Percentile: 90}}
	}
	planner := learnreplay.PlannerSwitches()
	planner[ReplayPackageSLO][slo.SwitchSLOSizes] = false
	tight := replaySLO(t, "ttft-three-pods", planner, ttft(100*time.Millisecond), true)
	loose := replaySLO(t, "ttft-three-pods", planner, ttft(10*time.Second), true)
	t.Logf("TTFT 100ms: live on %d of %d cycles, prefill asked %d, prefill X %d, judged %v",
		tight.live, tight.cycles, tight.prefillAsk, tight.prefillX, tight.judged)
	t.Logf("TTFT 10s: live on %d of %d cycles, prefill asked %d, prefill X %d, judged %v",
		loose.live, loose.cycles, loose.prefillAsk, loose.prefillX, loose.judged)
	if tight.judged["ttft"] == 0 || loose.judged["ttft"] == 0 {
		t.Fatalf("TTFT judged on %d and %d cycles, want some at both targets", tight.judged["ttft"], loose.judged["ttft"])
	}
	if loose.live == 0 || loose.prefillAsk == 0 {
		t.Fatalf("TTFT 10s: the slo analyzer was live on %d cycles and asked %d prefill replicas, want both above 0", loose.live, loose.prefillAsk)
	}
	if tight.prefillAsk == loose.prefillAsk {
		t.Errorf("the slo analyzer asked %d prefill replicas at TTFT 100ms and at 10s: the target moved nothing", tight.prefillAsk)
	}
	if tight.prefillX != loose.prefillX {
		t.Errorf("prefill X %d at TTFT 100ms and %d at 10s: the composite sized from the slo analyzer", tight.prefillX, loose.prefillX)
	}
}

// With slo.SwitchSLOSizes on, its default, the composite sizes prefill from
// the slo analyzer beside saturation, in the controller's switches and the
// planner's: the TTFT target moves the prefill count, and no target asks
// fewer than saturation alone (the switch off). A target no count within
// the search bound meets is refused (prefillAsk), so the variant falls back
// to saturation there: a tighter target is not always more replicas.
func TestControllerReplay_TheSLOAnalyzerSizesPrefill(t *testing.T) {
	ttft := func(d time.Duration) *config.SLOPolicy {
		return &config.SLOPolicy{TTFT: &config.SLOObjective{Target: config.SLODuration{Duration: d}, Percentile: 90}}
	}
	for name, switches := range map[string]func() map[string]map[string]bool{
		"controller": func() map[string]map[string]bool { return map[string]map[string]bool{ReplayPackageSLO: {}} },
		"planner":    learnreplay.PlannerSwitches,
	} {
		t.Run(name, func(t *testing.T) {
			off := switches()
			off[ReplayPackageSLO][slo.SwitchSLOSizes] = false
			alone := replaySLO(t, "ttft-three-pods", off, ttft(time.Second), true)
			x := map[time.Duration]int{}
			for _, d := range []time.Duration{time.Second, 10 * time.Second} {
				got := replaySLO(t, "ttft-three-pods", switches(), ttft(d), true)
				t.Logf("TTFT %v: prefill X %d over %d cycles, slo live on %d; saturation alone %d", d, got.prefillX, got.cycles, got.live, alone.prefillX)
				if got.prefillX <= alone.prefillX {
					t.Errorf("TTFT %v: prefill X %d, saturation alone %d: the slo analyzer sized nothing", d, got.prefillX, alone.prefillX)
				}
				x[d] = got.prefillX
			}
			if x[time.Second] == x[10*time.Second] {
				t.Errorf("prefill X %d at TTFT 1s and at 10s: the target moved no count", x[time.Second])
			}
		})
	}
}
