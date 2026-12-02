package whatifapi

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// This file names which TTFT and TPOT models priced a source, and why
// (whatif.SelectModels): a model a request or a flag asked for, else the
// model the fleet's class earns in whatif.ModelByClass, else the classic
// one. The table's one entry is provisional; every other class is priced
// with the classic models. An answer whose latencies chose no model (each
// classic, by "off" or because the table holds none for its class)
// carries no models block (ModelSelections.Shown): it is the answer priced
// before the table, byte for byte.
//
// Every command reads the class the same way: from the signals the
// resolver read off the source (InputsResponse.ClassSignals), through
// whatif.ClassOf. A resolver that read none (a test's) gives the fleet's
// own counts and engines (signalsOfFleet).

// ModelSelections is which models priced a source's TTFT and TPOT
// percentiles, and why (InputsResponse, ReportResponse, BacktestResponse
// and DayPlanResponse.Models).
type ModelSelections struct {
	TTFT whatif.ModelSelection `json:"ttft"`
	TPOT whatif.ModelSelection `json:"tpot"`
}

// Chose says m, the choice before pricing, chose a model for either
// latency: asked, or held for the class by the table.
func (m ModelSelections) Chose() bool {
	return m.TTFT.Model != "" || m.TPOT.Model != ""
}

// Shown is the models block an answer carries for m, the choice before
// pricing, once priced (priced): nil where m chose no model (Chose), so
// that the answer is the one priced before the class table.
func (m ModelSelections) Shown(priced ModelSelections) *ModelSelections {
	if !m.Chose() {
		return nil
	}
	return &priced
}

// Priced is m once the models priced: a model that abstained (ttft and
// tpot, why each did; "" where it priced or was not asked) is named as the
// classic one that priced in its place, with why.
func (m ModelSelections) Priced(ttft, tpot string) ModelSelections {
	return ModelSelections{TTFT: m.TTFT.Abstained(ttft), TPOT: m.TPOT.Abstained(tpot)}
}

// PricedBy is m priced with the main view's models, as fitted (either nil
// where none was).
func (m ModelSelections) PricedBy(ttft *TTFTModelInfo, tpot *TPOTModelInfo) ModelSelections {
	var tw, pw, from, fromWhy string
	if ttft != nil {
		tw, from, fromWhy = ttft.Abstained, ttft.FellFrom, ttft.FellWhy
	}
	if tpot != nil {
		pw = tpot.Abstained
	}
	return m.pricedChain(from, fromWhy, tw, pw)
}

// pricedChain is m priced (Priced), where the TTFT model the table chose
// abstained (fromWhy) and its fallback was fitted in its place (from
// names the model it fell from; ttft is then the fallback's abstention):
// the fallback, or the classic model after both, is the one named.
func (m ModelSelections) pricedChain(from, fromWhy, ttft, tpot string) ModelSelections {
	out := m.Priced(ttft, tpot)
	if from != "" {
		out.TTFT = m.TTFT.FellBack(fromWhy, ttft)
	}
	return out
}

// PricedBacktest is m once bt is priced: a model that abstained on the
// whole backtest is named as the classic one that priced in its place.
func (m ModelSelections) PricedBacktest(bt *BacktestResponse) ModelSelections {
	var ttft, tpot, from, fromWhy string
	if r := bt.RankMixture; r != nil {
		ttft, from, fromWhy = r.Abstained, r.FellFrom, r.FellWhy
	}
	if r := bt.TPOTDistribution; r != nil {
		tpot = r.Abstained
	}
	return m.pricedChain(from, fromWhy, ttft, tpot)
}

// signalsOf is the class signals doc carries, or its fleet's.
func signalsOf(doc *InputsResponse) whatif.ClassSignals {
	if doc.ClassSignals != nil {
		return *doc.ClassSignals
	}
	return signalsOfFleet(doc)
}

// signalsOfFleet is the class signals of doc's fleet alone: its counts
// at the cycle, the prefill engine's (else the decode engine's) MoE class,
// attention kind and step budget binding, the router's policy and the
// source's window. The decode line's floor and the tier load are not in
// the document, and read none.
func signalsOfFleet(doc *InputsResponse) whatif.ClassSignals {
	f := doc.Fleet
	s := whatif.ClassSignals{PrefillRole: f.Prefill != nil, PrefillPods: -1, DecodePods: float64(f.Decode.Replicas),
		From: doc.Source.FirstAt, To: doc.Source.LastAt}
	e := f.Decode.Engine
	if f.Prefill != nil {
		s.PrefillPods = float64(f.Prefill.Replicas)
		if f.Prefill.Engine != nil {
			e = f.Prefill.Engine
		}
	}
	if e != nil {
		s.MoE, s.Attention = capacity.MoEClass(knownOr(e.MoE)), capacity.AttentionKind(knownOr(e.Attention))
		if e.StepBudgetBinding != nil {
			s.StepBudgetBinding = e.StepBudgetBinding.Class
		}
	}
	if doc.Policy.Router != nil {
		s.RouterPolicy = doc.Policy.Router.Policy
	}
	return s
}

// knownOr is a class read as a string, "" for unknown.
func knownOr(v string) string {
	if v == whatif.ClassUnknown {
		return ""
	}
	return v
}

// ClassOfInputs is the class of the fleet doc reads, fitted on its own
// window: what inputs, the report and the day plan choose by.
func ClassOfInputs(doc *InputsResponse) whatif.ModelClass {
	return whatif.ClassOf(signalsOf(doc))
}

// ClassOfBacktest is the class of a backtest's test fleet, fitted on fit's
// window (whatif.ClassOfBacktest); sameSource says one source is split.
func ClassOfBacktest(fit, test *InputsResponse, sameSource bool) whatif.ModelClass {
	return whatif.ClassOfBacktest(signalsOf(fit), signalsOf(test), sameSource)
}

// byClass sets on req, an inputs request, each model sel chose by class
// that req did not ask for: the TTFT model (the variant with both its
// modes, the study's recipe, unless the entry prices it without them; v2
// as shipped), the TPOT model. It reports whether it set one.
func byClass(req *InputsRequest, sel ModelSelections) bool {
	set := false
	if !sel.TTFT.Asked && sel.TTFT.Model != "" && req.TTFTModel == "" {
		req.TTFTModel = sel.TTFT.Model
		if sel.TTFT.Model == string(whatif.QueueRankMixtureNLLine) && !sel.TTFT.NoModes {
			req.RankMixtureKVHold, req.RankMixtureRemainderSpread = true, true
		}
		set = true
	}
	if !sel.TPOT.Asked && sel.TPOT.Model != "" && req.TPOTModel == "" {
		req.TPOTModel = sel.TPOT.Model
		set = true
	}
	return set
}

// SelectModelsFor is the models a fleet of class c is priced with, from
// whatif.ModelByClass: askedTTFT and askedTPOT are the models a request or
// a flag named ("" none, whatif.ModelOff the classic model).
func SelectModelsFor(c whatif.ModelClass, askedTTFT, askedTPOT string) ModelSelections {
	ttft, tpot := whatif.SelectModels(c, askedTTFT, askedTPOT, whatif.ModelByClass)
	return ModelSelections{TTFT: ttft, TPOT: tpot}
}

// pricedModel is the model asked once the table has read it: "" for
// whatif.ModelOff, which prices the classic model.
func pricedModel(asked string) string {
	if asked == whatif.ModelOff {
		return ""
	}
	return asked
}
