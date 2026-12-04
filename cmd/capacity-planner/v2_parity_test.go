package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// plannerV2At is the capacity planner's experimental models fitted on the
// recording at cycle (0 the last), as at-replicas --experimental-ttft=v2
// --experimental-tpot=v2 fits them.
func plannerV2At(t *testing.T, recording string, cycle int) (*whatifapi.TTFTModelInfo, *whatifapi.TPOTModelInfo) {
	t.Helper()
	return plannerV2With(t, recording, cycle, whatifapi.TTFTModelOptions{Model: string(whatif.QueueRankMixture), Stratified: whatif.DefaultRankMixtureStratified})
}

// plannerV2With is plannerV2At with the TTFT model options opts.
func plannerV2With(t *testing.T, recording string, cycle int, opts whatifapi.TTFTModelOptions) (*whatifapi.TTFTModelInfo, *whatifapi.TPOTModelInfo) {
	t.Helper()
	src := &servedSources{warn: io.Discard, recordings: filepath.Dir(recording)}
	res, err := src.Resolve(context.Background(), whatifapi.InputsRequest{TTFTModel: opts.Model,
		TPOTModel: whatif.TPOTRenewalLognormal,
		Source:    &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: filepath.Base(recording), Cycle: cycle}})
	require.NoError(t, err)
	var out whatifapi.ReportResponse
	return whatifapi.ApplyTTFTModel(res, &out, whatifapi.ReportQuery{},
			opts),
		whatifapi.ApplyTPOTModel(res, &out, whatifapi.ReportQuery{}, 0)
}

// controllerV2At is the slo analyzer's v2 learners refitted at cycle on the
// same recording, replayed through learnreplay as the engine feeds a passive
// model's cycles; edit changes each input first. The class table is off, as
// the planner's experimental v2 fits whatever the class (the table's own
// parity is class_table_parity_test.go).
func controllerV2At(t *testing.T, recording string, cycle int, edit func(*domain.AnalyzerInput)) slo.ModelFit {
	t.Helper()
	return controllerV2With(t, recording, cycle, tableOffSwitches(), edit)
}

// tableOffSwitches is the controller's constructor switches with the class
// table off.
func tableOffSwitches() map[string]bool { return map[string]bool{slo.SwitchClassTable: false} }

// controllerV2With is controllerV2At with the slo replay switches switches.
func controllerV2With(t *testing.T, recording string, cycle int, switches map[string]bool, edit func(*domain.AnalyzerInput)) slo.ModelFit {
	t.Helper()
	raw, err := os.ReadFile(recording)
	require.NoError(t, err)
	b, err := gunzipped(raw)
	require.NoError(t, err)
	fit, err := learnreplay.ModelV2At(context.Background(), learnreplay.BytesSource(b), learnreplay.StateQuery{Cycle: cycle}, switches, edit)
	require.NoError(t, err)
	return fit
}

// The controller and the capacity planner give the same v2 figures on the
// same recording (issue #440): the slo analyzer's learners, fed the
// recording's cycles through learnreplay, and the planner's experimental
// models, fitted on the same cycles by at-replicas, call the same fit cores
// (whatif.FitMixtureWindow, whatif.FitTPOTWindow) on cycles built by the same
// builder (whatif.FitCycleOf), and agree to the last bit: the TPOT model's
// fit, its p90 and p95 ratios and the highest load it served; the TTFT
// model's fit, here abstaining on the q32 warm-up (2.4 h, under the 12 h its
// spread is calibrated on) for the same reason. Two cycles: the last, and
// one inside the recording, where the TPOT window is shorter.
//
// The controller is fitted with v2's share profile at the load as the
// planner's default reads it (slo.SwitchV2ShareLoadCurve at
// whatif.DefaultRankMixtureShareLoadCurve): off from the controller's
// constructor, it is adopted there by an explicit flip (#169), and the two
// agree once it is. The class table is off, as controllerV2At sets it.
//
// Negative control: dropping the router's TPOT histogram on the controller
// side alone moves the TPOT fit, so the comparison reads the inputs and not
// only the code.
func TestV2Parity_ControllerAndPlannerAgreeOnTheRecording(t *testing.T) {
	asPlanner := tableOffSwitches()
	asPlanner[slo.SwitchV2ShareLoadCurve] = whatif.DefaultRankMixtureShareLoadCurve
	for _, cycle := range []int{0, 400} {
		ttft, tpot := plannerV2At(t, q32Recording, cycle)
		got := controllerV2With(t, q32Recording, cycle, asPlanner, nil)

		require.NotNil(t, tpot.Fit)
		require.NotNil(t, got.TPOT.Fitted)
		assert.Equal(t, *tpot.Fit, got.TPOT.Fitted.Report, "cycle %d: the TPOT fit", cycle)
		assert.Equal(t, tpot.Abstained, got.TPOT.Abstained, "cycle %d", cycle)
		if cycle != 0 {
			// 20 steps of the router's histogram by cycle 400: under the 24
			// the distribution fits on, for both.
			assert.Contains(t, got.TPOT.Abstained, "under 24")
			continue
		}
		require.Empty(t, tpot.Abstained, "the TPOT model prices on the whole warm-up")
		require.NotNil(t, tpot.P90Ratio)
		require.NotNil(t, tpot.P95Ratio)
		assert.Equal(t, *tpot.P90Ratio, got.TPOT.Ratio(0.9), "cycle %d: p90 ratio", cycle)
		assert.Equal(t, *tpot.P95Ratio, got.TPOT.Ratio(0.95), "cycle %d: p95 ratio", cycle)
		require.NotNil(t, tpot.MeasuredUpTo)
		assert.Equal(t, *tpot.MeasuredUpTo, got.TPOT.Top, "cycle %d: highest load served", cycle)

		require.NotNil(t, ttft.Fit, "the TTFT model fitted, then abstained")
		require.NotNil(t, got.TTFT.Fitted)
		assert.Equal(t, *ttft.Fit, got.TTFT.Fitted.Report, "cycle %d: the TTFT fit", cycle)
		assert.Equal(t, ttft.Abstained, got.TTFT.Abstained(), "cycle %d", cycle)
		assert.Contains(t, got.TTFT.Abstained(), "spread not calibrated")
	}

	dropped := controllerV2At(t, q32Recording, 0, func(in *domain.AnalyzerInput) {
		if in.RouterLatency != nil {
			r := *in.RouterLatency
			r.TPOTBuckets = nil
			in.RouterLatency = &r
		}
	})
	_, tpot := plannerV2At(t, q32Recording, 0)
	assert.NotEqual(t, *tpot.Fit, dropped.TPOT.Fitted.Report, "an input dropped on the controller side moves the fit")
	assert.NotEmpty(t, dropped.TPOT.Abstained)

	// The decode engines' TPOT histogram rides on the controller's decode
	// cycle (whatif.DecodeCycle.EngineTPOT) and joins the router's in the
	// fit's fold scores: dropped on the controller side alone, they move.
	joined := 0
	for _, f := range tpot.Fit.Fold {
		joined += f.EngineJoined
	}
	require.Positive(t, joined, "the recording's decode engines read a TPOT histogram the folds join")
	noEngine := controllerV2At(t, q32Recording, 0, func(in *domain.AnalyzerInput) {
		for i := range in.ReplicaMetrics {
			in.ReplicaMetrics[i].TPOTBuckets = nil
		}
	})
	assert.NotEqual(t, tpot.Fit.Fold, noEngine.TPOT.Fitted.Report.Fold, "the engines' histogram dropped on the controller side moves the folds")
}

// The planner's default TTFT recipe, v2nl-line with the KV-deferral hold and
// the remainder spread, fits the same on both sides of the same recording:
// the controller's learner with the planner's slo switches
// (learnreplay.PlannerSwitches: slo.SwitchV2NLLine, slo.SwitchV2KVHold,
// slo.SwitchV2RemainderSpread), the planner's main view with the same
// options. The q32 warm-up is 2.4 h, under the 12 h the spread is calibrated
// on, so both abstain for the same reason after fitting: the fit reports are
// compared, not priced figures; no committed recording is long enough for
// v2nl-line to price. Nor does it hold the router's request-processing
// histogram, so on both sides the remainder spread draws the remainder as
// its line, and says so; TestV2Parity_TheRemainderSpreadReadsTheHistogram
// gives both sides one.
//
// Negative controls: with the controller's switches off the learner fits v2,
// not the planner's v2nl-line; with the variant on and either mode off
// alone, the fit differs from the planner's, so each mode switch reaches it.
func TestV2Parity_TheNLLineRecipeAgreesOnTheRecording(t *testing.T) {
	recipe := nlLineSwitches()
	for _, name := range []string{slo.SwitchV2NLLine, slo.SwitchV2KVHold, slo.SwitchV2RemainderSpread} {
		require.True(t, recipe[name], "the planner's replay runs %s", name)
	}
	ttft, _ := plannerV2With(t, q32Recording, 0, nlLineRecipe)
	got := controllerV2With(t, q32Recording, 0, recipe, nil)
	require.NotNil(t, ttft.Fit, "the planner fitted v2nl-line")
	require.NotNil(t, got.TTFT.Fitted)
	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), ttft.Fit.Model)
	assert.Equal(t, *ttft.Fit, got.TTFT.Fitted.Report, "the v2nl-line fit")
	assert.Equal(t, ttft.Abstained, got.TTFT.Abstained())
	assert.True(t, got.TTFT.Fitted.M.KVHold, "the KV-deferral hold asked for")
	assert.True(t, got.TTFT.Fitted.M.RemainderSpread, "the remainder spread asked for")

	off := controllerV2With(t, q32Recording, 0, tableOffSwitches(), nil)
	require.NotNil(t, off.TTFT.Fitted)
	assert.Equal(t, string(whatif.QueueRankMixture), off.TTFT.Fitted.Report.Model, "switches off: v2, as before")

	assert.Contains(t, ttft.Fit.Assumed, "router remainder drawn as its line", "q32 holds no processing histogram")

	for _, mode := range []string{slo.SwitchV2KVHold, slo.SwitchV2RemainderSpread} {
		oneOff := maps.Clone(recipe)
		oneOff[mode] = false
		fit := controllerV2With(t, q32Recording, 0, oneOff, nil)
		require.NotNil(t, fit.TTFT.Fitted, mode)
		assert.Equal(t, string(whatif.QueueRankMixtureNLLine), fit.TTFT.Fitted.Report.Model, mode)
		assert.NotEqual(t, *ttft.Fit, fit.TTFT.Fitted.Report, "%s off on the controller side alone moves the fit", mode)
	}
}

// nlLineSwitches is the planner's slo switches with the class table off:
// the slo switches' recipe, v2nl-line with both its modes, whatever the
// class (the class table's own parity is class_table_parity_test.go).
func nlLineSwitches() map[string]bool {
	recipe := maps.Clone(learnreplay.PlannerSwitches()[learnreplay.PackageSLO])
	recipe[slo.SwitchClassTable] = false
	return recipe
}

// nlLineRecipe is the planner's default TTFT, v2nl-line with the
// KV-deferral hold and the remainder spread, as the planner's flags set it.
var nlLineRecipe = whatifapi.TTFTModelOptions{Model: string(whatif.QueueRankMixtureNLLine),
	Stratified: whatif.DefaultRankMixtureStratified, KVHold: true, RemainderSpread: true}

// The remainder spread's own input, end to end: a copy of the q32 warm-up
// with a router request-processing histogram on every router reading
// (withProcessingHistogram) fits the same v2nl-line on both sides, and on
// both the spread reads the histogram rather than drawing the remainder as
// its line. The fit still abstains on the 2.4 h window, so the reports are
// compared, not priced figures.
//
// Negative control: the same recording without the histogram fits other
// than with it, on both sides.
func TestV2Parity_TheRemainderSpreadReadsTheHistogram(t *testing.T) {
	recording := withProcessingHistogram(t, q32Recording)
	recipe := nlLineSwitches()
	ttft, _ := plannerV2With(t, recording, 0, nlLineRecipe)
	got := controllerV2With(t, recording, 0, recipe, nil)
	require.NotNil(t, ttft.Fit)
	require.NotNil(t, got.TTFT.Fitted)
	assert.Equal(t, *ttft.Fit, got.TTFT.Fitted.Report, "the v2nl-line fit on the router's processing histogram")
	assert.Equal(t, ttft.Abstained, got.TTFT.Abstained())
	assert.NotContains(t, ttft.Fit.Assumed, "router remainder drawn as its line", "the planner read the histogram")
	assert.NotContains(t, got.TTFT.Fitted.Report.Assumed, "router remainder drawn as its line", "the controller read the histogram")

	plain, _ := plannerV2With(t, q32Recording, 0, nlLineRecipe)
	plainGot := controllerV2With(t, q32Recording, 0, recipe, nil)
	assert.NotEqual(t, *plain.Fit, *ttft.Fit, "the histogram moves the planner's fit")
	assert.NotEqual(t, plainGot.TTFT.Fitted.Report, got.TTFT.Fitted.Report, "the histogram moves the controller's fit")
}

// withProcessingHistogram writes a copy of recording, gzipped, into a test
// directory, with a router request-processing histogram and its mean on
// every router reading, as the collector records them, and returns its
// path. The recording must hold none to begin with.
func withProcessingHistogram(t *testing.T, recording string) string {
	t.Helper()
	raw, err := os.ReadFile(recording)
	require.NoError(t, err)
	b, err := gunzipped(raw)
	require.NoError(t, err)
	require.Zero(t, bytes.Count(b, []byte(`"ProcessingBuckets"`)), "the recording holds no processing histogram")
	anchor := []byte(`"RouterLatency":{"WindowSeconds":300,`)
	n := bytes.Count(b, anchor)
	require.Positive(t, n, "the recording holds router readings")
	with := bytes.ReplaceAll(b, anchor, []byte(`"RouterLatency":{"WindowSeconds":300,`+
		`"ProcessingBuckets":[{"UpperBound":0.01,"Rate":0.1},{"UpperBound":0.025,"Rate":0.4},{"UpperBound":0.05,"Rate":0.75},`+
		`{"UpperBound":0.1,"Rate":0.95},{"UpperBound":0.25,"Rate":1},{"UpperBound":"+Inf","Rate":1}],`+
		`"ProcessingSumRate":0.04,"ProcessingCountRate":1,`))
	require.Equal(t, n, bytes.Count(with, []byte(`"ProcessingBuckets"`)), "every router reading carries one")
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	_, err = zw.Write(with)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	path := filepath.Join(t.TempDir(), filepath.Base(recording))
	require.NoError(t, os.WriteFile(path, out.Bytes(), 0o600))
	return path
}
