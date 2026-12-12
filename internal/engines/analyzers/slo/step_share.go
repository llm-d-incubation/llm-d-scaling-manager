package slo

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// StepShares reads the eps a decode variant is priced at
// (whatif.Decode.SingleStepShare, C38): the saturation analyzer pools it
// over the decode windows a seed carried, and this analyzer reads the same
// figure rather than keeping a pool of its own.
// *saturation.SaturationAnalyzer implements it.
//
// It takes the saturation analyzer's pool lock only, never its mu, and the
// saturation analyzer never calls back here, so it may be read with this
// analyzer's own lock held.
type StepShares interface {
	StepShare(namespace, modelID, variant, role string) float64
}

// WithStepShares sets where the analyzer reads each decode variant's eps
// from: the engine and the replay pass their saturation analyzer. Unset,
// every eps is 0, the line as it stands. Call it before the analyzer is
// used.
func (a *Analyzer) WithStepShares(s StepShares) *Analyzer {
	a.stepShares = s
	return a
}

// stepShareLine is line priced at the single-sequence share eps: fitted
// again at eps (itl.StepMoments.LineAt) where it is r's full fit, so its
// intercept is the batched one the price cuts at one sequence; line as
// it stands for any other line, and at eps 0.
func stepShareLine(r itl.Reading, line itl.Model, eps float64) itl.Model {
	if r.Tier != itl.TierOLS || r.Model != line {
		return line
	}
	return r.StepMoments.LineAt(line, eps)
}

// StepShareEngines reads the engines a decode variant's eps is read over
// (whatif.Decode.StepEngines), as the saturation analyzer read its rows.
// *saturation.SaturationAnalyzer implements it; a StepShares that does
// not reads every variant as one engine.
type StepShareEngines interface {
	StepShareEngines(namespace, modelID, variant, role string) int
}

// stepEngines is variant v's whatif.Decode.StepEngines on input's model: 1
// with no source, or one that does not read it.
func (a *Analyzer) stepEngines(input domain.AnalyzerInput, v string) int {
	s, ok := a.stepShares.(StepShareEngines)
	if !ok {
		return 1
	}
	for _, vs := range input.VariantStates {
		if vs.VariantName == v {
			return s.StepShareEngines(input.Namespace, input.ModelID, v, vs.Role)
		}
	}
	return 1
}

// stepShare is variant v's eps on input's model, 0 with no source set.
func (a *Analyzer) stepShare(input domain.AnalyzerInput, v string) float64 {
	if a.stepShares == nil {
		return 0
	}
	for _, vs := range input.VariantStates {
		if vs.VariantName == v {
			return a.stepShares.StepShare(input.Namespace, input.ModelID, v, vs.Role)
		}
	}
	return 0
}
