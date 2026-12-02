package saturation

import (
	"math"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// SwitchDemandAtSizedRate is the replay switch that sizes the demand at the
// arrival rate the capacity planner sizes a bucket for, not at this cycle's.
//
// Off (as shipped), each cycle's demand is the KV its replicas hold now, and
// its throughput floor divides this cycle's arrival rate by mu: the fleet is
// sized at the cycle's own one-minute rate. The planner's day plan sizes each
// five-minute bucket for the p95 of its cycles' rates less their counting
// noise (whatifapi.SizeForP95Modulation). On a client day the planner's
// recipe in the controller asked one replica under the planner on 9 of 289
// buckets, and three under on one, where the forward TPOT at the count asked
// was 20.1-25.2 ms against a 20 ms target: the cycles of a bucket sat under
// the rate the bucket was sized for.
//
// On, the analyzer keeps the model's arrival rates over the trailing
// whatifapi.DefaultDayPlanStep and reads the planner's statistic of them
// (whatifapi.P95ModulationRate: the p95 less counting noise of
// whatifapi.MinPercentileCycles cycles or more, the mean of fewer). Every
// variant's resident-KV demand, decode's and prefill's alike, is scaled by
// that rate over this cycle's (sizedRateFactor), and the throughput floor
// divides that rate by mu. The router's queue is not scaled: it is work
// already waiting, not a rate. The window moves every cycle, so the figure is
// continuous; on a steady load it is the mean and the factor is about 1. It
// can lower the demand on a cycle whose rate is above the window's statistic,
// as the planner's bucket does.
//
// Off from the constructor and in the capacity planner
// (learnreplay.PlannerSwitches does not list it), until it passes a scored
// check.
const SwitchDemandAtSizedRate = "demand-at-sized-rate"

// sizedRateMemo is one model's trailing arrival rates
// (SwitchDemandAtSizedRate), oldest first, and when the model was last read.
type sizedRateMemo struct {
	samples []whatifapi.SeriesSample
	seen    time.Time
}

// noteSizedRate keeps input's arrival rate (offeredArrivalRate) at now in the
// model's trailing window, drops what is older than
// whatifapi.DefaultDayPlanStep, and returns the window's sized rate
// (whatifapi.P95ModulationRate) and this cycle's rate. ok is false with the
// switch off, or no rate read this cycle. A cycle with no rate keeps nothing.
func (a *SaturationAnalyzer) noteSizedRate(input domain.AnalyzerInput, now time.Time) (sized, rate float64, ok bool) {
	if !a.demandAtSizedRate {
		return 0, 0, false
	}
	rate = offeredArrivalRate(input)
	if !(rate > 0) || math.IsInf(rate, 0) {
		return 0, 0, false
	}
	key := input.Namespace + "|" + input.ModelID
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.sizedRates[key]
	if m == nil {
		m = &sizedRateMemo{}
		a.sizedRates[key] = m
	}
	m.seen = now
	m.samples = append(m.samples, whatifapi.SeriesSample{At: now, Rate: rate, RateKnown: input.ArrivalRate > 0})
	from := now.Add(-whatifapi.DefaultDayPlanStep)
	i := 0
	for i < len(m.samples) && !m.samples[i].At.After(from) {
		i++
	}
	m.samples = m.samples[i:]
	return whatifapi.P95ModulationRate(m.samples), rate, true
}

// sizedRateFactor is what SwitchDemandAtSizedRate scales this cycle's
// resident demand by: the window's sized rate over this cycle's. 1 with the
// switch off, or either rate not a figure above 0.
func sizedRateFactor(sized, rate float64) float64 {
	f := sized / rate
	if !(f > 0) || math.IsInf(f, 0) || math.IsNaN(f) {
		return 1
	}
	return f
}

// scaleToSizedRate multiplies each variant's demand, and its utilization with
// it, by f (sizedRateFactor). An f that is not above 0 (a cycle that never
// read the window) scales nothing.
func scaleToSizedRate(variants []domain.VariantCapacity, f float64) {
	if !(f > 0) || f == 1 {
		return
	}
	for i := range variants {
		variants[i].TotalDemand *= f
		variants[i].Utilization *= f
	}
}
