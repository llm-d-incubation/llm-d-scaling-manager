package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// alwaysOn turns always answer on (off by default): every test below is its
// own negative control, asking the same question without it.
const alwaysOn = "--always-answer"

// hasRefusedFlag reports whether flags name the refusal an answer stands in
// for (Refused<Reason>).
func hasRefusedFlag(flags []string) bool {
	return slices.ContainsFunc(flags, func(f string) bool {
		return strings.HasPrefix(f, "Refused") && len(f) > len("Refused")
	})
}

// checkBanded asserts that a rate or latency result on the wire is answered
// with a band, its value inside it, and counts those that stood in for a
// refusal (flagged AnsweredRefusal and Refused<Reason>).
func checkBanded(t *testing.T, name, what string, r *wireResult) int {
	t.Helper()
	if r == nil {
		return 0
	}
	require.Nil(t, r.Refused, "%s: %s refused", name, what)
	require.NotNil(t, r.Answer, "%s: %s", name, what)
	if !slices.Contains(r.Answer.Flags, string(whatif.AnsweredRefusal)) {
		return 0
	}
	require.NotNil(t, r.Answer.Band, "%s: %s stood in with no band", name, what)
	assert.LessOrEqual(t, r.Answer.Band.Lo, r.Answer.Value, "%s: %s", name, what)
	assert.GreaterOrEqual(t, r.Answer.Band.Hi, r.Answer.Value, "%s: %s", name, what)
	assert.True(t, hasRefusedFlag(r.Answer.Flags), "%s: %s names no refusal: %v", name, what, r.Answer.Flags)
	return 1
}

// checkBandedTTFT is checkBanded on a TTFT.
func checkBandedTTFT(t *testing.T, name string, r *wireTTFTResult) int {
	t.Helper()
	if r == nil {
		return 0
	}
	require.Nil(t, r.Refused, "%s: TTFT refused", name)
	require.NotNil(t, r.Answer, name)
	if !slices.Contains(r.Answer.Flags, string(whatif.AnsweredRefusal)) {
		return 0
	}
	require.NotNil(t, r.Answer.Band, "%s: TTFT stood in with no band", name)
	assert.LessOrEqual(t, r.Answer.Band.Lo, r.Answer.Value, name)
	assert.GreaterOrEqual(t, r.Answer.Band.Hi, r.Answer.Value, name)
	assert.True(t, hasRefusedFlag(r.Answer.Flags), "%s: %v", name, r.Answer.Flags)
	return 1
}

// answeredEverywhere asserts every result of every role is answered, banded
// where it stood in for a refusal, and returns how many stood in.
func answeredEverywhere(t *testing.T, name string, w wireOutput) int {
	t.Helper()
	n := 0
	for _, r := range w.Roles {
		res := r.Results
		n += checkBanded(t, name, r.Role+" knee", res.Knee)
		n += checkBanded(t, name, r.Role+" operating rate", res.OperatingRate)
		n += checkBanded(t, name, r.Role+" mean TPOT", res.MeanTPOT)
		n += checkBanded(t, name, r.Role+" percentile TPOT", res.PercentileTPOT)
		n += checkBanded(t, name, r.Role+" rate", res.Rate)
		n += checkBandedTTFT(t, name, res.TTFT)
	}
	return n
}

// slo-to-rate and replicas-to-slo: with always answer no question the
// planner refuses returns a refusal; every figure carries a value and a
// band, flagged AnsweredRefusal and the reason it stands in for. Without it
// each refuses (exit 3), so always answer is what answers it. With it, the
// command exits 0, but 3 where some figure stands at its safe edge with
// nothing known (NothingKnown: a prefill knee and TTFT with no a and no
// fallback to bound them), so that a script tells that apart.
func TestAlwaysAnswer_NoQuestionRefusesWithoutAFigureAndABand(t *testing.T) {
	base := func(cmd string, extra ...string) []string {
		return slices.Concat([]string{cmd, "--recording", olsSweep}, workedShape, extra, []string{"-o", "json"})
	}
	questions := map[string][]string{
		"rate: TPOT below the floor":     base("slo-to-rate", "--tpot", "2ms"),
		"rate: TTFT with no V_P":         base("slo-to-rate", "--tpot", "4ms", "--ttft", "200ms@p95"),
		"rate: TTFT alone with no V_P":   base("slo-to-rate", "--prefill", "2", "--decode", "1", "--ttft", "1s"),
		"rate: TTFT below the floor":     base("slo-to-rate", "--model", "model-02", "--prefill", "1", "--decode", "1", "--tpot", "4ms", "--assume-vp", "30000", "--assume-router-hop", "20ms", "--ttft", "190ms@p95"),
		"rate: TTFT mean below the hop":  base("slo-to-rate", "--model", "model-02", "--prefill", "4", "--decode", "1", "--assume-vp", "30000", "--assume-router-hop", "20ms", "--ttft", "10ms"),
		"rate: TPOT and TTFT both below": base("slo-to-rate", "--tpot", "2ms", "--ttft", "1ms"),
		"replicas: TTFT with no V_P":     base("replicas-to-slo", "--ttft-percentile", "95"),
		"replicas: a rate past the knee": base("replicas-to-slo", "--rate", "1000"),
		"replicas: a prefill knee with no a": {"replicas-to-slo", "--recording", stair("ttft-staircase-b-on"),
			"--ttft-percentile", "95", "-o", "json"},
	}
	exits := map[int]int{}
	for name, args := range questions {
		out, code := runCmd(t, args...)
		require.Equal(t, 3, code, "%s refuses without always answer: %s", name, out)

		out, code = runCmd(t, slices.Concat(args, []string{alwaysOn})...)
		want := 0
		if strings.Contains(out, `"`+string(whatif.NothingKnown)+`"`) {
			want = 3
		}
		require.Equal(t, want, code, "%s: %s", name, out)
		exits[code]++
		assert.Positive(t, answeredEverywhere(t, name, decodeOutput(t, out)), "%s: some figure stood in for a refusal", name)
	}
	assert.Positive(t, exits[0], "a question answered with something known exits 0: %v", exits)
}

// A TTFT whose target is under the floor at this count answers 0, the safe
// edge: a sizer reading counts in turn moves on to a larger one.
func TestAlwaysAnswer_BelowTheFloorIsZero(t *testing.T) {
	out, code := runCmd(t, slices.Concat([]string{"slo-to-rate", "--recording", olsSweep}, workedShape,
		[]string{"--tpot", "2ms", "-o", "json", alwaysOn})...)
	require.Equal(t, 0, code, out)
	w := decodeOutput(t, out)
	i := slices.IndexFunc(w.Roles, func(r wireRole) bool { return r.Role == "decode" })
	require.GreaterOrEqual(t, i, 0)
	a := w.Roles[i].Results.Rate.Answer
	require.NotNil(t, a)
	assert.Zero(t, a.Value)
	assert.Contains(t, a.Flags, string(whatif.SLOBelowFloor))
	assert.Contains(t, a.Flags, string(whatif.RefusedReason(whatif.TargetBelowFloor)))
}

// at-replicas (the report): where no fleet within the bound holds, the
// needed fleet is the largest searched, flagged SLOUnmetAtMax, the role short
// still named; without the switch the need is unmet, its counts 0.
// The decode-only need (a prefill side that does not price) reads the same
// way, and its fleet knee, stood in at 0, is never a load to divide by: the
// report judges against the knees the model priced.
func TestAlwaysAnswer_AtReplicasNeedsTheLargestCountSearched(t *testing.T) {
	for name, c := range map[string]struct {
		args       []string
		decodeOnly bool
	}{
		"fleet":       {[]string{"at-replicas", "--recording", olsSweep, "--tpot", "2ms", "--load-seen", "5", "--load", "seen"}, false},
		"decode only": {[]string{"at-replicas", "--recording", outputSpreadRun, "--tpot", "2ms", "--load", "seen"}, true},
	} {
		for _, off := range []bool{true, false} {
			a := c.args
			if !off {
				a = slices.Concat(c.args, []string{alwaysOn})
			}
			rep := concReport(t, a...)
			require.NotEmpty(t, rep.Shapes, name)
			n := rep.Shapes[0].Verdict.Needed
			require.NotNil(t, n, "%s off=%v: %+v", name, off, rep.Shapes[0].Verdict)
			if off {
				assert.NotEmpty(t, n.Unmet, "%s off: unmet", name)
				assert.Zero(t, n.Decode, name)
				assert.NotContains(t, n.Flags, whatifapi.FlagSLOUnmetAtMax, name)
				continue
			}
			assert.Contains(t, n.Flags, whatifapi.FlagSLOUnmetAtMax, name)
			assert.Equal(t, n.MaxReplicas, n.Decode, "%s: the largest count searched", name)
			assert.Equal(t, c.decodeOnly, n.DecodeOnly, name)
			assert.NotEmpty(t, n.Unmet, "%s: the role short is still named", name)
		}
	}
}

// The API (POST /v1/size): where no fleet within the bound reaches the rate,
// the answer is the bound fleet, flagged SLOUnmetAtMax, with why it falls
// short; without serve's --always-answer it is unmet.
func TestAlwaysAnswer_ServeSizeAnswersTheBoundFleet(t *testing.T) {
	for _, off := range []bool{true, false} {
		h, src := servedAPI(t)
		src.replay.alwaysAnswer = !off
		in, _ := apiInputs(t, h, "ols-sweep.jsonl.gz", "model-02")
		base := workedRate()
		base.InputsID = in.InputsID
		req := sizeOfPlan(base, 1e4, 2)
		out := apiSize(t, h, req)
		if off {
			require.NotNil(t, out.Unmet, "off: unmet")
			assert.Nil(t, out.Answer)
			continue
		}
		require.Nil(t, out.Unmet, "%+v", out.Unmet)
		require.NotNil(t, out.Answer)
		assert.Equal(t, whatifapi.FleetCounts{Prefill: 2, Decode: 2}, out.Answer.Fleet, "the largest fleet searched")
		assert.Contains(t, out.Answer.Flags, whatifapi.FlagSLOUnmetAtMax)
		require.NotNil(t, out.Answer.Short, "why it falls short")
		assert.NotEmpty(t, out.Answer.Short.Refused.Reason)
	}
}

// The inputs id names the switch: the same source read with always answer
// on and off is two inputs, never one cached answer for both.
func TestAlwaysAnswer_ServeInputsIDNamesTheSwitch(t *testing.T) {
	ids := map[bool]string{}
	for _, off := range []bool{true, false} {
		h, src := servedAPI(t)
		src.replay.alwaysAnswer = !off
		in, _ := apiInputs(t, h, "ols-sweep.jsonl.gz", "model-02")
		ids[off] = in.InputsID
	}
	assert.NotEqual(t, ids[true], ids[false])
}

// The backtest: a step the planner refused is, with always answer, a
// figure; one at an unbounded latency is counted unscored
// (latencyUnbounded), never scored at 10^6 s, and no step is left refused
// but for a reason that stands.
func TestAlwaysAnswer_BacktestRefusesNoStep(t *testing.T) {
	args := []string{"backtest", "--recording", stair("ttft-staircase-b-on"), "--split", "50%", "-o", "json"}
	refused := func(extra ...string) (n, unbounded int, bt whatifapi.BacktestResponse) {
		out, code := runCmd(t, slices.Concat(args, extra)...)
		require.Contains(t, []int{0, 3}, code, out)
		require.NoError(t, json.Unmarshal([]byte(out), &bt), out)
		for _, sc := range slices.Concat(bt.Summary.TTFT, bt.Summary.TPOT) {
			for reason, c := range sc.Refused {
				if !whatif.Stands(whatif.Reason(reason)) {
					n += c
				}
			}
			unbounded += sc.Unscored[whatifapi.UnscoredLatencyUnbounded]
		}
		return n, unbounded, bt
	}
	off, unboundedOff, _ := refused()
	require.Positive(t, off, "the backtest has a step the planner refuses")
	assert.Zero(t, unboundedOff)
	on, _, bt := refused(alwaysOn)
	assert.Zero(t, on, "always answer leaves a step refused")
	for _, sc := range slices.Concat(bt.Summary.TTFT, bt.Summary.TPOT) {
		if b := sc.All.Bias; b != nil {
			assert.Less(t, *b, 1e5, "%s: an unbounded latency was scored", sc.Statistic)
		}
	}
}

// The day plan's buckets read through the same sizer: none is refused or
// unmet with always answer on where one was with it off, and a bucket past
// every count searched is sized at the bound, flagged: on decode alone (a
// TPOT below the floor) and on the fleet (a TTFT no fleet meets).
func TestAlwaysAnswer_DayPlanSizesEveryBucket(t *testing.T) {
	bound := []string{"--max-prefill", "2", "--max-decode", "2", "-o", "json"}
	for name, args := range map[string][]string{
		"decode only": slices.Concat([]string{"day-plan", "--recording", olsSweep}, workedShape, []string{"--tpot", "2ms"}, bound),
		"fleet":       slices.Concat([]string{"day-plan", "--recording", stair("ttft-three-pods"), "--ttft", "50ms"}, bound),
	} {
		dayPlanSizesEveryBucket(t, name, args)
	}
}

// dayPlanSizesEveryBucket is TestAlwaysAnswer_DayPlanSizesEveryBucket's
// check of one question.
func dayPlanSizesEveryBucket(t *testing.T, name string, args []string) {
	t.Helper()
	count := func(extra ...string) (unmet, refused, atMax int) {
		out, code := runCmd(t, slices.Concat(args, extra)...)
		require.Contains(t, []int{0, 3}, code, out)
		var r whatifapi.DayPlanResponse
		require.NoError(t, json.Unmarshal([]byte(out), &r), out)
		for _, b := range r.Buckets {
			switch b.Status {
			case whatifapi.BucketUnmet:
				unmet++
			case whatifapi.BucketRefused:
				refused++
			}
			if slices.Contains(b.Flags, whatifapi.FlagSLOUnmetAtMax) {
				atMax++
			}
		}
		return unmet, refused, atMax
	}
	unmetOff, refusedOff, _ := count()
	require.Positive(t, unmetOff+refusedOff, "%s: the question has a bucket the planner refused or could not size", name)
	unmet, refused, atMax := count(alwaysOn)
	assert.Zero(t, unmet, name)
	assert.Zero(t, refused, name)
	assert.Positive(t, atMax, name)
}
