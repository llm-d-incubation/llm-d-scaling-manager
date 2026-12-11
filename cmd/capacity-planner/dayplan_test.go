package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The day plan's tests replay each recording once per test binary: every
// day-plan command line on a recording shares one resolved source, as the
// CLI would resolve it (resolveDay), and every plan of one source and one
// request is priced once (planDay). A replay of a staircase takes seconds;
// the commands below ask about the same few dozen times.
var (
	resolved   sync.Map // key: resolveKey -> func() (resolvedDay, error)
	planned    sync.Map // key: *Resolved and the request -> func() (*whatifapi.DayPlanResponse, error)
	realResolv = resolveDay
	realPlan   = planDay
)

// resolveKey names what resolve reads from a recording: the recording, the
// inputs request the flags ask (the model, the variants, the self-check,
// every switch and the experimental TTFT and TPOT models) and how those
// models are fitted, the class table, which chooses the models a source is
// read with, and the switches a test turned (testReplaySwitches). Two command lines that resolve differently never share a
// Resolved: one that left out the TPOT model handed a request another
// model's decode series, or none.
func resolveKey(f *dayPlanFlags) string {
	in := f.inputs()
	ttft, tpotSteps := f.fits(in)
	b, err := json.Marshal(struct {
		Recording string
		Inputs    whatifapi.InputsRequest
		TTFT      whatifapi.TTFTModelOptions
		TPOTSteps int
		Classes   string
		Test      map[string]map[string]bool
		Always    bool
	}{f.recording, in, ttft, tpotSteps, fmt.Sprintf("%+v", whatif.ModelByClass), testReplaySwitches, f.alwaysAnswer})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// cachedResolve is resolve, once per resolveKey in cache, leaving f's
// flags as the resolve left them: the models the class table chose, set on
// every caller as on the first.
func cachedResolve(cache *sync.Map, f *dayPlanFlags, resolve func(context.Context, *dayPlanFlags, io.Writer) (*whatifapi.Resolved, error)) (*whatifapi.Resolved, error) {
	mine := *f
	once, _ := cache.LoadOrStore(resolveKey(f), sync.OnceValues(func() (resolvedDay, error) {
		g := mine
		res, err := resolve(context.Background(), &g, io.Discard)
		return resolvedDay{res: res, f: g}, err
	}))
	rd, err := once.(func() (resolvedDay, error))()
	f.rankMixtureTTFT, f.rankMixtureNLLine, f.ttftFallback = rd.f.rankMixtureTTFT, rd.f.rankMixtureNLLine, rd.f.ttftFallback
	f.rankMixtureFit.kvHold, f.rankMixtureFit.remainderSpread = rd.f.rankMixtureFit.kvHold, rd.f.rankMixtureFit.remainderSpread
	f.tpotDistribution, f.tpotModel = rd.f.tpotDistribution, rd.f.tpotModel
	return rd.res, err
}

func init() {
	resolveDay = func(ctx context.Context, f *dayPlanFlags, warn io.Writer) (*whatifapi.Resolved, error) {
		if f.recording == "" {
			return realResolv(ctx, f, warn)
		}
		return cachedResolve(&resolved, f, realResolv)
	}
	planDay = func(ctx context.Context, res *whatifapi.Resolved, req whatifapi.DayPlanRequest, schema string) (*whatifapi.DayPlanResponse, error) {
		b, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		key := struct {
			res *whatifapi.Resolved
			req string
		}{res, string(b) + schema}
		once, _ := planned.LoadOrStore(key, sync.OnceValues(func() (*whatifapi.DayPlanResponse, error) {
			return realPlan(context.Background(), res, req, schema)
		}))
		return once.(func() (*whatifapi.DayPlanResponse, error))()
	}
}

// resolvedDay is one cached resolve of a day plan's source, with the
// flags as the resolve left them.
type resolvedDay struct {
	res *whatifapi.Resolved
	f   dayPlanFlags
}

// dayArgs are the day plan's golden question on the guide's sample
// recording: V_P assumed, as the guide's sample assumes it.
var dayArgs = []string{"day-plan", "--recording", olsSweep, "--model", "model-02", "--assume-vp", "30000",
	"--ttft", "500ms@p95", "--tpot", "4ms"}

// stairDir is the staircase recordings' directory: real P/D runs, one
// prefill and one decode variant, two pods each.
const stairDir = "../../internal/engines/analyzers/learnreplay/testdata/goldens/"

// stair is a staircase recording's path.
func stair(name string) string { return stairDir + name + "/recording.jsonl.gz" }

// dayStairAssumed are the terms the b-on staircase did not learn, assumed, and
// targets it can meet.
var dayStairAssumed = []string{"--assume-vp", "200000", "--assume-a", "20ms", "--ttft", "2s@p90", "--tpot", "30ms"}

// The day plan's goldens, text and JSON. On the sample recording its
// 4k-token buckets put the 500 ms TTFT under the zero-load floor: prefill
// refused there, exit 3. On real P/D staircases: b-on with V_P and a assumed
// sizes every bucket; b-on as recorded learned no V_P, so decode is sized
// alone, a lower bound, and the plan exits 3 naming the refusal; b-off as
// recorded refuses every term that sizes a role, and says so, exit 3, with
// no figure of a need. go test ./cmd/capacity-planner -run TestDayPlanGolden
// -update rewrites them.
func TestDayPlanGolden(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		code int
	}{
		{"day-plan-ols-sweep", dayArgs, 3},
		{"day-plan-ols-sweep-json", append(slices.Clone(dayArgs), "-o", "json"), 3},
		{"day-plan-staircase-b-on-assumed", slices.Concat([]string{"day-plan", "--recording", stair("ttft-staircase-b-on")}, dayStairAssumed), 0},
		{"day-plan-staircase-b-on", []string{"day-plan", "--recording", stair("ttft-staircase-b-on")}, 3},
		{"day-plan-staircase-b-on-json", []string{"day-plan", "-o", "json", "--recording", stair("ttft-staircase-b-on")}, 3},
		{"day-plan-staircase-b-off", []string{"day-plan", "--recording", stair("ttft-staircase-b-off")}, 3},
		// Asked for the experimental models on a recording too short to fit
		// them (under 12 h): each says it abstained, and the plan is the
		// planner's own, figure for figure (TestDayPlanV2AbstainedIsTheDefault).
		{"day-plan-staircase-b-on-v2", []string{"day-plan", "--recording", stair("ttft-staircase-b-on"), "--experimental-ttft=v2", "--experimental-tpot=v2"}, 3},
		{"day-plan-staircase-b-on-v2-json", []string{"day-plan", "-o", "json", "--recording", stair("ttft-staircase-b-on"),
			"--experimental-ttft=v2", "--experimental-tpot=v2"}, 3},
	} {
		t.Run(c.name, func(t *testing.T) { checkGolden(t, c.name, c.code, c.args) })
	}
}

// dayJSON is a day-plan command line's JSON plan and exit code.
func dayJSON(t *testing.T, args ...string) (*whatifapi.DayPlanResponse, int) {
	t.Helper()
	out, code := runCmd(t, slices.Concat([]string{"day-plan", "-o", "json"}, args)...)
	var p whatifapi.DayPlanResponse
	require.NoError(t, jsonStrict([]byte(out), &p), out)
	return &p, code
}

// On real P/D staircases a refusal is the source's, not a bucket's: no
// bucket is unmet, a refused prefill leaves decode sized alone, a lower
// bound, with no prefill figure, and a refused decode knee leaves nothing
// to bound decode: each bucket is answered at the bound, flagged
// NothingKnown and SLOUnmetAtMax, the plan names why and exits 3 (nothing
// known). The b-on phase ran one prompt size and never ran quiet: its
// prefill is priced on the fallback's law of that size (SinglePromptBound)
// where the target is above the floor, and refused TargetBelowFloor where
// it is not, a true answer (the router measured the TTFT over the target in
// every bucket).
func TestDayPlanStaircaseRefusals(t *testing.T) {
	pinnedLineOff(t)
	onlyDecode, code := dayJSON(t, "--recording", stair("ttft-staircase-b-on"))
	assert.Equal(t, 3, code)
	require.Len(t, onlyDecode.Refused, 1)
	// Its prefill pod never queued and never ran quiet: V_P and a come from
	// the fallback's law, read on one prompt size; under the floor the
	// target is refused.
	assert.Equal(t, "TargetBelowFloor", onlyDecode.Refused[0].Reason)
	assert.Contains(t, onlyDecode.Refused[0].Hint, "Raise the TTFT target")
	assert.Zero(t, onlyDecode.Summary.Counts.Unmet, "a refusal of the source is no bucket's")
	assert.Positive(t, onlyDecode.Summary.Counts.Sized)
	var priced, alone int
	for _, b := range onlyDecode.Buckets {
		if b.Needed == nil {
			continue
		}
		if b.Needed.Prefill != nil {
			priced++
			assert.Contains(t, b.Flags, string(whatif.SinglePromptBound), "%s", b.Start)
			assert.Contains(t, b.Flags, string(whatif.TTFTFallback), "%s", b.Start)
			continue
		}
		alone++
		assert.True(t, b.Needed.AtLeast, "%s: decode alone is a lower bound", b.Start)
		assert.Contains(t, b.Flags, whatifapi.FlagPrefillNotPriced)
	}
	assert.Positive(t, priced, "prefill priced where the target is above the floor")
	assert.Positive(t, alone, "and refused, decode alone, where it is not")
	assert.Nil(t, onlyDecode.Summary.NeededGPUHours, "half a fleet's GPUs are not set beside a whole fleet's")
	assert.Nil(t, onlyDecode.Summary.NeededReplicaHours.Prefill)

	// b-off's decode, pinned, with no prior to price it on: refused, and
	// nothing bounds decode. With the prior on it is priced
	// (TestDayPlanPinnedDecodeOnThePrior).
	pinnedLineNoPrior(t)
	none, code := dayJSON(t, "--recording", stair("ttft-staircase-b-off"))
	assert.Equal(t, 3, code)
	assert.True(t, none.KnowsNothing())
	assert.Positive(t, none.Summary.Counts.Sized)
	assert.Zero(t, none.Summary.Counts.Unmet)
	assert.Zero(t, none.Summary.Counts.Refused, "every bucket is answered")
	assert.Empty(t, none.Summary.RefusedHours)
	for _, b := range none.Buckets {
		if b.Status != whatifapi.BucketSized {
			continue
		}
		require.NotNil(t, b.Needed, "%s", b.Start)
		assert.Equal(t, none.MaxReplicas.Decode, b.Needed.Decode, "%s: nothing bounds decode: the bound", b.Start)
		assert.True(t, b.Needed.AtLeast, "%s", b.Start)
		assert.Nil(t, b.Needed.Prefill, "%s: prefill sized without a", b.Start)
		assert.Contains(t, b.Flags, string(whatif.NothingKnown), "%s", b.Start)
		assert.Contains(t, b.Flags, whatifapi.FlagSLOUnmetAtMax, "%s", b.Start)
	}
	reasons := make([]string, 0, len(none.Refused))
	for _, r := range none.Refused {
		reasons = append(reasons, r.Term+":"+r.Reason)
		assert.NotEmpty(t, r.Hint)
		assert.Positive(t, r.Buckets, r.Term)
	}
	// Its prefill is priced on the law of its one prompt size now, so the
	// TTFT refuses on the decode side it rests on, the pinned decode line
	// (item 3: pinned-line decode), not on a.
	assert.Equal(t, []string{"ttft:DecodeTTFTUnderLoad", "decodeKnee:PinnedDefaultB"}, reasons)

	full, code := dayJSON(t, slices.Concat([]string{"--recording", stair("ttft-staircase-b-on")}, dayStairAssumed)...)
	assert.Equal(t, 0, code)
	assert.Empty(t, full.Refused)
	assert.Equal(t, len(full.Buckets), full.Summary.Counts.Sized)
	for _, b := range full.Buckets {
		require.NotNil(t, b.Needed.Prefill, "%s", b.Start)
		assert.GreaterOrEqual(t, *b.Limit.Value, *b.SizedRate*(1-1e-9), "%s", b.Start)
	}
}

// A decode line the planner refuses (pinned on the default intercept)
// prices neither TPOT nor the decode knee. With a assumed, prefill prices
// on these recordings, but no rule bounds decode: every bucket is answered
// at the bound, flagged NothingKnown and SLOUnmetAtMax, never on prefill's
// limit alone (which read 1 decode replica in every bucket: three-pods, 17
// prefill + 1 decode at the busiest), the plan names the decode knee, as
// at-replicas refuses the same fleet ("the decode knee is not priced"),
// and it exits 3 (nothing known). Asked with no TPOT, the same.
func TestDayPlanUnpricedDecodeSizesNothing(t *testing.T) {
	pinnedLineNoPrior(t)
	for name, c := range map[string]struct {
		recording, tpot string
		want            []string
	}{
		"pinned line":         {stair("ttft-three-pods"), "30ms", []string{"tpot:PinnedDefaultB", "decodeKnee:PinnedDefaultB"}},
		"pinned line no tpot": {stair("ttft-three-pods"), "none", []string{"decodeKnee:PinnedDefaultB"}},
	} {
		t.Run(name, func(t *testing.T) {
			p, code := dayJSON(t, "--recording", c.recording, "--assume-a", "20ms", "--ttft", "2s@p90", "--tpot", c.tpot)
			assert.Equal(t, 3, code)
			assert.True(t, p.KnowsNothing())
			assert.Positive(t, p.Summary.Counts.Sized)
			assert.Zero(t, p.Summary.Counts.Refused, "every bucket is answered")
			require.NotEmpty(t, p.Buckets)
			for _, b := range p.Buckets {
				if b.Status != whatifapi.BucketSized {
					continue
				}
				require.NotNil(t, b.Needed, "%s", b.Start)
				assert.Equal(t, p.MaxReplicas.Decode, b.Needed.Decode, "%s: a decode count no rule bounds is the bound", b.Start)
				assert.True(t, b.Needed.AtLeast, "%s", b.Start)
				assert.Contains(t, b.Flags, string(whatif.NothingKnown), "%s", b.Start)
			}
			for _, h := range p.Hours {
				if h.Needed != nil {
					assert.Equal(t, p.MaxReplicas.Decode, h.Needed.Decode, "%s", h.Start)
				}
			}
			reasons := make([]string, 0, len(p.Refused))
			for _, r := range p.Refused {
				reasons = append(reasons, r.Term+":"+r.Reason)
				assert.Positive(t, r.Buckets, r.Term)
				assert.NotContains(t, r.Hint, "--tpot none", "asking no TPOT does not price the knee")
			}
			assert.Equal(t, c.want, reasons)
			require.NotEmpty(t, p.Refused)
			assert.Contains(t, p.Refused[len(p.Refused)-1].Effect, "Nothing the models price bounds the pods")

			// at-replicas says the same of the fleet the recording had.
			out, _ := runCmd(t, "at-replicas", "--recording", c.recording, "--assume-a", "20ms", "--ttft", "2s@p90", "--tpot", "30ms")
			assert.Contains(t, out, "the decode knee is not priced")
		})
	}
}

// A recording that learned no decode line (ttft-saturated), whose window
// read decode's floor below the band, prices decode on its class prior
// through that floor, where it once refused NoLine: every bucket is sized,
// prefill and decode, flagged DecodeClassPrior, no term is refused, and
// the plan exits 0. at-replicas prices the same knee.
func TestDayPlanMissingDecodeLineSizesOnTheClassPrior(t *testing.T) {
	pinnedLineOff(t)
	path := stair("ttft-saturated")
	p, code := dayJSON(t, "--recording", path, "--assume-a", "20ms", "--ttft", "2s@p90", "--tpot", "30ms")
	assert.Equal(t, 0, code)
	assert.False(t, p.KnowsNothing())
	assert.Empty(t, p.Refused)
	assert.Positive(t, p.Summary.Counts.Sized)
	assert.Zero(t, p.Summary.Counts.Refused)
	for _, b := range p.Buckets {
		if b.Status != whatifapi.BucketSized {
			continue
		}
		require.NotNil(t, b.Needed, "%s", b.Start)
		require.NotNil(t, b.Needed.Prefill, "%s", b.Start)
		assert.Positive(t, b.Needed.Decode, "%s", b.Start)
		assert.Less(t, b.Needed.Decode, p.MaxReplicas.Decode, "%s: priced, not the bound", b.Start)
		assert.Contains(t, b.Flags, string(whatif.DecodeClassPrior), "%s", b.Start)
		assert.NotContains(t, b.Flags, string(whatif.NothingKnown), "%s", b.Start)
	}
	out, _ := runCmd(t, "at-replicas", "--recording", path, "--assume-a", "20ms", "--ttft", "2s@p90", "--tpot", "30ms")
	assert.NotContains(t, out, "the decode knee is not priced")
}

// threePodsDefaultDecode is ttft-three-pods' decode per bucket on its own
// line (the default switches), asked --assume-a 20ms --ttft 2s@p90 with no
// TPOT: the floor a plan on a weaker decode line may not ask under.
var threePodsDefaultDecode = []int{1, 3, 3, 4, 4, 5, 5, 5, 3, 4, 3}

// A decode pinned on the default intercept (ttft-three-pods, the fallback
// line and the gate on the slope's error off) asked no TPOT is held under
// its knee: no bucket asks fewer decode pods than the same plan on the
// recording's own line. The TTFT prices decode's part on the decode
// engine's measured TTFT, whose knee holds none of decode's; before, the
// fleet's only cap was headroom times that knee, and nothing held decode.
func TestDayPlanNoTPOTHoldsDecodeUnderItsKnee(t *testing.T) {
	def, code := dayJSON(t, "--recording", stair("ttft-three-pods"), "--assume-a", "20ms", "--ttft", "2s@p90", "--tpot", "none")
	require.Equal(t, 0, code)
	got := make([]int, 0, len(def.Buckets))
	for _, b := range def.Buckets {
		require.NotNil(t, b.Needed, "%s", b.Start)
		got = append(got, b.Needed.Decode)
	}
	require.Equal(t, threePodsDefaultDecode, got, "the default line's plan")

	pinnedLineOff(t)
	p, code := dayJSON(t, "--recording", stair("ttft-three-pods"), "--assume-a", "20ms", "--ttft", "2s@p90", "--tpot", "none")
	assert.Equal(t, 0, code)
	assert.Empty(t, p.Refused)
	require.Len(t, p.Buckets, len(threePodsDefaultDecode))
	for i, b := range p.Buckets {
		require.NotNil(t, b.Needed, "%s", b.Start)
		assert.GreaterOrEqual(t, b.Needed.Decode, threePodsDefaultDecode[i], "%s: decode under the default line's", b.Start)
		assert.Less(t, b.Needed.Decode, p.MaxReplicas.Decode, "%s: priced, not the bound", b.Start)
		assert.Contains(t, b.Flags, string(whatif.DecodeClassPrior), "%s", b.Start)
		assert.NotContains(t, b.Flags, string(whatif.NothingKnown), "%s", b.Start)
	}
}

// A decode pinned on the default intercept is priced on its class prior
// (the fallback line and the gate on the slope's error off, the prior on),
// where it was refused and every bucket answered at the bound: on
// ttft-three-pods asked a TPOT, and on the b-off staircase with a TPOT and
// without, no decode term is refused, no bucket is answered at the bound
// for want of a decode rule, and no bucket asks fewer decode pods than the
// same plan on the recording's own line. On three-pods the bucket's TPOT
// anchor (Knobs.TPOTScale) scales the prior's line under 1, and a knee
// that rose by the inverse would ask fewer decode pods than the default
// line: a scale under 1 moves the latency, never the knee
// (whatif.Decode.StepScale). Every bucket either sizes on both lines or on
// neither, for the same want of data; none is refused or unmet on the
// prior. The refusal with the prior off is
// TestDayPlanUnpricedDecodeSizesNothing's.
func TestDayPlanPinnedDecodeOnThePrior(t *testing.T) {
	// b-off's prefill is refused (NoPrefillCapacity: V_P only a lower
	// bound), on either line, so that plan exits 3 with decode sized alone.
	for _, c := range []struct {
		recording, tpot string
		code            int
	}{
		{"ttft-three-pods", "30ms", 0}, {"ttft-three-pods", "none", 0}, {"ttft-staircase-b-off", "30ms", 3}, {"ttft-staircase-b-off", "none", 3},
	} {
		t.Run(c.recording+"/"+c.tpot, func(t *testing.T) {
			args := []string{"--recording", stair(c.recording), "--assume-a", "20ms", "--ttft", "2s@p90", "--tpot", c.tpot}
			saved := testReplaySwitches
			t.Cleanup(func() { testReplaySwitches = saved })
			testReplaySwitches = nil
			def, code := dayJSON(t, args...)
			require.Equal(t, c.code, code, "the default line's plan")
			pinnedLineOff(t)
			p, code := dayJSON(t, args...)
			require.Equal(t, c.code, code, "the plan on the prior")
			for _, r := range p.Refused {
				assert.Equal(t, "prefill", r.Role, "%s %s: %s", r.Term, r.Reason, r.Detail)
				assert.NotEqual(t, "decodeKnee", r.Term, "%s: %s", r.Reason, r.Detail)
				assert.NotEqual(t, "tpot", r.Term, "%s: %s", r.Reason, r.Detail)
			}
			assert.Equal(t, c.code == 3, len(p.Refused) > 0, "a refusal exactly where the plan exits 3")
			require.Len(t, p.Buckets, len(def.Buckets))
			priced := 0
			for i, b := range p.Buckets {
				d := def.Buckets[i]
				require.Equal(t, d.Start, b.Start)
				assert.NotContains(t, []string{whatifapi.BucketRefused, whatifapi.BucketUnmet}, b.Status, "%s: on the prior", b.Start)
				if d.Needed == nil {
					assert.Nil(t, b.Needed, "%s: sized on the prior, not on the default line (%s)", b.Start, d.Status)
					assert.Equal(t, d.Status, b.Status, "%s: unsized for the same reason", b.Start)
					assert.Contains(t, []string{whatifapi.BucketNoData, whatifapi.BucketTooLittleData}, b.Status, "%s", b.Start)
					continue
				}
				require.NotNil(t, b.Needed, "%s: sized on the default line (%s), not on the prior (%s)", b.Start, d.Status, b.Status)
				priced++
				assert.GreaterOrEqual(t, b.Needed.Decode, d.Needed.Decode, "%s: decode under the default line's", b.Start)
				assert.Less(t, b.Needed.Decode, p.MaxReplicas.Decode, "%s: priced, not the bound", b.Start)
				assert.Contains(t, b.Flags, string(whatif.DecodeClassPrior), "%s", b.Start)
				assert.NotContains(t, b.Flags, whatifapi.FlagSLOUnmetAtMax, "%s", b.Start)
				assert.NotContains(t, b.Flags, string(whatif.NothingKnown), "%s", b.Start)
			}
			assert.Positive(t, priced)
		})
	}
}

// A plan that sizes no bucket exits 3, even with nothing refused and no rate
// beyond the bound: every bucket has too little data.
func TestDayPlanNothingSizedExits3(t *testing.T) {
	p, code := dayJSON(t, slices.Concat([]string{"--recording", stair("ttft-staircase-b-on"), "--min-requests", "1e12"}, dayStairAssumed)...)
	assert.Empty(t, p.Refused)
	assert.Zero(t, p.Summary.Counts.Unmet)
	assert.Zero(t, p.Summary.Counts.Sized)
	assert.Equal(t, len(p.Buckets), p.Summary.Counts.TooLittleData)
	assert.Equal(t, 3, code)
}

// olsRes is the sample recording, resolved as the CLI resolves it, once per
// test binary.
func olsRes() (*whatifapi.Resolved, error) {
	return resolveDay(context.Background(), &dayPlanFlags{recording: olsSweep, model: "model-02"}, io.Discard)
}

// stubResolver resolves every request to one Resolved.
type stubResolver struct{ res *whatifapi.Resolved }

func (s stubResolver) Resolve(context.Context, whatifapi.InputsRequest) (*whatifapi.Resolved, error) {
	return s.res, nil
}

// dayPlanParity is each JSON golden of the day plan, with the recording it
// was planned from and the request its command line asks.
func dayPlanParity() map[string]struct {
	flags dayPlanFlags
	req   whatifapi.DayPlanRequest
} {
	minReq := fp(whatifapi.DefaultMinRequests)
	return map[string]struct {
		flags dayPlanFlags
		req   whatifapi.DayPlanRequest
	}{
		"day-plan-ols-sweep-json": {dayPlanFlags{recording: olsSweep, model: "model-02"}, whatifapi.DayPlanRequest{
			SLO: &whatifapi.SLORequest{TTFT: &whatifapi.Objective{Statistic: "p95", Target: fp(0.5)},
				TPOT: &whatifapi.Objective{Statistic: statMean, Target: fp(0.004)}},
			Assume: &whatifapi.Assume{VP: fp(30000)}, MinRequests: minReq, Step: "5m0s"}},
		"day-plan-staircase-b-on-json": {dayPlanFlags{recording: stair("ttft-staircase-b-on")}, whatifapi.DayPlanRequest{
			MinRequests: minReq, Step: "5m0s"}},
		"day-plan-staircase-b-on-v2-json": {dayPlanFlags{recording: stair("ttft-staircase-b-on"), rankMixtureTTFT: true,
			tpotDistribution: true, tpotModel: whatif.TPOTRenewalLognormal},
			whatifapi.DayPlanRequest{MinRequests: minReq, Step: "5m0s", ExperimentalModels: true}},
	}
}

// POST /v1/dayplan's body is the CLI's JSON golden, byte for byte but for
// the ids: one code path, for every JSON golden of the day plan.
func TestDayPlanAPIParity(t *testing.T) {
	for golden, c := range dayPlanParity() {
		t.Run(golden, func(t *testing.T) {
			// The models the command line was asked for, read before it
			// resolves: it sets the flags of the models the class table
			// chose, which the API's inputs choose by the same table.
			askTTFT, askTPOT := c.flags.rankMixtureTTFT, c.flags.tpotDistribution
			res, err := resolveDay(context.Background(), &c.flags, io.Discard)
			require.NoError(t, err)
			h := whatifapi.New(whatifapi.Config{Resolver: stubResolver{res}, WhatifSchema: "schema-v" + strconv.Itoa(schemaVersion)}).Handler()
			// Inputs resolved for the models the command line fitted.
			var ask whatifapi.InputsRequest
			if askTTFT {
				ask.TTFTModel = string(whatif.QueueRankMixture)
			}
			if askTPOT {
				ask.TPOTModel = whatif.TPOTRenewalLognormal
			}
			code, body := apiPost(t, h, "/v1/inputs", ask)
			require.Equal(t, 200, code, "%s", body)
			var in whatifapi.InputsResponse
			require.NoError(t, json.Unmarshal(body, &in))
			req := c.req
			req.InputsID = in.InputsID
			// The command line prices a day plan with the models the class
			// table chose (it sets their flags); the API, where the plan asks.
			req.ExperimentalModels = req.ExperimentalModels || c.flags.rankMixtureTTFT || c.flags.tpotDistribution
			code, body = apiPost(t, h, "/v1/dayplan", req)
			require.Equal(t, 200, code, "%s", body)
			var api whatifapi.DayPlanResponse
			require.NoError(t, jsonStrict(body, &api))
			b, err := os.ReadFile(filepath.Join("testdata", golden+".golden"))
			require.NoError(t, err)
			var cli whatifapi.DayPlanResponse
			require.NoError(t, jsonStrict(b, &cli))
			assert.NotEmpty(t, cli.WhatifSchema, "the CLI names the schema its figures follow")
			api.DayPlanID, cli.DayPlanID, api.InputsID, cli.InputsID = "", "", "", ""
			assert.Equal(t, cli, api)
			assert.NotEmpty(t, api.Buckets)
		})
	}
}

// Two day plans on one recording that differ only in the TPOT model each
// get the source resolved for their own model, whichever is asked first: the
// tests' resolve cache keys on the model, so a plan never reads another
// model's decode series.
func TestDayPlanResolveCacheKeepsEachTPOTModel(t *testing.T) {
	stub := func(_ context.Context, f *dayPlanFlags, _ io.Writer) (*whatifapi.Resolved, error) {
		return &whatifapi.Resolved{TPOTModel: f.inputs().TPOTModel}, nil
	}
	models := []string{whatif.TPOTRenewalLognormal, whatif.TPOTPerLengthMixture}
	for _, order := range [][]string{models, {models[1], models[0]}} {
		t.Run(strings.Join(order, "-then-"), func(t *testing.T) {
			var cache sync.Map
			for _, model := range order {
				f := dayPlanFlags{recording: stair("ttft-staircase-b-on"), tpotDistribution: true, tpotModel: model}
				res, err := cachedResolve(&cache, &f, stub)
				require.NoError(t, err)
				assert.Equal(t, model, res.TPOTModel, "a plan asking for %s was resolved for another model", model)
			}
		})
	}
}

// Every flag that changes what resolve reads names another resolution, and
// a flag that only shapes the plan, or a default given explicitly, does not.
func TestDayPlanResolveKeyNamesEveryResolveInput(t *testing.T) {
	// The test binary turns the self-check off by default
	// (selfcheck_init_test.go), where --no-self-check moves nothing: on, as
	// the CLI runs, it moves the inputs request.
	was := defaultSelfCheck
	defaultSelfCheck = true
	t.Cleanup(func() { defaultSelfCheck = was })
	base := func() dayPlanFlags {
		return dayPlanFlags{recording: stair("ttft-staircase-b-on"), rankMixtureTTFT: true, tpotDistribution: true,
			tpotModel: whatif.TPOTRenewalLognormal}
	}
	moved := map[string]func(*dayPlanFlags){
		"recording":          func(f *dayPlanFlags) { f.recording = stair("ttft-staircase-b-off") },
		"model":              func(f *dayPlanFlags) { f.model = "model-02" },
		"prefill variant":    func(f *dayPlanFlags) { f.prefillVariant = "p" },
		"decode variant":     func(f *dayPlanFlags) { f.decodeVariant = "d" },
		"no self-check":      func(f *dayPlanFlags) { f.noSelfCheck = true },
		"vp plateau":         func(f *dayPlanFlags) { f.vpPlateau = true },
		"hit at count":       func(f *dayPlanFlags) { f.hitAtCount = true },
		"vp service line":    func(f *dayPlanFlags) { f.vpServiceLine = true },
		"f load curve":       func(f *dayPlanFlags) { f.fLoadCurve = true },
		"decode loop gain":   func(f *dayPlanFlags) { f.decodeLoopGain = true },
		"experimental ttft":  func(f *dayPlanFlags) { f.experimentalTTFT = true },
		"no ttft model":      func(f *dayPlanFlags) { f.rankMixtureTTFT = false },
		"ttft model v2nl":    func(f *dayPlanFlags) { f.rankMixtureNLLine = true },
		"kv hold":            func(f *dayPlanFlags) { f.rankMixtureFit.kvHold = true },
		"remainder spread":   func(f *dayPlanFlags) { f.rankMixtureFit.remainderSpread = true },
		"remainder server":   func(f *dayPlanFlags) { f.rankMixtureFit.remainderServer = true },
		"min fit window":     func(f *dayPlanFlags) { f.rankMixtureFit.minFitWindow = 2 * time.Hour },
		"no tpot model":      func(f *dayPlanFlags) { f.tpotDistribution, f.tpotModel = false, "" },
		"tpot model":         func(f *dayPlanFlags) { f.tpotModel = whatif.TPOTPerLengthMixture },
		"tpot min fit steps": func(f *dayPlanFlags) { f.tpotFit.minFitSteps = 8 },
	}
	b := base()
	keys := map[string]string{resolveKey(&b): "base"}
	for name, move := range moved {
		f := base()
		move(&f)
		k := resolveKey(&f)
		if other, ok := keys[k]; ok {
			t.Errorf("%s resolves under the key of %s", name, other)
		}
		keys[k] = name
	}
	same := map[string]func(*dayPlanFlags){
		"bucket":                    func(f *dayPlanFlags) { f.bucket = "15m" },
		"min requests":              func(f *dayPlanFlags) { f.minRequests = 5 },
		"assume vp":                 func(f *dayPlanFlags) { f.assumeVP = 30000 },
		"min fit window at default": func(f *dayPlanFlags) { f.rankMixtureFit.minFitWindow = whatif.MinSpreadFitWindow },
		"min fit steps at default":  func(f *dayPlanFlags) { f.tpotFit.minFitSteps = whatifapi.MinTPOTDistFitSteps },
	}
	for name, move := range same {
		f := base()
		move(&f)
		assert.Equal(t, resolveKey(&b), resolveKey(&f), "%s only shapes the plan, or is the default: the same resolution", name)
	}
}

// day24h is a day of synthesized cycles every 15 s from 2026-11-01 00:00
// UTC: a diurnal rate from about 2 r/s at night to about 16 r/s at 16:00,
// with a jitter within each five minutes, every cycle at 1,000 prompt and
// 1,000 output tokens, and a fleet of 2 prefill and 3 decode replicas. A
// half hour from 03:00 has no cycles: a scrape gap.
func day24h() []whatifapi.SeriesSample {
	var out []whatifapi.SeriesSample
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 24*240; i++ {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		if at.Hour() == 3 && at.Minute() < 30 {
			continue
		}
		h := at.Sub(t0).Hours()
		rate := 2 + 14*(0.5-0.5*math.Cos(2*math.Pi*(h-4)/24))
		rate *= 1 + 0.15*math.Sin(float64(i)*1.7)
		out = append(out, whatifapi.SeriesSample{At: at, Rate: rate, RateKnown: true, Prefill: 2, Decode: 3, PrefillGPUs: 1, DecodeGPUs: 1,
			PromptTokens: 1000, OutputTokens: 1000, HasShape: true})
	}
	return out
}

// dayRequest is the 24-hour plan's question. It sizes each bucket for its
// p95, which the tests on it check, not the default p95 less counting noise
// (#295): the day's jitter is not counting noise.
func dayRequest() whatifapi.DayPlanRequest {
	return whatifapi.DayPlanRequest{SizeFor: whatifapi.SizeForP95, SLO: &whatifapi.SLORequest{TTFT: &whatifapi.Objective{Statistic: "p95", Target: fp(0.5)},
		TPOT: &whatifapi.Objective{Statistic: statMean, Target: fp(0.004)}}, Assume: &whatifapi.Assume{VP: fp(30000)}}
}

// day24hPlan is the day plan of day24h on the sample recording's learned
// state, planned once per test binary.
var day24hPlan = sync.OnceValues(func() (*whatifapi.DayPlanResponse, error) {
	res, err := olsRes()
	if err != nil {
		return nil, err
	}
	r := *res
	r.Series = day24h()
	return whatifapi.DayPlan(context.Background(), &r, dayRequest(), "schema-v3")
})

// dayPlan24h is day24hPlan for t.
func dayPlan24h(t *testing.T) *whatifapi.DayPlanResponse {
	t.Helper()
	p, err := day24hPlan()
	require.NoError(t, err)
	return p
}

// A day of 5-minute buckets, held to its golden: the hours, the summary and
// the notes. go test ./cmd/capacity-planner -run TestDayPlan24hGolden -update
// rewrites it.
func TestDayPlan24hGolden(t *testing.T) {
	p := dayPlan24h(t)
	require.Len(t, p.Buckets, 288)
	assert.Equal(t, 6, p.Summary.Counts.NoData, "the half hour with no cycles")
	assert.Equal(t, 282, p.Summary.Counts.Sized)
	assert.Equal(t, 282, p.Summary.Counts.SizedForP95, "20 cycles a bucket: every bucket sized for its p95")
	var b bytes.Buffer
	require.NoError(t, writeDayPlanText(&b, whatifapi.InputsResponse{Namespace: "ns", Model: "model-02"}, p))
	path := filepath.Join("testdata", "day-plan-24h.golden")
	if *update {
		require.NoError(t, os.WriteFile(path, b.Bytes(), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "go test ./cmd/capacity-planner -run TestDayPlan24hGolden -update writes it")
	assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), b.String())
}

// neededTotalRises asserts that the replicas a bucket needs, in all, never
// fall as its sized rate rises, among the sized buckets of one shape (the
// search is the fewest in all, SmallestFleet). A role alone may: one more
// decode replica can take a prefill replica's place.
func neededTotalRises(t *testing.T, buckets []whatifapi.DayBucket) int {
	t.Helper()
	byShape := map[[2]float64][]whatifapi.DayBucket{}
	for _, b := range buckets {
		if b.Status != whatifapi.BucketSized || b.Needed.Prefill == nil {
			continue
		}
		var k [2]float64
		if b.Shape.PromptTokens != nil && b.Shape.OutputTokens != nil {
			// The shape grid the plan prices on: 5% steps.
			k = [2]float64{math.Round(math.Log(*b.Shape.PromptTokens) / math.Log(1.05)), math.Round(math.Log(*b.Shape.OutputTokens) / math.Log(1.05))}
		}
		byShape[k] = append(byShape[k], b)
	}
	n := 0
	for _, bs := range byShape {
		sort.SliceStable(bs, func(i, j int) bool { return *bs[i].SizedRate < *bs[j].SizedRate })
		for i := 1; i < len(bs); i++ {
			lo, hi := bs[i-1], bs[i]
			n++
			assert.GreaterOrEqual(t, *hi.Needed.Prefill+hi.Needed.Decode, *lo.Needed.Prefill+lo.Needed.Decode,
				"%d+%d at %.4g r/s (%s), fewer than %d+%d at %.4g r/s (%s)", *hi.Needed.Prefill, hi.Needed.Decode, *hi.SizedRate,
				hi.Start.Format("15:04"), *lo.Needed.Prefill, lo.Needed.Decode, *lo.SizedRate, lo.Start.Format("15:04"))
		}
	}
	return n
}

// The replicas a bucket needs follow its own rate: the fleet's limit at the
// replicas found reaches the bucket's own p95, every bucket sized, and the
// replicas needed in all never fall as the rate rises. Sizing every bucket
// at one rate, the window's mean, fails the first: a bucket over the mean is
// short of it.
func TestDayPlanNeededFollowsRate(t *testing.T) {
	p := dayPlan24h(t)
	assert.Equal(t, whatifapi.SizeForP95, p.SizeFor)
	var sized []whatifapi.DayBucket
	for _, b := range p.Buckets {
		if b.Status != whatifapi.BucketSized {
			continue
		}
		sized = append(sized, b)
		require.NotNil(t, b.Limit.Value, "%s", b.Start)
		assert.GreaterOrEqual(t, *b.Limit.Value, b.Rate.P95*(1-1e-9), "%s: the fleet needed does not serve the bucket's p95", b.Start)
	}
	require.Len(t, sized, 282)
	assert.Equal(t, 281, neededTotalRises(t, p.Buckets), "every neighbouring pair of one shape compared")
	peak, low := p.Summary.PeakNeeded, p.Summary.MinNeeded
	assert.Greater(t, peak.Decode+*peak.Prefill, low.Decode+*low.Prefill, "a day from 2 to 16 r/s needs the same fleet all day")
	assert.NotEmpty(t, p.Summary.UnderHours, "the peak needs more than 2 prefill and 3 decode")
	assert.NotEmpty(t, p.Summary.OverHours, "the night needs fewer")
}

// On a real P/D staircase too, the replicas needed in all never fall as a
// bucket's rate rises (b-on with V_P and a assumed: every bucket sized).
func TestDayPlanStaircaseNeededTotalRises(t *testing.T) {
	p, _ := dayJSON(t, slices.Concat([]string{"--recording", stair("ttft-staircase-b-on")}, dayStairAssumed)...)
	assert.Positive(t, neededTotalRises(t, p.Buckets))
}

// The fleet a bucket had is judged whole at the bucket's rate. At 14:50 of
// the day the fewest replicas in all are 3 prefill and 2 decode for 17.97
// r/s; the fleet that ran, 2 prefill and 3 decode, as many in all, serves it
// too, so the bucket is no SLO risk, though prefill alone (2 against 3) reads
// short. At 10:15 the fewest in all are 1 prefill and 2 decode (1 + 1 on
// the slope-error gate's line before its knee was held at the line's top
// reading, whatif.BoundFitTop), where a
// search fixing decode at its own floor first found 3 + 1. Every verdict is
// the had fleet's limit against the rate.
func TestDayPlanVerdictIsTheFleetItHad(t *testing.T) {
	p := dayPlan24h(t)
	at := func(hhmm string) *whatifapi.DayBucket {
		for i := range p.Buckets {
			if p.Buckets[i].Start.Format("15:04") == hhmm {
				return &p.Buckets[i]
			}
		}
		t.Fatalf("no bucket at %s", hhmm)
		return nil
	}
	b := at("14:50")
	require.NotNil(t, b.Needed.Prefill)
	assert.Equal(t, whatifapi.DayNeeded{Prefill: ptrInt(3), Decode: 2}, *b.Needed)
	assert.Greater(t, *b.Needed.Prefill, b.Actual.Prefill, "the case: prefill alone reads short")
	require.NotNil(t, b.HadLimit.Value)
	assert.GreaterOrEqual(t, *b.HadLimit.Value, *b.SizedRate, "the fleet it had serves the rate")
	assert.NotEqual(t, whatifapi.DayVerdictUnder, b.Verdict)
	assert.Equal(t, whatifapi.DayNeeded{Prefill: ptrInt(1), Decode: 2}, *at("10:15").Needed, "the fewest in all, not 3 + 1")
	for _, x := range p.Buckets {
		if x.Status != whatifapi.BucketSized {
			continue
		}
		short := *x.HadLimit.Value < *x.SizedRate*(1-1e-9)
		assert.Equal(t, short, x.Verdict == whatifapi.DayVerdictUnder, "%s: had %g r/s at %g r/s, verdict %s",
			x.Start.Format("15:04"), *x.HadLimit.Value, *x.SizedRate, x.Verdict)
	}
}

// A day plan judges its buckets' trust as at-replicas judges its verdict's
// (#298): on the b-on staircase with V_P and a assumed, every bucket sized
// and exit 0, a self-check that found the TTFT figures inconsistent marks
// each bucket that priced prefill not trusted, beside the hour's verdict
// and in a line under the buckets, and the plan exits 4 (ExitUntrusted),
// the plan still printed; one that found nothing inconsistent but did not
// test a bucket's rate says not covered, and exits 0. A refusal's 3
// outranks the 4.
func TestDayPlanJudgesTrust(t *testing.T) {
	args := slices.Concat([]string{"day-plan", "--recording", stair("ttft-staircase-b-on")}, dayStairAssumed)
	plain, code := runCmd(t, args...)
	require.Equal(t, 0, code, plain)
	require.NotContains(t, plain, "self-check")
	sc := &whatifapi.SelfCheck{Status: whatifapi.SelfCheckInconsistent, Untrusted: []string{"ttft"},
		Covered: &whatifapi.SelfCheckCoverage{RateLo: 0.01, RateHi: 1000, Fleets: []whatifapi.FleetCounts{{Prefill: 2, Decode: 2}}}}
	withCheck := func(t *testing.T, sc *whatifapi.SelfCheck) {
		t.Helper()
		cached := planDay
		planDay = func(ctx context.Context, res *whatifapi.Resolved, req whatifapi.DayPlanRequest, schema string) (*whatifapi.DayPlanResponse, error) {
			p, err := cached(ctx, res, req, schema)
			if err != nil {
				return nil, err
			}
			b, err := json.Marshal(p)
			if err != nil {
				return nil, err
			}
			var own whatifapi.DayPlanResponse
			if err := json.Unmarshal(b, &own); err != nil {
				return nil, err
			}
			c := *sc
			own.SelfCheck = &c
			own.JudgeTrust()
			return &own, nil
		}
		t.Cleanup(func() { planDay = cached })
	}

	t.Run("not trusted", func(t *testing.T) {
		withCheck(t, sc)
		out, code := runCmd(t, args...)
		assert.Equal(t, whatifapi.ExitUntrusted, code, out)
		p, code := dayJSON(t, args[1:]...)
		assert.Equal(t, whatifapi.ExitUntrusted, code)
		require.Positive(t, p.Summary.Counts.Sized)
		assert.Equal(t, p.Summary.Counts.Sized, p.Summary.Counts.Untrusted, "every bucket priced prefill")
		for _, b := range p.Buckets {
			if b.Verdict != "" {
				assert.True(t, strings.HasPrefix(b.Trust, whatifapi.TrustNot+": the self-check found this recording's TTFT figures"), "%s: %q", b.Start, b.Trust)
			}
		}
		for _, h := range p.Hours {
			if h.Verdict != "" {
				assert.Equal(t, whatifapi.TrustNot, h.Trust, h.Start)
				assert.Regexp(t, h.Start.Format("2006-01-02 15:04")+` .*; not trusted\n`, out)
			}
		}
		assert.Contains(t, out, fmt.Sprintf("self-check: %d bucket(s) not trusted: their verdicts rest on the TTFT figures, "+
			"which the self-check found inconsistent with this recording.\n", p.Summary.Counts.Sized))
	})
	t.Run("not covered", func(t *testing.T) {
		// Every fleet the plan had is one the check tested: the rate alone
		// is not covered.
		had, _ := dayJSON(t, args[1:]...)
		fleets := []whatifapi.FleetCounts{}
		for _, b := range had.Buckets {
			if b.Actual != nil && !slices.Contains(fleets, *b.Actual) {
				fleets = append(fleets, *b.Actual)
			}
		}
		narrow := *sc
		narrow.Status, narrow.Untrusted = whatifapi.SelfCheckWeak, nil
		narrow.Covered = &whatifapi.SelfCheckCoverage{RateLo: 1000, RateHi: 2000, Fleets: fleets}
		withCheck(t, &narrow)
		out, code := runCmd(t, args...)
		assert.Equal(t, 0, code, out)
		p, _ := dayJSON(t, args[1:]...)
		assert.Equal(t, p.Summary.Counts.Sized, p.Summary.Counts.NotCovered, "every sized bucket is below 1000 r/s")
		assert.Contains(t, out, "; not covered by the self-check\n")
		assert.Contains(t, out, fmt.Sprintf("self-check: %d bucket(s) not covered: it tested 1000.00 to 2000.00 r/s at ", p.Summary.Counts.Sized))
		assert.NotContains(t, out, "not trusted")
	})
	t.Run("a refusal outranks", func(t *testing.T) {
		tpot := *sc
		tpot.Untrusted = []string{"tpot"}
		withCheck(t, &tpot)
		out, code := runCmd(t, "day-plan", "--recording", stair("ttft-staircase-b-on"))
		assert.Equal(t, 3, code, out)
		assert.Contains(t, out, "not trusted: their verdicts rest on the TPOT figures,", "decode sized alone rests on the TPOT figures")
	})
}

// ptrInt is a pointer to n.
func ptrInt(n int) *int { return &n }

// jsonStrict decodes b into v, refusing a field v does not name.
func jsonStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// Asked for on a recording too short to fit them, the experimental models
// abstain: the plan names each with why, and every figure, refusal and count
// is the planner's own, under an id of its own. The flags are refused
// without a recording, and a TPOT model the planner does not know is a usage
// error.
func TestDayPlanV2AbstainedIsTheDefault(t *testing.T) {
	// The staircase is a P/D lab window, which the class table's short
	// entry holds: without the table, only the flags ask.
	withTable(t, nil)
	plain, code := dayJSON(t, "--recording", stair("ttft-staircase-b-on"))
	require.Equal(t, 3, code)
	v2, code := dayJSON(t, "--recording", stair("ttft-staircase-b-on"), "--experimental-ttft=v2", "--experimental-tpot=v2")
	require.Equal(t, 3, code)
	assert.Nil(t, plain.TTFTModel)
	assert.Nil(t, plain.TPOTModel)
	require.NotNil(t, v2.TTFTModel)
	require.NotNil(t, v2.TPOTModel)
	assert.NotEmpty(t, v2.TTFTModel.Abstained, "the TTFT model abstains on a short window")
	assert.NotEmpty(t, v2.TPOTModel.Abstained, "the TPOT model abstains on a short window")
	assert.NotEqual(t, plain.DayPlanID, v2.DayPlanID)
	assert.Equal(t, plain.Refused, v2.Refused)
	assert.Equal(t, plain.Summary, v2.Summary)
	assert.Equal(t, plain.Buckets, v2.Buckets)

	_, code = runCmd(t, "day-plan", "--prometheus", "http://127.0.0.1:1", "--namespace", "x", "--experimental-ttft=v2")
	assert.Equal(t, 2, code, "v2 fits its model on a recording")
	_, code = runCmd(t, "day-plan", "--recording", stair("ttft-staircase-b-on"), "--experimental-tpot=v3")
	assert.Equal(t, 2, code, "no TPOT model v3")
}

// A bucket a model priced marks its hour with the dagger, whatever zone
// its start was read in, and the models' line counts what each priced.
// No golden carries such a bucket: the public recordings are too short for
// the models to fit.
func TestDayPlanMarksTheHoursAModelPriced(t *testing.T) {
	hour := time.Date(2026, 11, 6, 2, 0, 0, 0, time.UTC)
	zoned := hour.Add(5 * time.Minute).In(time.FixedZone("x", 3600))
	p := &whatifapi.DayPlanResponse{
		Buckets: []whatifapi.DayBucket{
			{Start: zoned, Status: whatifapi.BucketSized, Limit: &whatifapi.Figure{Flags: []string{string(whatif.RankMixtureTTFT)}}},
			{Start: hour.Add(time.Hour), Status: whatifapi.BucketSized, Limit: &whatifapi.Figure{}},
		},
		TTFTModel: &whatifapi.TTFTModelInfo{Label: "Experimental TTFT model"},
		TPOTModel: &whatifapi.TPOTModelInfo{Label: "Experimental TPOT model"},
	}
	p.Summary.Counts.Sized = 2
	marked := experimentalHours(p)
	assert.True(t, marked[hour.Unix()], "the hour of the bucket the model priced")
	assert.False(t, marked[hour.Add(time.Hour).Unix()], "the hour of a bucket the planner priced")
	text := dayModelsText(p)
	assert.Contains(t, text, "Experimental TTFT model: priced 1 of the 2 sized buckets, each marked "+dagger)
	assert.Contains(t, text, "Experimental TPOT model: priced 0 of the 2 sized buckets")
}
