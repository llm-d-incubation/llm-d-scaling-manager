package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The class table in the controller (slo.SwitchClassTable, issue #169):
// for the same recording, the slo analyzer's v2 learners, replayed with the
// planner's slo switches (learnreplay.PlannerSwitches, the table on), pick
// the model the planner's /v1/inputs picks for the class, through the same
// chain, and give the same figures.
//
// What is compared, and how:
//
//   - the pick, byte for byte: each latency's model, its provisional mark,
//     its modes, and the reason in the planner's words; and the class on
//     the axes the controller reads (whatif.RoleClassAxes);
//   - the TTFT figures, byte for byte as JSON: the fit as /v1/inputs
//     carries it (whatif.RankMixtureReport), why it abstained, the model it
//     fell from and why, and, where it prices, the held-out score (within,
//     low, steps and the median ratio, each a priced figure) and the
//     highest load measured;
//   - the TPOT figures, byte for byte: the fit, why it abstained, and where
//     it prices its p90 and p95 ratios.
//
// float64 figures are compared exactly: the planner's pass through JSON and
// back, and Go writes the shortest form that reads back to the same bits.

// classTableRecipe is the planner's slo switches, the class table on: what
// the controller runs with in each case.
func classTableRecipe(t *testing.T) map[string]bool {
	t.Helper()
	recipe := maps.Clone(learnreplay.PlannerSwitches()[learnreplay.PackageSLO])
	require.True(t, recipe[slo.SwitchClassTable], "the planner's replay runs the class table")
	return recipe
}

// modelRef is one model of a recording, "" and "" for its only one.
type modelRef struct{ namespace, model string }

// String is the model as a recording names it.
func (m modelRef) String() string { return m.namespace + "/" + m.model }

// plannerInputs is /v1/inputs on m of recording, at its last cycle; the
// body too, where it refused.
func plannerInputs(t *testing.T, recording string, m modelRef) (whatifapi.InputsResponse, string, bool) {
	t.Helper()
	// A recording source takes no namespace: the model's name alone, which
	// every golden holds once.
	code, body := apiPost(t, servedOne(t, recording), "/v1/inputs", whatifapi.InputsRequest{Model: m.model,
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "run.jsonl.gz"}})
	if code != 200 {
		return whatifapi.InputsResponse{}, string(body), false
	}
	var in whatifapi.InputsResponse
	require.NoError(t, json.Unmarshal(body, &in))
	return in, "", true
}

// modelsNamed is the models a refusal of a recording with several names
// ("the recording holds ns-01/model-01, ns-01/model-02; name one"); nil for
// any other refusal.
func modelsNamed(refusal string) []modelRef {
	_, rest, ok := strings.Cut(refusal, "the recording holds ")
	if !ok {
		return nil
	}
	list, _, ok := strings.Cut(rest, "; name one")
	if !ok {
		return nil
	}
	var out []modelRef
	for _, name := range strings.Split(list, ", ") {
		if ns, model, ok := strings.Cut(name, "/"); ok {
			out = append(out, modelRef{namespace: ns, model: model})
		}
	}
	return out
}

// controllerFit is the slo analyzer's v2 learners refitted at m's last
// cycle of the recording with switches.
func controllerFit(t *testing.T, recording string, m modelRef, switches map[string]bool) (slo.ModelFit, bool) {
	t.Helper()
	raw, err := os.ReadFile(recording)
	require.NoError(t, err)
	b, err := gunzipped(raw)
	require.NoError(t, err)
	fit, err := learnreplay.ModelV2At(context.Background(), learnreplay.BytesSource(b),
		learnreplay.StateQuery{Namespace: m.namespace, ModelID: m.model}, switches, nil)
	if err != nil {
		t.Logf("the replay refused %s: %v", recording, err)
		return slo.ModelFit{}, false
	}
	return fit, true
}

// jsonOf is v as JSON.
func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// classOn is c's axes of whatif.RoleClassAxes, as the class string names
// them.
func classOn(c string) string {
	var keep []string
	for _, term := range strings.Fields(c) {
		for _, a := range whatif.RoleClassAxes {
			if strings.HasPrefix(term, a+"=") {
				keep = append(keep, term)
			}
		}
	}
	return strings.Join(keep, " ")
}

// pickOf is a selection with its class cut to the controller's axes.
func pickOf(s whatif.ModelSelection) whatif.ModelSelection {
	s.Class = classOn(s.Class)
	return s
}

// assertClassTableParity holds the controller's pick and figures on m of
// recording to the planner's /v1/inputs answer in, and returns the
// planner's models block (nil where both latencies are classic).
func assertClassTableParity(t *testing.T, recording string, m modelRef, in whatifapi.InputsResponse) *whatifapi.ModelSelections {
	t.Helper()
	got, ok := controllerFit(t, recording, m, classTableRecipe(t))
	require.True(t, ok, "the planner reads the recording, so the replay must")

	if in.Models == nil {
		// Both latencies classic: the planner shows no models block, and
		// the controller fits no v2 model.
		assert.Empty(t, got.TTFTModel.Model, "classic TTFT: %s", got.TTFTModel.Reason)
		assert.Empty(t, got.TPOTModel.Model, "classic TPOT: %s", got.TPOTModel.Reason)
		assert.True(t, strings.HasPrefix(got.TTFTModel.Reason, "classic: "), got.TTFTModel.Reason)
		assert.Nil(t, in.TTFTModel, "the planner fitted no TTFT model")
		return nil
	}
	assert.Equal(t, pickOf(in.Models.TTFT), pickOf(got.TTFTModel), "the TTFT pick")
	assert.Equal(t, pickOf(in.Models.TPOT), pickOf(got.TPOTModel), "the TPOT pick")
	assert.Equal(t, classOn(in.Models.TTFT.Class), classOn(got.Class.String()), "the class on R, N and L")

	if in.TTFTModel != nil {
		require.NotNil(t, got.TTFT.Fitted)
		assert.Equal(t, in.TTFTModel.Abstained, got.TTFT.Abstained())
		if in.TTFTModel.Fit == nil {
			// The planner abstained before fitting (a source with no
			// per-rank series): the abstention is the figure compared.
			require.NotEmpty(t, in.TTFTModel.Abstained)
			t.Logf("TTFT abstained before a fit: %s", in.TTFTModel.Abstained)
		} else {
			assert.Equal(t, jsonOf(t, in.TTFTModel.Fit), jsonOf(t, got.TTFT.Fitted.Report), "the TTFT fit")
		}
		if in.TTFTModel.Abstained == "" {
			require.NotNil(t, in.TTFTModel.HeldOut, "a priced TTFT is scored")
			h := got.TTFT.HeldOut
			assert.Equal(t, [3]int{in.TTFTModel.HeldOut.Within, in.TTFTModel.HeldOut.Low, in.TTFTModel.HeldOut.Steps},
				[3]int{h.Within, h.Low, h.Steps}, "the held-out counts")
			assert.Equal(t, in.TTFTModel.HeldOut.MedianRatio, h.MedianRatio, "the held-out median ratio")
			require.NotNil(t, in.TTFTModel.MeasuredUpTo)
			assert.Equal(t, *in.TTFTModel.MeasuredUpTo, got.TTFT.Top, "the highest load measured")
		}
	} else {
		assert.Empty(t, in.Models.TTFT.Model)
	}
	if in.TPOTModel != nil {
		require.NotNil(t, got.TPOT.Fitted)
		require.NotNil(t, in.TPOTModel.Fit)
		assert.Equal(t, jsonOf(t, in.TPOTModel.Fit), jsonOf(t, got.TPOT.Fitted.Report), "the TPOT fit")
		assert.Equal(t, in.TPOTModel.Abstained, got.TPOT.Abstained)
		if in.TPOTModel.Abstained == "" {
			require.NotNil(t, in.TPOTModel.P90Ratio)
			require.NotNil(t, in.TPOTModel.P95Ratio)
			assert.Equal(t, *in.TPOTModel.P90Ratio, got.TPOT.Ratio(0.9), "the TPOT p90 ratio")
			assert.Equal(t, *in.TPOTModel.P95Ratio, got.TPOT.Ratio(0.95), "the TPOT p95 ratio")
		}
	}
	return in.Models
}

// The table's two provisional P/D entries and its classic rest, on both
// sides:
//
//   - short: the q32 warm-up (a P/D window of 2 h 25 m) is R=pd,L=short:
//     v2nl-line without its modes, which abstains on both sides, and the
//     classic TPOT;
//   - long: the warm-up stretched five times (12 h 5 m, inside the
//     controller's 13 h window, over the 12 h of L=long) is R=pd,L=long:
//     v2 first, which abstains, then v2nl-line without its modes in its
//     place, which abstains too, so the classic figure prices; and TPOT v2,
//     which prices, so its p90 and p95 ratios are compared;
//   - long-first-nl-line: the same long class under a test table whose
//     long entry takes v2nl-line without its modes first, with no chain.
//
// No committed recording is one where a v2 TTFT model prices (v2 or
// v2nl-line): on each one here the model the table chose abstains on both
// sides for the same reason, and the TTFT fits are compared byte for byte
// up to it. The pricing path is held by the slo unit tests, on stubbed fits.
//
// Negative control: with the switch off the controller fits the slo
// switches' recipe (v2nl-line with both its modes), not the table's pick,
// so its fit differs from the planner's on the short case.
func TestClassTableParity_PDWindows(t *testing.T) {
	long := stretchedRecording(t, q32Recording, 5)
	run := func(t *testing.T, recording string) *whatifapi.ModelSelections {
		t.Helper()
		in, refused, ok := plannerInputs(t, recording, modelRef{})
		require.True(t, ok, refused)
		m := assertClassTableParity(t, recording, modelRef{}, in)
		require.NotNil(t, m)
		t.Logf("TTFT: %s | TPOT: %s", m.TTFT.Reason, m.TPOT.Reason)
		return m
	}
	t.Run("short", func(t *testing.T) {
		m := run(t, q32Recording)
		assert.Contains(t, m.TTFT.Class, "L=short")
	})
	t.Run("long", func(t *testing.T) {
		m := run(t, long)
		assert.Contains(t, m.TTFT.Class, "L=long")
		assert.Contains(t, m.TTFT.Reason, "v2 abstained (", "v2 was fitted first, and abstained")
		assert.Equal(t, whatif.TPOTRenewalLognormal, m.TPOT.Model, "TPOT v2 prices")
	})
	t.Run("long-first-nl-line", func(t *testing.T) {
		withTable(t, []whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd,L=long"), TTFT: string(whatif.QueueRankMixtureNLLine),
			TTFTNoModes: true, TPOT: whatif.TPOTRenewalLognormal, Provisional: true, Evidence: whatif.ProvisionalPrefix + " test"}})
		m := run(t, long)
		assert.NotContains(t, m.TTFT.Reason, "v2 abstained (", "no chain in the test's entry")
	})

	off := maps.Clone(classTableRecipe(t))
	off[slo.SwitchClassTable] = false
	in, refused, ok := plannerInputs(t, q32Recording, modelRef{})
	require.True(t, ok, refused)
	got, ok := controllerFit(t, q32Recording, modelRef{}, off)
	require.True(t, ok)
	require.NotNil(t, in.TTFTModel)
	require.NotNil(t, got.TTFT.Fitted)
	assert.Empty(t, got.TTFTModel.Reason, "off: no pick")
	assert.True(t, got.TTFT.Fitted.M.KVHold, "off: the slo switches' recipe, with its modes")
	assert.NotEqual(t, jsonOf(t, in.TTFTModel.Fit), jsonOf(t, got.TTFT.Fitted.Report), "off: not the planner's pick")
}

// Every model of every learnreplay golden recording the planner reads: the
// controller picks what the planner picks, each class classic where the
// table holds none. A recording of several models is read model by model.
func TestClassTableParity_Goldens(t *testing.T) {
	recs, err := filepath.Glob("../../internal/engines/analyzers/learnreplay/testdata/goldens/*/recording.jsonl.gz")
	require.NoError(t, err)
	require.NotEmpty(t, recs)
	compared, refused := 0, 0
	for _, rec := range recs {
		name := filepath.Base(filepath.Dir(rec))
		models := []modelRef{{}}
		if _, why, ok := plannerInputs(t, rec, modelRef{}); !ok {
			models = modelsNamed(why)
			if models == nil {
				t.Logf("%s: the planner refuses it: %s", name, why)
				refused++
				continue
			}
		}
		for _, m := range models {
			t.Run(name+"/"+m.String(), func(t *testing.T) {
				in, why, ok := plannerInputs(t, rec, m)
				if !ok {
					t.Logf("the planner refuses %s: %s", m, why)
					refused++
					return
				}
				got := assertClassTableParity(t, rec, m, in)
				compared++
				if got != nil {
					t.Logf("%s: TTFT %s | TPOT %s", got.TTFT.Class, got.TTFT.Reason, got.TPOT.Reason)
				}
			})
		}
	}
	t.Logf("%d models compared on %d goldens, %d refused by the planner", compared, len(recs), refused)
	// 20 models compared when this was written; the rest the planner
	// refuses (a model with several decode variants, which a plan prices
	// one of). Fewer is coverage lost, not a pass.
	assert.GreaterOrEqual(t, compared, 20, "the goldens both sides read")
}
