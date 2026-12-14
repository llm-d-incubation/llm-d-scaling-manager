package whatif

import (
	"fmt"
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// Decode is one decode role as the planner prices it: Replicas identical
// replicas, each running the fitted line over its band, sharing arrivals
// evenly (docs/proposals/slo-capacity-planner.md, "Decode: TPOT from the ITL
// line").
//
// A replica at fill k holds n(k) = min(k*C/KVreq, ReplicaCap) sequences, each
// emitting a token every ITL(k), so its request rate is
// lambda_rep(k) = n(k) / (ITL(k) * OL).
type Decode struct {
	// Line is the variant's fitted ITL line, ITL(k) = A*k + B in seconds.
	Line itl.Model
	// Band is the fill range the line is fitted over; prices are clamped to
	// it. It must meet FillBand's precondition.
	Band FillBand
	// CapacityTokens is C, the replica's whole KV capacity in tokens
	// (CapacityTokens).
	CapacityTokens float64
	// SaturatedKV is the KV tokens a replica held where a queue stood on
	// it, the controller's measured k2 (docs/proposals/shared-knee.md, "KV
	// memory on the GPU"); 0 where none was measured. Where set it is a
	// third limit on the slots, floor(SaturatedKV / KVreq), beside the
	// batch cap and the band top (slotLimits, BoundKVAtSaturation), so a
	// fleet that saturated before is priced at the fill where it did.
	SaturatedKV float64
	// Resources is the pod resource rows' models the knee is also held to
	// (ResourceModel; saturation's resource rows): the fleet rate at
	// which a row with a measured, stated or derived knee reaches its onset
	// (FleetKneeOf), where that is under the knee the slots give. Nil prices
	// the knee as before.
	Resources []ResourceModel
	// Served is a rate a fleet of the variant was measured to serve stably
	// (ServedRate). The knee at any count is at least that count's share of
	// it, and past the line's own knee the figures are flagged
	// DecodeServedFloor (servedFloor). The zero value holds none.
	Served ServedRate
	// StepScale is the factor Scaled stretched or shrank the steps by (the
	// product, where it scaled more than once), to meet a TPOT measured at
	// one fleet; 0 or 1 where they are as measured. The knee is the lower
	// of the knee the scaled steps read and the knee the same Decode reads
	// with its steps unscaled (kneeBound): an asymmetric rule, by design. A
	// scale under 1 never raises the knee: the anchor moves the latency
	// level, not the capacity the fill measured against the rate, and
	// otherwise 3 decode pods at 0.25 would read 4 times their knee. A scale
	// over 1 lowers it: longer steps fill the slots at a lower rate, and an
	// under-ask is the worse error. The unscaled knee is read off the
	// Decode as it stands, so it follows a later change of Replicas,
	// Prefill, Served or Line (a band's resample) as the scaled one does,
	// each Decode held to its own unscaled knee. The fill a rate sets, the
	// admission chain and the rate a TPOT target allows are read on the
	// same slower steps (capacity); only the TPOT is read on the scaled ones.
	StepScale float64
	// KVPerRequest is KVreq, the KV tokens one in-flight request holds on
	// average (shape.Shape.KVreq).
	KVPerRequest float64
	// OutputTokens is OL, the mean output length a request rate is divided
	// by.
	OutputTokens float64
	// ReplicaCap is the most sequences one replica runs: one engine's batch
	// cap times the data-parallel ranks the replica runs.
	ReplicaCap int64
	// Replicas is N_d, the decode replicas sharing the arrivals.
	Replicas int
	// Tier is where Line came from (TierOLS, TierPinnedB, TierHeld,
	// TierBorrowed), carried into every Basis; "" when the caller does not
	// know it. A pinned-B or held line on the default intercept is refused
	// (PinnedDefaultB).
	Tier string
	// BelowBand says how the line is read below the band; the zero value
	// reads it at the band's bottom, as the controller prices.
	BelowBand BelowBand
	// HeldBefore is the seconds a request holds its KV on the decode replica
	// before its first output token: on a P/D fleet the KV pull and the
	// first step, the decode engine's own TTFT (issue
	// llm-d-incubation/llm-d-scaling-manager#301). Residence is then
	// HeldBefore + (OL - 1) * ITL(k), not OL * ITL(k): the TTFT ends at the
	// first output token, so that step is in it. At 8k prompts and 26 output
	// tokens the pull is about a third of the residence. 0, as the controller
	// prices, leaves it out. It must be a TTFT read with no decode backlog: a
	// request waiting for decode capacity holds no KV.
	//
	// Two simplifications. HeldBefore is the TTFT read at the recorded load
	// and held at every rate priced: the pull's own wait grows with the rate,
	// so above the recorded load the residence reads short (the knee high),
	// below it long. And the same residence times the batch slots, where a
	// request pulling its KV holds cache but not yet a running-batch slot
	// (vLLM's WAITING_FOR_REMOTE_KVS): a knee the slots bind (BoundBatchCap)
	// is under-priced, conservatively, by up to HeldBefore over the
	// residence.
	HeldBefore float64
	// ArrivalCV2 is Ca^2, the squared coefficient of variation of the fleet's
	// interarrival times, where the caller prices how clustered arrivals
	// load the fill a request runs at (issue
	// llm-d-incubation/llm-d-scaling-manager#291): 0 or 1 is Poisson, as the
	// controller prices, and below 1 prices as Poisson too (burstFill).
	ArrivalCV2 float64
	// AssumedB says the caller stated Line's intercept B and refitted the
	// slope through it (the capacity planner's --assume-itl-b): a line on the
	// default intercept is then priced, not refused (PinnedDefaultB), and the
	// caller flags every figure as assumed. The controller never sets it.
	AssumedB bool
	// FloorError is the line's own error against the readings it rests on,
	// seconds of ITL (itl.LineError): the root mean square of their
	// residuals. RateForTPOT refuses a target the floor clears by no more
	// than it times R_q (TargetNearFloor): the fill the target sets is then
	// read inside the line's error, and a flat line inverted there prices a
	// replica at a small share of the KV it holds. 0, unread, refuses
	// nothing, as before. Controller and planner set it from the same
	// reading (itl.LineError), so both refuse the same target.
	FloorError float64
	// Batch is the ITL the step adds past the roofline (BatchTerm, issue
	// llm-d-incubation/llm-d-scaling-manager#309), read on top of Line at
	// every fill (itlAt). The zero value prices Line alone. The capacity
	// planner sets it from a term it fitted; the controller never does.
	Batch BatchTerm
	// Context is one engine rank's KV cache against the engine's context
	// window (ContextFit): a rank that cannot hold one request at
	// max_model_len is refused (KVBelowContext), since vLLM does not start
	// it. The zero value checks nothing, as the controller prices; the
	// capacity planner sets it.
	Context ContextFit
	// Prefill is the prefill share of an aggregated replica's GPU time
	// (PrefillShare): Line is then the decode step's own, and every price at
	// a rate reads it stretched by 1/(1 - rho) at that rate. The zero value
	// prices Line as it is, as the controller does.
	Prefill PrefillShare
	// FitTop is the highest fill among the readings Line was fitted on, 0
	// where they are not known. Above it the line is an extrapolation of a
	// slope no reading tested, and a slope fitted low under-reads the ITL
	// there: on the 0.6B B-off staircase the slope-error gate's line read
	// ITL 36% low at fill 0.83-0.87 and its knee 39% high. So the replica's
	// slots stop at the fill FitTop holds (BoundFitTop, a lower bound:
	// the knee is at least the rate the line carries there, and its error
	// one-sided), where that is under the band's top and the batch cap.
	// The capacity planner sets it; the controller leaves it 0, since a
	// lower bound read while unsaturated never floors the controller
	// (FloorOf): priced at its own top reading, a fleet held under that top
	// reads a lower one at each window, and the count ratchets up.
	FitTop float64
	// Measured is the most sequences a replica of the variant was measured
	// to run, and the band its line may be read past it
	// (MeasuredSequences): no count is priced as running more sequences a
	// replica than were measured, times that band (BoundMeasuredSequences).
	// It is an edge of the data, not a saturation knee (ceilingKnee): the
	// knee stays the slots' own, the operating-point headroom scales that
	// knee only, and the ceiling caps the rate unscaled. A rate past it is
	// refused Saturated, as past the knee. The capacity planner sets it on
	// a line not fitted on the variant's own readings, the class prior and
	// the fallback line, whose bands it carries; the zero value holds
	// nothing, as on an own line, where FitTop holds the knee instead.
	Measured MeasuredSequences
	// ceilingSlots counts the measured ceiling among the slots' limits
	// (slotLimits), for ceilingKnee's copy only.
	ceilingSlots bool
	// SingleStepShare is eps, the share of the line's intercept B a busy
	// step running one sequence does not pay (C38, itl.SingleStepFraction):
	// the step is read B (1 - eps pi1(n)) + A k, n the sequences at fill k,
	// so a replica at one sequence steps faster than the batched line's
	// intercept. It is pooled over other runs on the same hardware and model
	// (PooledStepShare); 0, as with no such runs, prices the line as it
	// stands, to the last bit.
	SingleStepShare float64
	// StepEngines is the engines a replica's sequences split over, each
	// stepping its own batch, in the unit eps and the tail's batch are
	// read in: a LeaderWorkerSet group whose Pods each run an engine, read
	// engine by engine (domain.EngineRows), steps StepEngines batches of
	// n / StepEngines sequences. 0 or 1 is one: a replica that is one
	// engine, or a group read as the group.
	StepEngines int
}

// BelowBand is how a Decode reads its line at a fill under the band's bottom.
type BelowBand struct {
	// Read reads the line at the fill itself, down to the floor LowestFill
	// sets, for a line fitted on the variant's own readings
	// (MeasuredIntercept) with a floor read below the band. The planner sets
	// it; the controller does not.
	Read bool
	// LeastITL is the floor below the band, in seconds: a low percentile of
	// the mean ITLs the variant's replicas read at a fill under the band's
	// bottom, readings the line's fit drops as idle. The line is never read
	// below it. 0 when there were too few such readings to trust one.
	LeastITL float64
	// LeastSequences is the fewest sequences a replica ran in the readings
	// LeastITL was read from, and ByCount the floor kept by the sequences it
	// was read at, as the line is kept by fill: the line ITL = A n + B
	// through the floors of those readings grouped by their sequences n
	// (itl.Model, n in place of the fill). A replica running fewer sequences
	// steps faster, and one running more slower, so LeastITL stands for
	// LeastSequences and more, raised to the floor ByCount reads at a count
	// where that is higher (lowestFillAt); a TPOT
	// priced at fewer is held to the floor ByCount reads at its own count,
	// never above LeastITL, and flagged ExtrapolatedBelowFloor (issue
	// llm-d-incubation/llm-d-scaling-manager#286). LeastSequences 0 is
	// unknown, and LeastITL then stands for every count; a ByCount that is
	// not a valid line (itl.ValidModel) leaves LeastITL, the lowest-count
	// floor, flagged all the same. The flag is set only where the floor
	// holds the figure up: a TPOT the line reads above it is the line's.
	LeastSequences float64
	// MostSequences is the most sequences a replica ran in those readings:
	// ByCount is read between the two; past MostSequences it is read at
	// MostSequences and carried on at the decode line's slope (floorFill),
	// for a line through floors does not say how a replica steps at a count
	// no reading ran, and held flat there every count past it read one TPOT.
	// 0 is unknown, and ByCount then raises no floor above LeastSequences.
	MostSequences float64
	ByCount       itl.Model
	// KVPerRequest is the KV a request held, in tokens, in the readings the
	// floors by count were read from: the window's own (the measured
	// resident KV, or the measured shape's context). A floor read at n
	// sequences holds those sequences' context, so at another length the
	// same n hold another fill, and the line's slope prices the difference
	// (floorFill): a shorter request does not step as slowly as the longer
	// ones the floor was read on. 0 reads them at the Decode's own
	// KVPerRequest, as a figure priced at the window's own shape is.
	KVPerRequest float64
	// Replicas is the decode replicas the fleet ran where the floor was
	// read. A TPOT at that count or more is held to the floor, as before;
	// at fewer, each replica runs more sequences than any of that fleet's,
	// and the floor does not hold the figure flat: it is the line through
	// the figure that fleet is held to (Decode.fleetScale). 0, unknown,
	// holds the floor at every count, as the controller prices.
	Replicas int
}

// BelowBandOf is the floor below the band e's readings give, read (Read):
// the floor (e.BelowBandPoint at no bottom, as the capacity planner's replay
// reads every reading it kept as below the band), the fewest sequences its
// readings ran and the floor kept by them (e.BelowBandByCount). A nil e, or
// too few readings, gives a LeastITL of 0, and the line is read no lower
// than the band's bottom (LowestFill). The controller's slo analyzer builds
// its TPOT mean's floor with it (slo.SwitchTPOTBelowBand); the planner
// reads the same two estimates of the same admission
// (itl.BelowBandKeeper) through its replay's state.
func BelowBandOf(e *itl.Evidence) BelowBand {
	b := BelowBand{Read: true}
	if p, ok := e.BelowBandPoint(math.Inf(1)); ok {
		b.LeastITL = p.ITLSec
	}
	b.LeastSequences, b.MostSequences, b.ByCount = e.BelowBandSequences()
	return b
}

// check refuses a Decode the planner cannot price, naming the first input
// that fails. The order is the order an operator fixes them in: the question
// first, then the line, the capacity, the cap and the shape.
func (d Decode) check() *Unanswerable {
	var u Unanswerable
	switch {
	// The band is the policy's, so an invalid one is a configuration error;
	// everything below it is read from the cluster, so a bad value is data.
	case !d.Band.valid():
		u = refuse(InvalidInput, fmt.Sprintf("band [%g, %g], want 0 < lo < hi < 1", d.Band.Lo, d.Band.Hi))
	case d.Replicas < 1:
		u = refuse(NoDecodeReplicas, fmt.Sprintf("decode replicas %d", d.Replicas))
	// B must be positive as well as A: with B <= 0 the request rate does not
	// rise with fill, so no fill answers a rate and the line describes no
	// engine (every step has a fixed cost).
	case !itl.ValidModel(d.Line.A, d.Line.B) || !Finite(d.Line.B) || !(d.Line.B > 0):
		u = refuse(NoLine, fmt.Sprintf("line A=%g B=%g", d.Line.A, d.Line.B))
	case !d.Batch.IsZero() && !d.Batch.usable(d.Line):
		u = refuse(InvalidInput, fmt.Sprintf("batch term %g s per token past %g tokens per rank, on a line with B=%g",
			d.Batch.Slope, d.Batch.Roof, d.Line.B))
	case d.onDefaultB():
		u = refuse(PinnedDefaultB, fmt.Sprintf("a %s line on the default intercept %g s", d.Tier, itl.DefaultBaselineSec))
	case !Finite(d.CapacityTokens) || !(d.CapacityTokens > 0):
		u = refuse(NoCapacity, fmt.Sprintf("KV capacity %g tokens", d.CapacityTokens))
	// A rank that cannot hold one request of the full context is an engine
	// vLLM does not start: its figures describe no replica that serves.
	case d.Context.Refused():
		u = refuse(KVBelowContext, d.Context.String())
	case d.ReplicaCap <= 0:
		u = refuse(NoBatchCap, fmt.Sprintf("replica cap %d", d.ReplicaCap))
	case !Finite(d.OutputTokens) || !(d.OutputTokens > 0) || !Finite(d.KVPerRequest) || !(d.KVPerRequest > 0):
		u = refuse(NoTraffic, fmt.Sprintf("output %g tokens, KV per request %g tokens", d.OutputTokens, d.KVPerRequest))
	case !Finite(d.HeldBefore) || d.HeldBefore < 0:
		u = refuse(InvalidInput, fmt.Sprintf("held before the first token %g s, want a finite value of at least 0", d.HeldBefore))
	// The band's top must hold one whole request: a replica that cannot
	// serves none, and the closed form would price a fraction of one.
	case math.Floor(d.Band.Hi*d.CapacityTokens/d.KVPerRequest) < 1:
		u = refuse(NoCapacity, fmt.Sprintf("KV capacity %g tokens holds no whole request of %g at the band top %g",
			d.CapacityTokens, d.KVPerRequest, d.Band.Hi))
	default:
		return nil
	}
	return &u
}

// defaultBTolerance is how near itl.DefaultBaselineSec, relative to it, an
// intercept reads as that default rather than a measurement: a pinned fit
// holds B exactly, but a line that travelled through a snapshot or a borrow
// may not hold every bit of it.
const defaultBTolerance = 1e-9

// onDefaultB reports a line whose slope was fitted against the default
// intercept rather than a measured one: a pinned-B, held or above-band fit
// pins B, and a borrowed line is its donor's, so one of those on the
// default B rests on no measured floor (PinnedDefaultB). An ols line fits B
// itself and is never refused for where it lands. A B the caller stated
// (AssumedB) is not the default's.
func (d Decode) onDefaultB() bool {
	return !d.AssumedB && OnDefaultB(d.Tier, d.Line)
}

// OnDefaultB reports a line of tier on the default intercept, the line a
// Decode refuses as PinnedDefaultB (Decode.onDefaultB).
func OnDefaultB(tier string, line itl.Model) bool {
	switch tier {
	case TierPinnedB, TierHeld, TierBorrowed:
		return math.Abs(line.B-itl.DefaultBaselineSec) <= defaultBTolerance*itl.DefaultBaselineSec
	}
	return false
}

// MeasuredIntercept reports a line whose intercept B is not a guess: an ols
// fit's own B; a pinned-B or held line's B, which a full fit stores (the
// tracker's baseline) or the floor below the band sets, unless it is the
// default, itl.DefaultBaselineSec, which no fit measured; or an above-band line's B, the least ITL read above
// the band, which is an upper bound on the engine's floor by construction,
// so reading below the band from it errs high, never low. A fallback line's
// B is read through the floor below the band, or off its own readings
// (itl.FallbackLine). A borrowed line is another variant's, and a line of
// unknown tier has no known provenance: neither is read below the band.
func MeasuredIntercept(tier string, line itl.Model) bool {
	switch tier {
	case TierOLS, TierBySequences, TierFallback:
		return true
	case TierPinnedB, TierHeld, TierAboveBand:
		return math.Abs(line.B-itl.DefaultBaselineSec) > defaultBTolerance*itl.DefaultBaselineSec
	}
	return false
}

// LowestFill is the lowest fill the line is read at, below band, when the
// reading below the band is asked for (BelowBand.Read):
//
//   - band.Lo, the band's bottom, for an intercept that is a guess
//     (MeasuredIntercept), or when no floor was read below the band
//     (leastITL 0): with no evidence there, the line is not extrapolated;
//   - otherwise the fill at which the line reaches leastITL, the floor read
//     below the band, clamped to [0, band.Lo]: the line is read at the fill
//     itself, never below what the engines were seen to do there.
//
// A fill below the band is flagged BelowFittedBand either way. Measured on
// the Qwen3-32B P/D staircases at fills of 0.02 to 0.06, a held line read at
// the fill came within -5% to +1% of the mean TPOT the clients saw; read at
// the band's bottom, 0.15, it was 29% to 46% high.
func LowestFill(band FillBand, tier string, line itl.Model, leastITL float64) float64 {
	if !readsFloor(tier, line, leastITL) {
		return band.Lo
	}
	return min(max((leastITL-line.B)/line.A, 0), band.Lo)
}

// readsFloor reports whether LowestFill reads line down to the floor
// leastITL, rather than stopping at the band's bottom.
func readsFloor(tier string, line itl.Model, leastITL float64) bool {
	return MeasuredIntercept(tier, line) && line.A > 0 && leastITL > 0 && Finite(leastITL)
}

// lowestFill is the lowest fill d reads its line at: LowestFill when the
// reading below the band is asked for, the band's bottom otherwise.
func (d Decode) lowestFill() float64 {
	if !d.BelowBand.Read {
		return d.Band.Lo
	}
	return LowestFill(d.Band, d.Tier, d.Line, d.BelowBand.LeastITL)
}

// lowestFillAt is the lowest fill d reads its line at for a TPOT at fill k.
// Where k holds at least the sequences the floor was read at
// (BelowBand.LeastSequences) it is lowestFill, raised to LowestFill at the
// floor kept by count (BelowBand.ByCount) at k's own sequences where that
// floor reads above LeastITL: a replica running more sequences steps
// slower, and the engines' own floors by count say by how much, so the
// floor rises with the count, up to the band's bottom, and past the most
// sequences its readings ran
// (BelowBand.MostSequences) at the decode line's slope (floorFill); with
// that count unknown it raises nothing. Under them it is LowestFill at the floor kept by count at
// k's own sequences, never above LeastITL; a floor by count that reads no
// positive ITL there holds nothing up, and the line is read from its
// intercept, fill 0, as it is under any floor below B. extrapolated
// reports the second: the floor is read below every count it saw. A line
// whose intercept is a guess is never read below the band's bottom
// (LowestFill), so it is never extrapolated either.
func (d Decode) lowestFillAt(k float64) (fill float64, extrapolated bool) {
	least := d.BelowBand.LeastSequences
	if !d.BelowBand.Read || !(least > 0) || !Finite(least) || !readsFloor(d.Tier, d.Line, d.BelowBand.LeastITL) {
		return d.lowestFill(), false
	}
	n := CappedSequences(k, d.CapacityTokens, d.KVPerRequest, float64(d.ReplicaCap))
	if !(n < least) {
		if m, most := d.BelowBand.ByCount, d.BelowBand.MostSequences; itl.ValidModel(m.A, m.B) && most > 0 && Finite(most) {
			if f := m.A*min(n, most) + m.B; Finite(f) && f > d.BelowBand.LeastITL {
				return d.floorFill(f, k, n, most), false
			}
		}
		return d.lowestFill(), false
	}
	floor := d.BelowBand.LeastITL
	if m := d.BelowBand.ByCount; itl.ValidModel(m.A, m.B) {
		f := m.A*n + m.B
		if !(f > 0) {
			return 0, true
		}
		floor = min(floor, f)
	}
	return LowestFill(d.Band, d.Tier, d.Line, floor), true
}

// floorFill is the fill d's line is read at for the floor kept by count, f
// (ByCount read at k's own n sequences, or at the most sequences its
// readings ran where n is past them): the fill the line reaches f at,
// (f - B) / A, and past the most sequences that fill moved up by the fill
// the sequences past them hold, k less the fill the most hold. The floor's
// own line is not read past the counts its readings ran; the decode line,
// fitted over every reading, carries the floor on from there, so a replica
// running more sequences than any reading did steps slower by the line's
// slope. The read of the floor is held at the band's bottom, as LowestFill
// holds it; the carry past the most is added on top. Read unheld, a floor
// kept by count above the line at the band's bottom priced fleets that
// served past their knee: on a P/D staircase priced at the stated
// floor-B, every one of 6 steps it served at 2 decode read overloaded, and
// the controller's decode on another staircase fell under the forward
// minimum in 5 buckets, not 2.
//
// Held at the most sequences and at the band's bottom, every decode count
// that ran its replicas past the most read one TPOT: a sizer found the same
// TPOT at 3 and 4 replicas of a live fleet, and the replicas a p90 TPOT
// target needed fell from 6 to 3 between targets 0.5 ms apart.
// lowestFillAt reads it only where the intercept is measured (readsFloor),
// so A > 0 here.
//
// The floor at m = min(n, most) sequences was read on m sequences of the
// readings' own KV per request (BelowBand.KVPerRequest). Priced at another
// length, the same m sequences hold m (KVPerRequest - read) / CapacityTokens
// more fill, fewer where the request is shorter, and the fill moves by that:
// the line's slope prices context, whose attention the floor holds as the
// readings ran it. Carried past the most, the two together put the fill at
// k less the fill the most held in the readings. At the readings' own
// length the shift is 0, to the bit.
func (d Decode) floorFill(f, k, n, most float64) float64 {
	fill := min((f-d.Line.B)/d.Line.A, d.Band.Lo)
	if d.CapacityTokens > 0 && d.KVPerRequest > 0 {
		if n > most {
			fill += max(k-most*d.KVPerRequest/d.CapacityTokens, 0)
		}
		if read := d.BelowBand.KVPerRequest; read > 0 && Finite(read) && read != d.KVPerRequest {
			fill += min(n, most) * (d.KVPerRequest - read) / d.CapacityTokens
		}
	}
	return max(fill, 0)
}

// fleetScale is what the line is multiplied by at d's count, below the fleet
// the floor was read on (BelowBand.Replicas): the ITL that fleet is priced
// at for the same rate, held to its floor (readFill), over the line's own
// ITL there. That fleet's replicas run at fill seen*N/F, below the band a
// replica's fill being near proportional to its share of the arrivals (as
// flatAtFloor reads it). The line scaled by it passes through the figure
// the measured fleet is held to and rises with the line's slope from
// there, so fewer replicas never read faster than the fleet that ran, and
// the floor does not hold every count under it at one TPOT. 1 where the
// line reads above the floor at that fleet. ok is false at or above that
// fleet, with it unknown (0), or where the line reads no positive ITL.
func (d Decode) fleetScale(seen float64) (float64, bool) {
	f := d.BelowBand.Replicas
	if f < 1 || d.Replicas < 1 || d.Replicas >= f || !(seen > 0) || !Finite(seen) {
		return 0, false
	}
	kf := seen * float64(d.Replicas) / float64(f)
	at, _ := d.readFill(kf)
	held, line := d.itlAt(at), d.itlAt(kf)
	if !(line > 0) || !(held > 0) || !Finite(held/line) {
		return 0, false
	}
	return max(held/line, 1), true
}

// flatAtFloor reports whether a TPOT read at fill seen is held to a floor,
// lowest (lowestFillAt), that one replica more does not lower: the line
// reads under it, and the floor at the fill each replica would run with
// one more sharing the load, seen*N/(N+1), is the same. Below the band a
// replica's fill is near proportional to its share of the arrivals.
func (d Decode) flatAtFloor(seen, lowest float64) bool {
	if !(lowest > seen) || !(seen > 0) || d.Replicas < 1 {
		return false
	}
	lower, _ := d.lowestFillAt(seen * float64(d.Replicas) / float64(d.Replicas+1))
	return lower == lowest
}

// readFill is the fill d reads its line at for a replica at fill k: k,
// raised to the floor at k's own count (lowestFillAt) where the line reads
// under it. Every reader of the floor goes through it, so the knee, the
// admission chain, the TPOT-target inversion, the TTFT's decode step and the
// TPOT itself read one floor (issue
// llm-d-incubation/llm-d-scaling-manager#485). It rises with k: the line and
// the floor by count both do (itl.ValidModel needs A > 0). extrapolated
// reports the floor read below every count it saw, at a fill the old
// lowest-count floor would have held up (lowestFill above k), the cases
// ExtrapolatedBelowFloor names.
func (d Decode) readFill(k float64) (fill float64, extrapolated bool) {
	lowest, ext := d.lowestFillAt(k)
	return max(k, lowest), ext && d.lowestFill() > k
}

// fullPoint is where a replica saturates: the sequences it runs there, the
// fill those occupy, and the fill the line is read at.
type fullPoint struct {
	// slots is c, a whole number of sequences: the replica cap, or the
	// sequences the band's top holds, floor(band.Hi*C/KVreq), when that is
	// fewer. Kept as a float: a cap read as MaxInt64 is a number here, and
	// only the admission chain needs it as a count (maxSlots bounds that).
	slots float64
	// slotFill is the fill the slots occupy, c*KVreq/C: never above band.Hi.
	slotFill float64
	// fill is k_full, the fill the line is read at: slotFill, raised to
	// the floor at the slots' own count (readFill) when the slots fill less
	// than that (a line without a measured intercept is read no lower than
	// the band's bottom).
	fill float64
	// by is what set the slots.
	by Bound
	// belowBand is slotFill < band.Lo: the knee sits below the band the line
	// was fitted over.
	belowBand bool
	// extrapolated is the knee read at the floor by count below every count
	// the floor saw (readFill).
	extrapolated bool
}

// slotLimits is the lowest of the limits on a replica's sequences (LeastOf):
// the batch cap, which the engine's flags state, the sequences the band's
// top holds, floor(band.Hi*C/KVreq), which the policy's band sets, and the
// sequences the line's top reading holds (fitTopSlots), a lower bound. The
// batch cap is given first, so it names a tie, and the band's top before the
// fit's. Where a k2 was measured (SaturatedKV), the sequences it holds,
// floor(SaturatedKV/KVreq), are the last: a measured k2 names the knee only
// where it is under the others. The measured ceiling (measuredSlots) is
// among them only on ceilingKnee's copy.
func (d Decode) slotLimits() Least {
	limits := []Limit{
		{By: BoundBatchCap, Value: float64(d.ReplicaCap), Source: LimitStated},
		{By: BoundBandTop, Value: math.Floor(d.Band.Hi * d.CapacityTokens / d.KVPerRequest), Source: LimitDerived},
		d.fitTopSlots(),
	}
	if d.ceilingSlots {
		limits = append(limits, d.measuredSlots())
	}
	if d.SaturatedKV > 0 && Finite(d.SaturatedKV) {
		limits = append(limits, Limit{By: BoundKVAtSaturation, Value: math.Floor(d.SaturatedKV / d.KVPerRequest), Source: LimitMeasured})
	}
	return LeastOf(limits...)
}

// fitTopSlots is the sequences the fill FitTop holds, floor(FitTop*C/KVreq)
// and at least one, as a lower bound (BoundFitTop): the line was read up to
// there. A FitTop at or under the band's bottom is read at the bottom: the
// line is priced over the band at the least, as below it (lowestFill). Not
// seen where FitTop is unknown (0), not finite, or at or above the band's
// top, which then binds.
func (d Decode) fitTopSlots() Limit {
	top := d.FitTop
	if !(top > 0) || !Finite(top) || top >= d.Band.Hi {
		return NotSeen(BoundFitTop)
	}
	top = max(top, d.Band.Lo)
	return Limit{By: BoundFitTop, Value: max(math.Floor(top*d.CapacityTokens/d.KVPerRequest), 1), Source: LimitLowerBound}
}

// full is the replica's saturation point. The knee and the admission chain
// both saturate at it, so the two never disagree about where a rate stops
// being carried.
func (d Decode) full() fullPoint {
	m := d.slotLimits()
	p := fullPoint{slots: m.Value, by: m.By}
	p.slotFill = p.slots * d.KVPerRequest / d.CapacityTokens
	p.fill = min(p.slotFill, d.Band.Hi) // a rounding above Hi reads Hi, as chainMu does
	if p.slotFill < d.Band.Lo {
		p.fill, p.extrapolated = d.readFill(p.slotFill)
		p.belowBand = true
	}
	return p
}

// flags is BelowFittedBand when the knee sits below the band, and
// ExtrapolatedBelowFloor when it is read at the floor by count below every
// count the floor saw.
func (p fullPoint) flags() []Flag {
	var flags []Flag
	if p.belowBand {
		flags = append(flags, BelowFittedBand)
	}
	if p.extrapolated {
		flags = append(flags, ExtrapolatedBelowFloor)
	}
	return flags
}

// replicaRate is lambda_rep(k), one replica's request rate at fill k: the
// sequences resident there, capped at the slots (CappedSequences), each
// advancing a token every ITL(seenFill(k)), ITL(k) for Poisson arrivals,
// over the output length.
func (d Decode) replicaRate(k float64) float64 {
	seqs := CappedSequences(k, d.CapacityTokens, d.KVPerRequest, d.full().slots)
	itlSec := d.itlAt(d.seenFill(k))
	if !(seqs > 0) || !(itlSec > 0) {
		return 0
	}
	return seqs / d.residence(itlSec)
}

// burstFill is the fill of the sequences a request finds running beside it
// over what Poisson arrivals give it, from ArrivalCV2 (issue
// llm-d-incubation/llm-d-scaling-manager#291). Little's law gives the time
// average fill k; a request is counted where requests arrive, and clustered
// arrivals put more of them beside it. For a stationary arrival stream with
// interarrival squared coefficient of variation Ca^2, the arrivals expected
// beside a typical one, beyond the rate's share, number Ca^2 - 1 in all (the
// counts' variance over a long window is Ca^2 times their mean); each of N_d
// decode replicas, taking a share 1/N_d of them at random (Bernoulli
// splitting), holds (Ca^2 - 1)/N_d of them. They are taken as all overlapping the request's residence, which
// holds where the residence is long against the clusters (a residence of
// hundreds of steps): where it is not, this reads a request's fill high.
// The line was fitted on what the engines measured at their own arrivals
// (Poisson for every recording that states none), so only the excess over
// Poisson is priced, and a Ca^2 at or below 1 prices none: a smoother
// stream would read a lower TPOT, which no recording has shown.
func (d Decode) burstFill() float64 {
	if !Finite(d.ArrivalCV2) || !(d.ArrivalCV2 > 1) || d.Replicas < 1 {
		return 0
	}
	return (d.ArrivalCV2 - 1) / float64(d.Replicas) * d.KVPerRequest / d.CapacityTokens
}

// seenFill is the fill a request runs at where the time average is k: k and
// the burst's fill (burstFill), never past k_full, where the slots are
// full, nor under k.
func (d Decode) seenFill(k float64) float64 {
	e := d.burstFill()
	if e == 0 {
		return k
	}
	return max(k, min(k+e, d.full().fill))
}

// SeenFill is the fill a request runs at where the replica's time average is
// k (Basis.Fill): k itself for Poisson arrivals, higher where they cluster
// (ArrivalCV2 above 1). The line is read there, so a caller checking a fill
// against what was observed checks this one.
func (d Decode) SeenFill(k float64) float64 {
	return d.seenFill(k)
}

// residence is a request's seconds on the replica at step time itlSec:
// HeldBefore, then the steps after it (steps).
func (d Decode) residence(itlSec float64) float64 {
	return d.HeldBefore + d.steps()*itlSec
}

// steps is the output steps a request takes on the replica after
// HeldBefore: OL with none, OL - 1 with one, since the decode engine's TTFT
// that HeldBefore is read from ends at the first output token, so its step
// is already in it.
func (d Decode) steps() float64 {
	if d.HeldBefore > 0 {
		return max(d.OutputTokens-1, 0)
	}
	return d.OutputTokens
}

// chainMu is the rate a replica holding m sequences completes them:
// m / residence(ITL(k_m)), OL * ITL(k_m) with no HeldBefore, with k_m = m*KVreq/C raised to the floor at m's own
// count (readFill) and clamped to band.Hi
// (below the band only a measured intercept is read at the fill itself). The
// admission chain's state m completes at chainMu(min(m, c)), and the knee is
// N_d * chainMu(c): one formula, so the chain and the knee saturate at the
// same rate by construction.
//
// A served rate (Decode.Served) holds it to at least the rate the fleet that
// ran completed requests at (servedMu): only near the full state, where the
// line's residence is longer than that fleet's could have been.
//
// It is read on the steps capacity is read on (capacity), so the chain
// saturates at the knee under a TPOT anchor's scale too.
func (d Decode) chainMu(m float64) float64 {
	mu := d.capacity().lineChainMu(m)
	if f := d.servedMu(m, d.full().slots); f > mu {
		return f
	}
	return mu
}

// lineChainMu is chainMu on the line alone, with no served rate.
func (d Decode) lineChainMu(m float64) float64 {
	k, _ := d.readFill(m * d.KVPerRequest / d.CapacityTokens)
	k = min(k, d.Band.Hi)
	return m / d.residence(d.itlAt(k))
}

// kneeRate is the fleet's knee, N_d * chainMu(c): N_d * c / residence(ITL(k_full)),
// N_d * c / (OL * ITL(k_full)) with no HeldBefore.
func (d Decode) kneeRate() float64 {
	k, _ := d.kneeBound()
	return k
}

// boundWords is ", bound by <resource>" where the knee is set by a
// resource past the batch cap and the band top (a measured k2, or a pod
// resource row), for a refusal's detail (the day plan's DayRefusal.Detail);
// "" where the slots' own bound set it, so those details read as before.
func (d Decode) boundWords() string {
	_, by := d.kneeBound()
	if len(by) == 0 || by[0] == BoundBatchCap || by[0] == BoundBandTop {
		return ""
	}
	return ", bound by " + string(by[0])
}

// kneeBound is the knee and what set it: the slots' bound (full), or the
// resource whose row's fleet knee is under it (Resources, FleetKneeOf), the
// resource then named alone; either held to at least the rate a fleet of
// the variant served stably (servedKnee), BoundServed where that is over
// it. Steps Scaled under 1 are held first to the knee the same Decode reads
// unscaled (StepScale), named by what set that knee.
func (d Decode) kneeBound() (float64, []Bound) {
	k, by := d.lineKneeBound()
	if s := d.StepScale; s > 0 && s < 1 {
		u := d.stepsTimes(1 / s)
		if c, cb := u.lineKneeBound(); c < k {
			k, by = c, cb
		}
	}
	if f := d.servedKnee(); f > k {
		return f, []Bound{BoundServed}
	}
	return k, []Bound{by}
}

// capacity is d on the steps its capacity is read on: the slower of its
// steps as scaled and as measured (StepScale). A scale under 1 moves the
// latency only, so the fill a rate sets, the admission chain and the
// gate's share are read on the unscaled steps, as the knee is
// (kneeBound); a scale over 1 is read as it stands, the safe side. The
// TPOT at that fill stays the scaled steps' (tpotAt). The result of a
// scale under 1 carries none; capacity is idempotent.
func (d Decode) capacity() Decode {
	if s := d.StepScale; s > 0 && s < 1 {
		d = d.stepsTimes(1 / s)
		d.StepScale = 1
	}
	return d
}

// lineKneeBound is kneeBound on the steps as they stand: no served rate,
// no unscaled knee.
func (d Decode) lineKneeBound() (float64, Bound) {
	p := d.full()
	k, by := float64(d.Replicas)*d.lineChainMu(p.slots), p.by
	if len(d.Resources) > 0 {
		n := max(d.Replicas, 1)
		if r := FleetKneeOf(d.Resources, RowsAt(d.Resources, k, n), n); r.OK && r.Value < k {
			k, by = r.Value, r.By
		}
	}
	return k, by
}

// fillAtReplicaRate is the closed-form fill one replica runs at while it
// carries lam requests a second (Little's law, residence H + S*ITL(k), H
// the HeldBefore, S its steps):
//
//	k(lam) = lam*(H + S*B) / (C/KVreq - lam*S*A)
//
// It is valid while the denominator is positive and the sequences are under
// the slots (the fill under slotFill); ok is false past that, where the
// replica is saturated. With clustered arrivals (burstFill e) a request's
// steps run at ITL(k + e), so its residence is H + S*ITL(k + e):
//
//	k(lam) = lam*(H + S*B + S*A*e) / (C/KVreq - lam*S*A)
//
// while k + e is under k_full, and lam*(H + S*ITL(k_full))*KVreq/C past it.
// With a batch term the rate has no closed form, and the fill is found by
// bisection (fillAtReplicaRateBisected), on the same residence. With a
// single-sequence share (SingleStepShare) the intercept depends on the fill,
// and the closed form is iterated to its fixed point (fillAtStepShare).
func (d Decode) fillAtReplicaRate(lam float64) (k float64, ok bool) {
	k, ok, _ = d.servedFillAtReplicaRate(lam)
	return k, ok
}

// servedFillAtReplicaRate is fillAtReplicaRate, and whether the fill is the
// served rate's (servedFill): past the line's own knee, where a fleet of the
// variant was measured to carry lam a replica, the replica is read with its
// slots full. The fill is read on the steps capacity is read on
// (capacity): a TPOT anchor's scale under 1 does not lower it.
func (d Decode) servedFillAtReplicaRate(lam float64) (k float64, ok, served bool) {
	d = d.capacity()
	if k, ok = d.lineFillAtReplicaRate(lam); ok {
		return k, true, false
	}
	if k, ok = d.servedFill(lam); ok {
		return k, true, true
	}
	return 0, false, false
}

// lineFillAtReplicaRate is fillAtReplicaRate on the line alone.
func (d Decode) lineFillAtReplicaRate(lam float64) (k float64, ok bool) {
	if !d.Batch.IsZero() {
		return d.fillAtReplicaRateBisected(lam)
	}
	if d.SingleStepShare != 0 {
		return d.fillAtStepShare(lam)
	}
	s := d.steps()
	den := d.CapacityTokens/d.KVPerRequest - lam*s*d.Line.A
	if !(den > 0) {
		return 0, false
	}
	// With no HeldBefore the sum is left out, so the controller's figure is
	// the same to the last bit as before the term; so too with no burst.
	e := d.burstFill()
	switch {
	case e > 0:
		k = lam * (d.HeldBefore + s*d.Line.B + s*d.Line.A*e) / den
		if kf := d.full().fill; k+e > kf {
			k = lam * d.residence(d.Line.ITLAt(kf)) * d.KVPerRequest / d.CapacityTokens
		}
	case d.HeldBefore > 0:
		k = lam * (d.HeldBefore + s*d.Line.B) / den
	default:
		k = lam * s * d.Line.B / den
	}
	if !Finite(k) || k > d.full().slotFill {
		return 0, false
	}
	return k, true
}

// KneeRate is the rate, in requests per second over the fleet, at which the
// decode replicas saturate, N_d * c / residence(ITL(k_full)) (question 2, step 1):
// the knee. Basis.KneeRate repeats it, Basis.Fill is k_full, Basis.BoundBy
// names whether the band's top or the batch cap set the slots, and
// BelowFittedBand flags a knee read at the band's bottom because the slots
// fill less than it.
func KneeRate(d Decode) Result {
	if u := d.check(); u != nil {
		return *u
	}
	if !d.Prefill.IsZero() {
		return d.shareKneeAnswer()
	}
	return d.kneeAnswer()
}

func (d Decode) kneeAnswer() Answer {
	p := d.full()
	knee, by := d.kneeBound()
	flags := p.flags()
	if by[0] == BoundServed {
		flags = append(flags, DecodeServedFloor)
	}
	return Answer{Value: knee, Flags: flags, Basis: Basis{Fill: p.fill, KneeRate: knee, BoundBy: by, Tier: d.Tier, Kappa: d.kappaAt(knee)}}
}

// checkRate refuses a rate that is not a finite, non-negative number of
// requests per second.
func checkRate(rate float64) *Unanswerable {
	if Finite(rate) && rate >= 0 {
		return nil
	}
	u := refuse(InvalidInput, fmt.Sprintf("rate %g, want a finite rate of at least 0", rate))
	return &u
}

// FillAtRate is the KV fill each decode replica runs at while the fleet
// carries rate requests a second, shared evenly: the closed form k(lambda_rep)
// with lambda_rep = rate / N_d. Saturated at or above the knee.
func FillAtRate(d Decode, rate float64) Result {
	if u := d.check(); u != nil {
		return *u
	}
	if !d.Prefill.IsZero() {
		return d.shareFillAtRate(rate)
	}
	return d.fillAtRate(rate)
}

func (d Decode) fillAtRate(rate float64) Result {
	if u := checkRate(rate); u != nil {
		return *u
	}
	knee := d.kneeRate()
	if rate >= knee {
		return refuse(Saturated, fmt.Sprintf("rate %.4g r/s at or above the knee %.4g r/s%s", rate, knee, d.boundWords()))
	}
	k, ok, served := d.servedFillAtReplicaRate(rate / float64(d.Replicas))
	if !ok {
		return refuse(Saturated, fmt.Sprintf("no fill carries %.4g r/s", rate))
	}
	var flags []Flag
	if served {
		flags = []Flag{DecodeServedFloor}
	}
	return Answer{Value: k, Flags: flags, Basis: Basis{Fill: k, KneeRate: knee, Tier: d.Tier, Kappa: d.kappaAt(rate)}}
}

// TPOTTarget is a TPOT service level: the mean, or a percentile over requests
// of each request's own TPOT, (e2e - TTFT)/(output tokens - 1).
type TPOTTarget struct {
	// Seconds is the target.
	Seconds float64
	// Percentile is q in (0, 1) for a per-request percentile, or 0 for the
	// mean.
	Percentile float64
	// OverTokenGaps asks for a percentile over individual token gaps (ITL)
	// rather than over requests. It is refused: nothing models the spread of
	// single steps (TokenGapPercentile).
	OverTokenGaps bool
	// Ratio is R_q, the q-th percentile of per-request TPOT over its mean.
	// Required for a percentile; ignored for the mean.
	Ratio TPOTRatio
}

// TPOTRatio is R_q: learned from a TPOT histogram (TPOTRatioFromWindows), or
// assumed by the caller. A zero Value is "no ratio".
type TPOTRatio struct {
	// Value is the global R_q, read from every window.
	Value float64
	// Assumed marks a ratio the caller supplied rather than learned; answers
	// priced with it carry AssumedTPOTRatio.
	Assumed bool
	// ByFill is R_q by KV-fill bucket, rising with the fill; nil prices Value
	// at every fill. A percentile is priced at the R_q of the fill it is read
	// at (At).
	ByFill []FillRatio
	// Analytic, when set, prices the percentile on the decode station's own
	// state (decode_tail.go) in place of Value and ByFill: R_q exp(m_q) at
	// every fill, the C36 margin included.
	Analytic *AnalyticTail
	// Lower is the least R_q the histogram allows: the q bucket's lower
	// edge over the window's mean, at the rank Value is read at. Value
	// reads the bucket at or above the true quantile, so a percentile priced
	// at Value is an upper bound, and one under Lower times the mean is
	// below what any request ran. 0 where it was not read (an assumed or
	// analytic ratio, the mean).
	Lower float64
}

// one is the multiplier of the mean: R_q = 1 at every fill.
func one() TPOTRatio { return TPOTRatio{Value: 1} }

// ratio resolves the multiplier a target applies to the mean ITL: 1 for the
// mean, R_q for a percentile, with the flags it brings.
func (t TPOTTarget) ratio() (TPOTRatio, []Flag, *Unanswerable) {
	var u Unanswerable
	curve := t.Ratio.check()
	switch {
	case t.OverTokenGaps:
		u = refuse(TokenGapPercentile, "percentiles over token gaps are not modelled; use a per-request TPOT percentile")
	case t.Percentile == 0:
		return one(), nil, nil
	case !(t.Percentile > 0 && t.Percentile < 1):
		u = refuse(InvalidInput, fmt.Sprintf("TPOT percentile %g, want 0 < q < 1", t.Percentile))
	case t.Ratio.Analytic != nil:
		if bad := t.Ratio.Analytic.check(); bad != nil {
			u = *bad
			break
		}
		if t.Ratio.Analytic.Q != t.Percentile {
			u = refuse(InvalidInput, fmt.Sprintf("analytic tail for q %g asked for q %g", t.Ratio.Analytic.Q, t.Percentile))
			break
		}
		return t.Ratio, []Flag{AnalyticTPOTTail}, nil
	case t.Ratio.Value == 0:
		u = refuse(NoTPOTHistogram, fmt.Sprintf("no R_q for the p%g TPOT: no histogram and none assumed", 100*t.Percentile))
	case !Finite(t.Ratio.Value) || !(t.Ratio.Value >= 1):
		u = refuse(InvalidInput, fmt.Sprintf("R_q %g, want a finite ratio of at least 1", t.Ratio.Value))
	case curve != nil:
		u = *curve
	default:
		var flags []Flag
		if t.Ratio.Assumed {
			flags = append(flags, AssumedTPOTRatio)
		}
		return t.Ratio, flags, nil
	}
	return TPOTRatio{}, nil, &u
}

// tpotAtFill is ITL(k) times R_q at k, and whether the global R_q stood in
// for a thin fill bucket there.
func (d Decode) tpotAtFill(k float64, r TPOTRatio) (float64, bool) {
	rk, global := r.At(k)
	return d.itlAt(k) * rk, global
}

// fillForTPOT is the fill k* at which ITL(k) times R_q(k) reaches t. With
// one ratio and no batch term it is the closed form (t/R_q - B)/A; with a
// batch term, an analytic tail (decode_tail.go) or a single-sequence share
// (SingleStepShare) it is bisected
// (fillForTPOTBisected). With R_q by fill the product
// rises strictly in k (A and B are positive and R_q never falls), so k* is
// found by bisection on [lo, 1]; past a full cache R_q is flat at its last
// bucket, and the closed form at that ratio is exact there. R_q steps up at a
// bucket's edge, where the product can jump past t: the bisection returns the
// side below t, so the fill answered never prices a TPOT above the target.
// The flag says the global R_q stood in for a thin bucket at k*.
func (d Decode) fillForTPOT(t float64, r TPOTRatio, lo float64) (float64, bool) {
	if !d.Batch.IsZero() || r.Analytic != nil || d.SingleStepShare != 0 {
		return d.fillForTPOTBisected(t, r, lo)
	}
	if len(r.ByFill) == 0 {
		return (t/r.Value - d.Line.B) / d.Line.A, false
	}
	if at, _ := d.tpotAtFill(1, r); at < t {
		r1, global := r.At(1)
		return (t/r1 - d.Line.B) / d.Line.A, global
	}
	hi := 1.0
	for range 100 {
		mid := (lo + hi) / 2
		if mid == lo || mid == hi {
			break
		}
		if at, _ := d.tpotAtFill(mid, r); at < t {
			lo = mid
		} else {
			hi = mid
		}
	}
	_, global := r.At(lo)
	return lo, global
}

// MeanTPOT is the mean TPOT, in seconds, of a request on a replica whose
// time-average fill is k: the line read at the fill the request sees
// (SeenFill), held up by the floor at its own count (readFill), as
// SLOAtReplicas prices its MeanTPOT at the fill it answers. It is the one
// mean the capacity planner and the controller's slo analyzer read
// (slo.SwitchTPOTBelowBand, issue
// llm-d-incubation/llm-d-scaling-manager#169, item 3): each side's line,
// floor below the band (BelowBand) and capacity go in, one figure comes
// out. d is not checked: a Decode SLOAtReplicas refuses reads its line as
// it stands, NaN where that reads none.
func (d Decode) MeanTPOT(k float64) float64 {
	return d.tpotRead(d.seenFill(k), one())
}

// tpotRead is the TPOT, times R_q, a request running at fill k prices: the
// line read at readFill(k), held up by the floor at k's own count.
func (d Decode) tpotRead(k float64, r TPOTRatio) float64 {
	f, _ := d.readFill(k)
	v, _ := d.tpotAtFill(f, r)
	return v
}

// fillForTPOTRead is the fill k* at which tpotRead reaches t, the floor read
// at each count searched. A target the line meets above lowestFill is
// fillForTPOT's, from lowestFill, where the floor at that fill's own count
// (lowestFillAt) does not hold the line up there. Otherwise it is met, if at
// all, at fewer sequences: a target at or under the line at lowestFill, or
// one the floor by count above the fewest sequences holds up. tpotRead
// rises with k, so k* is bisected on [0, that fill] and the side below t
// returned, as fillForTPOT does. Its one caller has refused a target at or
// under tpotRead(0).
func (d Decode) fillForTPOTRead(t float64, r TPOTRatio) (float64, bool) {
	hi := d.lowestFill()
	if at, _ := d.tpotAtFill(hi, r); at < t {
		k, global := d.fillForTPOT(t, r, hi)
		if f, _ := d.lowestFillAt(k); !(f > k) {
			return k, global
		}
		hi = k
	}
	lo := 0.0
	for range 200 {
		mid := (lo + hi) / 2
		if mid == lo || mid == hi {
			break
		}
		if d.tpotRead(mid, r) < t {
			lo = mid
		} else {
			hi = mid
		}
	}
	f, _ := d.readFill(lo)
	_, global := r.At(f)
	return lo, global
}

// RateQuery is question 1's input beyond the fleet.
type RateQuery struct {
	// Target is the TPOT service level.
	Target TPOTTarget
	// Headroom places the operating-point cap at Headroom times the knee: the
	// scaling policy's scaleUpThreshold, 0.85 by default. Valid in (0, 1]; 1
	// lifts the cap, and the knee alone bounds the rate. Anything else is
	// InvalidInput.
	Headroom float64
}

// RateForTPOT answers question 1 for decode: the largest rate, in requests per
// second over the fleet, at which the replicas hold the TPOT target
// (docs/proposals/slo-capacity-planner.md, "Question 1").
//
// It inverts ITL(k)*R_q(k) = t (fillForTPOT; k* = (t/R_q - B)/A with one R_q,
// and R_q = 1 for the mean), the line read through the floor at each count
// searched (fillForTPOTRead), refuses with TargetBelowFloor when the floor at
// the fewest sequences, tpotRead(0), already reaches t, clamps k* to k_full,
// and prices N_d * lambda_rep(k*). The rate is then capped at the operating
// point, headroom times the knee, because past it the admission wait is no
// longer small; a headroom of 1 lifts the cap. The measured ceiling
// (ceilingKnee) then caps it as it stands, not scaled by the headroom, named
// BoundMeasuredSequences. A final fill below the band is
// flagged BelowFittedBand, and one priced at the floor by count below every
// count the floor saw ExtrapolatedBelowFloor, as SLOAtReplicas's TPOT is.
// A target under the floor measured at the fewest sequences the floor saw
// (measuredFloor) by no more than the line's own error is answered at that
// floor instead, flagged TargetWithinFloorError (atFloorWithinError); one
// under it by more is refused as TargetBelowFloor, not reachable by adding
// replicas (belowMeasuredFloor). Both read one floor and one edge
// (floorWindow).
//
// Basis.Uncapped is the rate the target alone allows, Basis.Fill the fill the
// answer runs at, Basis.Floor the floor at its own count, and Basis.BoundBy
// what set the rate.
func RateForTPOT(d Decode, q RateQuery) Result {
	if u := d.check(); u != nil {
		return *u
	}
	if !d.Prefill.IsZero() {
		return d.shareRateForTPOT(q)
	}
	t := q.Target
	if !Finite(t.Seconds) || !(t.Seconds > 0) {
		return refuse(InvalidInput, fmt.Sprintf("TPOT target %g s", t.Seconds))
	}
	r, flags, u := t.ratio()
	if u != nil {
		return *u
	}
	if !(q.Headroom > 0 && q.Headroom <= 1) {
		return refuse(InvalidInput, fmt.Sprintf("headroom %g, want 0 < headroom <= 1 for question 1", q.Headroom))
	}
	// A target under the measured floor's edge is refused first, in the
	// words of that floor, the one the plain words read: the lowest TPOT
	// measured, not the one extrapolated to no sequences.
	if u := d.belowMeasuredFloor(t.Seconds, r); u != nil {
		return *u
	}
	// The lowest TPOT any rate prices is the one at fill 0, read at the
	// floor of the fewest sequences (readFill): under the floor's counts the
	// floor by count sits below lowestFill's.
	least := d.tpotRead(0, r)
	if least >= t.Seconds {
		if rq0, _ := r.At(0); Finite(rq0) {
			if u := unresolvedPercentile(t.Seconds, least, least, rq0, r); u != nil {
				return *u
			}
		}
		return refuse(TargetBelowFloor, fmt.Sprintf("target %.4g ms at or below the floor %.4g ms", 1000*t.Seconds, 1000*least))
	}
	if u := d.nearFloor(t.Seconds, least, r); u != nil {
		return *u
	}
	p := d.full()
	k, global := d.fillForTPOTRead(t.Seconds, r)
	// A target under the floor at the fewest sequences its readings ran, by
	// no more than the line's own error, is answered at that floor, not
	// below every count the floor saw (atFloorWithinError).
	held := false
	if kf, g, ok := d.atFloorWithinError(t.Seconds, k, r); ok {
		k, global, held = kf, g, true
	}
	by := []Bound{BoundTPOT}
	e := d.burstFill()
	// Under a burst a target met at k_full itself is met at every fill a
	// request can see, so it is the knee's too (>=, not >): with none the
	// bound stays the target's at k_full, as before.
	clamped := k > p.fill || (e > 0 && k >= p.fill)
	if clamped {
		k, by = p.fill, []Bound{p.by}
	}
	// k is the fill a request runs at (seenFill); the replica's own is the
	// burst's fill (burstFill) under it. A target a request misses at the
	// burst alone has no rate.
	if e > 0 && !clamped {
		if k <= e {
			burstFloor := d.tpotRead(e, r)
			return refuse(TargetBelowFloor, fmt.Sprintf("target %.4g ms at or below the TPOT the arrivals' clustering alone prices, %.4g ms",
				1000*t.Seconds, 1000*burstFloor))
		}
		k -= e
	}
	// below is whether the line is read under the band: at the fill a
	// request sees (seenFill), not the replica's time average. Set once per
	// place k is set, and flagged once, at the end.
	below := d.seenFill(k) < d.Band.Lo
	if clamped {
		below = p.belowBand
	}
	knee, kneeBy := d.kneeBound()
	// The target sets the fill on the scaled steps (the latency); the rate
	// that fill carries is read on the steps capacity is read on, so a
	// scale under 1 never reads a rate past the knee it is held to.
	uncapped := float64(d.Replicas) * d.capacity().replicaRate(k)
	if !Finite(uncapped) || !(uncapped > 0) {
		return refuse(NoLine, fmt.Sprintf("the line prices no rate at fill %g", k))
	}
	rate := uncapped
	// A headroom of 1 is no cap: the knee bounds the rate, and the
	// operating point is not named (NotSeen). The cap is given first, so on
	// a tie it is named first and the rate stays the one the target set.
	// The knee is given last: the target's fill k_full carries the slots'
	// knee, but a resource row can set the knee under it (kneeBound), and
	// at a headroom of 1 nothing else holds the rate there. On a tie the
	// rate stays the target's, and both are named, the target's first.
	op := NotSeen(BoundOperatingPoint)
	if q.Headroom < 1 {
		op.Value = q.Headroom * knee
	}
	m := LeastOf(op, Limit{By: by[0], Value: rate}, Limit{By: kneeBy[0], Value: knee})
	switch {
	case m.Value < rate && m.By != BoundOperatingPoint:
		// The knee under the target's rate: the fill its rate holds
		// (saturationFill), the slots' own where they set it.
		rate, k, by = knee, d.saturationFill(), m.BoundBy
		below = d.seenFill(k) < d.Band.Lo
		if k == p.fill {
			below = p.belowBand
		}
	case m.By != BoundOperatingPoint:
		// The target's rate, or a tie with the knee at it: the rate stays
		// the target's, and a knee equal to it is named after it.
		by = m.BoundBy
	case m.By == BoundOperatingPoint:
		// A cap under the rate sets it alone; one equal to it is a tie, and
		// both are named.
		if len(m.BoundBy) == 1 {
			// The cap's own fill, from the closed form. Below the knee it
			// exists; if it did not, the answer would have no fill to stand
			// on, so it is refused rather than reported at the uncapped one.
			kop, ok := d.fillAtReplicaRate(m.Value / float64(d.Replicas))
			if !ok {
				return refuse(Saturated, fmt.Sprintf("no fill carries the operating point %.4g r/s", m.Value))
			}
			rate, k, below = m.Value, kop, kop < d.Band.Lo
		}
		by = m.BoundBy
	}
	// The measured ceiling caps the rate as it stands, after the headroom,
	// which it is not scaled by (ceilingKnee): an edge of the data, not a
	// knee.
	if ck, kf, ok := d.ceilingKnee(); ok && ck < rate {
		rate, k, by = ck, kf, []Bound{BoundMeasuredSequences}
		below = d.seenFill(k) < d.Band.Lo
	}
	if below {
		flags = append(flags, BelowFittedBand)
	}
	// The floor is the one at the answer's own count, as tpotAt reports it.
	seen := d.seenFill(k)
	lowest, _ := d.lowestFillAt(seen)
	floor, _ := d.tpotAtFill(lowest, r)
	if _, extrapolated := d.readFill(seen); extrapolated {
		flags = append(flags, ExtrapolatedBelowFloor)
	}
	if held {
		flags = append(flags, TargetWithinFloorError)
	}
	// The thin bucket's stand-in matters only where the target sets the rate:
	// k* is then the answer's fill.
	if global && slices.Contains(by, BoundTPOT) {
		flags = append(flags, GlobalTPOTRatio)
	}
	return Answer{Value: rate, Flags: flags, Basis: Basis{
		Fill: k, KneeRate: knee, Floor: floor, Uncapped: uncapped, BoundBy: by, Tier: d.Tier,
	}}
}

// ReplicasQuery is question 2's input beyond the fleet: where to operate, and
// which TPOT percentile to report besides the mean. Set exactly one of
// Headroom and Rate; both set, or neither, is InvalidInput.
type ReplicasQuery struct {
	// Headroom places the operating point at Headroom times the knee: the
	// scaling policy's scaleUpThreshold, 0.85 by default. Valid in (0, 1):
	// unlike question 1, where 1 lifts the cap, question 2 refuses 1, because
	// the knee itself is a point no fill carries (ask KneeRate for it).
	Headroom float64
	// Rate is the operating rate in requests per second over the fleet, in
	// place of Headroom times the knee (--rate). Valid when finite and
	// positive; at or above the knee it is Saturated.
	Rate float64
	// PercentileTarget, when not nil, asks for the TPOT at that per-request
	// percentile as well as the mean (its Percentile, Ratio and
	// OverTokenGaps; Seconds is ignored). Nil asks for the mean only.
	PercentileTarget *TPOTTarget
}

// DecodeSLO is question 2's decode answer. Each field is its own Result, so a
// percentile refused for want of a histogram leaves the mean answered.
type DecodeSLO struct {
	// KneeRate is the saturation rate, requests per second over the fleet.
	KneeRate Result
	// Rate is the operating rate the TPOTs are priced at.
	Rate Result
	// MeanTPOT is the mean TPOT there, in seconds.
	MeanTPOT Result
	// PercentileTPOT is the per-request TPOT percentile there, in seconds.
	//
	// NIL WHEN NO PERCENTILE WAS ASKED (ReplicasQuery.PercentileTarget nil):
	// neither an answer nor a refusal. Check it before a type switch;
	// ExitCode skips it.
	PercentileTPOT Result
}

// SLOAtReplicas answers question 2 for decode: the knee, the operating rate
// below it, and the TPOT held there (docs/proposals/slo-capacity-planner.md,
// "Question 2"). The TPOT is the line at the closed-form fill, as the mean and,
// when asked, times R_q; it never beats the floor, ITL(lowestFill) (times
// R_q). A fill below the band is flagged BelowFittedBand and read at the fill
// itself for a measured intercept, at the band's bottom otherwise.
//
// At a rate at or past the knee, or one no fill carries, Rate is refused
// Saturated and the TPOTs are answered at the saturation fill
// (saturationFill), flagged PastKneeFlags: the forward never refuses. A rate
// past the measured ceiling (ceilingKnee) is refused; under the knee its
// TPOTs are the line's at the rate's own fill (PastMeasuredFlags), past it
// they are read as past the knee, at no fill under the one the rate needs,
// so more rate never shows a shorter TPOT. The operating point at a
// headroom is held to the ceiling, not to headroom times it.
func SLOAtReplicas(d Decode, q ReplicasQuery) DecodeSLO {
	// every refuses each asked-for field with u.
	every := func(out DecodeSLO, u Unanswerable) DecodeSLO {
		out.Rate, out.MeanTPOT = u, u
		if q.PercentileTarget != nil {
			out.PercentileTPOT = u
		}
		return out
	}
	if u := d.check(); u != nil {
		return every(DecodeSLO{KneeRate: *u}, *u)
	}
	if !d.Prefill.IsZero() {
		return d.shareSLOAtReplicas(q)
	}
	out := DecodeSLO{KneeRate: d.kneeAnswer()}
	knee := d.kneeRate()

	var rate float64
	var rateBy []Bound
	switch {
	case q.Rate != 0 && q.Headroom != 0:
		return every(out, refuse(InvalidInput, fmt.Sprintf("rate %g and headroom %g both set; set one", q.Rate, q.Headroom)))
	case q.Rate != 0:
		rate = q.Rate // fillAtRate refuses a negative or non-finite one
	// Question 2 operates below the knee: at a headroom of 1 the operating
	// point is the knee itself, where no fill carries the rate and the
	// admission wait is unbounded.
	case !(q.Headroom > 0 && q.Headroom < 1):
		return every(out, refuse(InvalidInput, fmt.Sprintf("headroom %g, want 0 < headroom < 1 for question 2", q.Headroom)))
	default:
		rate, rateBy = q.Headroom*knee, []Bound{BoundOperatingPoint}
	}
	// The measured ceiling (ceilingKnee): the operating point is held to it,
	// not to headroom times it; a rate asked past it is refused as past the
	// knee, its TPOTs read at the ceiling's fill.
	ck, ckFill, capped := d.ceilingKnee()
	atCeiling := capped && q.Rate == 0 && ck < rate
	if atCeiling {
		rate, rateBy = ck, []Bound{BoundMeasuredSequences}
	}
	res := d.fillAtRate(rate)
	// beyond is the refusal of a rate past the measured ceiling that the
	// line still carries, under the knee: an edge of the data, not
	// saturation. The rate stays refused, so no count is sized there, and
	// the TPOTs are the line's own at the rate's fill, flagged
	// PastMeasuredSequences (PastMeasuredFlags), the answer the line gives
	// past what was measured, with its band.
	var beyond *Unanswerable
	switch {
	case atCeiling:
		res = Answer{Value: ckFill}
	case capped && rate > ck:
		if _, carried := res.(Answer); carried {
			u := pastMeasured(rate, ck)
			beyond = &u
		} else {
			res = pastCeiling(rate, ck)
		}
	}
	var k float64
	// past is the flags of a TPOT priced past the knee (PastKneeFlags), or
	// past the measured ceiling (PastMeasuredFlags), nil under both.
	var past []Flag
	// Every figure at the rate carries the loop's condition there, its own
	// copy; it moves none of them. Past the knee there is none.
	kappa := func() *float64 { return d.kappaAt(rate) }
	switch v := res.(type) {
	case Answer:
		k = v.Value
		out.Rate = Answer{Value: rate, Flags: v.Flags, Basis: Basis{Fill: k, KneeRate: knee, BoundBy: rateBy, Tier: d.Tier, Kappa: kappa()}}
		if beyond != nil {
			out.Rate, past = *beyond, PastMeasuredFlags()
		}
	case Unanswerable:
		if v.Reason != Saturated {
			return every(out, v)
		}
		// The forward never refuses (C36, bug fixes (a) and (b)): the rate
		// is not carried and stays refused, and the TPOTs are the ones the
		// replica runs at saturation, its batch held at the slots.
		out.Rate = v
		// Read at the fill the rate needs, never under it: the ceiling's
		// fill is under the saturation fill, and reading there showed more
		// load as a shorter TPOT. A lower bound, flagged LatencyAtLeast.
		k, past = d.saturationFill(), PastKneeFlags()
		if capped && rate > ck {
			k = max(k, ckFill)
		}
		kappa = func() *float64 { return nil }
	}
	mean := d.tpotAt(k, knee, one(), slices.Clone(past))
	mean.Basis.Kappa = kappa()
	out.MeanTPOT = mean
	if p := q.PercentileTarget; p != nil {
		if p.Percentile == 0 && !p.OverTokenGaps {
			// A percentile asked with no percentile is a caller's mistake,
			// not a request for the mean twice.
			out.PercentileTPOT = refuse(InvalidInput, "TPOT percentile 0 asked for")
			return out
		}
		r, flags, u := p.ratio()
		if u != nil {
			out.PercentileTPOT = *u
		} else {
			pt := d.tpotAt(k, knee, r, append(slices.Clone(past), flags...))
			pt.Basis.Kappa = kappa()
			out.PercentileTPOT = pt
		}
	}
	return out
}

// PastKneeFlags is the flags of a TPOT question 2 prices at a rate the
// replicas do not carry (SLOAtReplicas): LatencyAtLeast, since the TPOT at
// saturation is a lower bound of one that a growing queue only lengthens,
// and AnsweredRefusal with Refused<Saturated>, the refusal it stands in for,
// which the answer contract reads as infeasible (ContractTriggers).
func PastKneeFlags() []Flag {
	return []Flag{LatencyAtLeast, AnsweredRefusal, RefusedReason(Saturated)}
}

// PastMeasuredFlags is the flags of a TPOT question 2 prices at a rate the
// line carries past the measured ceiling (Decode.Measured, SLOAtReplicas):
// PastMeasuredSequences, since each replica runs more sequences than any
// measured times the narrower of the class prior's band and the line's own, and the line is read past its data; and
// AnsweredRefusal with Refused<Saturated>, the refusal of the rate it
// stands beside, so no count is sized there (ContractTriggers reads it as
// infeasible, PastKnee as not carried). Not LatencyAtLeast: the figure is
// the line's own at the rate's fill, an estimate with the line's band, not
// a lower bound.
func PastMeasuredFlags() []Flag {
	return []Flag{PastMeasuredSequences, AnsweredRefusal, RefusedReason(Saturated)}
}

// PastKnee reports whether r is a figure at a rate the replicas do not
// carry: refused Saturated, or answered in place of that refusal
// (PastKneeFlags). A target is never met there, whatever the figure reads:
// the queue grows without bound.
func PastKnee(r Result) bool {
	switch v := r.(type) {
	case Unanswerable:
		return v.Reason == Saturated
	case Answer:
		return slices.Contains(v.Flags, RefusedReason(Saturated))
	}
	return false
}

// saturationFill is the fill a replica runs at once the fleet's rate is past
// what it carries: k_full, the fill its slots occupy (the reference's batch
// capped at min(max_num_seqs, KV / KVreq)), or, where a resource row sets
// the knee under the slots (kneeBound), the fill that knee's rate holds.
func (d Decode) saturationFill() float64 {
	p := d.full()
	knee, by := d.kneeBound()
	if len(by) == 1 && by[0] == p.by {
		return p.fill
	}
	if k, ok := d.fillAtReplicaRate(knee / float64(d.Replicas)); ok {
		return k
	}
	return p.fill
}

// tpotAt is the TPOT at fill k, times R_q at that fill, never below the floor.
// The line is read at the fill a request sees (seenFill); Basis.Fill is the
// replica's time-average k, and Basis.Floor the line's floor at the lowest
// fill, not the higher floor a burst puts under every request. A TPOT at
// fewer sequences than the floor was read at is held to the floor at its own
// count (lowestFillAt), and says so where the floor read at those counts
// would have held it up; one the line reads above that floor is the line's,
// as before. At fewer replicas than the fleet the floor was read on
// (BelowBand.Replicas) the floor does not flatten the curve: the TPOT is the
// line scaled through the figure that fleet is held to at the same rate
// (fleetScale), where that is above the floor, and is not flagged
// AtTPOTFloor.
func (d Decode) tpotAt(k, knee float64, r TPOTRatio, flags []Flag) Answer {
	seen := d.seenFill(k)
	lowest, extrapolated := d.lowestFillAt(seen)
	if extrapolated && d.lowestFill() > seen {
		flags = append(flags, ExtrapolatedBelowFloor)
	}
	floor, _ := d.tpotAtFill(lowest, r)
	at := max(seen, lowest)
	// Below the band where the line is read: the fill the request sees.
	if seen < d.Band.Lo {
		flags = append(flags, BelowFittedBand)
	}
	v, global := d.tpotAtFill(at, r)
	// Fewer replicas than the fleet that read the floor: the line through
	// the figure that fleet is held to (fleetScale), where that is higher.
	// Each replica runs more sequences than any of that fleet's did at the
	// same rate, and steps no faster.
	held := true
	if s, ok := d.fleetScale(seen); ok {
		if line, _ := d.tpotAtFill(seen, r); line*s > v {
			v, held = line*s, false
		}
	}
	if held && d.flatAtFloor(seen, lowest) {
		flags = append(flags, AtTPOTFloor)
	}
	if global {
		flags = append(flags, GlobalTPOTRatio)
	}
	return Answer{Value: v, Flags: flags, Basis: Basis{Fill: k, KneeRate: knee, Floor: floor, Tier: d.Tier}}
}
