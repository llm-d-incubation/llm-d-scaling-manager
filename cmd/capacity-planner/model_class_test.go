package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// withTable sets whatif.ModelByClass to table for the test.
func withTable(t *testing.T, table []whatif.ClassModels) {
	t.Helper()
	require.NoError(t, whatif.ValidateModelTable(table))
	was := whatif.ModelByClass
	whatif.ModelByClass = table
	t.Cleanup(func() { whatif.ModelByClass = was })
}

// pdBoth is a table that earns the P/D class both models.
var pdBoth = []whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd"), TTFT: string(whatif.QueueRankMixtureNLLine),
	TPOT: whatif.TPOTRenewalLognormal, Evidence: "test"}}

// atReplicasQ32 is at-replicas on the q32 P/D warm-up, as JSON.
func atReplicasQ32(t *testing.T, extra ...string) (whatifapi.ReportResponse, map[string]any) {
	t.Helper()
	return atReplicasOn(t, q32Recording, extra...)
}

// atReplicasOn is at-replicas on recording, as JSON.
func atReplicasOn(t *testing.T, recording string, extra ...string) (whatifapi.ReportResponse, map[string]any) {
	t.Helper()
	out, _ := runCmd(t, slices.Concat([]string{"at-replicas", "--recording", recording, "--ttft", "2s@p90", "-o", "json"}, extra)...)
	var r whatifapi.ReportResponse
	require.NoError(t, json.Unmarshal([]byte(out), &r), out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m))
	return r, m
}

// On a class no entry holds (the q32 warm-up rewritten as an aggregated
// fleet; every table entry is P/D), at-replicas prices the classic
// models, and its answer is the one priced before the table, byte for
// byte: no models block, and the same bytes as with both flags =off and
// as with the empty table. Both flags =off on a class the table holds (the
// q32 warm-up itself) are the empty table's bytes too.
func TestModelByClass_UnheldClassIsClassic(t *testing.T) {
	args := []string{"at-replicas", "--recording", aggregatedRecording(t, q32Recording, 1), "--ttft", "2s@p90", "-o", "json"}
	unheld, _ := runCmd(t, args...)
	var r whatifapi.ReportResponse
	require.NoError(t, json.Unmarshal([]byte(unheld), &r), unheld)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(unheld), &m))
	assert.NotContains(t, m, "models", "no latency chose a model: no models block")
	assert.Nil(t, r.TTFTModel)
	assert.Nil(t, r.TPOTModel)

	off, _ := runCmd(t, append(slices.Clone(args), "--"+experimentalTTFTFlag+"=off", "--"+experimentalTPOTFlag+"=off")...)
	assert.Equal(t, unheld, off, "=off answers the bytes an unheld class answers")
	q32 := []string{"at-replicas", "--recording", q32Recording, "--ttft", "2s@p90", "-o", "json"}
	q32Off, _ := runCmd(t, append(slices.Clone(q32), "--"+experimentalTTFTFlag+"=off", "--"+experimentalTPOTFlag+"=off")...)
	withTable(t, nil)
	empty, _ := runCmd(t, args...)
	assert.Equal(t, empty, unheld, "the empty table answers the same bytes")
	q32Empty, _ := runCmd(t, q32...)
	assert.Equal(t, q32Empty, q32Off, "=off on a held class answers the empty table's bytes")

	// One latency chosen shows the block, and the other says why it is
	// classic, naming no model.
	withTable(t, []whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd"), TPOT: whatif.TPOTRenewalLognormal, Evidence: "test"}})
	one, _ := atReplicasQ32(t)
	require.NotNil(t, one.Models)
	assert.Equal(t, "R=pd M=unknown A=unknown B=unknown P=none F=hi T=none N=multi X=unknown L=short", one.Models.TTFT.Class)
	assert.Equal(t, "classic: no TTFT model validated for this class", one.Models.TTFT.Reason)
}

// A class the table earns both models is priced with them, the TTFT variant
// with both its modes, as the flags ask them; an explicit flag overrides
// the table.
func TestModelByClass_EarnedModelsAreTheFlagsRecipe(t *testing.T) {
	withTable(t, pdBoth)
	r, _ := atReplicasQ32(t)
	require.NotNil(t, r.Models)
	assert.Equal(t, "TPOT v2, validated for class cell R=pd (test)", r.Models.TPOT.Reason)
	require.NotNil(t, r.TTFTModel)
	require.NotNil(t, r.TPOTModel)

	asked, _ := atReplicasQ32(t, "--"+experimentalTTFTFlag+"="+experimentalTTFTV2NLLine, "--rank-mixture-kv-hold",
		"--rank-mixture-remainder-spread", "--"+experimentalTPOTFlag+"="+experimentalTPOTV2)
	assert.Equal(t, *asked.TTFTModel, *r.TTFTModel, "the class's TTFT model is the flags' recipe")
	assert.Equal(t, *asked.TPOTModel, *r.TPOTModel, "the class's TPOT model is the flag's")

	off, _ := atReplicasQ32(t, "--"+experimentalTTFTFlag+"=off", "--"+experimentalTPOTFlag+"=off")
	assert.Nil(t, off.TTFTModel, "=off overrides the table")
	assert.Nil(t, off.TPOTModel, "=off overrides the table")
	assert.Nil(t, off.Models, "both classic: no models block")
	ttftOff, _ := atReplicasQ32(t, "--"+experimentalTTFTFlag+"=off")
	require.NotNil(t, ttftOff.Models, "the TPOT model the class earns shows the block")
	assert.Equal(t, "classic, asked", ttftOff.Models.TTFT.Reason)
}

// A model the class earns never removes a figure the classic models
// priced. On the q32 warm-up (a fit window under 12 h) the TTFT variant
// abstains, so every TTFT figure is the classic one, and models.ttft names
// the classic model, with why; the TPOT distribution prices the
// percentiles, so only TPOT figures may move, and none is dropped.
func TestModelByClass_NeverRemovesAClassicFigure(t *testing.T) {
	_, classic := atReplicasQ32(t, "--"+experimentalTTFTFlag+"=off", "--"+experimentalTPOTFlag+"=off")
	withTable(t, pdBoth)
	r, earned := atReplicasQ32(t)
	require.NotNil(t, r.TTFTModel)
	require.NotEmpty(t, r.TTFTModel.Abstained, "the variant abstains on the warm-up")
	assert.Empty(t, r.Models.TTFT.Model, "the model that abstained did not price")
	assert.Equal(t, "classic: v2nl-line abstained ("+r.TTFTModel.Abstained+")", r.Models.TTFT.Reason)
	require.NotNil(t, r.TPOTModel)
	if r.TPOTModel.Abstained == "" {
		assert.Equal(t, whatif.TPOTRenewalLognormal, r.Models.TPOT.Model)
	} else {
		assert.Empty(t, r.Models.TPOT.Model)
	}
	var problems []string
	keptAll(&problems, "", classic, earned)
	assert.Empty(t, problems)
}

// The same holds on the backtest: where the variant abstains on the whole
// backtest, models.ttft names the classic model that priced.
func TestModelByClass_BacktestNamesTheModelThatPriced(t *testing.T) {
	withTable(t, pdBoth)
	r := backtestOf(t, "--recording", q32Recording, "--split", "50%", "--arrival-cv2", "1")
	require.NotNil(t, r.Models)
	require.NotNil(t, r.RankMixture)
	if r.RankMixture.Abstained != "" {
		assert.Empty(t, r.Models.TTFT.Model)
		assert.Equal(t, "classic: v2nl-line abstained ("+r.RankMixture.Abstained+")", r.Models.TTFT.Reason)
	} else {
		assert.Equal(t, string(whatif.QueueRankMixtureNLLine), r.Models.TTFT.Model)
	}
	assert.Contains(t, r.Models.TTFT.Class, "X=same", "one recording split")
}

// Every command reads the class the same way (classSignalsOf, then
// whatif.ClassOf): on an aggregated fleet and on a P/D one, at-replicas,
// day-plan (P/D only), the backtest and serve's inputs name one class. The
// table holds TPOT v2 for both roles, so that every answer carries the
// class in its models block.
func TestModelByClass_OneClassOnEveryCommand(t *testing.T) {
	withTable(t, tpotForBothRoles)
	for name, rec := range map[string]string{"pd": q32Recording, "agg": aggregatedRecording(t, q32Recording, 1)} {
		t.Run(name, func(t *testing.T) {
			at, _ := atReplicasOn(t, rec)
			require.NotNil(t, at.Models)
			class := at.Models.TTFT.Class
			assert.True(t, strings.HasPrefix(class, "R="+name+" "), class)
			for _, a := range whatif.ClassAxes {
				assert.Equal(t, !slices.Contains(whatif.OutcomeClassAxes, a), strings.Contains(class, a+"="), "%s in %s", a, class)
			}

			dayPlan := []string{"day-plan", "--recording", rec, "--ttft", "2s@p90", "-o", "json"}
			if name == "agg" {
				// A day plan sizes a P/D fleet only: it refuses this one.
				assert.Contains(t, lastError(t, dayPlan...), "no prefill variant")
			} else {
				out, _ := runCmd(t, dayPlan...)
				var plan whatifapi.DayPlanResponse
				require.NoError(t, json.Unmarshal([]byte(out), &plan), out)
				require.NotNil(t, plan.Models)
				assert.Equal(t, class, plan.Models.TTFT.Class, "day-plan")
			}

			code, body := apiPost(t, servedOne(t, rec), "/v1/inputs", whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{
				Kind: whatifapi.SourceRecording, Name: "run.jsonl.gz"}})
			require.Equal(t, 200, code, "%s", body)
			var in whatifapi.InputsResponse
			require.NoError(t, json.Unmarshal(body, &in))
			require.NotNil(t, in.Models)
			assert.Equal(t, class, in.Models.TTFT.Class, "serve")

			bt := backtestOf(t, "--recording", rec, "--split", "50%", "--arrival-cv2", "1")
			require.NotNil(t, bt.Models)
			assert.Equal(t, strings.Replace(class, "X=unknown", "X=same", 1), bt.Models.TTFT.Class, "backtest")
		})
	}
}

// tpotForBothRoles is a table that earns TPOT v2 for an aggregated fleet
// and a P/D one.
var tpotForBothRoles = []whatif.ClassModels{
	{Cell: whatif.MustClassCell("R=pd"), TPOT: whatif.TPOTRenewalLognormal, Evidence: "test"},
	{Cell: whatif.MustClassCell("R=agg"), TPOT: whatif.TPOTRenewalLognormal, Evidence: "test"},
}

// serve --experimental-ttft=off and --experimental-tpot=off price the
// classic models over the table, as the other commands' flags do, and a
// request's ttftModel and tpotModel "off" do the same.
func TestModelByClass_ServeOffOverridesTheTable(t *testing.T) {
	withTable(t, pdBoth)
	inputs := func(t *testing.T, args []string, ttft, tpot string) whatifapi.InputsResponse {
		t.Helper()
		fs := newFlags("serve", io.Discard)
		var f serveFlags
		fs.Var(experimentalTTFTValue{switches: &f.experimentalTTFT, v2: &f.rankMixtureTTFT, nlLine: &f.rankMixtureNLLine}, experimentalTTFTFlag, "")
		fs.StringVar(&f.experimentalTPOT, experimentalTPOTFlag, "", "")
		require.NoError(t, fs.Parse(args))
		f.recordings, f.listen, f.auth, f.noSelfCheck = q32Dir, net.JoinHostPort("127.0.0.1", "0"), whatifapi.AuthNone, true
		h, err := f.handler(fs, io.Discard)
		require.NoError(t, err)
		code, body := loopbackPost(t, h, "/v1/inputs", whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording,
			Name: "warmup.jsonl.gz"}, TTFTModel: ttft, TPOTModel: tpot})
		require.Equal(t, 200, code, "%s", body)
		var in whatifapi.InputsResponse
		require.NoError(t, json.Unmarshal(body, &in))
		return in
	}
	earned := inputs(t, nil, "", "")
	require.NotNil(t, earned.Models)
	assert.False(t, earned.Models.TTFT.Asked)
	assert.NotNil(t, earned.TTFTModel, "the table's model is fitted")
	assert.NotNil(t, earned.TPOTModel, "the table's model is fitted")

	for name, in := range map[string]whatifapi.InputsResponse{
		"serve =off":  inputs(t, []string{"--" + experimentalTTFTFlag + "=off", "--" + experimentalTPOTFlag + "=off"}, "", ""),
		"request off": inputs(t, nil, whatif.ModelOff, whatif.ModelOff),
	} {
		assert.Nil(t, in.Models, "%s: both classic, no models block", name)
		assert.Nil(t, in.TTFTModel, name)
		assert.Nil(t, in.TPOTModel, name)
	}
}

// Every model the table may hold (whatif.ValidateModelTable) is one the
// commands price: the TTFT variant is the one the flags price with both
// its modes, and each TPOT model has a flag that asks for it.
func TestModelByClass_TableIsValid(t *testing.T) {
	require.NoError(t, whatif.ValidateModelTable(whatif.ModelByClass))
	for _, e := range whatif.ModelByClass {
		on, _, modes := byClassTTFT(whatifapi.ModelSelections{TTFT: whatif.ModelSelection{Model: e.TTFT, NoModes: e.TTFTNoModes}})
		assert.False(t, e.TTFTNoModes && modes, "%s: priced without its modes", e.Cell)
		assert.True(t, e.TTFT == "" || e.TTFT == whatif.ModelOff || on, "%s: TTFT %q", e.Cell, e.TTFT)
	}
	for m, wantNL := range map[whatif.QueueModel]bool{whatif.QueueRankMixtureNLLine: true, whatif.QueueRankMixture: false} {
		require.NoError(t, whatif.ValidateModelTable([]whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd"), TTFT: string(m), Evidence: "x"}}))
		on, nl, _ := byClassTTFT(whatifapi.ModelSelections{TTFT: whatif.ModelSelection{Model: string(m)}})
		assert.True(t, on, "%s: the commands price it", m)
		assert.Equal(t, wantNL, nl, "%s: the variant takes its modes, v2 is priced as shipped", m)
	}
	for _, m := range []string{whatif.TPOTRenewalLognormal, whatif.TPOTPerLengthMixture} {
		require.NoError(t, whatif.ValidateModelTable([]whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd"), TPOT: m, Evidence: "x"}}))
		got, err := experimentalTPOTOf(tpotFlagOf(m))
		require.NoError(t, err)
		assert.Equal(t, m, got, "--%s=%s asks for %s", experimentalTPOTFlag, tpotFlagOf(m), m)
	}
	require.Error(t, whatif.ValidateModelTable([]whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd"), TTFT: "rank-mixture-v3",
		Evidence: "x"}}), "a model no command prices")
}

// modelKeys are the keys that name or note the models: the earned answer
// adds or rewords them by design.
var modelKeys = map[string]bool{"models": true, "ttftModel": true, "tpotModel": true, "assumed": true, "notes": true,
	"flags": true, "label": true, "notValidated": true}

// keptAll records in problems every figure of a that b drops, and every
// TTFT number b moves.
func keptAll(problems *[]string, path string, a, b any) {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			*problems = append(*problems, path+": not an object")
			return
		}
		for k, x := range av {
			if modelKeys[k] || x == nil {
				continue
			}
			y, ok := bv[k]
			if !ok || y == nil {
				*problems = append(*problems, path+"."+k+": removed")
				continue
			}
			keptAll(problems, path+"."+k, x, y)
		}
	case []any:
		bv, ok := b.([]any)
		if !ok || len(bv) < len(av) {
			*problems = append(*problems, path+": fewer entries")
			return
		}
		for i := range av {
			keptAll(problems, fmt.Sprintf("%s[%d]", path, i), av[i], bv[i])
		}
	case float64:
		p := strings.ToLower(path)
		if strings.Contains(p, "ttft") && !strings.Contains(p, "tpot") && b != a {
			*problems = append(*problems, fmt.Sprintf("%s: TTFT moved %v -> %v", path, a, b))
		}
	}
}
