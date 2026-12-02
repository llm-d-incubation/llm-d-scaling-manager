package whatif

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/balance"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// pdSignals is a P/D fleet of two prefill pods, its engine dense with full
// attention, fitted on a day.
func pdSignals() ClassSignals {
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	return ClassSignals{PrefillRole: true, DecodeRole: domain.RoleDecode, PrefillPods: 2, DecodePods: 4, MoE: capacity.MoEDense,
		Attention: capacity.AttentionFull, StepBudgetBinding: "does-not-bind", RouterPolicy: balance.PolicyCacheAware,
		FloorSeconds: 0.008, LineTier: itl.TierPinnedB, From: from, To: from.Add(24 * time.Hour)}
}

// The table holds two provisional entries. A P/D fleet fitted on a day
// takes v2 as shipped, with v2nl-line without its modes behind it, and
// TPOT v2; a P/D fleet on a short lab window takes v2nl-line without its
// modes and the classic TPOT model; an aggregated fleet stays classic.
// Each says its entry is provisional and why.
func TestModelByClass_TheProvisionalEntry(t *testing.T) {
	require.NoError(t, ValidateModelTable(ModelByClass))
	require.Len(t, ModelByClass, 2)
	e := ModelByClass[0]
	assert.Equal(t, "R=pd,L=long", e.Cell.String())
	assert.True(t, e.Provisional)
	why := "provisional: DEV evidence, not a scored verdict (A4.1 part 1: cross-day TTFT mean median 1.06, 93% within 20%; " +
		"TPOT p90 2 against 317 certain misses)"
	assert.Equal(t, why, e.Evidence)

	day := pdSignals()
	require.Equal(t, 24*time.Hour, day.To.Sub(day.From))
	ttft, tpot := SelectModels(ClassOf(day), "", "", ModelByClass)
	assert.Equal(t, string(QueueRankMixture), ttft.Model)
	assert.True(t, ttft.Provisional)
	assert.False(t, ttft.NoModes)
	assert.Equal(t, string(QueueRankMixtureNLLine), ttft.Fallback, "v2nl-line is behind v2")
	assert.Equal(t, "v2 for class cell R=pd,L=long ("+why+")", ttft.Reason)
	assert.Equal(t, TPOTRenewalLognormal, tpot.Model)
	assert.True(t, tpot.Provisional)
	assert.Equal(t, "TPOT v2 for class cell R=pd,L=long ("+TPOTClientCV+")", tpot.Reason)

	lab := pdSignals()
	lab.To = lab.From.Add(3 * time.Hour)
	short := "provisional: DEV evidence. v2 abstains on short windows; v2nl-line without modes covers them (production " +
		"cross-day mean within 20% on 72% against v2's 93%, so v2 is first where it prices)."
	assert.Equal(t, short, ModelByClass[1].Evidence)
	lt, lp := SelectModels(ClassOf(lab), "", "", ModelByClass)
	assert.Equal(t, string(QueueRankMixtureNLLine), lt.Model, "a short window takes v2nl-line")
	assert.True(t, lt.NoModes, "without its modes")
	assert.True(t, lt.Provisional)
	assert.Empty(t, lt.Fallback)
	assert.Equal(t, "v2nl-line without modes for class cell R=pd,L=short ("+short+")", lt.Reason)
	assert.Empty(t, lp.Model, "the short entry holds no TPOT verdict")
	assert.Equal(t, "classic: no TPOT model validated for this class", lp.Reason)

	agg := pdSignals()
	agg.PrefillRole, agg.DecodeRole = false, domain.RoleBoth
	at, ap := SelectModels(ClassOf(agg), "", "", ModelByClass)
	assert.Empty(t, at.Model)
	assert.Empty(t, ap.Model)
	assert.False(t, at.Provisional || ap.Provisional)
	assert.Equal(t, "classic: no TTFT model validated for this class", at.Reason)

	a := lt.Abstained("too few steps")
	assert.False(t, a.Provisional || a.NoModes, "an abstained model did not price")
	assert.Equal(t, "classic: v2nl-line without modes abstained (too few steps)", a.Reason)
}

// The long entry's chain: v2, then v2nl-line without its modes where v2
// abstains, then the classic model (and its band) where that abstains too.
// A model with no fallback goes straight to the classic one.
func TestModelSelection_FellBack(t *testing.T) {
	ttft, _ := SelectModels(ClassOf(pdSignals()), "", "", ModelByClass)
	fell := ttft.FellBack("a0 negative", "")
	assert.Equal(t, string(QueueRankMixtureNLLine), fell.Model, "the fallback priced")
	assert.True(t, fell.NoModes)
	assert.True(t, fell.Provisional)
	assert.Empty(t, fell.Fallback)
	assert.Equal(t, "v2nl-line without modes, after v2 abstained (a0 negative); "+ttft.Reason, fell.Reason)

	both := ttft.FellBack("a0 negative", "too few steps")
	assert.Empty(t, both.Model, "the classic model priced")
	assert.False(t, both.Provisional || both.NoModes)
	assert.Equal(t, "classic: v2 abstained (a0 negative); v2nl-line without modes abstained (too few steps)", both.Reason)

	plain := ttft
	plain.Fallback = ""
	assert.Equal(t, plain.Abstained("a0 negative"), plain.FellBack("a0 negative", ""), "no fallback: classic")

	for _, bad := range []ClassModels{
		{Cell: MustClassCell("R=pd"), TTFT: string(QueueRankMixture), TTFTNoModes: true, Evidence: "x"},
		{Cell: MustClassCell("R=pd"), TTFT: string(QueueRankMixture), TTFTFallback: string(QueueRankMixture), Evidence: "x"},
		{Cell: MustClassCell("R=pd"), TPOT: TPOTRenewalLognormal, TTFTFallback: string(QueueRankMixtureNLLine), Evidence: "x"},
	} {
		assert.Error(t, ValidateModelTable([]ClassModels{bad}), "%+v", bad)
	}
}

// The axes and their values are the study classifier's columns (its AXES
// and the value sets its detectors write), then L, its derived fit window.
func TestClassAxes_AreTheClassifiers(t *testing.T) {
	assert.Equal(t, []string{"R", "M", "A", "B", "P", "V", "F", "G", "W", "T", "N", "X", "L"}, ClassAxes)
	assert.Equal(t, map[string][]string{
		"R": {"pd", "agg", "decode-only", "unknown"},
		"M": {"dense", "moe-tp", "moe-ep", "unknown"},
		"A": {"full", "mla", "sliding-window", "hybrid", "unknown"},
		"B": {"binds", "does-not-bind", "unknown"},
		"P": {"both", "cache", "load", "none", "unknown"},
		"V": {"learned", "lb-queued", "lb-never", "U"},
		"F": {"hi", "lo", "none"},
		"G": {"high", "low", "unread"},
		"W": {"spread", "no-spread", "thin", "error"},
		"T": {"tier", "none"},
		"N": {"multi", "single", "unknown"},
		"X": {"transfer", "same", "unknown"},
		"L": {"long", "short", "unknown"},
	}, ClassAxisValues)
	assert.Equal(t, []string{"V", "G", "W"}, OutcomeClassAxes)
	c := ClassOf(pdSignals())
	for _, a := range ClassAxes {
		_, ok := c[a]
		assert.Equal(t, !slices.Contains(OutcomeClassAxes, a), ok, "ClassOf reads %s exactly where it is not an outcome", a)
		if ok {
			assert.Contains(t, ClassAxisValues[a], c[a], "axis %s", a)
		}
	}
}

// Every cell the study gives a verdict on (each value of each column, the
// crossed R=pd,L=long and R=pd,L=short) parses into a key, prints back as
// the study names it, and, as the table's one entry, resolves for a fleet
// of that class. A cell on an outcome axis parses but is refused by the
// table: no fleet is in it before it is priced.
func TestParseClassCell_EveryStudyCellResolves(t *testing.T) {
	cells := []string{"R=pd,L=long", "R=pd,L=short"}
	for _, a := range ClassAxes {
		for _, v := range ClassAxisValues[a] {
			cells = append(cells, a+"="+v)
		}
	}
	for _, name := range cells {
		k, err := ParseClassCell(name)
		require.NoError(t, err, name)
		assert.Equal(t, name, k.String())
		table := []ClassModels{{Cell: k, TTFT: string(QueueRankMixtureNLLine), Evidence: "A4 " + name}}
		if slices.Contains(OutcomeClassAxes, k[0].Axis) {
			assert.ErrorContains(t, ValidateModelTable(table), "cannot choose the model", name)
			continue
		}
		require.NoError(t, ValidateModelTable(table), name)
		in := ModelClass{}
		for _, term := range k {
			in[term.Axis] = term.Value
		}
		ttft, _ := SelectModels(in, "", "", table)
		assert.Equal(t, string(QueueRankMixtureNLLine), ttft.Model, name)
		assert.Equal(t, "v2nl-line, validated for class cell "+name+" (A4 "+name+")", ttft.Reason)
		out := ModelClass{}
		for _, term := range k {
			out[term.Axis] = ClassAxisValues[term.Axis][(slices.Index(ClassAxisValues[term.Axis], term.Value)+1)%len(ClassAxisValues[term.Axis])]
		}
		ttft, _ = SelectModels(out, "", "", table)
		assert.Empty(t, ttft.Model, "%s: a fleet outside the cell is classic", name)
	}
	k, err := ParseClassCell(" L=long , R=pd ")
	require.NoError(t, err)
	assert.Equal(t, "R=pd,L=long", k.String(), "the terms are kept in the axes' order")
	for _, bad := range []string{"", "R", "R=", "Q=pd", "R=both", "R=pd,R=agg", "R=pd;L=long"} {
		_, err := ParseClassCell(bad)
		assert.Error(t, err, bad)
	}
}

// The most specific cell wins, latency by latency; of two as specific, the
// one first in the table; an entry =off is a "not better" verdict inside a
// better cell.
func TestSelectModels_MostSpecificCell(t *testing.T) {
	table := []ClassModels{
		{Cell: MustClassCell("R=pd"), TTFT: string(QueueRankMixtureNLLine), TPOT: TPOTRenewalLognormal, Evidence: "pd"},
		{Cell: MustClassCell("R=pd,L=short"), TTFT: ModelOff, Evidence: "pd short"},
		{Cell: MustClassCell("M=dense,N=multi"), TPOT: TPOTPerLengthMixture, Evidence: "dense multi"},
		{Cell: MustClassCell("M=dense,L=long"), TPOT: ModelOff, Evidence: "dense long"},
	}
	require.NoError(t, ValidateModelTable(table))
	long := ClassOf(pdSignals())
	ttft, tpot := SelectModels(long, "", "", table)
	assert.Equal(t, string(QueueRankMixtureNLLine), ttft.Model)
	assert.Equal(t, "v2nl-line, validated for class cell R=pd (pd)", ttft.Reason)
	assert.Equal(t, TPOTPerLengthMixture, tpot.Model, "two terms over one; of two with two, the first")
	assert.Equal(t, "TPOT v2-mix, validated for class cell M=dense,N=multi (dense multi)", tpot.Reason)

	s := pdSignals()
	s.To = s.From.Add(2 * time.Hour)
	ttft, _ = SelectModels(ClassOf(s), "", "", table)
	assert.Empty(t, ttft.Model)
	assert.Equal(t, "classic: no TTFT model better on class cell R=pd,L=short (pd short)", ttft.Reason)
}

// An asked model, =off included, overrides the table.
func TestSelectModels_Asked(t *testing.T) {
	table := []ClassModels{{Cell: MustClassCell("R=pd"), TTFT: string(QueueRankMixtureNLLine), TPOT: TPOTRenewalLognormal, Evidence: "pd"}}
	ttft, tpot := SelectModels(ClassOf(pdSignals()), ModelOff, TPOTPerLengthMixture, table)
	assert.True(t, ttft.Asked)
	assert.Empty(t, ttft.Model)
	assert.Equal(t, "classic, asked", ttft.Reason)
	assert.True(t, tpot.Asked)
	assert.Equal(t, TPOTPerLengthMixture, tpot.Model)
}

// Each axis is read as the study's classifier reads it.
func TestClassOf_ReadsTheClassifiersSignals(t *testing.T) {
	s := pdSignals()
	assert.Equal(t, "R=pd M=dense A=full B=does-not-bind P=cache F=hi T=none N=multi X=unknown L=long", ClassOf(s).String())

	axis := func(a string, edit func(*ClassSignals)) string {
		s := pdSignals()
		edit(&s)
		return ClassOf(s)[a]
	}
	assert.Equal(t, "agg", axis("R", func(s *ClassSignals) { s.PrefillPods = 0 }), "a prefill role that served no pod")
	assert.Equal(t, "pd", axis("R", func(s *ClassSignals) { s.PrefillPods = -1 }), "pods not read")
	assert.Equal(t, "agg", axis("R", func(s *ClassSignals) { s.PrefillRole, s.DecodeRole = false, domain.RoleBoth }))
	assert.Equal(t, "agg", axis("R", func(s *ClassSignals) { s.PrefillRole, s.DecodeRole = false, "" }))
	assert.Equal(t, "decode-only", axis("R", func(s *ClassSignals) { s.PrefillRole = false }))
	assert.Equal(t, "single", axis("N", func(s *ClassSignals) { s.PrefillPods = 1 }))
	assert.Equal(t, "multi", axis("N", func(s *ClassSignals) { s.PrefillPods = 0 }), "aggregated: the decode pods")
	assert.Equal(t, "unknown", axis("N", func(s *ClassSignals) { s.PrefillPods, s.DecodePods = 0, -1 }))
	assert.Equal(t, "moe-ep", axis("M", func(s *ClassSignals) { s.MoE = capacity.MoEExpertParallel }))
	assert.Equal(t, "moe-tp", axis("M", func(s *ClassSignals) { s.MoE = capacity.MoETensorParallel }))
	assert.Equal(t, "unknown", axis("M", func(s *ClassSignals) { s.MoE = capacity.MoEUnknown }))
	assert.Equal(t, "unknown", axis("A", func(s *ClassSignals) { s.Attention = capacity.AttentionUnknown }))
	assert.Equal(t, "unknown", axis("B", func(s *ClassSignals) { s.StepBudgetBinding = "" }))
	assert.Equal(t, "both", axis("P", func(s *ClassSignals) { s.RouterPolicy = balance.PolicyCacheAndLoadAware }))
	assert.Equal(t, "load", axis("P", func(s *ClassSignals) { s.RouterPolicy = balance.PolicyLoadAwareCacheNotDetected }))
	assert.Equal(t, "none", axis("P", func(s *ClassSignals) { s.RouterPolicy = balance.PolicyNotDetected }))
	assert.Equal(t, "unknown", axis("P", func(s *ClassSignals) { s.RouterPolicy = balance.PolicyNeither }), "as the classifier reads it")
	assert.Equal(t, "lo", axis("F", func(s *ClassSignals) { s.FloorSeconds = 0.004 }))
	assert.Equal(t, "none", axis("F", func(s *ClassSignals) { s.FloorSeconds, s.LineB = 0, 0.009 }), "a pinned line's B is not a floor")
	assert.Equal(t, "hi", axis("F", func(s *ClassSignals) { s.FloorSeconds, s.LineTier, s.LineB = 0, "ols", 0.009 }), "an unpinned line's own B")
	assert.Equal(t, "tier", axis("T", func(s *ClassSignals) { s.TierLoad = true }))
	assert.Equal(t, "short", axis("L", func(s *ClassSignals) { s.To = s.From.Add(ClassLongFitWindow - time.Second) }))
	assert.Equal(t, "long", axis("L", func(s *ClassSignals) { s.To = s.From.Add(ClassLongFitWindow) }))

	fit := pdSignals()
	fit.To = fit.From.Add(3 * time.Hour)
	test := pdSignals()
	c := ClassOfBacktest(fit, test, true)
	assert.Equal(t, "short", c["L"], "L is the fit's window")
	assert.Equal(t, "same", c["X"], "one source split")
	assert.Equal(t, "same", ClassOfBacktest(fit, test, false)["X"])
	test.PrefillPods = 4
	assert.Equal(t, "transfer", ClassOfBacktest(fit, test, false)["X"])
	test.PrefillPods, test.DecodePods = 0, -1
	assert.Equal(t, "unknown", ClassOfBacktest(fit, test, false)["X"])

	assert.Equal(t, 2.0, MedianPods([]int{-1, 1, 3, 2}))
	assert.Equal(t, 1.5, MedianPods([]int{1, 2}))
	assert.Equal(t, -1.0, MedianPods([]int{-1}))
}

// The table refuses what the commands cannot price: an unknown TTFT or
// TPOT model, a provisional entry not marked as one or the reverse,
// an outcome axis, a cell twice, an entry with no verdict or no evidence.
func TestValidateModelTable_RefusesWhatCannotPrice(t *testing.T) {
	cell := MustClassCell("R=pd")
	for name, table := range map[string][]ClassModels{
		"v3":          {{Cell: cell, TTFT: "rank-mixture-v3", Evidence: "x"}},
		"provisional": {{Cell: cell, TTFT: string(QueueRankMixture), Evidence: "x", Provisional: true}},
		"unmarked":    {{Cell: cell, TTFT: string(QueueRankMixture), Evidence: ProvisionalPrefix + " x"}},
		"tpot":        {{Cell: cell, TPOT: "v2", Evidence: "x"}},
		"outcome":     {{Cell: MustClassCell("V=learned"), TTFT: string(QueueRankMixtureNLLine), Evidence: "x"}},
		"twice":       {{Cell: cell, TTFT: ModelOff, Evidence: "x"}, {Cell: MustClassCell("R=pd"), TPOT: ModelOff, Evidence: "y"}},
		"no verdict":  {{Cell: cell, Evidence: "x"}},
		"no evidence": {{Cell: cell, TTFT: string(QueueRankMixtureNLLine)}},
		"no cell":     {{TTFT: string(QueueRankMixtureNLLine), Evidence: "x"}},
		"bad value":   {{Cell: ClassCell{{Axis: "R", Value: "both"}}, TTFT: string(QueueRankMixtureNLLine), Evidence: "x"}},
	} {
		assert.Error(t, ValidateModelTable(table), name)
	}
	assert.NoError(t, ValidateModelTable([]ClassModels{{Cell: cell, TTFT: string(QueueRankMixtureNLLine), TPOT: TPOTPerLengthMixture, Evidence: "x"}}))
	assert.NoError(t, ValidateModelTable([]ClassModels{{Cell: cell, TTFT: string(QueueRankMixture), Evidence: "x"}}), "v2 as shipped")
}

// A model that abstained did not price: the selection names the classic
// one, with why.
func TestModelSelection_Abstained(t *testing.T) {
	s := ModelSelection{Model: string(QueueRankMixtureNLLine), Class: "R=pd", Reason: "v2nl-line, validated for class cell R=pd (x)"}
	a := s.Abstained("fit window 2h under 12h")
	assert.Empty(t, a.Model)
	assert.Equal(t, "classic: v2nl-line abstained (fit window 2h under 12h)", a.Reason)
	assert.Equal(t, s, s.Abstained(""), "no abstention")
	asked := ModelSelection{Model: TPOTRenewalLognormal, Asked: true}.Abstained("too few steps")
	assert.Equal(t, "classic: TPOT v2 asked, but abstained (too few steps)", asked.Reason)
	assert.True(t, asked.Asked)
}
