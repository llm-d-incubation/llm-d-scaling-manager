package saturation

import (
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchMoEBusiestRank is the replay switch that fits the ITL line of a
// data-parallel MoE engine against its busiest rank's KV fill, not the mean
// over its ranks (busiestRankRows).
//
// vLLM runs the data-parallel ranks of an expert-parallel MoE engine in
// lockstep: each step is padded to the busiest rank's batch, idle ranks run
// dummy batches, and the expert all-to-all syncs every MoE layer, so the
// pod's step time follows its busiest rank. Its data-parallel balancer evens
// out request counts, not KV, so the busiest rank fills first: at a mean
// fill at the band's top it can be full, preempt, and stall every rank. A
// line and a band read on the mean put the knee too high (issue
// llm-d-incubation/llm-d-scaling-manager#312).
//
// On, for a variant whose engine serves a MoE model over more than one
// data-parallel rank (BusiestRankFillFor), the line's readings and its band
// are the busiest rank's, and the capacity planner prices the mean fill at
// the band's top over the busiest/mean ratio its replay read
// (learnreplay.VariantState.BusiestRankRatio). Dense engines' ranks step
// independently and are unchanged. Planner-only and off from the
// constructor; the planner's replay does not turn it on
// (learnreplay.PlannerSwitches): no recording we hold runs data parallelism,
// so the evidence for it is synthetic.
const SwitchMoEBusiestRank = "moe-dp-busiest-rank"

// BusiestRankFillFor reports whether a variant run under params has its ITL
// line read at its busiest rank: SwitchMoEBusiestRank on, and a vLLM engine
// serving a MoE model (capacity.EngineParams.MoEClass, issue
// llm-d-incubation/llm-d-scaling-manager#503) over more than one
// data-parallel rank in the pod (--data-parallel-size-local where it is set,
// below the global size). The busiest/mean ratio is read per pod, so a pod of
// one rank reads none.
//
// The class, not the expert-parallel flag: vLLM steps the data-parallel ranks
// of a MoE model in lockstep with or without expert parallelism, so a MoE
// model served with tensor parallelism alone (MoETensorParallel) is read at
// its busiest rank too, and a model whose config reads dense (MoEDense) is
// not, whatever its flags say. Without a config the flag alone says
// MoEExpertParallel, as before; with neither, the class is MoEUnknown and
// the mean is read.
//
// Not covered: a MoE model with data parallelism, no expert parallelism and
// no config read (MoEUnknown: the arguments do not say the model is MoE),
// and SGLang, whose lockstep comes from --enable-dp-attention, which the
// parser does not read. Its fill is the mean over its data-parallel ranks,
// as vLLM's is, so it is read at the mean.
func (a *SaturationAnalyzer) BusiestRankFillFor(params *capacity.EngineParams) bool {
	if !a.moeBusiestRank || params == nil || params.Engine == inferenceengine.EngineSGLang {
		return false
	}
	switch params.MoEClass() {
	case capacity.MoETensorParallel, capacity.MoEExpertParallel:
	default:
		return false
	}
	local := max(params.DataParallelSize, 1)
	if params.DataParallelSizeLocal > 0 {
		local = min(params.DataParallelSizeLocal, local)
	}
	return local > 1
}

// noteBusiestRatios keeps the cycle's busiest/mean rank fill ratios of each
// variant whose line is read at its busiest rank (BusiestRankFillFor), by the
// capacity planner's rule (itl.BusiestRatios: a row whose busiest rank fills
// at least the policy's band bottom, the latest itl.BusiestRatioRows of
// them), and returns each such variant's ratio, their median; a variant with
// none kept reads 0. The decode replica's KV is divided by it where the
// line's fill is the busiest rank's (the planner fill, the k2 held at the
// ITL target, the derived mu), as the planner divides its capacity by the
// ratio its replay read (learnreplay.VariantState.BusiestRankRatio). This
// cycle's ratio of a row alone, read at any load, divided a near-empty
// data-parallel pod by about its rank count: one rank holds the few
// sequences there are. Nil, and nothing kept, with SwitchMoEBusiestRank off.
func (a *SaturationAnalyzer) noteBusiestRatios(namespace, modelID string, rows []domain.ReplicaMetrics,
	cfg *config.ScalingPolicy) map[string]float64 {
	if !a.moeBusiestRank {
		return nil
	}
	busiest := map[string]bool{}
	for _, rm := range rows {
		if _, done := busiest[rm.VariantName]; !done {
			busiest[rm.VariantName] = a.BusiestRankFillFor(engineParamsFor(a, namespace, modelID, rm.VariantName))
		}
	}
	bottom, _ := cfg.ITLBand()
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.decodeFillMemoLocked(namespace+"|"+modelID, now)
	out := map[string]float64{}
	for _, rm := range rows {
		if busiest[rm.VariantName] {
			m.ratios.Note(rm, bottom)
		}
	}
	for variant, on := range busiest {
		if on {
			out[variant] = m.ratios.Ratio(variant)
		}
	}
	return out
}

// busiestRatio is the busiest/mean rank fill ratio a decode replica of
// variant is priced at (noteBusiestRatios), and whether it divides the
// replica's KV: the variant's line read at its busiest rank under params,
// and a ratio above 1 kept.
func (c *cycle) busiestRatio(variant string, params *capacity.EngineParams) (float64, bool) {
	r := c.busiestRatios[variant]
	return r, r > 1 && c.a.BusiestRankFillFor(params)
}

// deriveMu is whatif.DeriveMuAtCap for replica rm of role on line, at the
// replica's engine ranks (engineRanks) and the cycle's mu divisor, on the KV
// the line's fill is read against (lineCapacityTokens).
func (c *cycle) deriveMu(line itl.Model, rm domain.ReplicaMetrics, role string, params *capacity.EngineParams,
	batchCap int64, muShape shape.Shape, kPrice float64) whatif.DerivedMu {
	ranks := c.engineRanks(rm, role, params)
	return whatif.DeriveMuAtCap(line, params, batchCap, ranks, c.lineCapacityTokens(rm, params, ranks),
		muShape, kPrice, c.muDivisor)
}

// lineCapacityTokens is the KV, in tokens, a replica's line prices its
// sequences from: its whole capacity (whatif.CapacityTokens: the live
// reading, else the flag over its ranks), over the variant's busiest/mean
// rank fill ratio where its line is read at the busiest rank
// (cycle.busiestRatio). That line's fill is the busiest rank's, and the
// ranks hold their mean at it, the fill over the ratio: at kPrice the
// replica runs kPrice x C / ratio / KVreq sequences, as the planner's
// busiestRankCapacity prices them. On the whole C the derived mu read the
// busiest rank's step time for every rank's sequences at that fill, and
// was high by the ratio.
func (c *cycle) lineCapacityTokens(rm domain.ReplicaMetrics, params *capacity.EngineParams, ranks int) int64 {
	kv := whatif.CapacityTokens(params, ranks, rm.TotalKvCapacityTokens)
	if r, ok := c.busiestRatio(rm.VariantName, params); ok {
		kv /= r
	}
	return int64(kv)
}

// busiestRankRows is rows with each fill the ITL pairs with carried to the
// busiest rank: KvUsageMean and KvUsageInstant times the row's
// busiest/mean rank fill ratio (domain.ReplicaMetrics.BusiestRankFillRatio),
// at most 1, so KvUsageForITL reads BusiestRankKvUsageForITL. A row with no
// ratio read (one rank, or either series missing) keeps its mean. rows
// itself is not changed.
func busiestRankRows(rows []domain.ReplicaMetrics) []domain.ReplicaMetrics {
	out := slices.Clone(rows)
	for i := range out {
		r, ok := out[i].BusiestRankFillRatio()
		if !ok {
			continue
		}
		out[i].KvUsageMean = min(out[i].KvUsageMean*r, 1)
		out[i].KvUsageInstant = min(out[i].KvUsageInstant*r, 1)
	}
	return out
}
