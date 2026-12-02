package slo

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// evidenceWindow is the window of cycles kept as SwitchV2WindowEvidence
// keeps it, cycle by cycle, trimmed to ModelWindow at each.
func evidenceWindow(t *testing.T, cycles []whatif.FitCycle) (*Analyzer, *modelWindow) {
	t.Helper()
	a := New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2WindowEvidence: true}))
	w := &modelWindow{}
	for _, c := range cycles {
		a.keepModelCycle(w, c)
		w.trim(c.At)
	}
	return a, w
}

// exportAll is every window a exports, each encoded.
func exportAll(t *testing.T, a *Analyzer) map[string]ModelWindowSnapshot {
	t.Helper()
	out, errs := a.ExportModelWindows(nil)
	require.Empty(t, errs)
	return out
}

// windowSteps is every step of w, those cut and those still open.
func windowSteps(w *modelWindow) []whatif.FitStep {
	return append(append([]whatif.FitStep(nil), w.steps...), openSteps(w.cycles, w.steps)...)
}

// fitsOf is the fits FitMixtureWindow and FitTPOTWindow, or their step
// forms, make of a window, as JSON, and the TTFT priced at a few rates at
// the window pooled, whether or not an identifiability check refused it
// (the synthetic window's TTFT fit does not pass them: the price is the
// fitted model's, which is what the window's form moves).
type fitsOf struct {
	TTFT   whatif.RankMixtureReport
	TPOT   whatif.TPOTDistReport
	Ratio  [2]float64
	Top    float64
	Pooled [2][][2]float64
	Priced [][]float64
	R      [2]float64
}

// histPairs is h as (edge, value) pairs by edge, which JSON can hold.
func histPairs(h map[float64]float64) [][2]float64 {
	out := make([][2]float64, 0, len(h))
	for _, e := range slices.Sorted(maps.Keys(h)) {
		if !math.IsInf(e, 1) {
			out = append(out, [2]float64{e, h[e]})
		}
	}
	return out
}

func pricedFits(tt whatif.MixtureWindowFit, pooled whatif.MixtureStep, tp whatif.TPOTWindowFit, windows []whatif.TPOTWindow) fitsOf {
	f := fitsOf{TTFT: tt.Fitted.Report, Ratio: [2]float64{tp.Ratio(0.9), tp.Ratio(0.95)}, Top: tt.Top,
		Pooled: [2][][2]float64{histPairs(pooled.Computed), histPairs(pooled.Prompt)}}
	if tp.Fitted != nil {
		f.TPOT = tp.Fitted.Report
	}
	if tt.FitErr == nil {
		fitted := *tt.Fitted
		fitted.Report.Abstained = ""
		priceable := whatif.MixtureWindowFit{Fitted: &fitted, Pooled: pooled}
		for _, rate := range []float64{2, 6, 10} {
			mean, qs, ok := priceable.Price(rate, 1, 0.9, 0.95)
			if ok {
				f.Priced = append(f.Priced, append([]float64{mean}, qs...))
			}
		}
	}
	for i, q := range []float64{0.9, 0.95} {
		if r, _, u := whatif.TPOTRatioFromWindows(windows, q); u == nil {
			f.R[i] = r.Value
		}
	}
	return f
}

// maxRelDiff is the largest relative difference between two JSON trees'
// numbers, with the paths where their shapes or their other values differ.
// Strings of text (the reports' assumed and abstained sentences) are read
// for whether they are set, not for their words, which print numbers to
// three figures.
func maxRelDiff(a, b any) (float64, string, []string) {
	var worst float64
	var worstAt string
	var diffs []string
	var walk func(path string, x, y any)
	walk = func(path string, x, y any) {
		switch xv := x.(type) {
		case map[string]any:
			yv, ok := y.(map[string]any)
			if !ok {
				diffs = append(diffs, path)
				return
			}
			keys := map[string]bool{}
			for k := range xv {
				keys[k] = true
			}
			for k := range yv {
				keys[k] = true
			}
			names := make([]string, 0, len(keys))
			for k := range keys {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				walk(path+"."+k, xv[k], yv[k])
			}
		case []any:
			yv, ok := y.([]any)
			if !ok || len(xv) != len(yv) {
				diffs = append(diffs, path)
				return
			}
			for i := range xv {
				walk(fmt.Sprintf("%s[%d]", path, i), xv[i], yv[i])
			}
		case float64:
			yv, ok := y.(float64)
			if !ok {
				diffs = append(diffs, path)
				return
			}
			if d := math.Abs(xv-yv) / (math.Max(math.Abs(xv), math.Abs(yv)) + diffFloor); d > worst {
				worst, worstAt = d, path
			}
		case string:
			yv, ok := y.(string)
			if !ok || (xv == "") != (yv == "") {
				diffs = append(diffs, path)
			}
		default:
			if !reflect.DeepEqual(x, y) {
				diffs = append(diffs, path)
			}
		}
	}
	tree := func(v any) any {
		raw, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		var out any
		if err := json.Unmarshal(raw, &out); err != nil {
			panic(err)
		}
		return out
	}
	walk("", tree(a), tree(b))
	return worst, worstAt, diffs
}

// modelEvidenceTolerance is the largest share any figure of the v2 fits may
// move by when the window is kept as steps (SwitchV2WindowEvidence) rather
// than as cycles: the pooled histograms summed by step, in another order,
// carried through the fits' searches and draws. Measured at 6.1e-15 (the
// logged figure) on this window; with each reading a float32 it was 2.4e-2.
const modelEvidenceTolerance = 1e-12

// A window kept as steps fits as its cycles fit: on a full window of a
// large P/D model, under a load that rises and falls, every figure of both
// fits, the TTFT priced at three rates and the default model's R_q are
// within modelEvidenceTolerance of the cycles' fit, and the same gates
// pass.
func TestModelWindowEvidence_FitsAsTheCyclesFit(t *testing.T) {
	cycles := costCycles(int((ModelWindow+time.Hour)/costInterval), false)
	end := cycles[len(cycles)-1].At
	var kept []whatif.FitCycle
	for _, c := range cycles {
		if c.At.After(end.Add(-ModelWindow)) {
			kept = append(kept, c)
		}
	}
	sw := modelMixtureSwitches
	var windows []whatif.TPOTWindow
	for i := range kept {
		if tw, ok := whatif.TPOTWindowOf(kept[i].Router); ok {
			windows = append(windows, tw)
		}
	}
	first, last := kept[0].At, kept[len(kept)-1].At
	rawPooled := whatif.MixtureStepOf(whatif.MixtureCyclesIn(kept, first.Add(-time.Nanosecond), last), last)
	raw := pricedFits(whatif.FitMixtureWindow(kept, ModelStep, 8, modelHeldOutTolerance, sw), rawPooled,
		whatif.FitTPOTWindow(kept, ModelStep, 256, 0, whatif.TPOTRenewalLognormal, 0), windows)
	require.Positive(t, raw.TTFT.FitSteps, "the cycles' TTFT fit ran")
	require.False(t, raw.TTFT.SpreadDefaulted, "on a window its spread is calibrated on")
	require.Empty(t, raw.TPOT.Abstained, "the cycles' TPOT fit prices")
	require.Len(t, raw.Priced, 3)

	_, w := evidenceWindow(t, cycles)
	steps := windowSteps(w)
	got := pricedFits(whatif.FitMixtureWindowSteps(steps, 8, modelHeldOutTolerance, sw), whatif.PooledSteps(steps),
		whatif.FitTPOTWindowSteps(steps, 256, 0, whatif.TPOTRenewalLognormal, 0), whatif.RouterTPOTWindowsOf(steps))
	worst, at, diffs := maxRelDiff(raw, got)
	t.Logf("largest at %s", at)
	t.Logf("steps %d, raw cycles %d of %d; largest relative difference %.3g", len(w.steps), len(w.cycles), len(kept), worst)
	assert.Empty(t, diffs, "the same shape, and the same gates")
	assert.LessOrEqual(t, worst, modelEvidenceTolerance)
	assert.Equal(t, raw.TTFT.FitSteps, got.TTFT.FitSteps)
	assert.Equal(t, raw.TPOT.FitSteps, got.TPOT.FitSteps)

	ev, err := whatif.EncodeFitWindow(w.steps, w.cycles)
	require.NoError(t, err)
	t.Logf("evidence %d bytes for %d steps and %d cycles", len(ev), len(w.steps), len(w.cycles))
	assert.Less(t, len(ev), 400<<10, "the window's evidence stays under 400 KiB")
}

// The window restored from its snapshot at any cycle is the window the
// controller held, and refits to the same fit; without the snapshot (the
// switch off, or no store) the refit abstains for want of a window.
func TestModelWindowEvidence_ARestartAtEveryCycleRefitsTheSame(t *testing.T) {
	cycles := costCycles(int((ModelWindow+time.Hour)/costInterval), false)
	a := New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2WindowEvidence: true}))
	w := &modelWindow{prefill: "p", decode: "d", prefillArgs: "pa", decodeArgs: "da"}
	a.models[reportModel("ns", "m")] = w
	sw := modelMixtureSwitches
	refit := func(w *modelWindow) fitsOf {
		steps := windowSteps(w)
		return pricedFits(whatif.FitMixtureWindowSteps(steps, 8, modelHeldOutTolerance, sw), whatif.PooledSteps(steps),
			whatif.FitTPOTWindowSteps(steps, 256, 0, whatif.TPOTRenewalLognormal, 0), whatif.RouterTPOTWindowsOf(steps))
	}
	calibrated, longRefits := 0, 0
	for i, c := range cycles {
		a.keepModelCycle(w, c)
		w.trim(c.At)
		w.seen = c.At
		a.now = func() time.Time { return c.At }

		raw, err := json.Marshal(exportAll(t, a))
		require.NoError(t, err)
		var snap map[string]ModelWindowSnapshot
		require.NoError(t, json.Unmarshal(raw, &snap))
		b := New(nil, nil)
		require.NoError(t, b.SetSwitchesForReplay(map[string]bool{SwitchV2WindowEvidence: true}))
		b.now = a.now
		got := b.RestoreModelWindows(snap)
		require.Equal(t, 1, got.Restored, "cycle %d", i)
		r := b.models[reportModel("ns", "m")]
		require.True(t, reflect.DeepEqual(w.steps, r.steps), "cycle %d: the steps restored", i)
		require.True(t, reflect.DeepEqual(w.cycles, r.cycles), "cycle %d: the cycles restored", i)
		assert.Equal(t, w.span(), r.span(), "cycle %d", i)
		assert.Equal(t, w.cycleCount(), r.cycleCount(), "cycle %d", i)

		// The whole refit only where it is worth its seconds: every hour,
		// the last cycle, and the first four cycles the window spans what
		// the TTFT fit calibrates on.
		long := w.span() >= whatif.MinSpreadFitWindow
		if long {
			longRefits++
		}
		if i%240 != 0 && i != len(cycles)-1 && (!long || longRefits > 4) {
			continue
		}
		live, restored := refit(w), refit(r)
		assert.Equal(t, live, restored, "cycle %d: the restored window refits to the same fit", i)
		if long {
			// The negative control: the window a restart with no snapshot
			// starts from, this cycle alone, fits nothing of it.
			calibrated++
			cold := &modelWindow{}
			a.keepModelCycle(cold, c)
			got := refit(cold)
			assert.NotEqual(t, live, got, "cycle %d: a window not restored refits to another fit", i)
			assert.Less(t, got.TTFT.FitSteps, live.TTFT.FitSteps, "cycle %d", i)
			assert.NotEmpty(t, got.TPOT.Abstained, "cycle %d: and its TPOT abstains", i)
			assert.Empty(t, live.TPOT.Abstained, "cycle %d: where the restored window's prices", i)
		}
	}
	assert.Positive(t, calibrated, "refits on a window the TTFT spread is calibrated on")
}

// With the switch off nothing is exported, a snapshot's windows are not
// restored, and the window is its cycles, as before.
func TestModelWindowEvidence_OffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.v2WindowEvidence, "off from the constructor")
	assert.Contains(t, ReplaySwitchNames(), SwitchV2WindowEvidence)
	cycles := costCycles(2*int(ModelStep/costInterval), false)
	w := &modelWindow{}
	for _, c := range cycles {
		a.keepModelCycle(w, c)
	}
	a.models[reportModel("ns", "m")] = w
	assert.Equal(t, cycles, w.cycles, "the cycles as they came")
	assert.Empty(t, w.steps)
	assert.Nil(t, exportAll(t, a))

	on, ow := evidenceWindow(t, cycles)
	on.models[reportModel("ns", "m")] = ow
	snap := exportAll(t, on)
	require.Len(t, snap, 1)
	assert.Equal(t, ModelWindowsRestore{}, New(nil, nil).RestoreModelWindows(snap), "restored only with the switch on")
}

// A snapshot window is restored only where it can serve: not over one held
// already, not aged past the window, not past ModelMaxWindows, the most
// recently observed first, and not where its evidence does not read.
func TestModelWindowEvidence_RestoreSkipsWhatCannotServe(t *testing.T) {
	cycles := costCycles(2*int(ModelStep/costInterval), false)
	on, w := evidenceWindow(t, cycles)
	on.models[reportModel("ns", "m")] = w
	w.seen = cycles[len(cycles)-1].At
	base := exportAll(t, on)[reportModel("ns", "m")]
	now := w.seen.Add(time.Minute)
	snap := map[string]ModelWindowSnapshot{}
	for i := range 3 {
		s := base
		s.Seen = w.seen.Add(-time.Duration(i) * time.Second)
		snap[reportModel("ns", fmt.Sprintf("m%d", i))] = s
	}
	aged := base
	aged.Seen = now.Add(-ModelWindow - time.Minute)
	snap[reportModel("ns", "aged")] = aged
	bad := base
	bad.Evidence = "not evidence"
	bad.Seen = now
	snap[reportModel("ns", "bad")] = bad

	b := New(nil, nil)
	require.NoError(t, b.SetSwitchesForReplay(map[string]bool{SwitchV2WindowEvidence: true}))
	b.now = func() time.Time { return now }
	b.modelMaxWindows = 2
	b.models[reportModel("ns", "m0")] = &modelWindow{}
	got := b.RestoreModelWindows(snap)
	assert.Equal(t, ModelWindowsRestore{Restored: 1, Unreadable: 1, Aged: 1, Present: 1, OverLimit: 1,
		Reasons: map[string]string{
			reportModel("ns", "aged"): ModelWindowAged,
			reportModel("ns", "bad"):  ModelWindowUnreadable,
			reportModel("ns", "m0"):   ModelWindowPresent,
			reportModel("ns", "m2"):   ModelWindowOverLimit,
		}}, got, "each window left out, with its reason")
	assert.NotNil(t, b.models[reportModel("ns", "m1")], "the most recently observed of those left")
	assert.Nil(t, b.models[reportModel("ns", "m2")])
}

// diffFloor is the size under which two figures count as equal zeros: a
// spread of shares or a CV that is 0 in exact arithmetic reads 1e-17 one
// way and 1e-9 the other, a relative difference of 1 between two noughts.
const diffFloor = 1e-6

// Only a window the store says is due is encoded: every kept window is
// listed, so the store knows which it keeps, but the others carry no
// Evidence. due is asked about each window with its digest fields set and
// its Evidence not yet made, and the window it was handed encodes as the
// full export does.
func TestModelWindowEvidence_ExportEncodesOnlyTheWindowsDue(t *testing.T) {
	cycles := costCycles(2*int(ModelStep/costInterval), false)
	on, w := evidenceWindow(t, cycles)
	on.models[reportModel("ns", "a")] = w
	on.models[reportModel("ns", "b")] = w
	all := exportAll(t, on)
	require.Len(t, all, 2)
	asked := map[string]ModelWindowSnapshot{}
	got, errs := on.ExportModelWindows(func(key string, s ModelWindowSnapshot) bool {
		asked[key] = s
		return key == reportModel("ns", "a")
	})
	require.Empty(t, errs)
	require.Len(t, got, 2, "every kept window is listed")
	assert.Equal(t, all[reportModel("ns", "a")], got[reportModel("ns", "a")], "the window due, encoded as the full export")
	assert.Empty(t, got[reportModel("ns", "b")].Evidence, "the window not due is not encoded")
	assert.Equal(t, all[reportModel("ns", "b")].Steps, got[reportModel("ns", "b")].Steps, "but listed with its digest fields")
	assert.Positive(t, asked[reportModel("ns", "a")].Steps, "due sees the steps")
	for key, s := range asked {
		assert.Empty(t, s.Evidence, "due is asked before anything is encoded: %s", key)
	}
}
