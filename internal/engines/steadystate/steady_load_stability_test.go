package steadystate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The standing stability check: the controller's recommendation for a
// prefill/decode model under a load that does not change must hold still.
// The input is passive, as a replay of a recorded window is: the fleet runs
// the same replicas on every cycle whatever was recommended (CurrentReplicas
// is the running count each cycle), so what is measured is the
// recommendation, X, and not a fleet that followed it. A recommendation that
// swings on steady load scales replicas up and down for nothing once it is
// applied; replayed on a production P/D day, decode's moved on 348 cycles and
// reversed on 116. The check counts, for prefill and decode alike, the
// cycles X moves on and the cycles it reverses on (a move against the last
// one) over the steady window, and fails above stabilityMaxMoves or
// stabilityMaxReversals, or where X is within one replica of a single level
// on fewer than stabilityMinWithinOne of the cycles. It logs X less the
// running count, per role.
//
// Each case carries a reading that made that day swing:
//
//   - fillOnBandEdge: decode's instant fill sits on the ITL band's lower
//     edge, 0.16 on one cycle and 0.14 on the next, and its requests hold ten
//     times their context in KV (an engine with a draft model or an
//     indexer), so the resident reading passes the band's fill gate on one
//     cycle and not on the next. At slFloorArrivals the throughput floor
//     prices decode from the derived mu that reading moves.
//   - crossingIntoLowK2: five of eleven decode replicas serve short prompts,
//     a low derived k2, and a sixth joins them on every fourth cycle
//     (cache-aware routing).

// Steady-load fixture constants.
const (
	slModel    = "acme/steady"
	slNS       = "steady-ns"
	slPrefill  = "steady-p"
	slDecode   = "steady-d"
	slAccel    = "NVIDIA-H100-80GB-HBM3"
	slCapacity = 2_000_000.0 // KV tokens per decode replica
	slResident = 20_000.0    // KV a running decode request holds: ten times its context
	slInput    = 1900.0
	slShort    = 1000.0 // the short-prompt decode replicas' prompt
	slOutput   = 200.0
	slPrefills = 5
	slDecodes  = 11
	slCycles   = 160
	slSteadyAt = 80 // the steady window: cycles slSteadyAt..slCycles-1
	slHighFill = 0.16
	slLowFill  = 0.14
	slITLA     = 0.02
	slITLB     = 0.012
	slMaxSeqs  = 512
	// slFloorArrivals is an arrival rate at which the throughput floor sizes
	// decode, slArrivals one at which the KV does.
	slFloorArrivals = 60.0
	slArrivals      = 16.0
)

// stabilityMaxMoves and stabilityMaxReversals are the most moves and
// reversals of a role's X the steady window allows: a count that settles
// moves once or twice to settle and never back. stabilityMinWithinOne is the
// least share of the window's cycles X must spend within one replica of a
// single level (withinOneOfLevel).
const (
	stabilityMaxMoves     = 2
	stabilityMaxReversals = 0
	stabilityMinWithinOne = 0.90
)

// withinOneOfLevel is the largest share of xs within one of a single level:
// the level, of every value xs takes, that the most values lie within one of.
func withinOneOfLevel(xs []int) float64 {
	if len(xs) == 0 {
		return 0
	}
	best := 0
	for _, level := range xs {
		n := 0
		for _, x := range xs {
			if x >= level-1 && x <= level+1 {
				n++
			}
		}
		best = max(best, n)
	}
	return float64(best) / float64(len(xs))
}

// scaleMoves is how many times xs moves, and how many of those moves are
// reversals: against the direction of the move before.
func scaleMoves(xs []int) (moves, reversals int) {
	last := 0
	for i := 1; i < len(xs); i++ {
		d := xs[i] - xs[i-1]
		if d == 0 {
			continue
		}
		moves++
		if last != 0 && (d > 0) != (last > 0) {
			reversals++
		}
		last = d
	}
	return moves, reversals
}

// slLoad is one steady load: its arrival rate, whether decode's fill moves
// across the band's edge from cycle to cycle, and whether a sixth replica
// joins the five short-prompt ones on every fourth cycle.
type slLoad struct {
	arrivals                    float64
	fillOnBandEdge, crossingLow bool
}

// slRow is one replica's reading: at fill k of capTokens, its requests
// holding perRequest tokens each, at prompt in, carrying rate.
func slRow(pod, variant string, k, capTokens, perRequest, in, rate float64, since time.Time) domain.ReplicaMetrics {
	running := int(k * capTokens / perRequest)
	itlSec := slITLA*k + slITLB
	return domain.ReplicaMetrics{
		PodName: pod, VariantName: variant, Namespace: slNS, ModelID: slModel,
		Ready: true, ReadySince: since, StartSeconds: 75, Revision: "r1",
		KvCacheUsage: k, KvCacheUsageKnown: true, KvUsageInstant: k, KvUsageInstantKnown: true,
		MaxRankKvCacheUsage: k, EngineRanks: 1,
		NumGpuBlocks: int64(capTokens / 16), BlockSize: 16, TotalKvCapacityTokens: int64(capTokens),
		TokensInUse: int64(k * capTokens), RunningRequests: running, RunningRequestsKnown: true,
		CapacityQueueKnown: true,
		AvgInputTokens:     in, AvgOutputTokens: slOutput, AvgInputTokensRecent: in, AvgOutputTokensRecent: slOutput,
		AvgServiceTime: slOutput * itlSec, AvgTTFT: 0.3,
		AvgITL: itlSec, AvgITLKnown: true,
		GenerationTokenRate: float64(running) / itlSec, GenerationTokenRateKnown: true,
		PrefillComputedTokenRate: rate * in, PrefillComputedTokenRateKnown: true,
		RequestRate: rate, RequestRateKnown: true,
		PreemptionRateKnown: true,
	}
}

// inputAt is cycle c of the load: five prefill replicas and eleven decode
// replicas running, the same on every cycle.
func (l slLoad) inputAt(c int) domain.AnalyzerInput {
	since := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	fill := slHighFill
	if l.fillOnBandEdge && c%2 == 1 {
		fill = slLowFill
	}
	rows := make([]domain.ReplicaMetrics, 0, slPrefills+slDecodes)
	for i := range slPrefills {
		rows = append(rows, slRow(fmt.Sprintf("%s-%02d", slPrefill, i), slPrefill, 0.30, 400_000, slInput, slInput,
			l.arrivals/slPrefills, since))
	}
	for i := range slDecodes {
		in := slInput
		if i < 5 || (l.crossingLow && i == 5 && c%4 == 3) {
			in = slShort
		}
		rows = append(rows, slRow(fmt.Sprintf("%s-%02d", slDecode, i), slDecode, fill, slCapacity, slResident, in,
			l.arrivals/slDecodes, since))
	}
	policy := config.ScalingPolicy{
		KvCacheThreshold: 0.8, QueueLengthThreshold: 5, ScaleUpThreshold: 0.85, ScaleDownBoundary: 0.70,
		Analyzers: []config.AnalyzerScoreConfig{{Name: domain.SaturationAnalyzerName}},
	}
	state := func(variant, role string, n int) domain.VariantReplicaState {
		return domain.VariantReplicaState{VariantName: variant, Role: role, CurrentReplicas: n, DesiredReplicas: n,
			GPUsPerReplica: 8, AcceleratorName: slAccel}
	}
	meta := func(variant, role string) domain.VariantMetadata {
		return domain.VariantMetadata{VariantName: variant, Role: role, Cost: 8, ModelID: slModel, Namespace: slNS,
			AcceleratorName: slAccel, GPUsPerReplica: 8}
	}
	return domain.AnalyzerInput{ModelID: slModel, Namespace: slNS, ReplicaMetrics: rows, Config: &policy,
		ArrivalRate: l.arrivals,
		VariantStates: []domain.VariantReplicaState{state(slPrefill, domain.RolePrefill, slPrefills),
			state(slDecode, domain.RoleDecode, slDecodes)},
		VariantMetadata: []domain.VariantMetadata{meta(slPrefill, domain.RolePrefill), meta(slDecode, domain.RoleDecode)}}
}

// slParams is a variant's engine arguments: vLLM, a batch cap of slMaxSeqs.
func slParams() capacity.EngineParams {
	return capacity.EngineParams{
		Engine: inferenceengine.EngineVLLM, BlockSize: 16,
		MaxNumSeqs: slMaxSeqs, MaxNumSeqsSet: true,
		MaxNumBatchedTokens: 8192, EffectiveMaxBatchedTokens: 8192,
		TensorParallelSize: 8, DataParallelSize: 1,
	}
}

// replay replays the load on a controller as shipped and returns, per role,
// X on every cycle of the steady window, and the whole trace.
func (l slLoad) replay(t *testing.T) (map[string][]int, string) {
	t.Helper()
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: 15 * time.Second, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{slPrefill, slDecode} {
		r.FileScaleTarget(start, capacity.FileScaleTargetEvent{Namespace: slNS, ModelID: slModel, Variant: v,
			Accelerator: slAccel, GpuCount: 8, Params: slParams()})
	}
	xs := map[string][]int{}
	var trace strings.Builder
	for c := range slCycles {
		got, err := r.Step(context.Background(), start.Add(time.Duration(c)*15*time.Second), l.inputAt(c))
		if err != nil {
			t.Fatalf("cycle %d: %v", c, err)
		}
		if !got.Decided {
			t.Fatalf("cycle %d: not decided", c)
		}
		fmt.Fprintf(&trace, "%d/%d ", got.Roles[domain.RolePrefill].Suggested, got.Roles[domain.RoleDecode].Suggested)
		if c < slSteadyAt {
			continue
		}
		if got.WarmUp {
			t.Fatalf("cycle %d: still warming up in the steady window", c)
		}
		for _, role := range []string{domain.RolePrefill, domain.RoleDecode} {
			xs[role] = append(xs[role], got.Roles[role].Suggested)
		}
	}
	return xs, trace.String()
}

// Steady load holds every role's recommendation: over the steady window, no
// role's X moves more than stabilityMaxMoves times or reverses more than
// stabilityMaxReversals times, and X stays within one of a level on at least
// stabilityMinWithinOne of the cycles. The log gives X less the running
// count, per role.
func TestControllerReplay_SteadyLoadHoldsItsRecommendation(t *testing.T) {
	running := map[string]int{domain.RolePrefill: slPrefills, domain.RoleDecode: slDecodes}
	for name, l := range map[string]slLoad{
		"fillOnBandEdge":    {arrivals: slFloorArrivals, fillOnBandEdge: true},
		"crossingIntoLowK2": {arrivals: slArrivals, crossingLow: true},
		"both":              {arrivals: slFloorArrivals, fillOnBandEdge: true, crossingLow: true},
	} {
		t.Run(name, func(t *testing.T) {
			xs, trace := l.replay(t)
			t.Logf("prefill/decode X per cycle: %s", trace)
			for _, role := range []string{domain.RolePrefill, domain.RoleDecode} {
				moves, reversals := scaleMoves(xs[role])
				lo, hi := slices.Min(xs[role]), slices.Max(xs[role])
				gaps := map[int]int{}
				for _, x := range xs[role] {
					gaps[x-running[role]]++
				}
				within := withinOneOfLevel(xs[role])
				t.Logf("%s: %d cycles, moves %d, reversals %d, X %d-%d, within one of a level %.0f%%, X less running: %v",
					role, len(xs[role]), moves, reversals, lo, hi, 100*within, gaps)
				if within < stabilityMinWithinOne {
					t.Errorf("%s's recommendation is within one of a level on %.0f%% of the steady cycles, want at least %.0f%%",
						role, 100*within, 100*stabilityMinWithinOne)
				}
				if moves > stabilityMaxMoves || reversals > stabilityMaxReversals {
					t.Errorf("%s's recommendation swings on steady load: %d moves (at most %d) and %d reversals (at most %d) over %d cycles, X %d-%d",
						role, moves, stabilityMaxMoves, reversals, stabilityMaxReversals, len(xs[role]), lo, hi)
				}
			}
		})
	}
}

// slStepAt is the cycle a load step lands on (TestControllerReplay_ALoadStepIsFollowed).
const slStepAt = 100

// A real load step is still followed as fast as before the hold and the
// windowed k2: the arrival rate steps from slArrivals to slFloorArrivals and
// decode's fill from 0.16 to 0.45 at slStepAt, and decode's X reaches its
// new level within slStepCycles cycles, the count the commit before them
// took.
func TestControllerReplay_ALoadStepIsFollowed(t *testing.T) {
	const slStepCycles = 1
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: 15 * time.Second, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{slPrefill, slDecode} {
		r.FileScaleTarget(start, capacity.FileScaleTargetEvent{Namespace: slNS, ModelID: slModel, Variant: v,
			Accelerator: slAccel, GpuCount: 8, Params: slParams()})
	}
	before, after := slLoad{arrivals: slArrivals}, slLoad{arrivals: slFloorArrivals}
	xs := make([]int, 0, slStepAt+20)
	for c := range slStepAt + 20 {
		in := before.inputAt(c)
		if c >= slStepAt {
			in = after.inputAt(c)
			for i := range in.ReplicaMetrics {
				if rm := &in.ReplicaMetrics[i]; rm.VariantName == slDecode {
					*rm = slRow(rm.PodName, slDecode, 0.45, slCapacity, slResident, rm.AvgInputTokens,
						slFloorArrivals/slDecodes, rm.ReadySince)
				}
			}
		}
		got, err := r.Step(context.Background(), start.Add(time.Duration(c)*15*time.Second), in)
		if err != nil {
			t.Fatalf("cycle %d: %v", c, err)
		}
		xs = append(xs, got.Roles[domain.RoleDecode].Suggested)
	}
	t.Logf("decode X from cycle %d: %v", slStepAt-5, xs[slStepAt-5:])
	level := xs[len(xs)-1]
	if level <= xs[slStepAt-1] {
		t.Fatalf("premise: the step raises decode's X (%d before, %d after)", xs[slStepAt-1], level)
	}
	took := -1
	for c := slStepAt; c < len(xs); c++ {
		if xs[c] >= level {
			took = c - slStepAt + 1
			break
		}
	}
	if took < 0 || took > slStepCycles {
		t.Errorf("decode reached %d %d cycles after the step, want within %d: %v", level, took, slStepCycles, xs[slStepAt-1:])
	}
}

// The counter itself: a settle is one move, a swing a reversal per turn.
func TestScaleMoves(t *testing.T) {
	for _, c := range []struct {
		xs               []int
		moves, reversals int
	}{
		{nil, 0, 0},
		{[]int{5, 5, 5}, 0, 0},
		{[]int{5, 6, 6, 7}, 2, 0},
		{[]int{5, 6, 5, 6}, 3, 2},
		{[]int{8, 8, 6, 6, 9}, 2, 1},
	} {
		m, r := scaleMoves(c.xs)
		if m != c.moves || r != c.reversals {
			t.Errorf("%v: moves %d reversals %d, want %d %d", c.xs, m, r, c.moves, c.reversals)
		}
	}
}
