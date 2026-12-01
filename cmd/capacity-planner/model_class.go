package main

import (
	"flag"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The latency models by class (whatif.ModelByClass): where
// --experimental-ttft or --experimental-tpot is not given, backtest,
// at-replicas and day-plan price the fleet with the model its class earns
// in the table, as serve does (whatifapi.SelectModelsFor), and say which
// model priced and why. An explicit flag, =off included, overrides the
// table. The table's one entry is provisional; every other class is
// priced with the classic models, and its answer carries no models block
// (whatifapi.ModelSelections.Shown).
//
// Every command reads the class from the same signals (classSignalsOf),
// read off the replayed state: at-replicas directly, the others through
// the inputs the resolver builds (servedSources.resolved).

// modelChoice is one command's latency model flags as given: whether each
// flag was given, and what it asked.
type modelChoice struct {
	ttftGiven, tpotGiven bool
	// ttftModel is the TTFT model the flag asked (whatif.QueueRankMixture,
	// QueueRankMixtureNLLine or QueueRankMixtureAgg), whatif.ModelOff for any other value (the
	// classic model, its switches included).
	ttftModel string
	// tpotModel is the TPOT model the flag asked, whatif.ModelOff for =off.
	tpotModel string
}

// asked is the models c asked for, as whatif.SelectModels reads them: ""
// where a flag was not given.
func (c modelChoice) asked() (ttft, tpot string) {
	if c.ttftGiven {
		ttft = c.ttftModel
	}
	if c.tpotGiven {
		tpot = c.tpotModel
	}
	return ttft, tpot
}

// modelChoiceOf is c from the flags given (given; nil none), the TTFT
// flag's fields (agg its =v2agg) and the TPOT flag's model (experimentalTPOTOf; "" for
// =off). A model set is a model asked, whatever given says.
func modelChoiceOf(given func(string) bool, rankMixture, nlLine, agg bool, tpotModel string) modelChoice {
	if given == nil {
		given = func(string) bool { return false }
	}
	c := modelChoice{ttftGiven: given(experimentalTTFTFlag) || rankMixture, tpotGiven: given(experimentalTPOTFlag) || tpotModel != "",
		ttftModel: whatif.ModelOff, tpotModel: whatif.ModelOff}
	if rankMixture {
		c.ttftModel = rankMixtureModel(nlLine, agg)
	}
	if tpotModel != "" {
		c.tpotModel = tpotModel
	}
	return c
}

// selectModels is the models a fleet of the class given is priced with, c
// as given.
func (c modelChoice) selectModels(class whatif.ModelClass) whatifapi.ModelSelections {
	ttft, tpot := c.asked()
	return whatifapi.SelectModelsFor(class, ttft, tpot)
}

// classSignalsOf is what the class of the fleet of st's decode variant and
// prefill variant ps (nil none) is read from, the same signals the
// per-class study's classifier reads off the planner's answer:
//
//   - R and N: whether a prefill variant is priced, the decode variant's
//     role, and each role's median serving pods over the cycles;
//   - M, A and B: the prefill variant's engine (the decode variant's
//     without one), its MoE class, attention kind and step budget binding
//     (capacity's model config and step tokens, issues #499, #501, #503);
//   - P: the router's policy (balance.DetectRouterPolicy, #500);
//   - F: the decode line's floor below the band, read where
//     --assume-itl-b floor would read it (interceptAssumption), and the
//     line's own tier and B;
//   - T: the prefill side's tier load, priced where tierLoad prices it;
//   - L: the window replayed, the cycles the models fit on.
func classSignalsOf(st *learnreplay.State, decodeVariant string, ps *learnreplay.PrefillState) whatif.ClassSignals {
	s := whatif.ClassSignals{RouterPolicy: st.RouterPolicy.Policy}
	dv := variantState(st, decodeVariant)
	decodeRole, prefillVariant := "", ""
	if dv != nil {
		decodeRole = dv.Role
	}
	if ps != nil {
		prefillVariant = ps.Variant
	}
	// R, N and L, as the controller's slo analyzer reads them.
	s.ReadRoles(ps != nil, decodeRole, st.ServingReplicas[prefillVariant], st.ServingReplicas[decodeVariant], st.FirstAt, st.At)
	engine := dv
	if ps != nil {
		if pv := variantState(st, ps.Variant); pv != nil {
			engine = pv
		}
		if tl, ok := ps.PromptWindow.TierLoad(); ok && tl.OuterShare >= whatif.MinTierShare && len(tl.Unmeasured) == 0 {
			for _, v := range tl.Shares {
				s.TierLoad = s.TierLoad || v > 0
			}
		}
	}
	if engine != nil {
		if p := engine.Params; p != nil {
			s.MoE, s.Attention = p.MoEClass(), p.AttentionKind()
		}
		if e := engineInfo(engine); e != nil && e.StepBudgetBinding != nil {
			s.StepBudgetBinding = e.StepBudgetBinding.Class
		}
	}
	if dv != nil {
		s.LineTier, s.LineB = dv.Tier, dv.Line.B
		if !dv.Line.IsZero() && whatif.OnDefaultB(dv.Tier, dv.Line) && dv.Tier == whatif.TierPinnedB && dv.Refitted && len(dv.LineReadings) > 0 {
			s.FloorSeconds = dv.BelowBandITL
		}
	}
	return s
}

// byClassTTFT says sel chose a rank mixture by class (on), for a command
// whose flag was not given, whether it is the variant (nlLine), and
// whether with its modes (modes): the command then prices the variant with
// both its modes, as the table's recipe is, unless the entry prices it
// without them (whatif.ModelSelection.NoModes), and v2 as shipped.
func byClassTTFT(sel whatifapi.ModelSelections) (on, nlLine, modes bool) {
	if sel.TTFT.Asked {
		return false, false, false
	}
	switch whatif.QueueModel(sel.TTFT.Model) {
	case whatif.QueueRankMixtureNLLine:
		return true, true, !sel.TTFT.NoModes
	case whatif.QueueRankMixture:
		return true, false, false
	}
	return false, false, false
}

// byClassTPOT is the TPOT model sel chose by class, "" where it chose
// none or the flag was given.
func byClassTPOT(sel whatifapi.ModelSelections) string {
	if sel.TPOT.Asked {
		return ""
	}
	return sel.TPOT.Model
}

// byClass sets backtest's flags to the models the test fleet's class
// earns, fitted on fit (one source split where sameSource), each whose flag
// was not given (the TTFT variant with both its modes), and is the choice,
// for the answer to name.
func (f *backtestFlags) byClass(fit, test *whatifapi.Resolved, sameSource bool) whatifapi.ModelSelections {
	tpot, _ := experimentalTPOTOf(f.experimentalTPOT)
	sel := modelChoiceOf(givenIn(f.set), f.rankMixtureTTFT, f.rankMixtureNLLine, f.rankMixtureAgg, tpot).
		selectModels(whatifapi.ClassOfBacktest(&fit.Inputs, &test.Inputs, sameSource))
	if on, nl, modes := byClassTTFT(sel); on {
		f.rankMixtureTTFT, f.rankMixtureNLLine, f.ttftFallback = true, nl, sel.TTFT.Fallback
		f.rankMixtureKVHold, f.rankMixtureRemainderSpread = modes, modes
	}
	if m := byClassTPOT(sel); m != "" {
		f.experimentalTPOT = tpotFlagOf(m)
	}
	return sel
}

// withoutRecording is sel where no recording names the source (a
// --prometheus window): at-replicas and day-plan fit the models on a
// recording only, so a model the class earns is not fitted, and the
// classic one prices.
func withoutRecording(sel whatifapi.ModelSelections) whatifapi.ModelSelections {
	for _, s := range []*whatif.ModelSelection{&sel.TTFT, &sel.TPOT} {
		if !s.Asked && s.Model != "" {
			s.Model, s.Reason = "", "classic: "+s.Reason+", but the model fits on a --recording only"
		}
	}
	return sel
}

// tpotFlagOf is the --experimental-tpot value that asks for model.
func tpotFlagOf(model string) string {
	if model == whatif.TPOTPerLengthMixture {
		return experimentalTPOTV2Mix
	}
	return experimentalTPOTV2
}

// givenIn is whether each flag in set was given.
func givenIn(set map[string]bool) func(string) bool {
	return func(name string) bool { return set[name] }
}

// givenOn is whether each flag was given on fs, once it is parsed.
func givenOn(fs *flag.FlagSet) func(string) bool {
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	return givenIn(set)
}

// byClass sets day-plan's flags to the models the fleet res read earns by
// its class, each whose flag was not given, and says whether it set one:
// the source is then read again with them (dayPlanFlags.resolve). The
// choice is returned as made (chose, for ModelSelections.Shown) and as it
// prices (sel).
func (f *dayPlanFlags) byClass(res *whatifapi.Resolved) (chose, sel whatifapi.ModelSelections, again bool) {
	sel = modelChoiceOf(f.given, f.rankMixtureTTFT, f.rankMixtureNLLine, f.rankMixtureAgg, f.tpotModel).selectModels(whatifapi.ClassOfInputs(&res.Inputs))
	if f.recording == "" {
		return sel, withoutRecording(sel), false
	}
	set := false
	if on, nl, modes := byClassTTFT(sel); on {
		f.rankMixtureTTFT, f.rankMixtureNLLine, f.ttftFallback = true, nl, sel.TTFT.Fallback
		f.rankMixtureFit.kvHold, f.rankMixtureFit.remainderSpread = modes, modes
		set = true
	}
	if m := byClassTPOT(sel); m != "" {
		f.tpotDistribution, f.tpotModel = true, m
		set = true
	}
	return sel, sel, set
}
