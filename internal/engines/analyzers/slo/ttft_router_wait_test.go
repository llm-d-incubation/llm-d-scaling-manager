package slo

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The router's flow-control wait (SwitchTTFTRouterWait): opt-in, off by
// default at the CLI's default, a replay may turn it on, and with it on or off the
// analyzer's verdict, figure and flags are the shared ones (whatif.TTFTAt,
// whatif.TTFTMeets) on the same fleet, below the prefill onset, above it
// inside and past whatif.MaxRouterWaitKneeShare of the knee, and refused past
// the knee.
func TestTTFT_TheRouterWaitSwitch(t *testing.T) {
	a := newTTFTRig(ttftEstimate(), prefillRows("pre", 4000)).a
	require.Equal(t, whatif.DefaultPriceRouterWait, a.ttftRouterWait, "the analyzer's default is the CLI's")
	require.False(t, a.ttftRouterWait, "opt-in: off by default")
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTTFTRouterWait: true}))
	require.True(t, a.ttftRouterWait)

	in := ttftInputsAt(2, 1.5)
	in.flow = whatif.FlowControl{State: whatif.FlowControlOn, QueueThreshold: 0.2, KVThreshold: 0.8}
	in.decode = testDecode()
	in.processorSharing = true
	in.spread = whatif.PromptSpread{CV: 0.06} // inside MaxPSPromptCV, where the switch takes
	fl, _ := ttftFleet(in, 2)
	on, ok := whatif.FlowControlOnsets(fl).(whatif.Onsets)
	require.True(t, ok)
	knee, ok := whatif.PrefillKnee(fl.Prefill).(whatif.Answer)
	require.True(t, ok)
	within := on.Prefill * 1.01
	require.Less(t, within, whatif.MaxRouterWaitKneeShare*knee.Value, "precondition: a rate above the onset inside the share")
	require.Less(t, within, on.Decode, "precondition: under the decode onset")
	past := (whatif.MaxRouterWaitKneeShare + 1) / 2 * knee.Value
	cases := []struct {
		name string
		rate float64
	}{
		{"below the onset", 0.9 * on.Prefill},
		{"above the onset", within},
		{"past the share", past},
		{"past the knee", knee.Value * 1.01},
	}
	targets := []whatif.TTFTTarget{{Seconds: 100, Percentile: 0.9}, {Seconds: 1e-3, Percentile: 0.9}}
	seen := map[whatif.Flag]bool{}
	for _, routerWait := range []bool{false, true} {
		in.routerWait = routerWait
		fl, _ := ttftFleet(in, 2)
		require.Equal(t, routerWait, fl.PriceRouterWait)
		for _, c := range cases {
			for _, target := range targets {
				p := priceTTFT(in, c.rate, target)
				shared := whatif.TTFTAt(fl, c.rate, target.Percentile)
				met, known := whatif.TTFTMeets(shared, target)
				assert.Equal(t, known && !met, p.unmet, "switch %v, %s, target %g s: verdict", routerWait, c.name, target.Seconds)
				switch v := shared.(type) {
				case whatif.TTFT:
					require.NotNil(t, p.at, "switch %v, %s", routerWait, c.name)
					assert.Equal(t, v.Flags, p.at.Flags, "switch %v, %s: flags", routerWait, c.name)
					assert.Equal(t, v.Seconds, p.at.Seconds)
					for _, f := range v.Flags {
						seen[f] = true
					}
					wantFlag := map[bool]whatif.Flag{false: whatif.AboveFlowControlOnset, true: whatif.FlowControlWaitPriced}[routerWait && c.rate <= whatif.MaxRouterWaitKneeShare*knee.Value]
					above := c.rate >= on.Prefill
					assert.Equal(t, above, v.HasFlag(wantFlag), "switch %v, %s: %v", routerWait, c.name, v.Flags)
					if above && wantFlag == whatif.AboveFlowControlOnset {
						assert.True(t, p.unmet, "switch %v, %s: a miss however low the figure", routerWait, c.name)
					}
				case whatif.Unanswerable:
					require.NotNil(t, p.atRefused, "switch %v, %s", routerWait, c.name)
					assert.Equal(t, v.Reason, p.atRefused.Reason)
					assert.Contains(t, []whatif.Reason{whatif.Saturated, whatif.AboveDecodeOnset}, v.Reason, c.name)
					assert.True(t, p.unmet)
				}
			}
		}
	}
	assert.True(t, seen[whatif.AboveFlowControlOnset] && seen[whatif.FlowControlWaitPriced], "both flags reached: %v", seen)
	// With the switch on, inside the share the figure decides.
	in.routerWait = true
	assert.False(t, priceTTFT(in, within, targets[0]).unmet, "a figure under the target is met")

	// The rate the analyzer publishes meets the analyzer's own verdict at
	// that rate, with the switch off and on: question 1 is capped under the
	// prefill onset, where the verdict turns.
	for _, routerWait := range []bool{false, true} {
		in.routerWait = routerWait
		for _, secs := range []float64{0.5, 2, 100} {
			target := whatif.TTFTTarget{Seconds: secs, Percentile: 0.9}
			p := priceTTFT(in, 1, target)
			if p.rate == nil {
				continue
			}
			at := priceTTFT(in, p.rate.Value, target)
			assert.False(t, at.unmet, "switch %v, target %g s: rate %g r/s (bound %v) is unmet at itself: %v",
				routerWait, secs, p.rate.Value, p.rate.Basis.BoundBy, at.at)
		}
	}
}

// notOnTheTTFTPath are the whatif flags the S1 TTFT series does not publish:
// TPOT and decode-line flags no TTFT answer carries, and the joint model's,
// which SLOTTFTJointFlags lists. Listed when this test was written; a new
// whatif flag must go on constants.SLOTTFTFlags or here, with its reason.
var notOnTheTTFTPath = map[string]string{
	"AnsweredRefusal":               "always answer: the published TTFT series reads the model's own figure (priceTTFT); the asks read the answer",
	"DecodeServedFloor":             "a decode knee or fill answer's flag (KneeRate, FillAtRate); a TTFT answer does not carry it",
	"GateFormAssumed":               "the slo-gate-form-* switches are off from the analyzer constructor: published once a lab run validates them",
	"AtLeastFromKnee":               "always answer: a rate answered for a refusal, never published",
	"NothingKnown":                  "always answer: a figure answered for a refusal, never published",
	"SLOBelowFloor":                 "always answer: a rate answered for a refusal, never published",
	"SLOUnmetAtMax":                 "always answer: a count answered past every count searched, on the ask's reason, not a TTFT flag",
	"LatencyAtLeast":                "always answer: a latency answered for a refusal, never published",
	"LatencyUnbounded":              "always answer: a latency answered for a refusal, never published",
	"FallbackForTargetBelowFloor":   "planner only: slo-ttft-fallback-below-floor is off from the analyzer's constructor",
	"FallbackSafeSideUnmet":         "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackInterceptClamped":      "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackLawShort":              "planner only: prefill-law-short-gate is off from the analyzer's constructor",
	"FallbackSinglePrompt":          "planner only: prefill-law-short-gate is off from the analyzer's constructor",
	"SinglePromptBound":             "planner only: a V_P from the TTFT fallback's law, and slo-ttft-fallback-band is off from the analyzer's constructor",
	"AssumedShape":                  "decode question: the shape assumed",
	"AnalyticTPOTTail":              "TPOT: a percentile priced on the analytic tail (slo-tpot-analytic-tail)",
	"AssumedTPOTRatio":              "TPOT",
	"AtTPOTFloor":                   "TPOT: informational, a TPOT held to the floor below the band",
	"PastMeasuredSequences":         "TPOT: a TPOT read past the most sequences measured (Decode.Measured); a TTFT answer does not carry it",
	"BorrowedLine":                  "decode line",
	"CoarseTPOTBucket":              "TPOT",
	"TPOTPercentileUnresolved":      "TPOT: a percentile target refused inside the floor's histogram bucket; a TTFT answer does not carry it",
	"DecodeClassPrior":              "decode line: the class prior a cold start is priced on",
	"DecodeFallbackLine":            "planner only: decode-fallback-line is off from the analyzer's constructor; decode line",
	"DecodeFallbackHeld":            "planner only: a held decode-fallback-line, off from the analyzer's constructor; decode line",
	"TTFTFallback":                  "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackForNoPrefillCapacity":  "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackForNoFixedLatency":     "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackForPastLowerBoundKnee": "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackAboveServed":           "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackVPAtServedPeak":        "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackAnchored":              "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackSlopeUncertain":        "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"FallbackLawHeld":               "planner only: slo-ttft-fallback-band is off from the analyzer's constructor",
	"DecodeLoopGain":                "TPOT: the decode loop's gain",
	"MemoryNearLimit":               "a pod resource row's warning (whatif.ResourceRow), not a TTFT figure",
	"KVTierOverMemoryLimit":         "a pod resource row's warning (whatif.ResourceRow), not a TTFT figure",
	"KVTierOverShm":                 "a pod resource row's warning (whatif.ResourceRow), not a TTFT figure",
	"OnsetUnvalidated":              "a pod resource row's warning (whatif.ResourceRow), not a TTFT figure",
	"LPSHeavyTail":                  "planner backtest only: --experimental-ttft=v2",
	"EngineTPOTHistogram":           "TPOT",
	"ExtrapolatedFill":              "decode line",
	"ExtrapolatedBelowFloor":        "TPOT: the floor by running count is read only by the planner's TPOT figure",
	"TargetWithinFloorError":        "TPOT: a rate at a TPOT target within the line's error under the floor measured by running count (the controller reads it too, with SwitchDecodeAtPlannerFill on)",
	"GlobalTPOTRatio":               "TPOT",
	"MeanBoundedTPOTPercentile":     "TPOT",
	"P90BoundedTPOTPercentile":      "TPOT",
	"HeldLine":                      "decode line",
	"LineNearGate":                  "decode line",
	"TierUnstable":                  "decode line",
	"TransferHeld":                  "joint model",
	"VPFromPlateau":                 "planner only: the controller never reads V_P from the occupancy plateau",
	"PrefixHitAtCount":              "planner only: prefill-hit-at-count; the controller prices the prefill count it runs",
	"PrefixHitHeld":                 "planner only: prefill-hit-at-count; the controller prices the prefill count it runs",
	"KneeAtServedWork":              "planner only: whatif.ServedKneeFloor; the controller keeps no served work (prefill-vp-served-unqueued off)",
	"ServedWorkUnsteady":            "planner only: whatif.ServedKneeFloor; the controller keeps no served work (prefill-vp-served-unqueued off)",
	"VPPromptNotCovered":            "planner only: prefill-vp-prompt-coverage is off from the analyzer's constructor",
	"ExperimentalTTFT":              "planner only: the CLI's --experimental-ttft",
	"PSSlotsExceeded":               "planner only: slo-ttft-ps-by-engine, which the analyzer never prices with",
	"ChunkedTailShared":             "planner only: slo-ttft-chunked-tail-ps, off from the constructor, and the analyzer prices no body",
	"PrefillQueueTail":              "planner only: slo-ttft-prefill-queue-tail, off from the constructor, and the analyzer prices no sizes",
	"PrefillV3":                     "planner only: slo-ttft-prefill-v3, off from the constructor, and the analyzer prices no sizes",
	"QueueRankPrior":                "planner only: slo-ttft-prefill-v3, off from the constructor, and the analyzer prices no sizes",
	"RankMixtureTTFT":               "planner backtest only: --experimental-ttft=v2",
	"RankMixtureAbstained":          "planner backtest only: --experimental-ttft=v2",
	"RankMixtureShortFitWindow":     "planner only: --rank-mixture-min-fit-window or --rank-mixture-ident-spread",
	"RankMixtureSpreadUnidentified": "planner only: --rank-mixture-ident-spread",
	"RankMixtureLoadExtrapolated":   "planner only: --rank-mixture-ident-spread",
	"RemainderRestPastFit":          "planner only: --rank-mixture-remainder-server",
	"AggregatedAtCompletions":       "planner only: --experimental-ttft=v2agg",
	"RankMixtureAggStructural":      "planner backtest only: --rank-mixture-agg-structural",
	"AggregatedTPOTLine":            "planner backtest only: --agg-tpot-line",
	"LimitedPSHeavyTraffic":         "planner backtest only: --experimental-ttft=v2",
	"KVDeferralOutside":             "planner backtest only: --experimental-ttft=v2",
	"RelaxationLong":                "planner backtest only: --experimental-ttft=v2",
	"TPOTDistribution":              "TPOT, planner backtest only: --experimental-tpot=v2",
	"TPOTDistributionAbstained":     "TPOT, planner backtest only: --experimental-tpot=v2",
	"TPOTDistributionShortFit":      "TPOT, planner only: --tpot-dist-min-fit-steps",
	"RankMixtureMeasuredShape":      "planner backtest only: --rank-mixture-measured-shape; the learner's slo-v2-measured-shape is off from the constructor (#169)",
	"RankMixtureKVWaitMean":         "planner backtest only: --rank-mixture-kv-wait-mean; the learner's slo-v2-kv-wait-mean is off from the constructor (#169)",
	"RankMixtureFitP90Closed":       "planner backtest only: --rank-mixture-fit-p90-closure; the learner's slo-v2-fit-p90-closure is off from the constructor (#169)",
	"RankMixturePerRequestSlope":    "planner backtest only: --rank-mixture-per-request-slope; the learner's slo-v2-per-request-slope is off from the constructor (#169)",
	"RankMixtureSlowestPod":         "planner backtest only: --rank-mixture-slowest-pod; the learner's slo-v2-slowest-pod is off from the constructor (#169)",
	"RankMixtureStructural":         "planner backtest only: --rank-mixture-structural; the learner's slo-v2-structural is off from the constructor (#169)",
	"RankMixtureStructuralHeld":     "learner replay only: slo-v2-structural or slo-v2-structural-level refitting with a fit in use, both off from the constructor (#169); the planner's backtest holds no cost",
	"RankMixtureStructuralLevel":    "planner backtest only: --rank-mixture-structural-level, on by default in the planner's backtests; the learner's slo-v2-structural-level is off from the constructor (#169)",
}

// Every flag the whatif package declares is on the TTFT series' list, the
// joint series' list, or named above as off the path: a new model flag the
// series would drop fails here.
func TestTTFT_EveryModelFlagIsListedOrOffThePath(t *testing.T) {
	const dir = "../../../signals/whatif"
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	fset := token.NewFileSet()
	var declared []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		require.NoError(t, err)
		for _, d := range file.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			// A flag is a constant typed Flag or a Flag("x") conversion; an
			// untyped string beside flags in one group is a flag that lost
			// its type, which no list would catch.
			isFlag := func(vs *ast.ValueSpec) bool {
				id, ok := vs.Type.(*ast.Ident)
				return ok && id.Name == "Flag"
			}
			conv := func(e ast.Expr) (*ast.BasicLit, bool) {
				c, ok := e.(*ast.CallExpr)
				if !ok || len(c.Args) != 1 {
					return nil, false
				}
				if id, ok := c.Fun.(*ast.Ident); !ok || id.Name != "Flag" {
					return nil, false
				}
				lit, ok := c.Args[0].(*ast.BasicLit)
				return lit, ok
			}
			group := false
			for _, s := range g.Specs {
				vs := s.(*ast.ValueSpec)
				if isFlag(vs) {
					group = true
				}
				for _, v := range vs.Values {
					if _, ok := conv(v); ok {
						group = true
					}
				}
			}
			for _, s := range g.Specs {
				vs := s.(*ast.ValueSpec)
				for i, v := range vs.Values {
					lit, ok := conv(v)
					switch {
					case ok:
					case isFlag(vs):
						lit, ok = v.(*ast.BasicLit)
						require.True(t, ok, "flag %s is not a string literal", vs.Names[i].Name)
					default:
						if b, str := v.(*ast.BasicLit); str && b.Kind == token.STRING && vs.Type == nil && group {
							t.Errorf("%s: %s is an untyped string in a group of flags", name, vs.Names[i].Name)
						}
						continue
					}
					str, err := strconv.Unquote(lit.Value)
					require.NoError(t, err)
					declared = append(declared, str)
				}
			}
		}
	}
	require.Greater(t, len(declared), 30, "the parse found the flags")
	for f := range notOnTheTTFTPath {
		assert.Contains(t, declared, f, "notOnTheTTFTPath names %s, which whatif no longer declares", f)
	}
	for _, f := range declared {
		listed := slices.Contains(constants.SLOTTFTFlags, f) || slices.Contains(constants.SLOTTFTJointFlags, f)
		_, off := notOnTheTTFTPath[f]
		assert.True(t, listed || off, "whatif flag %s is on no list: add it to constants.SLOTTFTFlags, or to notOnTheTTFTPath with its reason", f)
		assert.False(t, listed && off, "whatif flag %s is listed and named off the path", f)
	}
}
