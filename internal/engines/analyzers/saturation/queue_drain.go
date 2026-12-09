package saturation

import (
	"math"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/floor"
)

// Queued work priced by drain time before mu (issue ev-shindin/llm-scaling-manager#520, cause B;
// docs/proposals/analyzer-learner.md, "Queued work priced by drain time before
// mu"). Occupancy charges a queued request as if it were resident, queue x
// (input + output) tokens, and the throughput floor swaps that charge for a
// drain price only where its term may order and the backlog is not growing
// (flooredDemand). A load step hits both gates at once: on pd-restart the
// decode role read 9.87 replicas against a need of 3, 260k of its demand the
// residency charge on 130 queued requests.
//
// On a role that generates output, with a backlog, the queue is priced as work
// to drain instead, in two regions: before the role has a mu that may order,
// and while its backlog grows. Per role:
//
//	arrival = max(lambda, sum of RunningRequests / AvgServiceTime + dB/dt)
//	N       = (arrival + B / T) / mu
//	demand  = max(resident KV, N x P, the floor's tokens)
//
// dB/dt is signed and counted on every cycle (backlogGrowthRate). mu before
// two readings is FirstReadHaircut of the first-read mu (mu0), the median of
// RunningRequests / AvgServiceTime over the role's replicas at their stated
// batch cap; while the backlog grows it is the lowest of the floor's mu, mu0
// and what the queued replicas complete (drainRead.served). B is
// each replica's queue capped at what it drains in T, plus the scheduler's
// queue for the role that owns it; T is floor.DrainHorizon. No starting
// replica is credited: the engine subtracts them as anticipated supply
// already, and crediting them here too counted them twice (ev-shindin/llm-scaling-manager#520).

// SwitchQueuePricedAsDrain is the replay switch for queued work priced by
// drain time where the floor's swap does not run (queue_drain.go). On, a
// generating role with a backlog is priced at max(resident KV, N x P, the
// floor's tokens) before its mu may order and while its backlog grows, and a
// price taken under the first-read haircut holds until every replica ordered
// under it is Ready. Off, as before, occupancy's residency charge stood there.
const SwitchQueuePricedAsDrain = "queue-priced-as-drain"

// SwitchQueueDrainFluidAfterStart is the replay switch for the drain price
// counted from when the capacity it orders lands (drainReplicasFluid).
//
// Off, the drain price is N = (arrival + B / T) / mu with B the queue
// standing now and T = floor.DrainHorizon(drain, start) = max(drain, start)
// from now. Capacity ordered now serves only after a start, so it has T -
// start of the horizon to work in: none at all once the start is at least
// the drain time, which is every start the probes measured (67-82 s against
// 60 s). Meanwhile the replicas already serving fall further behind, and the
// backlog the new capacity meets is not B (queueing review F7).
//
// On, the price is the fluid one: the queue is carried to landing by
// floor.BacklogAtLanding, the projection floor.Estimate prices its landing
// backlog with, and is cleared over the same horizon T counted after
// landing: N = arrival / mu + B_land / (mu x T), each queue capped at what
// its replica drains in start + T. B_land is B + arrival x start less what
// the ready replicas serve over the start, at the higher of N_ready x mu and
// what they complete now, and less what the replicas already starting serve
// once they land, credited by their ages with floor.Estimate's rule. The
// count differs from floor.Estimate's: it leaves the stuck replicas out, as
// the engine leaves them out of anticipated supply, where floor.Estimate
// counts every pending replica (startingByRole). Without that credit the start's arrivals were counted again on
// every cycle while an order started, and the fleet ratcheted past the
// price. With no start known it is the price off.
//
// The capacity this orders is still divided by the scale-up threshold by
// the engine (RC = D / scaleUp - anticipated), so the fleet after the drain
// runs at the threshold, not at 100 %.
//
// Planner-only: off from the constructor, on in learnreplay.PlannerSwitches.
const SwitchQueueDrainFluidAfterStart = "queue-drain-fluid-after-start"

// FirstReadHaircut is the share of the first-read mu the drain price divides
// by before the role has two mu readings.
//
// The first read is high: its one-minute service-time window still holds
// completions from before the replica reached its cap, which ran on a smaller
// batch and so faster. Measured on the first at-cap row of three recordings:
// 7.13 against the 6.2 it settled at (+15 %, pd-restart), 14.29 against 12.6
// (+13 %, throughput-sweep-restart), 6.53 to 6.58 against 6.2 (+5 % to +6 %,
// e1 and e1-tuned). A mu read high under-orders, the side that breaks the
// SLO. At 0.85 every one of those lands at or under its settled figure (6.06,
// 12.15, 5.58). The cost is at most 1 / 0.85 = 1.18x on the cycles it prices.
//
// It bounds a read at the batch cap only. A row saturated by its KV, under the
// cap, reads far higher, because its batch and its service time are still
// climbing: on ttft-staircase-b-off at 02:06:23 two replicas at batches of 126
// and 128 under a cap of 256 read 31.3 req/s against the 16.7 to 19.3 they
// served, 1.6x to 1.9x. So such rows give no first read (drainReads).
const FirstReadHaircut = 0.85

// drainHoldFreshFor is how many cycles a haircut price holds after the cycle
// that set it whether or not any replica is reported starting: the order it
// placed is seen as starting only on a later cycle.
const drainHoldFreshFor = 2

// drainHoldHorizons caps a hold at this many drain horizons after it was last
// set, however many replicas still report starting: a start longer than two
// horizons (each at least one start) is not a start (floor.FreshStarting), and
// a replica that reports no age cannot be told from one that never lands.
const drainHoldHorizons = 2

// Drain regions, as the throughput-demand-floor line names them.
const (
	drainBeforeTwoReadings = "before-two-readings"
	drainGrowing           = "growing"
	drainStanding          = "standing"
	drainHaircutHeld       = "haircut-held"
)

// drainHold is a role's haircut price, held while the replicas ordered under
// it start (SwitchQueuePricedAsDrain): the first-read mu it was priced at, the
// cycles since it last priced, and when that was.
type drainHold struct {
	mu0    float64
	cycles int
	setAt  time.Time
}

// drainRead is what one role's rows say this cycle for the drain price.
type drainRead struct {
	// mu0 is the first-read mu: the median, over the role's own replicas at
	// their stated batch cap, of RunningRequests / AvgServiceTime. Zero with
	// none, or with fewer than half the role's replicas at the cap.
	mu0 float64
	// throughput is what the role's own replicas complete now: the sum of
	// RunningRequests / AvgServiceTime over every replica that reports both.
	throughput float64
	// served is what the role's own replicas with a queue complete each
	// (RequestRate), the median over them; zero with fewer than half the
	// role's replicas queued.
	served float64
	// queues is each own replica's queue as the floor reads it
	// (ReplicaCapacity.QueueLength: on decode of a P/D model, the part that
	// waits for capacity, the full count at the sequence cap).
	queues []float64
	// perReplica is the median per-replica capacity (P) of the role's own
	// replicas, in tokens.
	perReplica float64
}

// drainReads reads, per role that generates output, the rows' first-read mu,
// current throughput, completions, queues and P.
//
// The first read comes only from rows at their stated batch cap
// (domain.ReplicaMetrics.AtBatchCap), and only when at least half the role's
// replicas are there. At the cap the batch is fixed, so RunningRequests /
// AvgServiceTime (service time excludes queue wait) is the replica's own rate
// for this shape, high by no more than the window's mix of earlier
// completions (FirstReadHaircut); that is not the retired Little's-law floor,
// which priced the service time of whatever batch the replica ran. A row
// saturated by its KV under the cap is still growing its batch, and reads
// 1.6x to 1.9x high: it keeps occupancy's pricing. A queue alone is not
// saturation either: on decode of a P/D model the requests waiting for their
// KV from prefill read as one while the batch runs far under its cap.
func (a *SaturationAnalyzer) drainReads(input domain.AnalyzerInput, replicas []capacity.ReplicaCapacity,
	variants []domain.VariantCapacity, roleOf map[string]string) map[string]drainRead {
	perReplica := make(map[string]float64, len(variants))
	for _, vc := range variants {
		perReplica[vc.VariantName] = vc.PerReplicaCapacity
	}
	queueOf := make(map[string]int, len(replicas))
	for _, rc := range replicas {
		if !rc.FromWarmPool {
			queueOf[rc.VariantName+"|"+rc.PodName] = rc.QueueLength
		}
	}
	caps := make(map[string]int64)
	mus := make(map[string][]float64)
	ps := make(map[string][]float64)
	queuedServed := make(map[string][]float64)
	out := make(map[string]drainRead)
	for _, rm := range input.ReplicaMetrics {
		role, known := roleOf[rm.VariantName]
		if !known || role == domain.RolePrefill || rm.FromWarmPool {
			continue
		}
		q, own := queueOf[rm.VariantName+"|"+rm.PodName]
		if !own {
			continue
		}
		d := out[role]
		d.queues = append(d.queues, float64(q))
		if p := perReplica[rm.VariantName]; finitePositive(p) {
			ps[role] = append(ps[role], p)
		}
		if q > 0 && finitePositive(rm.RequestRate) {
			queuedServed[role] = append(queuedServed[role], rm.RequestRate)
		}
		svc, running := rm.AvgServiceTime, float64(rm.RunningRequests)
		if finitePositive(svc) && running > 0 {
			rate := running / svc
			d.throughput += rate
			c, seen := caps[rm.VariantName]
			if !seen {
				c = a.atCapBatchCap(engineParamsFor(a, input.Namespace, input.ModelID, rm.VariantName), true).perRank
				caps[rm.VariantName] = c
			}
			if rm.AtBatchCap(c) {
				mus[role] = append(mus[role], rate)
			}
		}
		out[role] = d
	}
	for role, d := range out {
		// From at least half the role's replicas, or none: a minority that
		// saturated is a slow replica, not the fleet's rate. One pod at 0.3
		// of its fifteen siblings read as the fleet's first read ordered 58
		// replicas for a need of 18 on the probe's slow-pod case; the fleet's
		// own mu learner keeps that pod to its weight (mu_slow_pod.go).
		if 2*len(mus[role]) >= len(d.queues) {
			d.mu0, _ = medianRate(mus[role])
		}
		d.perReplica, _ = medianRate(ps[role])
		if 2*len(queuedServed[role]) >= len(d.queues) {
			d.served, _ = medianRate(queuedServed[role])
		}
		out[role] = d
	}
	return out
}

// cappedBacklog is B for a drain price at mu over horizon: each replica's own
// queue capped at what it drains in the horizon (localQueueBacklog's cap,
// kept while the queue grows: growth is priced through dB/dt), plus the
// scheduler's queue, uncapped, which the router may send to any replica.
func cappedBacklog(queues []float64, scheduler, mu, horizon float64) float64 {
	b := max(scheduler, 0)
	for _, q := range queues {
		b += min(q, mu*horizon)
	}
	return b
}

// drainReplicas is N = (arrival + backlog / horizon) / mu, the replicas at
// 100 % that keep up with arrival and clear backlog in horizon. Zero when mu
// or the horizon cannot price it, or arrival or backlog is not finite.
func drainReplicas(arrival, backlog, horizon, mu float64) float64 {
	if !finitePositive(mu) || !(horizon > 0) || math.IsNaN(arrival) || math.IsInf(arrival, 0) ||
		math.IsNaN(backlog) || math.IsInf(backlog, 0) {
		return 0
	}
	return (max(arrival, 0) + max(backlog, 0)/horizon) / mu
}

// drainReplicasFluid is the replicas at 100 % that keep up with arrival and
// clear backlog within horizon of when capacity ordered now lands, start
// seconds from now (SwitchQueueDrainFluidAfterStart): the backlog carried to
// landing (floor.BacklogAtLanding) by the ready replicas, serving the higher
// of ready x mu and what they complete now, and by the replicas already
// starting, credited by their ages, against arrival,
//
//	B_land = max(0, backlog + arrival x start - served)
//	served = max(ready x mu, completed) x start + mu x credit(starting)
//	N      = arrival / mu + B_land / (mu x horizon)
//
// With nothing starting and B_land positive, N - ready is (backlog +
// (arrival - ready x mu) x T) / (mu x (T - start)) with T = start + horizon,
// the fluid count of new replicas that clear the queue by T while serving
// only after start. The ready replicas are charged at what they complete
// because mu here is the sizing figure for replicas that land under their
// cap (FirstReadHaircut), while those already at their cap complete more.
// Never under arrival / mu. A start that is not a finite positive figure is
// none, and N is drainReplicas'. Zero where drainReplicas prices nothing.
func drainReplicasFluid(arrival, backlog, ready, completed, start, horizon, mu float64,
	starting []floor.StartingReplicas) (n, landing float64) {
	if !finitePositive(mu) || !(horizon > 0) || math.IsNaN(arrival) || math.IsInf(arrival, 0) ||
		math.IsNaN(backlog) || math.IsInf(backlog, 0) {
		return 0, 0
	}
	arrival, landing = max(arrival, 0), max(backlog, 0)
	if finitePositive(start) {
		// The ready replicas in replicas serving mu each.
		serving := 0.0
		if finitePositive(ready) {
			serving = ready
		}
		if finitePositive(completed) {
			serving = max(serving, completed/mu)
		}
		landing = floor.BacklogAtLanding(landing, arrival, mu, start, serving, starting)
	}
	return (arrival + landing/horizon) / mu, landing
}

// startingByRole is, per role, each variant's replicas starting, for the
// fluid drain price's credit (floor.BacklogAtLanding): the pending replicas
// less the stuck ones, as the engine counts them in anticipated supply, with
// the Pods' ages where they were read. floor.Estimate builds the same set
// with the stuck replicas still in the count; changing it there would move
// the controller's floor, so the two stay apart.
func startingByRole(variants []domain.VariantCapacity) map[string][]floor.StartingReplicas {
	out := make(map[string][]floor.StartingReplicas)
	for _, vc := range variants {
		count := max(vc.PendingReplicas-max(vc.StuckReplicas, 0), 0)
		if count == 0 && len(vc.PendingAges) == 0 {
			continue
		}
		role := domain.CanonicalRole(vc.Role)
		out[role] = append(out[role], floor.StartingReplicas{Count: count, Ages: vc.PendingAges})
	}
	return out
}

// backlogGrowthRate is how fast a role's backlog grew, in requests per
// second, on the cycle noteBacklogGrowth just recorded: the smaller of the
// slope over the last cycle and the slope since the reading it compared with.
// Negative while the backlog drains. Zero with fewer than two readings.
//
// Signed, and read on every cycle, not only while backlogGrew is set: what
// the replicas complete includes the backlog they drain, so served + dB/dt is
// the arrivals whichever way the queue moves. Floored at zero it read the
// drain as arrivals, and priced the same queue twice, once as arrivals and
// once as B / T: on pd-restart at 12:47:36 the replicas completed 25.4 req/s
// against 20.7 arriving, with 988 queued. The max with lambda keeps a noisy
// negative slope from pricing under the router's rate.
//
// The smaller, not the larger: backlogGrew lingers for a minute after the
// growth stops, and so does the slope over that minute. Read as the larger,
// a queue that had stopped growing when the first replicas landed still
// added 2.83 req/s to the arrivals on the probe's 90 s load step (12:03:45,
// the queue down from 420 to 410), and the haircut price ordered 16 for a
// need of 9. The slope over the last cycle says the growth stopped; the slope
// over the minute keeps one cycle's jitter from reading as growth.
func (a *SaturationAnalyzer) backlogGrowthRate(namespace, modelID, role string) float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	memo := a.k2Settle[namespace+"|"+modelID]
	if memo == nil || len(memo.backlogs) < 2 {
		return 0
	}
	cur := memo.backlogs[len(memo.backlogs)-1]
	rate := math.Inf(1)
	for _, ref := range []backlogReading{memo.backlogs[len(memo.backlogs)-2], memo.backlogs[0]} {
		if dt := cur.at.Sub(ref.at).Seconds(); dt > 0 {
			rate = min(rate, (cur.byRole[role]-ref.byRole[role])/dt)
		}
	}
	if math.IsInf(rate, 0) || math.IsNaN(rate) {
		return 0
	}
	return rate
}

// drainHoldStep reads and updates a role's haircut hold in one locked step.
// decide is given the hold as the last cycle left it (and whether there is
// one) and returns whether this cycle took a haircut price, at which first
// read. The hold then lasts while a replica of the role is still starting
// (freshPending), or for drainHoldFreshFor cycles after it was last set,
// whichever is longer, and never past drainHoldHorizons horizons after it was
// set. It returns the hold after the update and whether it holds. decide runs
// under a.mu and must take no lock.
func (a *SaturationAnalyzer) drainHoldStep(namespace, modelID, role string, freshPending int, horizon float64,
	now time.Time, decide func(prev drainHold, held bool) (set bool, mu0 float64)) (drainHold, bool) {
	model := namespace + "|" + modelID
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.k2Settle == nil {
		a.k2Settle = make(map[string]*settleMemo)
	}
	memo, ok := a.k2Settle[model]
	if !ok {
		memo = newSettleMemo(now)
		a.k2Settle[model] = memo
	}
	if memo.drainHolds == nil {
		memo.drainHolds = make(map[string]drainHold)
	}
	h, held := memo.drainHolds[role]
	set, mu0 := decide(h, held)
	if held {
		h.cycles++
		expired := horizon > 0 && now.Sub(h.setAt).Seconds() > drainHoldHorizons*horizon
		if expired || (freshPending == 0 && h.cycles >= drainHoldFreshFor) {
			held = false
		}
	}
	if set && mu0 > 0 {
		h, held = drainHold{mu0: mu0, setAt: now}, true
	}
	if !held {
		delete(memo.drainHolds, role)
		return drainHold{}, false
	}
	memo.drainHolds[role] = h
	return h, true
}

// drainHeld reports whether a role holds a haircut price as the last cycle
// left it; it changes nothing.
func (a *SaturationAnalyzer) drainHeld(namespace, modelID, role string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	memo := a.k2Settle[namespace+"|"+modelID]
	if memo == nil {
		return false
	}
	_, ok := memo.drainHolds[role]
	return ok
}

// clearDrainHolds drops every haircut hold of a model: a shape change
// (staleShape) makes the first read it was taken at another shape's.
func (a *SaturationAnalyzer) clearDrainHolds(namespace, modelID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if memo := a.k2Settle[namespace+"|"+modelID]; memo != nil {
		memo.drainHolds = nil
	}
}

// freshPendingByRole is, per role, the replicas starting that are still
// plausibly starting (floor.FreshStarting): stuck ones left out, and those
// with an age past two starts.
func freshPendingByRole(variants []domain.VariantCapacity, startSeconds map[string]float64) map[string]int {
	out := make(map[string]int)
	for _, vc := range variants {
		role := domain.CanonicalRole(vc.Role)
		out[role] += floor.FreshStarting(vc.PendingReplicas, vc.StuckReplicas, vc.PendingAges, startSeconds[role])
	}
	return out
}

// drainContext is what every role's drain price reads this cycle.
type drainContext struct {
	// lambda is the model's arrival rate, zero when it is not a finite
	// positive figure (newDrainContext).
	lambda       float64
	startSeconds map[string]float64
	freshPending map[string]int
	// starting is, per role, the replicas starting (startingByRole), which
	// the fluid drain price credits (SwitchQueueDrainFluidAfterStart).
	starting map[string][]floor.StartingReplicas
	grew     map[string]bool
	now      time.Time
	// minServedShare is the least share of the floor's mu what the queued
	// replicas complete may price at (MuChoice.MinMeasuredOfDerived).
	minServedShare float64
	// classPrior is the roles whose floor mu is priced on the decode class
	// prior (capacity.ReplicaCapacity.SaturatedThroughputClassPrior): the
	// growing region reads the first read over it, not under it.
	classPrior map[string]bool
}

// newDrainContext is the drain price's view of a cycle. A lambda that is not
// a finite positive figure is read as none, as floor.Estimate refuses it: a
// NaN passes the builtin max, and an +Inf priced demand at +Inf.
func newDrainContext(lambda float64, startSeconds map[string]float64, variants []domain.VariantCapacity,
	grew map[string]bool, now time.Time, minServedShare float64) drainContext {
	if !finitePositive(lambda) {
		lambda = 0
	}
	return drainContext{lambda: lambda, startSeconds: startSeconds,
		freshPending: freshPendingByRole(variants, startSeconds), starting: startingByRole(variants),
		grew: grew, now: now,
		minServedShare: minServedShare}
}

// drainTerm is one role's floor term and demand, as applyThroughputFloor has
// them when the drain price is taken.
type drainTerm struct {
	term    floor.Term
	inFloor bool
	// tokens is the floor's figure for the role, zero when it has none.
	tokens float64
	// want is the role's demand without the drain price, and resident its
	// measured demand with the queues' residency charge taken out.
	want, resident float64
	// scheduler is the scheduler's queue, for the role that owns it.
	scheduler float64
	// occupancy is the role's demand before the floor's swap: the higher of
	// occupancy's measured demand and the floor's tokens.
	occupancy float64
	// standing prices the floor's swap (a mu that may order, the backlog not
	// growing) at least at the growing region's formula with dB/dt at 0 and
	// the arrivals at least what the role completes, never above occupancy
	// (SwitchFloorTrustReadsCompletions).
	standing bool
	// completed is what the role completes (completedRateByRole), which a
	// standing price reads its arrivals from.
	completed float64
}

// drainPriced is what priceDrain priced a role at, for the log line.
type drainPriced struct {
	region                     string
	arrival, growth, mu, mu0   float64
	backlog, horizon, replicas float64
	// landing is the backlog carried to when the capacity ordered lands
	// (SwitchQueueDrainFluidAfterStart); 0 with the switch off.
	landing float64
	// deadline is when, from now, the fluid price clears the queue by: the
	// start plus the horizon (SwitchQueueDrainFluidAfterStart); 0 with the
	// switch off or no price taken.
	deadline float64
	// capped is the region's price without the floor's tokens: max(resident,
	// N x P), the engine queues in N capped at what each replica drains. Zero
	// where no region priced the role. A share split over a short budget
	// reads it for a growing queue (splitCut).
	capped float64
}

// priceDrain is a role's demand under SwitchQueuePricedAsDrain, and what it
// priced: max(resident, N x P, the floor's tokens) in a drain region, else
// t.want; and, while a haircut price holds (drainHoldStep) and a backlog
// stands, at least that price at this cycle's arrivals and queue.
//
// The regions, on a role with a backlog:
//
//   - before two readings: no mu that may order (no reading, one, or held),
//     and a first read at the batch cap, this cycle's or the one a held
//     haircut was taken at. mu = FirstReadHaircut x the read, P the role's
//     own.
//   - growing: a mu that may order, and the backlog grew (backlogGrew). mu =
//     the lowest of the floor's mu, this cycle's first read and what the
//     queued replicas complete (drainRead.served), P the floor's.
//   - standing (SwitchFloorTrustReadsCompletions, t.standing): a mu that may
//     order and the backlog not growing, where the floor's swap ran. The
//     growing region's formula with dB/dt at 0 (backlogGrowthRate reads the
//     last cycle's slope, which stands at 0) and the arrivals at least what
//     the role completes (RequestRate where RunningRequests / AvgServiceTime
//     is not read); the role's demand is at least that price, capped at
//     occupancy (t.occupancy), and the swap's trust never takes it lower. A
//     queue that stops growing is priced at its arrivals and backlog, not
//     its last growing cycle's: at mu 6 a queue grown to 160 priced 1.67
//     replicas growing and 1.44 standing, as main.
//     llm-d-incubation/llm-d-scaling-manager#54.
//
// A mu that may order with the backlog standing is otherwise the floor's
// swap, as before. The price may raise demand above occupancy's: on a load step the
// arrivals outrun what is resident. With no backlog the hold prices nothing:
// the queue its order was for has drained, and what remains is the floor's.
func (a *SaturationAnalyzer) priceDrain(namespace, modelID, role string, d drainRead, c drainContext,
	t drainTerm) (float64, drainPriced) {
	queued := t.scheduler
	for _, q := range d.queues {
		queued += q
	}
	grew := c.grew[role]
	out := drainPriced{mu0: d.mu0, horizon: floor.DrainHorizon(floor.BacklogDrainSeconds, c.startSeconds[role])}
	out.growth = a.backlogGrowthRate(namespace, modelID, role)
	out.arrival = max(c.lambda, d.throughput+out.growth)
	var p, holdMu float64
	region := ""
	_, held := a.drainHoldStep(namespace, modelID, role, c.freshPending[role], out.horizon, c.now,
		func(prev drainHold, held bool) (bool, float64) {
			// The first read this cycle, or, while a haircut price holds, the
			// one it was taken at: the replicas that land under it start under
			// their cap, and a fleet whose majority is not at it gives no read.
			firstRead := d.mu0
			if held && !(firstRead > 0) {
				firstRead = prev.mu0
			}
			if held {
				holdMu = prev.mu0
				if d.mu0 > 0 {
					holdMu = min(holdMu, d.mu0)
				}
			}
			switch {
			case !(queued > 0):
			case t.inFloor && t.term.MayOrder && !t.term.Held && !grew && !t.standing:
				// The floor's swap.
			case t.inFloor && t.term.MayOrder && (grew || !t.term.Held):
				region, out.mu, p = drainGrowing, t.term.Mu, t.term.PerReplica
				if !grew {
					region = drainStanding
					if finitePositive(t.completed) {
						out.arrival = max(out.arrival, t.completed+out.growth)
					}
				}
				switch {
				case d.mu0 > 0 && c.classPrior[role]:
					// The class prior's mu is its band's safe end, for a
					// decode nothing has measured; the first read at the
					// batch cap is a measurement, haircut as before two
					// readings, and the higher prices.
					out.mu = max(out.mu, a.drainHaircut*d.mu0)
				case d.mu0 > 0:
					out.mu = min(out.mu, d.mu0)
				}
				// A replica with a queue completes as much as it can, so
				// what the queued replicas complete is the most a replica
				// serves: a mu above it (a derived mu, a first read taken
				// while the batch still climbed) prices them over what they
				// do. Read from a majority only, as the first read is: one
				// slow pod's queue is not the fleet's rate. Clamped, not
				// dropped, at MinMeasuredOfDerived of the floor's mu, the
				// bar mu's own choice sets a measurement: a one-minute rate
				// that has just begun to queue reads a step late, and
				// unclamped priced pd-restart's 12:45:05 at 18.9 replicas
				// (one queued replica, mu 6.2) and e1-tuned's 16:24:13 at
				// 35. Dropped instead, a floor mu read 2.1x to 3.0x over
				// what the replicas serve priced at the full high figure,
				// 0.56 to 0.66 of need; clamped, at most 2x spend.
				if d.served > 0 {
					out.mu = min(out.mu, max(d.served, c.minServedShare*t.term.Mu))
				}
			case firstRead > 0:
				region, out.mu, p = drainBeforeTwoReadings, a.drainHaircut*firstRead, d.perReplica
				return true, firstRead
			}
			return false, 0
		})
	// size is the backlog and the replicas at mu: over the horizon from now,
	// or, with SwitchQueueDrainFluidAfterStart on, over the horizon after the
	// capacity ordered lands (drainReplicasFluid), each queue capped at what
	// its replica drains by then, and the deadline that clears it by (0
	// off). It changes nothing: the caller keeps what it prices with.
	size := func(mu float64) (backlog, replicas, landing, deadline float64) {
		if !a.queueDrainFluid {
			backlog = cappedBacklog(d.queues, t.scheduler, mu, out.horizon)
			return backlog, drainReplicas(out.arrival, backlog, out.horizon, mu), 0, 0
		}
		start := c.startSeconds[role]
		if !finitePositive(start) {
			start = 0
		}
		// Capped at what a replica drains in start + T, not in T as the
		// floor's term caps it (throughput_floor.go): a queue on one engine
		// is served only by that engine, which serves it through the start
		// as well. The floor's lower cap is harmless, as the price takes the
		// max with the floor's tokens.
		backlog = cappedBacklog(d.queues, t.scheduler, mu, start+out.horizon)
		// ready is the replicas whose queue was read, which is the ready
		// count only where every ready replica reports one; what they
		// complete (d.throughput / mu) covers the gap, the higher of the two
		// being charged.
		replicas, landing = drainReplicasFluid(out.arrival, backlog, float64(len(d.queues)), d.throughput,
			start, out.horizon, mu, c.starting[role])
		return backlog, replicas, landing, start + out.horizon
	}
	want := t.want
	if region != "" && finitePositive(out.mu) && finitePositive(p) {
		out.region = region
		out.backlog, out.replicas, out.landing, out.deadline = size(out.mu)
		price := max(t.resident, out.replicas*p)
		out.capped = price
		if t.inFloor {
			price = max(price, t.tokens)
		}
		want = price
		if region == drainStanding {
			want = max(t.want, min(t.occupancy, price))
		}
	} else {
		out.mu = 0
	}
	if held && region != drainBeforeTwoReadings && queued > 0 && finitePositive(holdMu) && finitePositive(d.perReplica) {
		mu := holdMu * a.drainHaircut
		b, n, landing, deadline := size(mu)
		if n*d.perReplica > want {
			want = n * d.perReplica
			out.region, out.mu, out.backlog, out.replicas = drainHaircutHeld, mu, b, n
			out.landing, out.deadline = landing, deadline
		}
	}
	if math.IsNaN(want) || math.IsInf(want, 0) {
		return t.want, drainPriced{}
	}
	return want, out
}
