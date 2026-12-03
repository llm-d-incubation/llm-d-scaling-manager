package saturation

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchK2BatchAtPlannerLine is the replay switch for a TPOT hold on a
// decode replica's capacity at the capacity planner's decode line.
//
// The derived k2's batch is the step budget's throughput ceiling: on a client
// P/D decode (B = 256, MTP proposing three drafts) 17.6 to 19.6 requests a
// rank, about twice the batch the planner sizes for a 20 ms TPOT. With the KV
// a request holds priced as measured (SwitchK2ResidentKV) that batch alone
// orders too few replicas for the target. On, a decode replica is held at
// the KV it holds at the fill the planner's reader answers the policy's TPOT
// target at, the policy's scale-up threshold its headroom, on the line the
// planner prices decode on:
//
//   - the variant's own line, where the controller would hold k2 at it
//     (k2ITLDistrust reads nothing against it) and its intercept is not the
//     default;
//   - else, where the variant fitted no line of its own or one on the
//     default intercept, the planner's decode fallback line (itl.FallbackLine,
//     SwitchDecodeFallbackLine): through the floor read below the band with
//     the slope of the window's readings about it;
//   - else none, and the k1/k2 price stands.
//
// The figure is decodePlannerCapacity's, the planner's fill read as the
// controller reads it for SwitchDecodeAtPlannerFill, and it only lowers: the
// replica is priced at min(k1, k2, it). With SwitchDecodeAtPlannerFill on
// the fill replaces k2 as that switch says, and this switch adds nothing. Off
// from the constructor.
const SwitchK2BatchAtPlannerLine = "k2-batch-at-planner-line"

// boundPlannerLine is the replica-capacity-decision line's boundBy where the
// planner's decode line held the replica under its k1/k2 price
// (SwitchK2BatchAtPlannerLine).
const boundPlannerLine = "planner-line"

// plannerLine is the line a decode variant's fill is read on this cycle
// (plannerLineFor): the model, its tier as the planner's reader takes it,
// and its error against the window's readings (whatif.Decode.FloorError).
type plannerLine struct {
	model    itl.Model
	tier     string
	floorErr float64
}

// fillReads reports whether the cycle keeps what the planner's fill is read
// from: the floor below the band and the lines' errors.
func (a *SaturationAnalyzer) fillReads() bool {
	return a.decodeAtPlannerFill || a.k2AtPlannerLine
}

// notePlannerLine records variant's planner line for this cycle under
// SwitchK2BatchAtPlannerLine (the switch's comment says which line). own is
// the variant's own fit, reading its tracker's reading, readings the window's.
func (c *cycle) notePlannerLine(variant string, own itl.Model, reading itl.Reading, readings []itl.Observation) {
	if !c.a.k2AtPlannerLine || c.a.decodeAtPlannerFill ||
		domain.CanonicalRole(c.rolesByVariant[variant]) != domain.RoleDecode {
		return
	}
	// A hold at the TPOT target: with none, no line and no hold.
	if tpot := sloTPOTTarget(c.cfg); !(tpot > 0) || math.IsInf(tpot, 0) {
		return
	}
	if c.plannerLines == nil {
		c.plannerLines = map[string]plannerLine{}
	}
	tier := ITLTier(itlSource(reading), false)
	why := k2ITLDistrust(reading)
	if !own.IsZero() && why == "" && !whatif.OnDefaultB(tier, own) {
		c.plannerLines[variant] = plannerLine{model: own, tier: tier, floorErr: itl.LineError(readings, own)}
		return
	}
	if !own.IsZero() && why != itlBoundDefaultB && !whatif.OnDefaultB(tier, own) {
		// A line the controller does not hold k2 at for another reason
		// (one-sided, above the band): no hold.
		return
	}
	floor, _ := c.a.decodeFloorPoint(c.input.Namespace, c.input.ModelID, variant)
	fit, ok := itl.FallbackLine(floor, readings)
	if !ok {
		return
	}
	c.plannerLines[variant] = plannerLine{model: fit.Model, tier: whatif.TierFallback,
		floorErr: itl.LineError(readings, fit.Model)}
}

// decodeFloorPoint is variant's floor below the band and its fill, as the
// planner's replay reads it (its leastBelowBand): the low-percentile ITL of
// the readings the band's fit drops as idle, from the same keeper
// (noteDecodeBelowBand). ok is false with too few such readings.
func (a *SaturationAnalyzer) decodeFloorPoint(namespace, modelID, variant string) (itl.Observation, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.decodeFillReads[namespace+"|"+modelID]
	if m == nil {
		return itl.Observation{}, false
	}
	return m.below.Evidence(variant).BelowBandPoint(math.Inf(1))
}

// fillLine is the line, tier and error decodePlannerCapacity reads variant's
// fill on: the variant's own under SwitchDecodeAtPlannerFill, as it was; its
// planner line under SwitchK2BatchAtPlannerLine alone. ok is false where
// there is none.
func (c *cycle) fillLine(variant string) (plannerLine, bool) {
	if c.a.decodeAtPlannerFill {
		return plannerLine{model: c.itlModels[variant], tier: c.itlTier[variant], floorErr: c.itlLineError[variant]}, true
	}
	l, ok := c.plannerLines[variant]
	return l, ok
}

// heldAtPlannerLine is capacity held at the planner's decode line
// (SwitchK2BatchAtPlannerLine): planner's figure where it is below
// capacity, with boundBy boundPlannerLine, and capacity with bound as they
// were otherwise.
func heldAtPlannerLine(capacity int64, bound string, planner plannerFillPrice) (int64, string) {
	if planner.hold && planner.capacity > 0 && planner.capacity < capacity {
		return planner.capacity, boundPlannerLine
	}
	return capacity, bound
}
