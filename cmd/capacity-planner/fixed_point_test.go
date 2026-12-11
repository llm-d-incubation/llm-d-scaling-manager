package main

import (
	"cmp"
	"context"
	"io"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/steadystate"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// fixedPointWindow is a steady window of a recording: five minutes on the
// cycles, every cycle's arrival rate within 10% of the window's mean, one
// running count per role, no warm-up.
type fixedPointWindow struct {
	start, end int64
	prefill    int
	decode     int
}

// fixedPointWindows are ttft-three-pods' steady windows: 3 prefill and 3
// decode pods at 10.8-11.5 r/s.
var fixedPointWindows = []fixedPointWindow{
	{1793818800, 1793819100, 3, 3},
	{1793819100, 1793819400, 3, 3},
	{1793819400, 1793819700, 3, 3},
	{1793820300, 1793820600, 3, 3},
}

// fixedPointMeasured is the router's TTFT over [from, to) at the statistic
// (the mean as sum over count, a percentile interpolated in the pooled
// histogram's bucket) and its mean TPOT; false where either is not read.
func fixedPointMeasured(lat []whatifapi.LatencySample, from, to time.Time, stat string) (ttft, tpot float64, ok bool) {
	pooled := map[float64]float64{}
	var ts, tc, ps, pc float64
	for _, l := range lat {
		if l.At.Before(from) || !l.At.Before(to) || l.Router == nil {
			continue
		}
		for _, b := range l.Router.TTFTBuckets {
			if !math.IsNaN(b.UpperBound) && b.Rate >= 0 && !math.IsInf(b.Rate, 0) {
				pooled[b.UpperBound] += b.Rate
			}
		}
		ts, tc = ts+l.Router.TTFTSumRate, tc+l.Router.TTFTCountRate
		ps, pc = ps+l.Router.TPOTSumRate, pc+l.Router.TPOTCountRate
	}
	if !(pc > 0) {
		return 0, 0, false
	}
	tpot = ps / pc
	if stat == backtestMean {
		return ts / tc, tpot, tc > 0
	}
	p, err := strconv.Atoi(stat[1:])
	if err != nil {
		return 0, 0, false
	}
	bs := make([]domain.LatencyBucket, 0, len(pooled))
	for ub, r := range pooled {
		bs = append(bs, domain.LatencyBucket{UpperBound: ub, Rate: r})
	}
	slices.SortFunc(bs, func(x, y domain.LatencyBucket) int { return cmp.Compare(x.UpperBound, y.UpperBound) })
	if len(bs) == 0 || !math.IsInf(bs[len(bs)-1].UpperBound, 1) {
		return 0, 0, false
	}
	for i := 1; i < len(bs); i++ {
		bs[i].Rate = max(bs[i].Rate, bs[i-1].Rate)
	}
	rank := float64(p) / 100 * bs[len(bs)-1].Rate
	lower, below := 0.0, 0.0
	for _, b := range bs {
		if b.Rate < rank {
			lower, below = b.UpperBound, b.Rate
			continue
		}
		if math.IsInf(b.UpperBound, 1) || b.Rate == below {
			return 0, 0, false
		}
		return lower + (b.UpperBound-lower)*(rank-below)/(b.Rate-below), tpot, true
	}
	return 0, 0, false
}

// fixedPointController is the shipped controller replayed to the window's
// end at the SLO, and its median suggestion per role over the window's
// cycles.
func fixedPointController(t *testing.T, path string, ttft, tpot *whatifapi.PolicyObjective, from, to time.Time) (prefill, decode int) {
	t.Helper()
	src, err := openRecording(path, true)
	require.NoError(t, err)
	defer src.Close()
	in, err := learnreplay.OpenControllerInputs(src.open, learnreplay.StateQuery{})
	require.NoError(t, err)
	defer in.Close()
	r, err := steadystate.NewControllerReplay(steadystate.ControllerReplayOptions{
		Interval: in.Start().Saturation.BorrowTickGap / 3, SLO: controllerSLO(ttft, tpot)})
	require.NoError(t, err)
	var ps, ds []int
	for {
		ci, ok, err := in.Next()
		require.NoError(t, err)
		if !ok || !ci.At.Before(to) {
			break
		}
		for _, st := range ci.Restored {
			r.Restore(st.At, st.State)
		}
		for _, d := range ci.Filed {
			r.FileScaleTarget(ci.At, d)
		}
		r.ServeRouter(ci.Router)
		got, _ := r.Step(context.Background(), ci.At, ci.Input)
		if ci.At.Before(from) || got.WarmUp {
			continue
		}
		if x, ok := got.Roles[domain.RolePrefill]; ok {
			ps = append(ps, x.Suggested)
		}
		if x, ok := got.Roles[domain.RoleDecode]; ok {
			ds = append(ds, x.Suggested)
		}
	}
	median := func(xs []int) int {
		if len(xs) == 0 {
			return -1
		}
		slices.Sort(xs)
		return xs[(len(xs)-1)/2]
	}
	return median(ps), median(ds)
}

// The fixed point: on a recorded steady window, with the SLO set to the
// latency that window measured at the fleet that ran (the router's TTFT at
// the mean, p90 and p95, and its mean TPOT), the planner's Needed and the
// replayed controller's suggestion are each within one pod of what ran,
// per role. A planner that over-reads the TTFT tail at the operating point
// asks for many more prefill pods than met the measurement (before the
// fallback figure was held to it, 8 or more at p95 here against 3 running);
// a controller that drops a target it cannot state sizes on saturation
// alone.
func TestFixedPoint_TheMeasuredSLOAsksForTheFleetThatRan(t *testing.T) {
	if testing.Short() {
		t.Skip("prices a day plan per window and statistic")
	}
	path := stair("ttft-three-pods")
	ctx := context.Background()
	flags := dayPlanFlags{recording: path, minRequests: whatifapi.DefaultMinRequests,
		bucket: whatifapi.DefaultDayPlanStep.String(), noSelfCheck: true}
	res, err := resolveDay(ctx, &flags, io.Discard)
	require.NoError(t, err)
	h := 0.85
	if res.Inputs.Policy.Headroom > 0 {
		h = res.Inputs.Policy.Headroom
	}
	within := func(got, ran int) bool { return got >= ran-1 && got <= ran+1 }
	checked := 0
	for _, stat := range []string{backtestMean, "p90", "p95"} {
		for _, w := range fixedPointWindows {
			from, to := time.Unix(w.start, 0).UTC(), time.Unix(w.end, 0).UTC()
			ttft, tpot, ok := fixedPointMeasured(res.Latency, from, to, stat)
			if !ok {
				// This recording's router publishes no TTFT sum and count:
				// no router mean to set the SLO at.
				t.Logf("%s %s: no router measurement", stat, from.Format("15:04"))
				continue
			}
			checked++
			req, err := flags.request()
			require.NoError(t, err)
			req.KeepSizing, req.Headroom = true, &h
			req.SLO = &whatifapi.SLORequest{TTFT: &whatifapi.Objective{Target: ptrTo(ttft), Statistic: stat},
				TPOT: &whatifapi.Objective{Target: ptrTo(tpot), Statistic: backtestMean}}
			pl, err := whatifapi.DayPlan(ctx, res, req, "schema-v"+strconv.Itoa(schemaVersion))
			require.NoError(t, err)
			np, nd := -1, -1
			for _, b := range pl.Buckets {
				if b.Start.Equal(from) && b.Needed != nil {
					nd = b.Needed.Decode
					if b.Needed.Prefill != nil {
						np = *b.Needed.Prefill
					}
				}
			}
			cp, cd := fixedPointController(t, path,
				&whatifapi.PolicyObjective{Statistic: stat, Seconds: ttft}, &whatifapi.PolicyObjective{Statistic: backtestMean, Seconds: tpot}, from, to)
			t.Logf("%s %s ttft %.3fs tpot %.4fs ran %d/%d: planner %d/%d, controller %d/%d", stat, from.Format("15:04"), ttft, tpot,
				w.prefill, w.decode, np, nd, cp, cd)
			if !within(np, w.prefill) {
				t.Errorf("%s %s: the planner needs %d prefill at the measured %.3fs, %d ran", stat, from.Format("15:04"), np, ttft, w.prefill)
			}
			if !within(nd, w.decode) {
				t.Errorf("%s %s: the planner needs %d decode at the measured %.4fs TPOT, %d ran", stat, from.Format("15:04"), nd, tpot, w.decode)
			}
			if !within(cp, w.prefill) {
				t.Errorf("%s %s: the controller suggests %d prefill at the measured %.3fs, %d ran", stat, from.Format("15:04"), cp, ttft, w.prefill)
			}
			if !within(cd, w.decode) {
				t.Errorf("%s %s: the controller suggests %d decode at the measured %.4fs TPOT, %d ran", stat, from.Format("15:04"), cd, tpot, w.decode)
			}
		}
	}
	// The p90 and p95 of every window: an empty gate is no pass.
	require.GreaterOrEqual(t, checked, 2*len(fixedPointWindows))
}
