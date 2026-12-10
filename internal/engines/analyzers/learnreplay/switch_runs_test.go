package learnreplay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/throughput"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle"
)

// The switch runs of the golden rule (analyzer-learner.md 2.5), over every
// committed golden, for this branch's switches: all off, each alone, all on.
//
//   - All on is the committed goldens (the golden check holds that too).
//   - All off is the base commit's goldens: an output no switch names is the
//     committed file, and an output a switch names is the base's, by digest
//     (switchBase).
//   - Each switch alone moves, from all off, only the outputs it names.
//
// A PR that adds a switch adds it to replaySwitches, and the base digests of
// the outputs it names. An earlier PR's switch whose seam is still in the
// code moves to earlierSeams, and is replayed off alone from all on; the PR
// that deletes a seam deletes its row. Every name SetSwitchesForReplay
// accepts has a row in one of the two.

// replaySwitches is each replay switch of this PR, saturation's or slo's
// (switchPackage), and the golden outputs (fixture/file) it is named to move.
//
// ev-shindin/llm-scaling-manager#275 prices an aggregated variant's ITL line by request shape, in two
// switches. Its base is main after ev-shindin/llm-scaling-manager#432 (67790e633): ev-shindin/llm-scaling-manager#432's switch is an earlier
// seam here (earlierSeams), on in every run below. Measured, each alone
// against all off:
//
//   - SwitchITLAggregatedShapeTerm moves acceptance/learned-state.csv and
//     engine/learned-state.csv, one row each export (two per file): model-01's
//     |both line now carries the shape it was fitted at (ITLLineShapes, g
//     257.14 at the fixture's shape), with no prefill reading (sigmaOK false:
//     the recordings carry no running-request count or completion rate on
//     the aggregated rows) and no point (a point needs one). Nothing else
//     moves: with no prefill reading the reported figure is ev-shindin/llm-scaling-manager#432's, on the
//     same case (the shape never moves past the tolerance in either fixture).
//   - SwitchITLAggregatedSizes moves nothing: it lifts only a figure with a
//     prefill reading and a GPS check that agreed, and no fixture has
//     either for an aggregated variant. Its unit tests hold it (heldBy), as
//     the shape term's cases, c, the prefill correction and the cap at a
//     measured rate are held by theirs (itl_aggregated_shape_test.go).
//
// Both on moves nothing past the shape term's two files: no interaction.
//
// ev-shindin/llm-scaling-manager#438 prices a vLLM data-parallel decode or aggregated variant at zero
// replicas at every engine rank its leader pod runs, not one: the derived
// figure, and the stored budget it falls back to. It moves no golden: no
// recorded scale target states a data-parallel size above 1, so every
// zero-replica estimate the fixtures price is one rank's either way. Its unit
// tests hold it (heldBy).
//
// Earlier PRs' switches (learner PRs 2, 3 and 4a, ev-shindin/llm-scaling-manager#396's bands, ev-shindin/llm-scaling-manager#399's
// batch cap, ev-shindin/llm-scaling-manager#415's mu key, ev-shindin/llm-scaling-manager#392's first k2 reading, ev-shindin/llm-scaling-manager#420's batch-cap
// readers, ev-shindin/llm-scaling-manager#274's ITL per accepted token, ev-shindin/llm-scaling-manager#276's output spread, ev-shindin/llm-scaling-manager#427's
// zero-replica batch cap, ev-shindin/llm-scaling-manager#431's forget of the slo line, ev-shindin/llm-scaling-manager#277's resident
// prefix-cache hits, ev-shindin/llm-scaling-manager#432's aggregated line) are not here: "all off" is this
// PR's switches, and an earlier PR's stay at their constructor default, on,
// as the base goldens were written (analyzer-learner.md, 2.5).
//
// Since learner PR 4b-1 the rows above (ev-shindin/llm-scaling-manager#275's two switches, ev-shindin/llm-scaling-manager#438's) are
// earlier seams (earlierSeams); 4b-1's own two are learner4b1Seams.
//
// Since learner PR 4b-2 this PR's are the throughput analyzer's ITL line on
// the engine's settle tracker, six switches, as learner PR 4a split the
// saturation and slo lines' (throughput/settle.go). Its base is main after
// 4b-1 merged (1c9a34fe8, ev-shindin/llm-scaling-manager#456), whose goldens are 4b-1's all-on run. The
// fixtures that run the throughput analyzer are the in-process three
// (acceptance, engine, mu-paths), and none was recorded with the analyzer
// given the engine's view (start.ThroughputConfig is absent): the replay
// builds it with none, and its line reads the tracker the analyzer observes
// itself. Measured, each alone against all off:
//
//   - SwitchITLReadsSettle moves nothing. The PR first measured it moving
//     acceptance/variant-capacities.csv and engine/variant-capacities.csv
//     (3 and 2 rows changed bytes):
//     after a clock jump past an hour, the analyzer's own tracker read the
//     gap as an absence (settle.Rejoined) for model-01, the first model
//     analyzed, and its line settled, while every later model, evicted
//     meanwhile, was first-seen and did not. Its review made a model the
//     own tracker has not seen for ownSettleTimeout first-seen whatever the
//     order (throughput/settle.go, observeOwnSettle), and the goldens came
//     back byte for byte to main's. Its unit tests hold it.
//   - SwitchITLWaitsAfterRestart moves nothing: an analyzer with no engine
//     view never waits. On the throughput-sweep recordings, which have the
//     view, it moves no output file either, but every settling reading they
//     hold rests on it: off, throughput-itl-settling falls 5 -> 0 and 8 -> 0,
//     and TestGoldens_ThroughputSweepFloors replays that. Its unit tests hold
//     it.
//   - The other four move nothing, as their 4a twins moved nothing; their
//     unit tests hold them.
//
// Since learner PR 4b-3 those six are earlier seams (learner4b2Seams), and
// this PR's one switch is the throughput line's cap admission
// (throughput.SwitchITLAdmitsAtSequenceCap): a reading above the band from a
// replica at the sequence cap its engine states, with requests waiting and
// preemption at most itlBand.capMaxPreemptionRate, is the band's. Its base
// is main after 4b-2 merged (891c071c4, ev-shindin/llm-scaling-manager#458), whose goldens are 4b-1's
// all-on run byte for byte. On the three in-process fixtures that run the
// throughput analyzer it moves nothing, by construction: they predate
// start.ThroughputConfig, so the replay builds it with no capacity store,
// and with no store it knows no cap. Its unit tests hold it there (heldBy).
// The throughput-sweep recordings state the store, and the restart
// recording's load holds the decode pod at its cap of 64 for 20 admitted
// readings, so it moves that fixture's outputs, its row below.
//
// The what-if PR P1 (docs/proposals/slo-capacity-planner.md, the PR plan)
// adds one: the saturation analyzer's prefill observation
// (saturation.SwitchPrefillCapacityObserve), on 4b-1's base. It moves no
// golden in S1a: it only logs (prefill-capacity-observed), and writes no
// state an output reads there; S1b's TTFT pricing reads the estimate it
// stashes. Its unit tests hold it (heldBy).
var replaySwitches = withMoves(staircaseSwitchMoves, map[string][]string{
	// The derived k2 (P3) at its windowed median, on from the constructor
	// (provisional): every golden replay runs it on, so it is this PR's
	// switch, and all off is the base, where it was off. Alone it moves the
	// outputs below: a P3 reading priced at its window's median.
	saturation.SwitchK2DerivedWindowMedian: k2DerivedWindowMoves,
	// The slo analyzer sizes beside saturation (slo.SwitchSLOSizes), on from
	// the constructor: every golden replay runs it on, and all off is the
	// base, where it only observed. Alone it moves the outputs below.
	slo.SwitchSLOSizes: sloSizesMoves,
	// The decode term of a TTFT on a decode line. It moves no golden, the
	// four staircase goldens included: those list slo and price each cycle, but
	// none of their cycles holds an a, so S1 stops at no-fixed-latency before a
	// line is priced. Its unit tests hold it
	// (heldBy); the CLI, which has no switch, moves its own goldens.
	slo.SwitchTTFTDecodeTerm: nil,
	// The prefill pod and the KV pull priced as processor-sharing stages. It
	// moves no golden, for the decode term's reason: no committed recording's
	// cycle holds an a, so S1 stops at no-fixed-latency before a fleet is
	// priced. Its unit tests hold it (heldBy); the CLI, which has no switch,
	// moves its own goldens.
	slo.SwitchTTFTProcessorSharing: nil,
	// The flow-control gate priced as a stage past the prefill onset, opt-in
	// and off in production (whatif.DefaultPriceRouterWait). It moves no golden: it moves
	// a figure only above the prefill onset with flow control on, and no
	// committed recording's cycle reaches a priced fleet. Its unit tests hold
	// it (heldBy).
	slo.SwitchTTFTRouterWait: nil,
	// The router's wait taken as inside the prefill price, the planner's
	// default --router-wait-in-prefill, off from the constructor (issue
	// #367). It moves no golden, for the gate stage's reason: it moves a
	// flag and a verdict only above the prefill onset with flow control on,
	// and no committed recording's cycle reaches a priced fleet. Its unit
	// tests hold it (heldBy).
	slo.SwitchTTFTRouterWaitInPrefill: nil,
	// The prefill onset on the processor-sharing stage, and the decode gate's
	// closed share charged to the published rate, both off in production
	// (whatif.DefaultPSOnsets, whatif.DefaultChargeDecodeGate). They move no
	// golden: both need flow control on and a priced fleet, and no committed
	// recording's cycle reaches one. Their unit tests hold them (heldBy).
	slo.SwitchTTFTPSOnsets:         nil,
	slo.SwitchTTFTDecodeGateCharge: nil,
	// The decode stage's gate priced by the form the router's gate picks,
	// one switch a form, off in production. They move no golden: each
	// prices only a cycle whose recording carries a gate, and no committed
	// recording carries one. Their unit tests hold them (heldBy).
	slo.SwitchGateFormA:            nil,
	slo.SwitchGateFormAPrime:       nil,
	slo.SwitchGateFormAConcurrency: nil,
	slo.SwitchGateFormB1:           nil,
	slo.SwitchGateFormB3:           nil,
	// The decode engine's TTFT read off its calm cycles, off in production
	// (llm-d-incubation/llm-d-scaling-manager#169). It moves no golden: the
	// figure prices only a fleet with no decode line, and no committed
	// recording's cycle reaches a priced fleet. Its unit tests hold it
	// (heldBy), and TestGoldens_TTFTLowLoadDecodeTTFTOnTheStaircases reads
	// the figure it moves on the staircase recordings.
	slo.SwitchTTFTLowLoadDecodeTTFT: nil,
	// J1 of the joint prefill and decode TTFT sizing: the joint inputs in
	// shadow, and the inverted V_P where P1 refused V_P. Base: main at
	// 90d1489. Alone it moves no golden: it runs inside S1's pricing, which
	// all off (slo.SwitchTTFTPrice off) never reaches. With S1 on, as
	// committed, it moves the slo-published output of every fixture with one
	// prefill and one decode variant under a TTFT target, six, every row of
	// each, all of them outputs another switch already names: the TTFT
	// reading gains its Joint field. ols-sweep-slo (83 rows) and
	// ols-sweep-slo-restart (143) read no-prefill-capacity there: no prefill
	// pod of theirs reads a queue time. The four staircases price the joint
	// mean on 84 of 128 (a-off: its first step's load is flat, so no decode
	// line is fitted until the second), 269 and 274 of 289 (b-off, b-on) and
	// 276 of 292 (c-on) rows; where P1 refused V_P the inverted V_P stands, so S1's
	// vp_source reads inverted on 116, 247, 276 and 243 rows, and its reason
	// moves from no-prefill-capacity to no-fixed-latency (116, 247, 34 rows;
	// no-decode-side stays on 242 and 243). Nothing else of S1 moves: no
	// cycle of them holds P1's a, so S1 prices none either way. Shadow only:
	// no ask, no composite. Its unit tests and the model row hold it
	// (heldBy).
	slo.SwitchTTFTJointInputs: nil,
	// Issue llm-d-incubation/llm-d-scaling-manager#440: the v2 latency
	// models' inputs. Analyze never reads them: the engine hands them to
	// ObserveModelInputs, which publishes coverage only. No golden moves.
	slo.SwitchV2Inputs: nil,
	// The v2 learners' gates: an empty gate abstains, and the TTFT folds'
	// spread is calibrated inside each fold. Only a refit of the v2
	// learners reads them, and no golden replay refits one. No golden
	// moves; their unit tests hold them (heldBy).
	slo.SwitchV2EmptyGateAbstains: nil,
	slo.SwitchV2HeldOutFoldSpread: nil,
	// v2's tail: the measured shape and the fit window's p90 closure. Only a
	// refit of the v2 TTFT learner reads them, and no golden replay refits
	// one. No golden moves; their unit tests hold them (heldBy).
	slo.SwitchV2MeasuredShape: nil,
	slo.SwitchV2FitP90Closure: nil,
	slo.SwitchV2KVWaitMean:    nil,
	// v2nl-line's TTFT behind a coordinator, step by step: only a refit of
	// the v2 TTFT learner reads it, on a window wholly behind a coordinator,
	// and no golden is one. No golden moves; its unit tests hold it.
	slo.SwitchV2CoordinatorParts: nil,
	// v2's per-request slope and slowest pod: as the tail switches above,
	// only a refit of the v2 TTFT learner reads them. No golden moves.
	slo.SwitchV2PerRequestSlope: nil,
	slo.SwitchV2SlowestPod:      nil,
	// v2's structural TTFT: as the tail switches above, only a refit of the
	// v2 TTFT learner reads it. No golden moves.
	slo.SwitchV2Structural: nil,
	// v2 at the structural TTFT's level: as above. No golden moves.
	slo.SwitchV2StructuralLevel: nil,
	// Issue llm-d-incubation/llm-d-scaling-manager#636: the aggregated chunked
	// TTFT. Only a refit of the v2 TTFT learner on an aggregated window reads
	// it, the class table holds no aggregated TTFT model, and no golden replay
	// refits one. No golden moves; its unit tests hold it (heldBy).
	slo.SwitchV2AggChunked: nil,
	// Issue llm-d-incubation/llm-d-scaling-manager#482: v2's share profile
	// at the load asked. Only a refit of the v2 TTFT learner reads it, and
	// no golden replay refits one. No golden moves; its unit tests hold it
	// (heldBy).
	slo.SwitchV2ShareLoadCurve: nil,
	// The capacity planner's latency estimates beside its figures, and the
	// band on the controller's report-only v2 figures. Analyze reads it only
	// to band an SLOPrediction, which only a model observed on the
	// analyzer's own cycle publishes, and no golden replay observes one. No
	// golden moves; its unit tests hold it (heldBy).
	slo.SwitchLatencyEstimates: nil,
	// The planner's default TTFT recipe in the v2 TTFT learner: v2nl-line,
	// the KV-deferral hold and the remainder spread. Only a refit of the v2
	// learners reads them, and no golden replay refits one. No golden
	// moves; their unit tests and the parity test hold them (heldBy).
	slo.SwitchV2NLLine:          nil,
	slo.SwitchV2KVHold:          nil,
	slo.SwitchV2RemainderSpread: nil,
	// The planner's class table in the v2 learners (issue #169): only a
	// refit of the v2 learners reads it, and its pods only ObserveModelInputs,
	// which no golden replay calls. No golden moves; its unit tests and the
	// parity tests hold it (heldBy).
	slo.SwitchClassTable: nil,

	// The v2 learners' window kept as steps and across a restart
	// (model_window_evidence.go). Only the v2 learners' window reads it,
	// and no golden replay observes one. No golden moves; its unit tests
	// and the restart sweep hold it (heldBy).
	slo.SwitchV2WindowEvidence: nil,
	// The TPOT mean read as the planner reads its own, through the floor
	// below the band (issue llm-d-incubation/llm-d-scaling-manager#169,
	// item 3). Only an observed model keeps the readings and publishes the
	// mean, and no golden replay observes one. No golden moves; its unit
	// test and the parity test hold it (heldBy).
	slo.SwitchTPOTBelowBand: nil,
	// ev-shindin/llm-scaling-manager#495's one slow pod (mu_slow_pod.go), four switches, measured each
	// alone against all off:
	//
	//   - SwitchMuWeighsFleet: a reading the served bound refused is now a
	//     sample (mu-paths: a window holds 6 samples, was 5), and samples
	//     whose readers sat under the tolerance of the unread replicas count
	//     them (start-seed-restart-2: a sample of 0.304 against 0.351, so the
	//     priced mu falls 5.7 % on 14 cycles; ttft-staircase-b-off: 15.06
	//     against 15.62 on 12 rows). Demand moves through the floor: its
	//     tokens rise as mu falls, so b-off's decode demand is up on 4
	//     cycles (to +7.7 %), but its trust blend (flooredDemand) reads
	//     lambda x P / mu against the resident KV, which a lower mu raises,
	//     and swaps out more of the queues' residency charge, so demand is
	//     down on 4 others (to -4.2 %) and start-seed-restart-2's total
	//     falls on 14 cycles (21:22:34: 1527 to 699) with occupancy's
	//     per-variant demand unchanged. The queue cap (localQueueBacklog)
	//     is not the term; TestMuSlowPod_TheFloorTrustIsHowALowerMuLowersDemand
	//     pins it.
	//   - SwitchMuYieldCappedAtMeasurement: a sibling yield never prices
	//     above the measurement (mu-paths: variant-02 at 09:01 priced at its
	//     measured 8.08 where it yielded to its siblings' 12.12, on 44 rows).
	//   - SwitchMuUnreadAtTarget moves nothing: no recording has an unread
	//     replica under the KV line beside readers under the tolerance of
	//     it. The unit tests and the closed-loop probe hold it (heldBy).
	saturation.SwitchMuWeighsFleet: {
		"mu-paths/learned-state.csv", "mu-paths/variant-capacities.csv",
		"start-seed-restart-2/composite-results.csv", "start-seed-restart-2/learned-state.csv",
		"start-seed-restart-2/results.csv", "start-seed-restart-2/variant-capacities.csv",
		"ttft-staircase-b-off/composite-results.csv", "ttft-staircase-b-off/composite-roles.csv",
		"ttft-staircase-b-off/results.csv", "ttft-staircase-b-off/variant-capacities.csv",
	},
	saturation.SwitchMuYieldCappedAtMeasurement: {
		"mu-paths/variant-capacities.csv",
	},
	saturation.SwitchMuUnreadAtTarget: nil,

	// The weighing's band (muChoice.weighs). Alone it moves nothing: with
	// SwitchMuWeighsFleet off there is no weighing to latch. On top of it,
	// all on, it moves mu-paths (learned-state 6 rows, variant capacities 4):
	// variant-01's 09:06 sample is its reader alone, 6.60, where the bare
	// tolerance weighed it to 12.12 on one reading, since the band sets on
	// a 5 min mean; the priced mu falls 11.537 to 10.884 (-5.7 %) on the
	// four cycles of 09:11, the cost side (measured on the mu-paths
	// recording before llm-d-incubation/llm-d-scaling-manager#188 took it
	// again with yv-a at 3). Both outputs are named by
	// SwitchMuWeighsFleet, so all off is still their base. Its unit tests
	// hold it (heldBy).
	saturation.SwitchMuWeighingBand: nil,

	// ev-shindin/llm-scaling-manager#526: mu's stale latch reads its ratio smoothed over 3 min. It moves
	// no golden: no recording holds a stale measurement whose ratio to the
	// derived figure crosses the 1.6-2.0 band. Its unit tests hold it
	// (heldBy), and ev-shindin/llm-scaling-manager#524's latch-return-excursion cases.
	saturation.SwitchMuLatchReadsSmoothedRatio: nil,

	// Issue #55: one replica's re-reads within a sample fold to the latest
	// one read while the row says it is still saturated (QueueMin above zero,
	// or a running batch not fallen), not to their max. Base: main at
	// 17c3970. Measured alone against all off, it moves 30 outputs of 8
	// fixtures: the measured mu and what prices from it. The reading kept is
	// never above the max of the replica's readings, so every mu that moves
	// falls (ServiceRate.Rate, all on against main): pd-restart by at most
	// 0.3 % (its exits, [6.23, 6.235, 5.99, 4.91] at 12:28:02, no longer
	// count: mu holds 6.208 where the latest alone held 5.061 for 17 min),
	// mu-paths 2 %, ttft-saturated 7 %, ttft-staircase-b-off 13 %, the start
	// fixtures 7-29 %, whose replicas complete a few requests a minute and
	// whose re-reads, read with work queued all minute, differ by up to 38 %.
	// Against main with issue #54's SwitchFloorTrustReadsCompletions on
	// (cea2f9e), model demand rises with the lower mu, the cost side:
	// pd-restart 109 of 111 rows that move, by at most 0.3 %; ttft-saturated
	// 68 of 68, by at most 1.8 %; ttft-staircase-b-off 17 of 20, up to
	// 15.2 %; start-seed 5 of 8, up to 12.1 %. The few rows that move down fall by
	// at most 1.4 %. Before #54 the start fixtures' demand fell by up to 96 %
	// through the floor's trust blend; with it, none falls past 1.4 %.
	// The unit tests hold the fold itself (heldBy).
	saturation.SwitchMuRereadTakesLatest: {
		"mu-paths/learned-state.csv",
		"mu-paths/variant-capacities.csv",
		"pd-restart/composite-results.csv",
		"pd-restart/composite-roles.csv",
		"pd-restart/results.csv",
		"pd-restart/variant-capacities.csv",
		"start-restored/composite-results.csv",
		"start-restored/learned-state.csv",
		"start-restored/results.csv",
		"start-restored/variant-capacities.csv",
		"start-seed-restart-2/composite-results.csv",
		"start-seed-restart-2/learned-state.csv",
		"start-seed-restart-2/results.csv",
		"start-seed-restart-2/variant-capacities.csv",
		"start-seed-restart/composite-results.csv",
		"start-seed-restart/learned-state.csv",
		"start-seed-restart/results.csv",
		"start-seed-restart/variant-capacities.csv",
		"start-seed/composite-results.csv",
		"start-seed/learned-state.csv",
		"start-seed/results.csv",
		"start-seed/variant-capacities.csv",
		"ttft-saturated/composite-results.csv",
		"ttft-saturated/composite-roles.csv",
		"ttft-saturated/results.csv",
		"ttft-saturated/variant-capacities.csv",
		"ttft-staircase-b-off/composite-results.csv",
		"ttft-staircase-b-off/composite-roles.csv",
		"ttft-staircase-b-off/results.csv",
		"ttft-staircase-b-off/variant-capacities.csv",
	},

	// Which rows the transfer is read from. It moves no golden: no committed
	// recording prices a line (the decode term's reason, above). Its unit test
	// holds it (heldBy).
	slo.SwitchTTFTQuietTransfer: nil,

	// llm-d-incubation/llm-d-scaling-manager#302 on the slo price: off from
	// the constructor since v0.14.1, and on in the planner (shared knee,
	// step 2). On, it moves
	// nothing: no committed recording runs a step budget under its
	// cap times 1 + k. Its unit test holds it (heldBy).
	slo.SwitchCapAtStepBudget: nil,
	// Shared knee, step 4: the CPU KV tier's hit at the rate priced lowers
	// the prefill knee. Planner-only, off from the constructor; it moves a
	// knee only where a prompt window read the computed share rising with
	// the tier's store rate, and no committed recording states a tier's
	// size (domain.ReplicaMetrics.KVTierTokens), so no learner golden
	// moves. Its unit tests hold it (heldBy).
	slo.SwitchPlannerKVTier: nil,

	// ev-shindin/llm-scaling-manager#276 on the slo line: KVreq with the spread of output lengths. It moves
	// no golden: of those that list slo, only the four staircases read the
	// output histogram, at D 1.000. Its unit test holds it (heldBy); the CLI,
	// which has no switch, moves its own goldens.
	slo.SwitchKVPerRequestOutputDispersion: nil,

	// ev-shindin/llm-scaling-manager#433, ev-shindin/llm-scaling-manager#276 on the throughput analyzer: KVreq with the spread of output
	// lengths, in its supply, local demand and GPS check. It moves the two
	// throughput-sweep recordings, the only ones that run the throughput
	// analyzer on rows whose output histogram spreads: the variant's
	// per-replica supply falls (KVreq rises), and the composite's release
	// bound and decode frames move with it. Measured alone against all off,
	// 8 outputs: throughput-sweep's variant-capacities (1 of 193 rows,
	// PerReplicaCapacity -2.14%) and composite-release (1 of 27, a decode
	// frame's demand +2.18%); throughput-sweep-restart's variant-capacities
	// (10 of 649), composite-release (1 of 14, ReleaseBound -1.52%) and
	// four composite outputs (9 rows each, a few parts in 10 million). The
	// spread is held at 1 for the shape-change window after the restart
	// recording's shape change (22:16:50 to 22:22:36), so those 13 cycles
	// price as before. With this PR's other switches on, as committed, it
	// moves four more of throughput-sweep (composite-results,
	// composite-roles, composite-variants, warm-pool-pressure) in their last
	// bits only (TotalDemand 82477.83086446974 -> ...977): float
	// reassociation on the cycles those switches already moved.
	throughput.SwitchKVPerRequestOutputDispersion: {
		"throughput-sweep-restart/composite-release.csv", "throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/composite-roles.csv", "throughput-sweep-restart/composite-variants.csv",
		"throughput-sweep-restart/variant-capacities.csv", "throughput-sweep-restart/warm-pool-pressure.csv",
		"throughput-sweep/composite-release.csv", "throughput-sweep/variant-capacities.csv",
	},

	// Issue ev-shindin/llm-scaling-manager#459: on the slo analyzer's own settle tracker, a model last
	// analyzed more than the state timeout ago is first-seen whether or not
	// EvictStale ran first. It moves no golden: a replay calls EvictStale at
	// the top of every cycle, as the engine does, so a model past the
	// timeout was evicted before its Analyze on either side; and a recording
	// with start.ThroughputConfig hands the analyzer the engine's view. Its
	// unit tests hold it (heldBy).
	slo.SwitchITLLongGapFirstSeen: nil,

	// Issue ev-shindin/llm-scaling-manager#511: the slo and throughput analyzers' own trackers take a
	// model's first rows as one observation, Joined itl.DefaultSteadyFor
	// before the cycle, not two whose gap reads as an absence. Neither moves
	// a golden: a replay hands the slo analyzer the engine's view, and the
	// throughput analyzer too whenever start.ThroughputConfig asks; with no
	// view the throughput line reads the backdated start only as its keys'
	// first sight, which is no settle. Their unit tests hold them (heldBy).
	slo.SwitchITLOwnSettleBackdates:        nil,
	throughput.SwitchITLOwnSettleBackdates: nil,

	saturation.SwitchPrefillCapacityObserve: nil,

	// ev-shindin/llm-scaling-manager#481: the throughput and slo lines take no rows in a rollout, and the
	// throughput line forgets under new arguments. None moves a golden: no
	// recording holds a rollout or a change of arguments under one variant's
	// rows. Their unit tests hold them (heldBy).
	throughput.SwitchITLRolloutGuard:          nil,
	throughput.SwitchITLForgetsOnNewArguments: nil,
	slo.SwitchITLRolloutGuard:                 nil,

	// ev-shindin/llm-scaling-manager#481 with ev-shindin/llm-scaling-manager#498: the saturation line clears its window on a new
	// revision, as the slo and throughput lines do under their guards. It
	// moves no golden: no recording changes a key's revision.
	saturation.SwitchITLClearsOnNewRevision: nil,

	// ev-shindin/llm-scaling-manager#495: the slo and throughput lines file reports, and the slo line logs
	// learner-write. They move no golden: nothing the analyzers price reads a
	// report, and no output reads the line. Their unit tests hold them
	// (heldBy).
	slo.SwitchITLFilesReports:        nil,
	throughput.SwitchITLFilesReports: nil,

	// ev-shindin/llm-scaling-manager#504: a variant the engine reports present keeps its throughput state.
	// It moves no replay golden: no recording holds the event.
	throughput.SwitchITLKeepsPresentVariants: nil,

	// ev-shindin/llm-scaling-manager#495: k2 waits after a rollout under a key already seen
	// (saturation.SwitchK2WaitsAfterRollout). It moves no golden: no recording
	// changes a replica's revision under its name. Its unit test holds it
	// (heldBy).
	saturation.SwitchK2WaitsAfterRollout: nil,

	// ev-shindin/llm-scaling-manager#495: mu on learn's list of learners
	// (saturation.SwitchMuForgetReported). It moves no golden: a forget and
	// an eviction drop the same entries either way, and only the report's
	// Forgotten and a learner-write line differ, which no output reads. Its
	// unit tests hold it (heldBy). The Report reaching the engine and the
	// restored field have no switch: the first adds a series no replay
	// publishes, the second a field on lines no output reads.
	saturation.SwitchMuForgetReported: nil,

	// ev-shindin/llm-scaling-manager#495: the ITL baseline's last-admitted stamp in the snapshot
	// (saturation.SwitchITLBaselineStamped). Measured alone against all off
	// at main 1573829cd, it adds rows and changes none: each export gains an
	// ITLBaselineAdmittedAt row per baseline a full fit set (2 in
	// acceptance, 27 in mu-paths). No recorded document holds the field, so
	// no restore in any recording reads it, and no figure moves. The
	// report's stamp has no switch: no output reads a report. Its unit tests
	// hold the restore (itl_baseline_stamp_test.go).
	saturation.SwitchITLBaselineStamped: {"acceptance/learned-state.csv", "mu-paths/learned-state.csv"},

	// ev-shindin/llm-scaling-manager#495: the variants follow a role the throughput floor or the
	// fleet-shape hold raises (saturation.SwitchThroughputFloorRaisesVariants):
	// the raised role is water-filled over its variants by supply, so they sum
	// to it. Measured alone against all off at main 01049df61, it moves the
	// per-variant outputs only, on the cycles the floor raised a role: each
	// raised variant's TotalDemand and Utilization rise to its share
	// (variant-capacities, composite-variants; up to 35x on a variant whose
	// occupancy read near zero), and its warm-pool SpareFraction falls by the
	// same amount (warm-pool-pressure; NeedsScaleUp turns true on one cycle
	// each of ols-sweep, ols-sweep-slo-restart and throughput-sweep). No
	// recording has a variant above its share on such a cycle: the water-fill
	// and the larger of own figure and share differ there in the last bit only.
	//
	// It can move a role's demand and the model total, though no golden
	// does: the hot-rank hold that runs after the floor (holdHotRanks) adds
	// what a hot replica's variant is short of against the variant's own
	// figure, so on it adds nothing a floored variant's share already covers,
	// where off it added the hot replica's want on top of the floor. No
	// recording has a hot rank on a floored role, so results, composite-roles,
	// composite-results, composite-holds and composite-release are unchanged
	// in every fixture. The unit tests hold that case (heldBy).
	// ev-shindin/llm-scaling-manager#392: a replica's joined clock also starts at its first return of load
	// after an idle run, as the settle tracker reads it
	// (saturation.SwitchJoinedFromFirstServed). Measured alone against all off
	// at main 39551b9be, it moves two fixtures:
	//
	//   - e1/variant-capacities.csv, 18 of 762 rows, Reason only. model-02's
	//     variant-01 has one Pod, Ready at 13:56:09 and idle until its first
	//     return at 14:01:31. Its reading at 14:02:16 (request rate 4.01 req/s
	//     against the 5.5-7.2 it served from 14:02:46) is refused, its
	//     14:02:31 reading, the window's first, is held for a second
	//     (k2_confirm.go), and nothing saturates the variant again: two rows
	//     P1-obs -> P3-k2, sixteen P2-hist -> P3-k2. The variant never records
	//     an observed k2: the cost of refusing k2 with mu. No capacity moves.
	//   - pd-restart, six outputs. Both decode Pods idle 12:26:02-12:26:32 and
	//     return at 12:26:47. For pod-01 it is the first return of its settle,
	//     so its partial readings at 12:27:02 and 12:27:17 (2.36 and 3.62
	//     req/s, against the 6.1-6.2 it serves from 12:27:32) are refused
	//     until 12:27:47; pod-07 had returned at 12:13:44, so its readings
	//     (2.78, 4.00) are admitted as before. Decode's priced mu reads 4.17 instead of 3.66
	//     at 12:27:17 (+13.8 %) and 6.21 instead of 5.60 at 12:27:32 (+10.9 %),
	//     the steady figure a cycle sooner; per-replica capacity is up 7-12 %
	//     on 12:27:17-12:28:17 and decode's required capacity down 31 % to
	//     4 % over the same cycles; from 12:28:47 the run is the base's (one
	//     row's K2Source P1-obs -> P2-hist).
	saturation.SwitchJoinedFromFirstServed: {
		"e1/variant-capacities.csv",
		"pd-restart/composite-results.csv", "pd-restart/composite-roles.csv", "pd-restart/composite-variants.csv",
		"pd-restart/store-records.csv", "pd-restart/variant-capacities.csv", "pd-restart/warm-pool-pressure.csv",
	},

	saturation.SwitchThroughputFloorRaisesVariants: {
		"e1-tuned/variant-capacities.csv",
		"e1/variant-capacities.csv",
		"ols-sweep-slo-restart/composite-variants.csv",
		"ols-sweep-slo-restart/variant-capacities.csv",
		"ols-sweep-slo-restart/warm-pool-pressure.csv",
		"ols-sweep-slo/composite-variants.csv",
		"ols-sweep-slo/variant-capacities.csv",
		"ols-sweep-slo/warm-pool-pressure.csv",
		"ols-sweep/composite-variants.csv",
		"ols-sweep/variant-capacities.csv",
		"ols-sweep/warm-pool-pressure.csv",
		"pd-restart/composite-variants.csv",
		"pd-restart/variant-capacities.csv",
		"pd-restart/warm-pool-pressure.csv",
		"throughput-sweep-restart/composite-variants.csv",
		"throughput-sweep-restart/variant-capacities.csv",
		"throughput-sweep-restart/warm-pool-pressure.csv",
		"throughput-sweep/composite-variants.csv",
		"throughput-sweep/variant-capacities.csv",
		"throughput-sweep/warm-pool-pressure.csv",
		"ttft-saturated/composite-variants.csv",
		"ttft-saturated/variant-capacities.csv",
		"ttft-saturated/warm-pool-pressure.csv",
		"ttft-staircase-b-off/composite-variants.csv",
		"ttft-staircase-b-off/variant-capacities.csv",
		"ttft-staircase-b-off/warm-pool-pressure.csv",
		"ttft-staircase-b-on/composite-variants.csv",
		"ttft-staircase-b-on/variant-capacities.csv",
		"ttft-staircase-b-on/warm-pool-pressure.csv",
		"ttft-staircase-c-on/composite-variants.csv",
		"ttft-staircase-c-on/variant-capacities.csv",
		"ttft-staircase-c-on/warm-pool-pressure.csv",
		"ttft-three-pods/composite-variants.csv",
		"ttft-three-pods/variant-capacities.csv",
		"ttft-three-pods/warm-pool-pressure.csv",
	},

	throughput.SwitchITLAdmitsAtSequenceCap: {
		"throughput-sweep-restart/composite-holds.csv",
		"throughput-sweep-restart/composite-release.csv",
		"throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/composite-roles.csv",
		"throughput-sweep-restart/composite-variants.csv",
		"throughput-sweep-restart/results.csv",
		"throughput-sweep-restart/variant-capacities.csv",
	},

	// The forget-learned-state annotation reaches the throughput analyzer's
	// line, one switch, recorded as an event of its own
	// (throughput.ForgetVariant). It moves no golden, measured: no committed
	// recording carries the event, and the acceptance and engine runs, taken
	// again, carry one each (Dropped 1: a window, no intercept) and give all
	// 19 outputs byte for byte with the event and without it. No cluster
	// recording forgets. Its unit tests hold it (heldBy). The steadystate
	// package's engine-run-event-counts.txt gains the event: that file is a
	// pin on the events the engine run records, not a replay output.
	throughput.SwitchITLForgetReachesTheLine: nil,

	// Learner PR 5b, on main after 5a (0fec87b18): the start guard opens on
	// distinct Pods. Measured alone against all off, it moves nothing: it
	// changes only when a start over three times the estimate is admitted,
	// and no output any recording replays differs on it. Its unit tests hold
	// it (heldBy).
	saturation.SwitchStartConfirmsByDistinctPod: nil,

	// P1's busy minutes (saturation.SwitchPrefillBusyMinutes), on P1's
	// observation: each prefill row's queue minimum goes to it, and a minute
	// whose queue never emptied is a busy minute, V_P's first source. It
	// moves no golden: no committed recording carries a queue minimum, and
	// the observation only logs. Its unit tests hold it (heldBy).
	saturation.SwitchPrefillBusyMinutes: nil,

	// P1's curved fit of a (saturation.SwitchPrefillAQuadratic), on main
	// after P1's busy minutes (c192d49a7): a is the intercept of the convex
	// curve through the low-load minutes' prompt clusters where four of
	// them span 3x, and of the line otherwise; an intercept extrapolated
	// from prompts all over 2500 tokens, or whose standard error is over
	// half of it, is refused. It moves no golden: the observation only
	// logs, and no output reads a (P3's adapter reads it, and no golden
	// runs P3). Its unit tests hold it (heldBy).
	saturation.SwitchPrefillAQuadratic: nil,
	// Issue ev-shindin/llm-scaling-manager#467, on main after ev-shindin/llm-scaling-manager#471 (602054e98): the saturation line priced
	// one-sided at the sequence cap while B is unlearned
	// (itl.Admission.OneSidedAboveKSat, at the line's pricing k), against the
	// line through the mean of the at-cap readings at or past that k with
	// intercept the prior on B (itl.Admission.BPrior: 30 ms, raised by B
	// learned on the physics, capped at the window's least ITL; neither
	// recording learns one). Measured alone against all off, it moves e1 and
	// e1-tuned, the two cluster recordings whose decode replica sits at its
	// stated cap above the band with no B learned: model-02's variant-01
	// line through the default 6 ms is raised where the prior's line is
	// higher at k 0.68 (first moved row: A 0.0856 -> 0.0874 on e1, 0.0889 ->
	// 0.1012 on e1-tuned; ITL at the pricing k 0.0642 -> 0.0654 s and 0.0665
	// -> 0.0748 s), so the derived mu falls (6.38 -> 6.26 and 6.17 -> 5.48
	// req/s). variant-capacities.csv carries the line and the rate (92 and
	// 60 rows) and results.csv the demand the floor prices from mu (70 and
	// 32 rows). In lines.csv the same 92 and 60 publishes are gone: a raised
	// line is not published for siblings to borrow. Nothing else moves.
	saturation.SwitchITLOneSidedAtCap: {
		"e1-tuned/lines.csv", "e1-tuned/results.csv", "e1-tuned/variant-capacities.csv",
		"e1/lines.csv", "e1/results.csv", "e1/variant-capacities.csv",
	},

	// Issue ev-shindin/llm-scaling-manager#467: the slo line priced one-sided at the sequence cap while B
	// is unlearned, at the fill where it meets the TPOT target, against the
	// line at the prior on B. It moves no
	// golden: no committed recording runs the slo analyzer on a replica at
	// a stated cap. Its unit tests hold it (heldBy).
	slo.SwitchITLOneSidedAtCap: nil,

	// S1 of the TTFT track (docs/proposals/slo-tiers.md, decision 4), on main
	// after ev-shindin/llm-scaling-manager#482 (59772fce2): each prefill variant of a model with a TTFT
	// target is priced against it, in shadow. It moves slo-published.csv in
	// the two ols-sweep-slo goldens, and nothing else: no result moves, so
	// no replica count can. Alone from all off,
	// P1's observation is off too, so the reason reads no-estimate; with it
	// on, as committed, no-prefill-capacity
	// (TestGoldens_TTFTPriceReadsTheObservation holds the pair). The
	// engine golden's P/D model is TPOT-only, and the four prefill-stress
	// recordings have no slo.Analyze to replay. The staircase goldens, added
	// since, have one on every cycle: their rows are staircaseSwitchMoves.
	slo.SwitchTTFTPrice: {
		"ols-sweep-slo/slo-published.csv", "ols-sweep-slo-restart/slo-published.csv",
	},

	// Issue ev-shindin/llm-scaling-manager#495: the ITL line's tier is latched, on all three lines that
	// share itl.Tracker's choice of fit, one named change with one switch per
	// analyzer (itl.Admission.TierHysteresis). Base: main at bef629924. It
	// moves the sweep recordings, whose load steps collapse the spread; each
	// analyzer moves only the line it fits, and no interaction shows: all
	// three on moves the union and no more. Measured against all off:
	//
	//   - The saturation line, 29 outputs. Over those recordings the mu falls
	//     on 222 of 298 moved cycles, to x0.858 at the lowest, and rises by at
	//     most 3.0 %, DefaultTierSafeMargin. Decode demand moves x0.933 to
	//     x1.120; in whole replicas of supply the decode requirement is higher
	//     on one cycle and lower on none. lines.csv loses the publishes of the
	//     fits a dwell held and of the resting fits.
	//   - The slo line, 4 outputs: slo-published.csv, on the fills priced, and
	//     the slo rows of variant-capacities.csv.
	//   - The throughput line, 6 outputs of throughput-sweep, whose line a
	//     dwell held.
	saturation.SwitchITLTierHysteresis: {
		"ols-sweep-slo-restart/composite-results.csv", "ols-sweep-slo-restart/composite-roles.csv",
		"ols-sweep-slo-restart/composite-variants.csv", "ols-sweep-slo-restart/lines.csv",
		"ols-sweep-slo-restart/results.csv", "ols-sweep-slo-restart/variant-capacities.csv",
		"ols-sweep-slo-restart/warm-pool-pressure.csv", "ols-sweep-slo/composite-results.csv",
		"ols-sweep-slo/composite-roles.csv", "ols-sweep-slo/lines.csv", "ols-sweep-slo/results.csv",
		"ols-sweep-slo/variant-capacities.csv", "ols-sweep/composite-results.csv",
		"ols-sweep/composite-roles.csv", "ols-sweep/lines.csv", "ols-sweep/results.csv",
		"ols-sweep/variant-capacities.csv", "throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/composite-roles.csv", "throughput-sweep-restart/composite-variants.csv",
		"throughput-sweep-restart/lines.csv", "throughput-sweep-restart/results.csv",
		"throughput-sweep-restart/variant-capacities.csv",
		"throughput-sweep-restart/warm-pool-pressure.csv", "throughput-sweep/composite-release.csv",
		"throughput-sweep/composite-results.csv", "throughput-sweep/lines.csv",
		"throughput-sweep/results.csv", "throughput-sweep/variant-capacities.csv",
		"ttft-staircase-b-on/composite-results.csv", "ttft-staircase-b-on/composite-roles.csv",
		"ttft-staircase-b-on/lines.csv", "ttft-staircase-b-on/results.csv",
		"ttft-staircase-b-on/variant-capacities.csv",
	},
	slo.SwitchITLTierHysteresis: {
		"ols-sweep-slo-restart/slo-published.csv", "ols-sweep-slo-restart/variant-capacities.csv",
		"ols-sweep-slo/slo-published.csv", "ols-sweep-slo/variant-capacities.csv",
	},
	throughput.SwitchITLTierHysteresis: {
		"throughput-sweep/composite-release.csv", "throughput-sweep/composite-results.csv",
		"throughput-sweep/composite-roles.csv", "throughput-sweep/composite-variants.csv",
		"throughput-sweep/variant-capacities.csv", "throughput-sweep/warm-pool-pressure.csv",
	},

	// Q1 of the TTFT track (docs/proposals/slo-capacity-planner.md, the PR
	// plan): the collector reads the computed-token histogram every cycle, and
	// S1's cv is measured where a row carries one. It moves no golden: no
	// committed recording carries the histogram. Its unit tests hold it
	// (heldBy), and a recording made since replays both ways.
	slo.SwitchTTFTMeasuredSpread: nil,
	// Q1 also reads the KV transfer time every cycle. The recordings have
	// always carried the field, so a replay read it already, and off replays
	// what production published before Q1. Measured off alone against all on,
	// it moves nothing either: both S1 goldens price with no transfer reading
	// to drop. Its unit test holds it (heldBy).
	slo.SwitchTTFTMeasuredTransfer: nil,
	// The prompt held at the longest its histogram allows, planner-only (off
	// from the constructor) and not in PlannerSwitches, so it moves no
	// golden: no replay turns it on. Its unit tests hold it (heldBy).
	slo.SwitchTTFTPromptSupport: nil,
	// The prompt body at the step budget, planner-only (off from the
	// constructor; the analyzer prices no body) and not in PlannerSwitches,
	// so it moves no golden: no replay turns it on. Its unit tests hold it
	// (heldBy).
	slo.SwitchTTFTChunkedTailPS: nil,
	// The measured prompt sizes' queue, planner-only in the same way: no
	// replay turns it on, and its unit tests hold it (heldBy).
	slo.SwitchTTFTPrefillQueueTail: nil,
	// The v3 parts on top of it, planner-only in the same way (heldBy).
	slo.SwitchTTFTPrefillV3: nil,
	// A prefix hit's cost in the planner (issue
	// llm-d-incubation/llm-d-scaling-manager#311), planner-only and off,
	// not in PlannerSwitches: the analyzer prices nothing with it, and no
	// committed recording has a prefix hit, so it moves no golden. Its unit
	// tests hold it (heldBy).
	slo.SwitchTTFTPrefixAttention: nil,
	// A whole prompt netted by the prefill pods' computed-token hit in the
	// planner, planner-only: the analyzer prices no stated prompt, and the
	// planner nets by it only where a hit is above
	// whatif.MaterialPrefixHitMove, which no committed recording has, so it
	// moves no golden. Its unit tests hold it (heldBy).
	slo.SwitchTTFTComputedHit: nil,
	// A cached token's load from a tier outside the GPU, and the attention
	// span over every tier's cached context, in the planner, planner-only:
	// the analyzer prices no tier, and the planner prices it only where the
	// prefill rows read the cached tokens by tier, which no committed
	// recording does, so it moves no golden. Its unit tests hold it
	// (heldBy).
	slo.SwitchTTFTTierLoad: nil,
	// The TTFT fallback with a band, on in PlannerSwitches and off from the
	// analyzer's constructor: it prices only where the TTFT model refuses for
	// want of V_P or a, or past a lower bound's knee, with the law read from
	// timed minutes, which no committed recording's refused figure has, so it
	// moves no golden. Its unit tests hold it (heldBy).
	slo.SwitchTTFTFallbackBand: nil,
	// The tier load priced at the engine's measured wait for the KV, with
	// the tier load on, planner-only: no committed recording reads the
	// cached tokens by tier, so it moves no golden. Its unit tests hold it.
	slo.SwitchTTFTTierKVWait: nil,
	// The prefill queue priced as processor sharing by the engine's flags,
	// planner-only: no committed recording states --max-num-batched-tokens,
	// so it moves no golden. Its unit tests hold it.
	slo.SwitchTTFTPSByEngine: nil,
	// A cached prompt token's cost, fitted on the source's steps and priced
	// in a request's own latency, planner-only: the analyzer fits none, and
	// the planner fits phi only where the prefill variant's computed-token
	// hit is above whatif.MaterialPrefixHitMove, which no committed
	// recording has, so it moves no golden. Its unit tests hold it (heldBy).
	slo.SwitchTTFTCachedTokenCost: nil,

	// Learner PR 5c, on main after 5b (602054e98): the replicaStartSeconds
	// seed is the prior (SwitchStartReadsSeed), and the first starts blend
	// with it (SwitchStartBlendsFirstSamples). Measured, each alone against
	// all off:
	//
	//   - SwitchStartReadsSeed moved nothing when 5c merged: no recording
	//     seeded a variant. The start-seed goldens do, so it now moves
	//     RoleStartSeconds on start-seed's first twelve cycles: 21 -> 120
	//     while the seeded variant has no measured start (share pacing reads
	//     the slowest variant, seeds included). Its unit tests hold what no
	//     golden reaches (heldBy).
	//   - SwitchStartBlendsFirstSamples moves the twelve outputs below, every
	//     figure up, none down. RoleStartSeconds (share pacing, the slowest
	//     variant as sized) rises where a key holds fewer than three Pods:
	//     sized at max(blend, mean, estimate), so 63 -> 67.67 and 62 ->
	//     67.33 (ols-sweep), 60 -> 66.67 (both ols-sweep-slo), 68 -> 69.33
	//     (pd-restart, prefill), 231.6 -> 234 (e1-tuned: the mean of two
	//     Pods over their EWMA). learned-state.csv gains a StartAdmittedAt
	//     row per start key per export (23, 23, 48). No TotalDemand and no
	//     variant capacity moves: the floor keeps the larger of its order at
	//     5c's start and at 5b's, and none of these fleets projects a backlog
	//     at a start the blend changed.
	//
	// Both on moves the blend's twelve and no more: no interaction. On
	// start-seed the blend's RoleStartSeconds rises 21 -> 53.67 alone, and
	// the two together give the seed's 120, then 241 (the measured Pod).
	saturation.SwitchStartReadsSeed: {
		"start-seed/composite-results.csv", "start-seed/results.csv",
	},
	saturation.SwitchStartBlendsFirstSamples: {
		"acceptance/learned-state.csv", "e1-tuned/results.csv", "engine/learned-state.csv",
		"mu-paths/learned-state.csv",
		"ols-sweep/composite-results.csv", "ols-sweep/results.csv",
		"ols-sweep-slo/composite-results.csv", "ols-sweep-slo/results.csv",
		"ols-sweep-slo-restart/composite-results.csv", "ols-sweep-slo-restart/results.csv",
		"pd-restart/composite-results.csv", "pd-restart/results.csv",
		// P2's ttft-saturated (ev-shindin/llm-scaling-manager#482), added before 5c merged: its decode
		// key holds two Pods, so RoleStartSeconds.decode rises, 98.3 ->
		// 100.5 on every cycle. No other TTFT golden moves.
		"ttft-saturated/composite-results.csv", "ttft-saturated/results.csv",
		// The start-seed goldens, recorded after 5c: RoleStartSeconds and
		// a StartAdmittedAt row per key per export.
		"start-seed/composite-results.csv", "start-seed/learned-state.csv", "start-seed/results.csv",
		"start-seed-restart/learned-state.csv", "start-seed-restart-2/learned-state.csv",
		// start-restored, recorded on a 5d build: a StartAdmittedAt row per
		// key per export.
		"start-restored/learned-state.csv",
		// The throughput-sweep goldens, added after 5c merged.
		"throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/results.csv",
		"throughput-sweep/composite-results.csv",
		"throughput-sweep/results.csv",
	},

	// Learner PR 5d, on main after 5c and ev-shindin/llm-scaling-manager#482 (59772fce2). Measured, each
	// alone against all off:
	//
	//   - SwitchStartCountedPodsRestored moves the six learned-state.csv
	//     below, rows added and none changed: each export gains a
	//     StartCounted row per counted Pod (103, 99, 180, 38, 80 and 51
	//     rows). No recorded document holds the field, so no restore in any
	//     recording reads it, and no figure moves. Its unit tests hold what it does
	//     after a restart (start_counted_test.go).
	//   - settle.SwitchFirstSightRestored moves nothing. start-restored
	//     holds a real settle.Restore, and E alone moves none of its outputs:
	//     its restored windows and lines price the fleet either way. Its unit
	//     tests hold it (heldBy), and
	//     TestGoldens_StartRestoredRestoresForReal asserts it on and off.
	saturation.SwitchStartCountedPodsRestored: {
		"acceptance/learned-state.csv", "engine/learned-state.csv", "mu-paths/learned-state.csv",
		// The start-seed goldens the same way. They predate 5d, so their
		// restores hold no startCounted and these replays still fold the
		// running Pods: golden_start_seed_chain_test.go shows the fold stop.
		"start-seed/learned-state.csv", "start-seed-restart/learned-state.csv", "start-seed-restart-2/learned-state.csv",
		// A real restart of a 5d build, whose document holds the field: off,
		// the running Pods are folded again, so RoleStartSeconds and the
		// estimate rows differ, beside the StartCounted rows.
		"start-restored/composite-results.csv", "start-restored/learned-state.csv", "start-restored/results.csv",
	},
	settle.SwitchFirstSightRestored: nil,

	// llm-d-incubation/llm-d-scaling-manager#220: a start that overlapped a
	// rollout is not folded. No recording holds a variant rolling out while
	// a Pod reports a start, so no golden moves; its unit tests hold it
	// (heldBy).
	saturation.SwitchStartHeldThroughRollout: nil,

	// Issue ev-shindin/llm-scaling-manager#397: the prefill bound held at a lower confidence bound
	// (saturation.SwitchPrefillBoundHeldConfidence): the window keeps its
	// samples as read, and the bound priced is the larger of their mean and
	// the max of lower confidence bounds on it, where off it was the running
	// max. Measured alone against all off on main 98ac6fc22, it moves no
	// golden: no committed recording turns EnablePrefillThroughputBound on
	// (every recorded policy states it false), so no replay writes the
	// bound's window. Its unit tests hold it (heldBy).
	saturation.SwitchPrefillBoundHeldConfidence: nil,

	// Issue ev-shindin/llm-scaling-manager#520 cause B (saturation.SwitchQueuePricedAsDrain,
	// queue_drain.go): on a generating role with a backlog, before its mu
	// may order and while the backlog grows, the queue is priced by drain
	// time, max(resident, (arrivals + B / T) / mu x P, the floor's tokens),
	// not as resident KV. Base: main at 98ac6fc22 with ev-shindin/llm-scaling-manager#529 merged. Measured
	// alone against all off, it moves the role and model demand outputs
	// (results, composite-results, composite-roles) of the fixtures whose
	// majority queues in those regions, and nothing else: the role demand
	// falls on the cycles the residency charge priced (pd-restart's decode
	// 9.87 -> 3.51 replicas at the target at 12:28:02, never under the
	// arrivals at the settled mu; down at most 70 % on ttft-staircase-b-off),
	// and rises where the arrivals the replicas complete outrun what
	// occupancy held (up to +31 % on throughput-sweep-restart, +49 % on
	// e1-tuned, +21 % on e1). The start fixtures fall by two orders
	// of magnitude in tokens: their P is a few tokens, so the residency charge
	// priced a queue of 50 at over a thousand replicas.
	//
	// With SwitchThroughputFloorRaisesVariants on as well, the roles it
	// raises lift their variants: all on also moves the variant outputs
	// (variant-capacities, composite-variants, warm-pool-pressure) of
	// e1, e1-tuned, pd-restart, throughput-sweep-restart and
	// ttft-staircase-c-on, which that switch's row and base digests already
	// name; neither alone moves them.
	saturation.SwitchQueuePricedAsDrain: {
		"e1-tuned/results.csv", "e1/results.csv",
		"pd-restart/composite-results.csv", "pd-restart/composite-roles.csv", "pd-restart/results.csv",
		"start-restored/composite-results.csv", "start-restored/results.csv",
		"start-seed-restart-2/composite-results.csv", "start-seed-restart-2/results.csv",
		"start-seed-restart/composite-results.csv", "start-seed-restart/results.csv",
		"start-seed/composite-results.csv", "start-seed/results.csv",
		"throughput-sweep-restart/composite-results.csv", "throughput-sweep-restart/composite-roles.csv",
		"throughput-sweep-restart/results.csv",
		"ttft-staircase-b-off/composite-results.csv", "ttft-staircase-b-off/composite-roles.csv",
		"ttft-staircase-b-off/results.csv",
		"ttft-staircase-c-on/composite-results.csv", "ttft-staircase-c-on/composite-roles.csv",
		"ttft-staircase-c-on/results.csv",
	},

	// llm-d-incubation/llm-d-scaling-manager#54 (saturation.SwitchFloorTrustReadsCompletions,
	// throughput_floor.go, queue_drain.go): the floor's trust reads lambda
	// against what the role completes, not lambda x P / mu against the
	// resident KV; the swap's drain price is the floor at no more than what
	// the queued replicas complete; and a standing queue is priced at least at
	// the growing region's price, capped at occupancy (drainStanding). It
	// moves role and model demand and nothing else. Down where occupancy
	// charged a queue as resident KV over its served-rate drain price
	// (ttft-saturated's prefill, to x0.21; the start fixtures, whose P is 6
	// tokens), up where the queued replicas serve under mu (pd-restart's
	// decode, to +61 %). Alone it also moves throughput-sweep-restart; with
	// SwitchQueuePricedAsDrain on, as all on runs, the drain price holds
	// those cycles. With SwitchThroughputFloorRaisesVariants on as well, all
	// on also moves e1's and e1-tuned's variant capacities, which that
	// switch's row names: an interaction.
	saturation.SwitchFloorTrustReadsCompletions: {
		"e1-tuned/results.csv", "e1/results.csv",
		"pd-restart/composite-results.csv", "pd-restart/composite-roles.csv", "pd-restart/results.csv",
		"start-restored/composite-results.csv", "start-restored/results.csv",
		"start-seed-restart-2/composite-results.csv", "start-seed-restart-2/results.csv",
		"start-seed-restart/composite-results.csv", "start-seed-restart/results.csv",
		"start-seed/composite-results.csv", "start-seed/results.csv",
		"ttft-saturated/composite-results.csv", "ttft-saturated/composite-roles.csv",
		"ttft-saturated/results.csv",
		"throughput-sweep-restart/composite-results.csv", "throughput-sweep-restart/composite-roles.csv",
		"throughput-sweep-restart/results.csv",
		"ttft-staircase-b-off/composite-results.csv", "ttft-staircase-b-off/composite-roles.csv",
		"ttft-staircase-b-off/results.csv",
		"ttft-staircase-b-on/composite-results.csv", "ttft-staircase-b-on/composite-roles.csv",
		"ttft-staircase-b-on/results.csv",
		"ttft-staircase-c-on/composite-results.csv", "ttft-staircase-c-on/composite-roles.csv",
		"ttft-staircase-c-on/results.csv",
	},

	// llm-d-incubation/llm-d-scaling-manager#51
	// (saturation.SwitchPrefillKeepsRouterPrompts, throughput_floor.go): a
	// prefill with no mu keeps the router queue's prompt tokens in its demand
	// and the model total, where they were dropped, up to one doubling of its
	// ready supply (floor.LowerBoundGrowthCap). It moves prefill's role
	// demand, its variant and the model total, only on the two staircase
	// fixtures run with flow control on, the only ones whose router queues
	// stood while prefill had no mu. Up every time: the cost side.
	//
	//   - ttft-staircase-b-on: 3 cycles (03:24:44, 03:26:14, 03:26:59),
	//     prefill demand up 12-27 % (178 835 to 226 550 at 03:24:44); its
	//     RequiredCapacity stays 0, so no order moves.
	//   - ttft-staircase-c-on: 12 cycles. Before the runaway, 4 cycles
	//     (05:35:04 to 05:49:35) with prefill demand up (244 124 to 977 854
	//     at 05:49:05) and RequiredCapacity still 0. In the runaway, 8 cycles
	//     (05:50:05 to 05:50:50, 05:55:06 to 05:55:51) with prefill demand
	//     capped at 3 126 824, one doubling of its two ready replicas at the
	//     scale-up threshold: RequiredCapacity 1 839 308 (2.00 replicas of
	//     k1) where it was 513 998 to 1 331 590 (0.56-1.45). The runaway's
	//     other cycles already priced prefill above the cap from what it
	//     held, and keep no share.
	// With the prefill TTFT hold (no switch) b-on's role rows no longer
	// move: the hold already holds the prefill count this share raised.
	saturation.SwitchPrefillKeepsRouterPrompts: {
		"ttft-staircase-b-on/composite-results.csv",
		"ttft-staircase-b-on/results.csv",
		"ttft-staircase-c-on/composite-results.csv", "ttft-staircase-c-on/composite-roles.csv",
		"ttft-staircase-c-on/composite-variants.csv", "ttft-staircase-c-on/results.csv",
		"ttft-staircase-c-on/variant-capacities.csv", "ttft-staircase-c-on/warm-pool-pressure.csv",
	},

	// llm-d-incubation/llm-d-scaling-manager#97
	// (saturation.SwitchLowerBoundCapsRouterShare, throughput_floor.go): a
	// prefill the floor prices on a lower bound keeps its router-queue share
	// only up to floor.LowerBoundGrowthCap, with
	// SwitchPrefillKeepsRouterPrompts on. Alone, from all off, no prefill is
	// priced on a lower bound (the busy-share bound is off, and no recording
	// turns enablePrefillThroughputBound on) and the share is dropped, so it
	// moves nothing; all on, it cuts the flow-control-on staircase's runaway,
	// whose outputs SwitchPrefillBusyShareBound's and
	// SwitchPrefillKeepsRouterPrompts' rows already name. Its unit test
	// holds it (heldBy).
	saturation.SwitchLowerBoundCapsRouterShare: nil,

	// llm-d-incubation/llm-d-scaling-manager#97
	// (saturation.SwitchPrefillBusyShareBound, prefill_busy_share.go): a
	// prefill with no window of its own is priced on its busy-share bound,
	// max(RequestRate, ranks / AvgServiceTime) kept as the back-pressure bound
	// keeps its readings, the held figure dropped when the prompt length moves
	// past 20 % and kept across a restart, and no reading from a service time
	// under a quarter of TTFT less queue time. It moves every P/D fixture
	// whose prefill rows carry a service time, and only prefill's demand (its
	// role, its variant capacity and the model total); no decode row moves.
	// Measured all on against the base (main e83f33477), in prefill replicas
	// the demand implies at the 0.85 target:
	//
	//   - Up, with no order moved: ols-sweep (140 cycles, to at most 0.36),
	//     ols-sweep-slo (60, 0.34), ols-sweep-slo-restart (80, 0.38),
	//     throughput-sweep (60, 0.35), throughput-sweep-restart (210, 0.37),
	//     pd-restart (141, 0.11 -> 0.16), ttft-open-loop-long (61, 0.10),
	//     ttft-open-loop-short (59, 0.09), ttft-staircase-a-off (125, 0.35),
	//     engine (2, 0.29 -> 0.66) and acceptance (12 rows, +25 000 tokens on
	//     a prefill variant). acceptance's and engine's learned-state gain the
	//     prefill-busy window (one sample, 2160 tokens/s).
	//   - ttft-saturated (52 cycles): to at most 2.0 from 0.42, and one
	//     replica ordered on 16 cycles where none was. Its prompts grow to
	//     30,000 tokens; the replicas served 3.1 req/s with their queues near
	//     empty, and the bound, its held figure dropped at the length change,
	//     reads 3.9-6 req/s there.
	//   - ttft-staircase-b-off (224 cycles) and -b-on (268): prefill at most
	//     1.50 and 1.58 replicas, from 0.19 and 0.29: two from about 28
	//     req/s, the rate the two-replica fleet first missed 200 ms p90 TTFT
	//     at. Two were running, so no order moves.
	//   - ttft-three-pods (157 cycles): to at most 3.03 from 1.60, and one
	//     replica ordered on 3 cycles (19:05:26, 19:11:26, 19:11:41) where
	//     none was, at RequiredCapacity under 0.04 of a replica.
	//   - ttft-staircase-c-on: up on 245 cycles before the runaway (two
	//     replicas from about 05:00), down on 22 in it (05:51-05:59). There
	//     the router share is capped (SwitchLowerBoundCapsRouterShare, all
	//     on) and the floor's drain price replaces prefill's engine-queue
	//     charge: demand 3.2-3.8M -> the 3 126 824 cap, or 1.5-1.9M on 3
	//     cycles, and one replica fewer ordered on 21 cycles (at most 2 where
	//     it was 3).
	//
	// Up is the cost side; c-on's runaway cycles are the SLO side.
	//
	// With the prefill TTFT hold (prefill_ttft_hold.go, no switch), b-off's
	// and b-on's prefill counts move with it too: the hold reads the demand
	// this bound lowers, so their composite-variants and warm-pool-pressure
	// move (92 and 123 of 578 rows), as c-on's already did.
	saturation.SwitchPrefillBusyShareBound: {
		"acceptance/learned-state.csv", "acceptance/results.csv", "acceptance/variant-capacities.csv",
		"engine/composite-results.csv", "engine/composite-roles.csv", "engine/learned-state.csv",
		"engine/results.csv", "engine/variant-capacities.csv", "ols-sweep-slo-restart/composite-results.csv",
		"ols-sweep-slo-restart/composite-roles.csv", "ols-sweep-slo-restart/results.csv",
		"ols-sweep-slo-restart/variant-capacities.csv", "ols-sweep-slo/composite-results.csv",
		"ols-sweep-slo/composite-roles.csv", "ols-sweep-slo/results.csv", "ols-sweep-slo/variant-capacities.csv",
		"ols-sweep/composite-results.csv", "ols-sweep/composite-roles.csv", "ols-sweep/results.csv",
		"ols-sweep/variant-capacities.csv", "pd-restart/composite-results.csv", "pd-restart/composite-roles.csv",
		"pd-restart/results.csv", "pd-restart/variant-capacities.csv",
		"throughput-sweep-restart/composite-results.csv", "throughput-sweep-restart/composite-roles.csv",
		"throughput-sweep-restart/results.csv", "throughput-sweep-restart/variant-capacities.csv",
		"throughput-sweep/composite-results.csv", "throughput-sweep/composite-roles.csv",
		"throughput-sweep/results.csv", "throughput-sweep/variant-capacities.csv",
		"ttft-open-loop-long/composite-results.csv", "ttft-open-loop-long/composite-roles.csv",
		"ttft-open-loop-long/results.csv", "ttft-open-loop-long/variant-capacities.csv",
		"ttft-open-loop-short/composite-results.csv", "ttft-open-loop-short/composite-roles.csv",
		"ttft-open-loop-short/results.csv", "ttft-open-loop-short/variant-capacities.csv",
		"ttft-saturated/composite-results.csv", "ttft-saturated/composite-roles.csv", "ttft-saturated/results.csv",
		"ttft-saturated/variant-capacities.csv", "ttft-staircase-a-off/composite-results.csv",
		"ttft-staircase-a-off/composite-roles.csv", "ttft-staircase-a-off/results.csv",
		"ttft-staircase-a-off/variant-capacities.csv", "ttft-staircase-b-off/composite-results.csv",
		"ttft-staircase-b-off/composite-roles.csv", "ttft-staircase-b-off/composite-variants.csv", "ttft-staircase-b-off/results.csv",
		"ttft-staircase-b-off/variant-capacities.csv", "ttft-staircase-b-off/warm-pool-pressure.csv",
		"ttft-staircase-b-on/composite-results.csv", "ttft-staircase-b-on/composite-roles.csv",
		"ttft-staircase-b-on/composite-variants.csv", "ttft-staircase-b-on/results.csv",
		"ttft-staircase-b-on/variant-capacities.csv", "ttft-staircase-b-on/warm-pool-pressure.csv",
		"ttft-staircase-c-on/composite-results.csv",
		"ttft-staircase-c-on/composite-roles.csv", "ttft-staircase-c-on/composite-variants.csv",
		"ttft-staircase-c-on/results.csv", "ttft-staircase-c-on/variant-capacities.csv",
		"ttft-staircase-c-on/warm-pool-pressure.csv", "ttft-three-pods/composite-results.csv",
		"ttft-three-pods/composite-roles.csv", "ttft-three-pods/results.csv",
		"ttft-three-pods/variant-capacities.csv",
	},

	// llm-d-incubation/llm-d-scaling-manager#201, on from the constructor
	// since v0.12.2 (they were earlier seams, off, until then).
	//
	//   - SwitchK2DecodeBudgetAtComputedPrompt: a P/D decode's derived k2
	//     (P3) charges its token budget the prompt it computes, not the
	//     whole prompt. It moves the three fixtures whose decode is priced
	//     at P3 with a stated --max-num-batched-tokens and reports the
	//     computed prompt. Decode's PerReplicaCapacity rises at the median
	//     7.4x on ttft-open-loop-long, 7.3x on ttft-saturated and 4.3x on
	//     ttft-open-loop-short. It is held at k1 (K2Source k1-bound) on every
	//     moved row of the first, all but two of the second, and a third of
	//     the third. One ttft-saturated row, its first P3 cycle, moves from
	//     P3-k2 to P4-k1. The store, the composite's supply and spare and the
	//     warm pool's spare fraction move with it, and decode's utilization
	//     falls where its demand stays. On the 20-40 cycles a fixture prices
	//     decode's demand at 0.7 of its supply, that demand scales with the
	//     supply and its utilization stays 0.7. No role's RequiredCapacity
	//     moves. ttft-saturated's model-level RequiredCapacity, which pools
	//     decode's new spare against prefill's need, falls on 65 cycles; a
	//     P/D model is sized per role (RoleCapacities), and prefill's is
	//     unchanged.
	//   - SwitchDecodeLandedNeedsABound: a landed request is a decode's
	//     backlog only where the replica can be at a bound. No committed
	//     recording has a decode with landed requests below its bound, so it
	//     moves no golden; its unit tests hold it (heldBy).
	saturation.SwitchK2DecodeBudgetAtComputedPrompt: {
		"ttft-open-loop-long/composite-results.csv", "ttft-open-loop-long/composite-roles.csv",
		"ttft-open-loop-long/composite-variants.csv", "ttft-open-loop-long/results.csv",
		"ttft-open-loop-long/store-records.csv", "ttft-open-loop-long/variant-capacities.csv",
		"ttft-open-loop-short/composite-results.csv", "ttft-open-loop-short/composite-roles.csv",
		"ttft-open-loop-short/composite-variants.csv", "ttft-open-loop-short/results.csv",
		"ttft-open-loop-short/store-records.csv", "ttft-open-loop-short/variant-capacities.csv",
		"ttft-open-loop-short/warm-pool-pressure.csv", "ttft-saturated/composite-results.csv",
		"ttft-saturated/composite-roles.csv", "ttft-saturated/composite-variants.csv",
		"ttft-saturated/results.csv", "ttft-saturated/store-records.csv",
		"ttft-saturated/variant-capacities.csv", "ttft-saturated/warm-pool-pressure.csv",
	},
	saturation.SwitchDecodeLandedNeedsABound: nil,

	// llm-d-incubation/llm-d-scaling-manager#169 item 1, on from the
	// constructor (an earlier seam, off, until then): a key with no learned
	// B pins its ITL line through the floor read below the band, not the
	// 6 ms default. It moves the seven fixtures whose decode lines sit on
	// the default B and read a floor: e1 and e1-tuned (B 9.3-12.3 ms; decode
	// asks one replica fewer on 18 of 762 and 2 of 748 cycles), the three
	// staircases (B 0.4-3.8 ms, mu falls 23-31 %, no replica moves),
	// ttft-three-pods (mu falls 12 %, one replica more on 31 of 203 cycles)
	// and pd-restart. TestGoldens_ITLBaselineFromFloorReplicas holds those
	// counts. Alone from all off it moves the 31 outputs below. With
	// SwitchThroughputFloorRaisesVariants on, as from the constructor, it
	// also moves the composite-variants and warm-pool-pressure outputs of
	// pd-restart, the staircases b-off, b-on and c-on and ttft-three-pods:
	// those are in that switch's row, which carries their base digests.
	// The capacity planner's replay turns it off (PlannerSwitches, issue
	// llm-d-incubation/llm-d-scaling-manager#318's regression), so none of
	// this reaches a planner figure; TestPlannerSwitches_TheFloorBIsOffInThePlanner
	// holds that.
	saturation.SwitchITLBaselineFromFloor: {
		"e1-tuned/lines.csv", "e1-tuned/results.csv", "e1-tuned/variant-capacities.csv",
		"e1/lines.csv", "e1/results.csv", "e1/variant-capacities.csv",
		"pd-restart/composite-results.csv", "pd-restart/composite-roles.csv",
		"pd-restart/lines.csv", "pd-restart/results.csv", "pd-restart/variant-capacities.csv",
		"ttft-staircase-b-off/composite-results.csv", "ttft-staircase-b-off/composite-roles.csv",
		"ttft-staircase-b-off/lines.csv", "ttft-staircase-b-off/results.csv",
		"ttft-staircase-b-off/variant-capacities.csv",
		"ttft-staircase-b-on/composite-results.csv", "ttft-staircase-b-on/composite-roles.csv",
		"ttft-staircase-b-on/lines.csv", "ttft-staircase-b-on/results.csv",
		"ttft-staircase-b-on/variant-capacities.csv",
		"ttft-staircase-c-on/composite-results.csv", "ttft-staircase-c-on/composite-roles.csv",
		"ttft-staircase-c-on/lines.csv", "ttft-staircase-c-on/results.csv",
		"ttft-staircase-c-on/variant-capacities.csv",
		"ttft-three-pods/composite-results.csv", "ttft-three-pods/composite-roles.csv",
		"ttft-three-pods/lines.csv", "ttft-three-pods/results.csv",
		"ttft-three-pods/variant-capacities.csv",
	},

	// llm-d-incubation/llm-d-scaling-manager#333, on from the constructor:
	// with SwitchITLBaselineFromFloor on, the B a key last read from its
	// floor is held on the cycles that read none, not dropped to the 6 ms
	// default. Alone from all off it moves nothing: with the floor off there
	// is no floor B to hold.
	saturation.SwitchITLFloorBaselineHeld: nil,

	// llm-d-incubation/llm-d-scaling-manager#188, on from the constructor
	// since v0.12.3 (an earlier seam, off, until then): a resident reading
	// above the whole context is priced as read, a shape with no hit takes a
	// reading too, and a P/D decode's requests holding KV without running
	// are counted with the running ones. It moves 40 outputs of 12 fixtures,
	// all through the derived mu (variant-capacities' ServiceRate). From all
	// on it moves 12 more, decode's composite-variants and warm-pool-pressure,
	// which SwitchThroughputFloorRaisesVariants names (kvAboveContextFloorMoves):
	//
	//   - acceptance, engine and mu-paths (in-process): mu falls to 0.41-0.62
	//     of off on 12-37 rows; the learned G moves on two rows of acceptance
	//     and engine, and mu-paths' learned state moves with its mu. Their
	//     demand does not move. mu-paths was taken again with yv-a measured
	//     at 3, not 6 (learner_mupath_test.go): its rows hold 2,500 KV
	//     tokens a request against a context of 1,050, so with the switch on
	//     its derived mu is 4.57, not 10.9, and at 6 the measurement sat
	//     above it and never ran the served yield.
	//   - e1 and e1-tuned: mu 0.89-1.00 of off, decode's demand up to 1.09x
	//     on 67-70 cycles. No RequiredCapacity moves.
	//   - ols-sweep, ols-sweep-slo-restart and throughput-sweep-restart (the
	//     simulator's decode of 1024 blocks): at a prompt-length step, new
	//     prompts of about 6,000 tokens run while the completed requests'
	//     mean still reads about 1,000, so the running requests read 5,000-7,000
	//     tokens each, 4-5 times the shape's context, and mu falls to as low as
	//     0.24-0.28 of off. RequiredCapacity goes from 0 to above it on 2, 3
	//     and 3 cycles, and on 10 more of throughput-sweep-restart it rises
	//     1.1-1.9x: decode asks up to 2, 3 and 3 replicas more, on 2, 3 and 5
	//     cycles.
	//   - ttft-staircase-b-off, -b-on, -c-on and ttft-three-pods: mu 0.83-1.00
	//     of off on 4-33 rows, decode's demand within 0.999-1.04x (one
	//     held-demand row of ttft-three-pods 1.64x). RequiredCapacity moves on
	//     4 rows of b-off (up to 1.08x) and 2 of c-on (0.999x); no decode
	//     replica ask moves.
	saturation.SwitchKVPerRequestAboveContext: slices.Clone(kvAboveContextMoves),
})

// kvAboveContextMoves is what llm-d-incubation/llm-d-scaling-manager#188's
// switch moves alone from all off (its replaySwitches row), and
// kvAboveContextFloorMoves what it moves past that from all on, where
// SwitchThroughputFloorRaisesVariants lifts the variants of the decode role
// it raises: outputs that switch's own row names already.
var kvAboveContextMoves = []string{
	"acceptance/learned-state.csv", "acceptance/variant-capacities.csv",
	"e1-tuned/results.csv", "e1-tuned/variant-capacities.csv", "e1/results.csv",
	"e1/variant-capacities.csv", "engine/learned-state.csv",
	"engine/variant-capacities.csv", "mu-paths/learned-state.csv",
	"mu-paths/variant-capacities.csv", "ols-sweep-slo-restart/composite-results.csv",
	"ols-sweep-slo-restart/composite-roles.csv",
	"ols-sweep-slo-restart/composite-variants.csv", "ols-sweep-slo-restart/results.csv",
	"ols-sweep-slo-restart/variant-capacities.csv",
	"ols-sweep-slo-restart/warm-pool-pressure.csv", "ols-sweep/composite-results.csv",
	"ols-sweep/composite-roles.csv", "ols-sweep/results.csv",
	"ols-sweep/variant-capacities.csv", "throughput-sweep-restart/composite-results.csv",
	"throughput-sweep-restart/composite-roles.csv", "throughput-sweep-restart/results.csv",
	"throughput-sweep-restart/variant-capacities.csv",
	"ttft-staircase-b-off/composite-results.csv",
	"ttft-staircase-b-off/composite-roles.csv", "ttft-staircase-b-off/results.csv",
	"ttft-staircase-b-off/variant-capacities.csv",
	"ttft-staircase-b-on/composite-results.csv", "ttft-staircase-b-on/composite-roles.csv",
	"ttft-staircase-b-on/results.csv", "ttft-staircase-b-on/variant-capacities.csv",
	"ttft-staircase-c-on/composite-results.csv", "ttft-staircase-c-on/composite-roles.csv",
	"ttft-staircase-c-on/results.csv", "ttft-staircase-c-on/variant-capacities.csv",
	"ttft-three-pods/composite-results.csv", "ttft-three-pods/composite-roles.csv",
	"ttft-three-pods/results.csv", "ttft-three-pods/variant-capacities.csv",
}

var kvAboveContextFloorMoves = []string{
	"ols-sweep/composite-variants.csv", "ols-sweep/warm-pool-pressure.csv",
	"throughput-sweep-restart/composite-variants.csv", "throughput-sweep-restart/warm-pool-pressure.csv",
	"ttft-staircase-b-off/composite-variants.csv", "ttft-staircase-b-off/warm-pool-pressure.csv",
	"ttft-staircase-b-on/composite-variants.csv", "ttft-staircase-b-on/warm-pool-pressure.csv",
	"ttft-staircase-c-on/composite-variants.csv", "ttft-staircase-c-on/warm-pool-pressure.csv",
	"ttft-three-pods/composite-variants.csv", "ttft-three-pods/warm-pool-pressure.csv",
}

// learner4b2Seams is learner PR 4b-2's switches, earlier seams now (merged
// into earlierSeams): the throughput line on the engine's settle tracker,
// six switches. Measured each alone against all off from 1c9a34fe8 (4b-1
// merged), none moves a golden: the in-process fixtures give the analyzer
// no engine view. Each is held by its unit tests (heldBy).
var learner4b2Seams = map[string][]string{
	throughput.SwitchITLReadsSettle:                  nil,
	throughput.SwitchITLWaitsAfterRestart:            nil,
	throughput.SwitchITLKeepsSettleThroughMissingRow: nil,
	throughput.SwitchITLRestartUnderName:             nil,
	throughput.SwitchITLIdleOnEvidence:               nil,
	throughput.SwitchITLReadsFinitePodMean:           nil,
}

// learner4b1Seams is learner PR 4b-1's switches, earlier seams now (merged
// into earlierSeams), with the outputs 4b-1 measured each to move, each
// alone against all off from f7b4f7e47 (4b-0):
//
//   - The steady gate moves the throughput rows of results.csv and
//     variant-capacities.csv in all three, and, through the composite, the
//     engine fixture's composite-holds, composite-release and
//     composite-variants. Its line needs 10 readings in the window and a
//     settled replica's, where the parent priced the first cycle's rows: the
//     first cycles of each variant have no throughput capacity.
//   - The GPS-mismatch switch alone moves the throughput rows of
//     variant-capacities.csv in all three: the in-process rows trip the check,
//     and kept, the window reaches a full fit where the clear had emptied it.
var learner4b1Seams = map[string][]string{
	throughput.SwitchITLSteadyGate: {
		"acceptance/results.csv", "acceptance/variant-capacities.csv",
		"engine/composite-holds.csv", "engine/composite-release.csv", "engine/composite-variants.csv",
		"engine/results.csv", "engine/variant-capacities.csv",
		"mu-paths/results.csv", "mu-paths/variant-capacities.csv",
		"throughput-sweep-restart/composite-holds.csv",
		"throughput-sweep-restart/composite-release.csv",
		"throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/composite-roles.csv",
		"throughput-sweep-restart/composite-variants.csv",
		"throughput-sweep-restart/results.csv",
		"throughput-sweep-restart/variant-capacities.csv",
		"throughput-sweep-restart/warm-pool-pressure.csv",
		"throughput-sweep/composite-holds.csv",
		"throughput-sweep/composite-release.csv",
		"throughput-sweep/composite-results.csv",
		"throughput-sweep/composite-roles.csv",
		"throughput-sweep/composite-variants.csv",
		"throughput-sweep/results.csv",
		"throughput-sweep/variant-capacities.csv",
		"throughput-sweep/warm-pool-pressure.csv",
	},
	throughput.SwitchITLKeepsWindowOnGPSMismatch: {
		"acceptance/variant-capacities.csv", "engine/variant-capacities.csv", "mu-paths/variant-capacities.csv",
	},
}

// learner4aSeams is learner PR 4a's switches, earlier seams now (merged
// into earlierSeams): the ITL line, and the slo analyzer's line, on the
// settle tracker, six switches each, with the outputs 4a named each to
// move. The restart wait moves the in-process runs and
// ols-sweep-slo-restart; the move itself the in-process runs on the cycles
// after their clock jumps a day (settle.Rejoined); the other four move
// nothing and are held by their unit tests (heldBy).
var learner4aSeams = map[string][]string{
	// Since ev-shindin/llm-scaling-manager#432 the move reaches the aggregated line of the acceptance and
	// engine fixtures too: off, model-01's variant-01 does not settle in
	// time for its first fit at 09:32:00, so it publishes no |both line that
	// cycle, variant-02 borrows none, and their reported service rates and
	// the learned-state export lose them, as the slo analyzer's line does
	// under slo.SwitchITLReadsSettle. Since
	// llm-d-incubation/llm-d-scaling-manager#169 item 1 is on
	// (SwitchITLBaselineFromFloor), it moves e1's line, results and variant
	// capacities too: off, the floor below the band is read from readings the
	// settle tracker would hold back, and so pins e1's lines through another
	// B.
	saturation.SwitchITLReadsSettle: {
		"acceptance/learned-state.csv", "acceptance/lines.csv", "acceptance/variant-capacities.csv",
		"e1/lines.csv", "e1/results.csv", "e1/variant-capacities.csv",
		"engine/learned-state.csv", "engine/lines.csv", "engine/variant-capacities.csv",
	},
	saturation.SwitchITLWaitsAfterRestart: {
		"acceptance/learned-state.csv", "acceptance/lines.csv", "acceptance/variant-capacities.csv",
		"engine/composite-variants.csv", "engine/learned-state.csv", "engine/lines.csv", "engine/variant-capacities.csv",
		"mu-paths/learned-state.csv", "mu-paths/lines.csv", "mu-paths/variant-capacities.csv",
		"ols-sweep-slo-restart/composite-results.csv", "ols-sweep-slo-restart/lines.csv",
		"ols-sweep-slo-restart/results.csv", "ols-sweep-slo-restart/variant-capacities.csv",
		"throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/lines.csv",
		"throughput-sweep-restart/results.csv",
		"throughput-sweep-restart/variant-capacities.csv",
	},
	saturation.SwitchITLKeepsSettleThroughMissingRow: nil,
	saturation.SwitchITLReadsFinitePodMean:           nil,
	saturation.SwitchITLRestartUnderName:             nil,
	// Since llm-d-incubation/llm-d-scaling-manager#169 item 1 is on
	// (SwitchITLBaselineFromFloor), off alone it moves e1's line, results
	// and variant capacities: off, a row with neither an ITL nor a k is idle,
	// which changes which of e1's readings below the band count as settled,
	// the readings the floor is read from, and so the B its lines are pinned
	// through.
	saturation.SwitchITLIdleOnEvidence: {"e1/lines.csv", "e1/results.csv", "e1/variant-capacities.csv"},
	slo.SwitchITLReadsSettle: {
		"acceptance/slo-published.csv", "acceptance/variant-capacities.csv",
		"engine/slo-published.csv", "engine/variant-capacities.csv",
		// With slo-sizes on in all on, the slo count it moves is one the
		// engine composite reads.
		"engine/composite-holds.csv", "engine/composite-release.csv", "engine/composite-variants.csv",
	},
	slo.SwitchITLWaitsAfterRestart: {
		"acceptance/slo-published.csv", "acceptance/variant-capacities.csv",
		"engine/slo-published.csv", "engine/variant-capacities.csv",
		"mu-paths/slo-published.csv", "mu-paths/variant-capacities.csv",
		"ols-sweep-slo-restart/slo-published.csv", "ols-sweep-slo-restart/variant-capacities.csv",
		// With slo-sizes on in all on, the slo count it moves is one the
		// ols-sweep-slo-restart composite reads.
		"ols-sweep-slo-restart/composite-holds.csv", "ols-sweep-slo-restart/composite-release.csv",
		"ols-sweep-slo-restart/composite-variants.csv",
	},
	slo.SwitchITLKeepsSettleThroughMissingRow: nil,
	slo.SwitchITLReadsFinitePodMean:           nil,
	slo.SwitchITLRestartUnderName:             nil,
	slo.SwitchITLIdleOnEvidence:               nil,
}

// switchPackage is the package whose hook accepts the switch name.
func switchPackage(name string) string {
	if slices.Contains(slo.ReplaySwitchNames(), name) {
		return PackageSLO
	}
	if slices.Contains(throughput.ReplaySwitchNames(), name) {
		return PackageThroughput
	}
	if slices.Contains(settle.ReplaySwitchNames(), name) {
		return PackageSettle
	}
	return PackageSaturation
}

// earlierSeams is each switch an earlier learner PR added whose seam the
// code still has, and the golden outputs that PR named it to move. Each
// stays on, at its constructor default, in this PR's runs; off alone, from
// all on, it may move only what it named. A seam's row goes with the seam,
// in the PR, or cleanup PR, that deletes it with zero golden diff. Learner
// PR 4a's rows are learner4aSeams, 4b-1's learner4b1Seams and 4b-2's
// learner4b2Seams, merged in.
var earlierSeams = withMoves(k2DerivedWindowSeamMoves, withMoves(kvAboveContextSeamMoves, withMoves(queueDrainSeamMoves, withMoves(floorVariantsSeamMoves, withMoves(staircaseSeamMoves, withMoves(startSeedSeamMoves, withSeams(learner4b2Seams, withSeams(learner4b1Seams, withSeams(learner4aSeams, map[string][]string{
	// The capacity planner's switches (learnreplay.PlannerSwitches): off from
	// the constructor, so every golden replay, the controller's, runs them
	// off, and off alone from all on moves nothing. Only StateAt turns them
	// on; their unit tests hold them (heldBy), and the planner's goldens
	// (cmd/capacity-planner/testdata) move with them.
	saturation.SwitchPrefillALowLoadPerRank: nil,
	saturation.SwitchPrefillAEngineTiming:   nil,
	saturation.SwitchPrefillQueueByCapacity: nil,
	saturation.SwitchPrefillFBusyMinutes:    nil,
	saturation.SwitchPrefillFPooledMinutes:  nil,
	saturation.SwitchPrefillALowLoadByRate:  nil,
	saturation.SwitchPrefillAMedianOverhead: nil,
	saturation.SwitchITLAdaptiveBandFloor:   nil,
	saturation.SwitchITLHoldSteadySlope:     nil,
	saturation.SwitchITLLineAtFloor:         nil,

	// Queueing review F7: the drain price counted from when the capacity it
	// orders lands. Planner-only, as the switches above.
	saturation.SwitchQueueDrainFluidAfterStart: nil,

	// Issue llm-d-incubation/llm-d-scaling-manager#556: every admitted start kept, for the day plan's lead.
	// Planner-only, off; it keeps a copy and moves no analyzer output, so
	// no learner golden moves. Its unit tests hold it.
	saturation.SwitchStartKeepsAdmittedStarts: nil,

	// The windowed derived k2 at the window's median alone, without the
	// lower-of rule's fall window (saturation.SwitchK2DerivedMedianAlone):
	// off from the constructor, so every golden replay runs it off, and off
	// alone from all on moves nothing. Its unit tests hold it (heldBy).
	saturation.SwitchK2DerivedMedianAlone: nil,

	// A decode replica charged its running sequences at their mean context
	// where that is less than its busiest rank's peak scaled
	// (saturation.SwitchDecodeDemandAtRunning): off from the constructor and
	// in the planner, so every golden replay runs it off, and off alone from
	// all on moves nothing. Its unit tests hold it (heldBy).
	saturation.SwitchDecodeDemandAtRunning: nil,

	// f at an unlearned prefill pod count read across counts, off in
	// production (whatif.DefaultImbalanceAcrossCounts), and the KV pull's
	// work read from each decode row at its request rate (issue
	// llm-d-incubation/llm-d-scaling-manager#301), off from the constructor:
	// both stay at their constructor's off in all on, as the planner-only
	// switches above. Since slo.SwitchSLOSizes prices a prefill variant with
	// the joint a0, the staircases price a fleet, and on together with it
	// they move ttft-staircase-a-off/slo-published.csv (2 of 128 rows, f
	// read across counts) and ttft-staircase-b-on/slo-published.csv (28 of
	// 289 rows, the pull's work), which the goldens, replayed at the
	// constructor's switches, do not hold. Each alone moves nothing from all
	// off. Their unit tests hold them (heldBy).
	slo.SwitchTTFTImbalanceAcrossCounts: nil,
	slo.SwitchTTFTPullWork:              nil,

	// llm-d-incubation/llm-d-scaling-manager#307: the bands carry the
	// pinned line's intercept error. Planner-only, off; read by the
	// planner's bands, not the replay's learners, so no learner golden
	// moves. Its unit tests hold it.
	saturation.SwitchITLBandIntercept: nil,
	// llm-d-incubation/llm-d-scaling-manager#558: a TPOT's ITL band widened
	// by its class's calibrated row. Planner-only, off; read by the
	// planner's bands, not the replay's learners, so no learner golden
	// moves. Its unit tests hold it.
	saturation.SwitchITLBandConformal: nil,
	// llm-d-incubation/llm-d-scaling-manager#565: a held ITL line banded at
	// the tier it holds. Planner-only, off; read by the planner's bands, not
	// the replay's learners, so no learner golden moves. Its unit tests hold
	// it.
	saturation.SwitchITLBandHeldTier: nil,
	// llm-d-incubation/llm-d-scaling-manager#279: R_q by interval-censored
	// maximum likelihood. Planner-only, off; read by the planner's answer,
	// not the replay, so no learner golden moves. Its unit tests hold it.
	saturation.SwitchTPOTRatioCensored: nil,
	// llm-d-incubation/llm-d-scaling-manager#301: a P/D decode's residence
	// holds the decode engine's TTFT. Planner-only, off; read by the
	// planner's answer, not the replay, so no learner golden moves. Its
	// unit tests hold it.
	saturation.SwitchDecodeResidencePull: nil,
	// llm-d-incubation/llm-d-scaling-manager#291 (b): the decode fill a
	// request sees beside clustered arrivals. Planner-only, off; read by the
	// planner's answer at a stated Ca^2, not the replay, so no learner
	// golden moves. Its unit tests hold it.
	saturation.SwitchDecodeBurstFill: nil,
	// llm-d-incubation/llm-d-scaling-manager#274: a backtest step priced at
	// its own output spread. Planner-only, off from the constructor and on
	// in the planner; read by the planner's answer at a spread the backtest
	// states, not the replay, so no learner golden moves (the planner's
	// backtest goldens do). Its unit tests hold it.
	saturation.SwitchBacktestStepOutputDispersion: nil,
	// The expert review's B3: the planner's sequence axis, and the prefill
	// share of an aggregated variant priced on it. Planner-only, off from
	// the constructor and listed off in the planner; no analyzer reads them,
	// so no learner golden moves. Their unit tests hold them (heldBy).
	saturation.SwitchITLSequenceAxis:           nil,
	saturation.SwitchITLAggregatedPrefillShare: nil,
	saturation.SwitchPrefillVPFloorServed:      nil,
	// The expert review's ml-stats F3: the ITL line weighted by what each
	// reading is a mean over. Planner-only, off from the constructor and
	// listed off in the planner, so no learner golden moves. Its unit
	// tests hold it (heldBy).
	saturation.SwitchITLLineRowWeighted: nil,
	// tpot-mean-prereg's model change: a learned B above the floor below
	// the band is dropped, a full fit above it not taken. Off from the
	// constructor and in the planner, so no learner golden moves, and
	// it reads only the floor SwitchITLBaselineFromFloor keeps. Its unit
	// tests hold it (heldBy).
	saturation.SwitchITLFloorCapsLearnedB: nil,
	// The planner's resident KV scaled by the context of the rows it was
	// read on, on a speculating decode only. Planner-only, off from the
	// constructor and on in the planner; read by the planner's answer at a
	// shape it is asked, not the replay, and no committed recording
	// speculates, so no golden moves. Its unit tests hold it.
	saturation.SwitchKVResidentOwnContext: nil,
	// The planner's V_P on a fleet that never queued (served peak as a
	// lower bound). Planner-only, off; the controller's replays never run
	// it, so no learner golden moves. Its unit tests hold it.
	saturation.SwitchPrefillVPServedUnqueued: nil,
	// The planner's peak under a queue over the whole window. Planner-only,
	// off; the controller's replays never run it. Its unit tests hold it.
	saturation.SwitchPrefillVPWindowBest: nil,
	// The planner's V_P for a TTFT raised with a knee floored at the served
	// work. Planner-only, off; read by the planner's pricing, not the replay,
	// so no learner golden moves. Its unit tests hold it.
	saturation.SwitchPrefillVPAtServedWork: nil,
	// llm-d-incubation/llm-d-scaling-manager#368: V_P from the occupancy
	// plateau. Planner-only, off from the constructor, so every golden
	// replay runs it off and off alone from all on moves nothing. Its unit
	// tests hold it (heldBy).
	saturation.SwitchPrefillVPOccupancyPlateau: nil,
	// llm-d-incubation/llm-d-scaling-manager#405: the prompts V_P speaks
	// for. Planner-only, off from the constructor, so every golden replay
	// runs it off and off alone from all on moves nothing. Its unit tests
	// hold it (heldBy).
	saturation.SwitchPrefillVPPromptCoverage: nil,
	// llm-d-incubation/llm-d-scaling-manager#406: V_P from the lone rate.
	// Planner-only, off from the constructor, so every golden replay runs
	// it off and off alone from all on moves nothing. Its unit tests hold
	// it (heldBy).
	saturation.SwitchPrefillVPLoneRate: nil,
	// llm-d-incubation/llm-d-scaling-manager#368, #416: V_P from the
	// prefill service line. Planner-only, off from the constructor, so every
	// golden replay runs it off and off alone from all on moves nothing. Its
	// unit tests hold it (heldBy).
	saturation.SwitchPrefillVPServiceLine: nil,
	// llm-d-incubation/llm-d-scaling-manager#384: the prefix hit at another
	// prefill count. Planner-only, off from the constructor, so every golden
	// replay runs it off and off alone from all on moves nothing. Its unit
	// tests hold it (heldBy).
	saturation.SwitchPrefillHitAtCount: nil,
	// llm-d-incubation/llm-d-scaling-manager#482: f against the load per
	// pod. Planner-only, off from the constructor, so every golden replay
	// runs it off and off alone from all on moves nothing. Its unit tests
	// hold it (heldBy).
	saturation.SwitchPrefillFLoadCurve: nil,
	// llm-d-incubation/llm-d-scaling-manager#281: the router hop read off
	// windows whose prefill pods held no queue, the planner's too (S1's off
	// from the constructor; the planner reads it for its own windows).
	slo.SwitchTTFTHopUnqueued: nil,
	// A speculating decode row (MTP) held for the decode term's D, planner-
	// only and off from the constructor (the planner turns it on): every
	// golden replay runs it off, and no committed recording has a decode row
	// that speculates, so off alone from all on moves nothing. Its unit tests
	// hold it (heldBy).
	slo.SwitchTTFTDecodeSpeculatingHeld: nil,
	// A decode row's accepted drafts per step withheld over k: off from the
	// constructor (the planner turns it on), so every golden replay runs it
	// off, and no committed recording has a decode row that speculates, so
	// off alone from all on moves nothing. Its unit tests hold it (heldBy).
	slo.SwitchSpecAcceptedAtMostK: nil,
	// The router hop read on its windows' means (prefill.DecodeTermCycle.
	// HopWindowMeans): planner-only, off from the constructor, so every
	// golden replay runs it off and off alone from all on moves nothing. Its
	// unit tests hold it (heldBy).
	slo.SwitchTTFTHopWindowMeans: nil,
	// The non-streamed requests priced apart from the TTFT (whatif.DecodeTerm.
	// StreamSplit): planner-only, off from the constructor, so every golden
	// replay runs it off. No committed recording carries the streaming="false"
	// series or a coordinator's share, so no mix is learned and on alone moves
	// nothing either. Its unit tests hold it (heldBy).
	slo.SwitchTTFTStreamSplit: nil,
	// llm-d-incubation/llm-d-scaling-manager#309: the planner's ITL batch
	// term past the roofline. No analyzer reads it, so no golden replay
	// moves; its unit tests hold it (heldBy).
	saturation.SwitchITLBatchTerm: nil,
	// llm-d-incubation/llm-d-scaling-manager#258: the derived k2's batch held
	// where the variant's ITL line reaches the policy's TPOT objective. On
	// from the constructor; no committed golden has a decode line it trusts
	// at a target it binds, so off alone from all on moves nothing. Its unit
	// tests hold it (heldBy).
	saturation.SwitchK2BatchAtITLTarget: nil,
	// llm-d-incubation/llm-d-scaling-manager#51 charges a P/D decode the
	// router's queue prefill can hand on: off from the constructor, so every
	// golden replay runs it off, and off alone from all on moves nothing.
	// Its unit tests hold it (heldBy).
	saturation.SwitchDecodeOwesRouterBacklog: nil,
	// The floor's trust in full on a role whose backlog is shrinking (run
	// 10's load step down): off from the constructor, so every golden replay
	// runs it off, and off alone from all on moves nothing. Its unit tests
	// hold it (heldBy).
	saturation.SwitchFloorTrustOnShrinkingQueue: nil,
	// The claim a share split reads for a growing queue, the engine queues
	// capped (run 10's pinned queue under scarcity): off from the constructor
	// and in the planner, so every golden replay runs it off, and off alone
	// from all on moves nothing the goldens read: it adds RoleSplitDemand,
	// which only the share planner reads. Its unit tests hold it (heldBy).
	saturation.SwitchShareSplitCappedBacklog: nil,
	// Issue llm-d-incubation/llm-d-scaling-manager#169, audit rows 3 and 4:
	// a role's scale-down decided on its own (the optimizer reads it, and
	// no golden replay runs the optimizer), and decode priced at its TPOT
	// fill. Both off from the constructor, so every golden replay runs them
	// off, and off alone from all on moves nothing. Their unit tests hold
	// them (heldBy).
	saturation.SwitchRoleWiseScaleDown:   nil,
	saturation.SwitchDecodeAtPlannerFill: nil,
	// The planner's decode fallback line: planner-only, off from the
	// constructor; read by the planner's answer, not the replay, so no
	// learner golden moves. Its unit tests hold it.
	saturation.SwitchDecodeFallbackLine: nil,
	// The planner's decode line read per group at its minute-mean fill,
	// its full fit gated on the slope's error: planner-only, off from the
	// constructor, so the controller's goldens run it off and none moves;
	// the planner's goldens move with it. Its unit tests hold it.
	saturation.SwitchITLLineMeanFillSEGate: nil,
	// Decode charged its mean KV where the planner's fill prices it: off
	// from the constructor and in the planner, so every golden replay runs
	// it off, and off alone from all on moves nothing the goldens pin. Its
	// unit tests hold it. Its sibling, the derived k2 at its windowed
	// median, is on from the constructor and so a switch of this PR
	// (replaySwitches).
	saturation.SwitchDecodeFillMeanKV: nil,
	// Issue llm-d-incubation/llm-d-scaling-manager#638: the fallback band by
	// class (planner-only) and the cold-start class prior, both off from the
	// constructor; the prior prices only a decode with no line of its own and
	// none to borrow, which no golden's controller replay asks. Their unit
	// tests hold them.
	saturation.SwitchDecodeFallbackBandByClass: nil,
	saturation.SwitchDecodeClassPrior:          nil,
	// The analytic TPOT tail (docs/plans/engine/model-port-1208.md), one
	// name in the saturation and slo analyzers: on from the constructors
	// since decode C39 was made final (2026-12-09), and in the planner. It
	// reads only a TPOT objective stated at a percentile, which no golden's
	// policy states, so off alone from all on moves nothing. Its unit tests
	// hold it.
	saturation.SwitchTPOTAnalyticTail: nil,
	// The extrapolation coverage switches, off from the constructors and
	// off in the planner until scored: the fallback's law from fewer timed
	// minutes and one prompt size (the controller never reads the law), the
	// class prior where the fallback line's readings stack at one fill
	// (planner-only), and the TTFT fallback in place of TargetBelowFloor on a
	// lower bound of V_P, which the controller's replay prices with the
	// fallback band off. None moves a golden. Their unit tests hold them.
	saturation.SwitchPrefillLawShortGate:     nil,
	saturation.SwitchDecodeClassPriorStacked: nil,
	slo.SwitchTTFTFallbackBelowFloor:         nil,
	// A refused figure answered at its band's safe edge: off in the
	// planner and the controller until a fit passes the safety gate. On,
	// the controller answers only the TTFT asks (prefillAsk, the online
	// asks) where no count meets the target. Its unit tests hold it.
	slo.SwitchAlwaysAnswer: nil,
	// llm-d-incubation/llm-d-scaling-manager#302 holds the derived mu, and
	// the planner's batch cap, to the batch the step budget runs: both off
	// from the constructor (the mu on since v0.14.1, after its held-out lab
	// arm), and both on in the planner; off
	// alone from all on moves nothing. On, they move nothing either: no
	// committed recording runs a budget under its cap times 1 + k. Their unit
	// tests hold them (heldBy).
	saturation.SwitchMuAtStepBudget:         nil,
	saturation.SwitchPlannerCapAtStepBudget: nil,
	// Shared knee, step 3: the planner's decode slots held to the measured
	// k2. Planner-only, off from the constructor; the analyzer moves no
	// figure with it alone (its decode fill reads it only beside
	// SwitchDecodeAtPlannerFill), so no learner golden moves. The planner's
	// goldens move with it. Its unit tests hold it (heldBy).
	saturation.SwitchPlannerKVAtSaturation: nil,
	// Shared knee, step 6: the resource rows' caps. Memory on from the
	// constructor, CPU and the KV transfer off; no committed recording
	// carries the container series (domain.ContainerResource) or a transfer
	// row in the controller, so no row has a knee and no golden moves, on or
	// off. Their unit tests hold them (heldBy).
	saturation.SwitchCapAtMemory:     nil,
	saturation.SwitchCapAtCPU:        nil,
	saturation.SwitchCapAtKVTransfer: nil,
	// Shared knee, step 5: the KV transfer bandwidth read per variant.
	// Planner-only, off from the constructor; it records points and a
	// window no figure of the analyzer reads, so no learner golden moves.
	// Its unit tests hold it (heldBy).
	saturation.SwitchPlannerKVTransfer: nil,
	// llm-d-incubation/llm-d-scaling-manager#533: the step-budget class read
	// from the computed prompts too. Planner-only, off from the constructor and on in the
	// planner; a report the replay reads, no figure, and no committed
	// recording carries the tokens-per-iteration series, so no learner golden
	// moves. Its unit tests hold it.
	saturation.SwitchStepBudgetPromptReading: nil,
	// llm-d-incubation/llm-d-scaling-manager#533 item 2: a decode pool's
	// step-budget class read by the tokens its steps scheduled.
	// Planner-only, off from the constructor and on in the planner; a report
	// the replay reads, no figure, and no committed recording carries the
	// tokens-per-iteration series, so no learner golden moves. Its unit tests
	// hold it.
	saturation.SwitchStepBudgetDecodeReading: nil,
	// llm-d-incubation/llm-d-scaling-manager#312 reads a data-parallel MoE
	// engine's line at its busiest rank: off from the constructor, so every
	// golden replay runs it off, and off alone from all on moves nothing. On,
	// it moves nothing either: no committed recording runs expert
	// parallelism over more than one data-parallel rank. Its unit tests hold
	// it (heldBy).
	saturation.SwitchMoEBusiestRank: nil,
	// ev-shindin/llm-scaling-manager#275 (two switches) and ev-shindin/llm-scaling-manager#438, this file's own rows before learner PR
	// 4b-1 (see replaySwitches).
	saturation.SwitchZeroReplicaDataParallel: nil,
	saturation.SwitchITLAggregatedShapeTerm:  {"acceptance/learned-state.csv", "engine/learned-state.csv"},
	saturation.SwitchITLAggregatedSizes:      nil,
	// The prefill-stress goldens (P2) were added after ev-shindin/llm-scaling-manager#392 and move under
	// it too: one decode cycle each in ttft-saturated and ttft-three-pods
	// takes k2's first reading, at the first queue (P1-obs in place of
	// P1-obs-unadmitted and P2-hist).
	saturation.SwitchK2FirstReadingWaits: {
		"e1-tuned/store-records.csv", "e1-tuned/variant-capacities.csv", "e1/variant-capacities.csv",
		"mu-paths/learned-state.csv", "mu-paths/store-records.csv", "mu-paths/variant-capacities.csv",
		"pd-restart/composite-results.csv", "pd-restart/composite-roles.csv", "pd-restart/composite-variants.csv",
		"pd-restart/store-records.csv", "pd-restart/variant-capacities.csv", "pd-restart/warm-pool-pressure.csv",
		"ttft-saturated/composite-variants.csv", "ttft-saturated/store-records.csv", "ttft-saturated/variant-capacities.csv",
		"ttft-three-pods/composite-variants.csv", "ttft-three-pods/store-records.csv", "ttft-three-pods/variant-capacities.csv",
		"throughput-sweep-restart/variant-capacities.csv",
	},
	saturation.SwitchK2ReadsSettle: nil,
	// No golden moved until the start-seed goldens (startSeedSeamMoves) and
	// throughput-sweep-restart. Its unit tests still hold it.
	saturation.SwitchMuKeyBucketHeld: {
		"throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/composite-roles.csv",
		"throughput-sweep-restart/results.csv",
		"throughput-sweep-restart/variant-capacities.csv",
	},
	saturation.SwitchMuMarginClamp: nil,
	saturation.SwitchMuSwapFreeze:  nil,
	saturation.SwitchK2WaitsAfterRestart: {
		"mu-paths/learned-state.csv", "mu-paths/store-records.csv", "mu-paths/variant-capacities.csv",
	},
	saturation.SwitchMuRepeatIsUse:       nil,
	saturation.SwitchMuUnknownAgeSafe:    nil,
	saturation.SwitchMuLatchRestoresSafe: nil,
	saturation.SwitchIdleBand:            nil,
	// As SwitchMuKeyBucketHeld: only the start-seed goldens
	// (startSeedSeamMoves) and throughput-sweep-restart move it.
	saturation.SwitchK2KeyBucketHeld: {
		"throughput-sweep-restart/variant-capacities.csv",
	},
	saturation.SwitchBatchCapDeclared:     nil,
	saturation.SwitchBatchCapLearned:      nil,
	saturation.SwitchBatchCapITLAdmission: nil,
	saturation.SwitchBatchCapDecodeView:   nil,
	saturation.SwitchBatchCapDerivedMu:    nil,
	slo.SwitchBatchCapAdmission:           nil,
	slo.SwitchBatchCapPerRank:             nil,
	saturation.SwitchITLPerToken:          nil,
	// ev-shindin/llm-scaling-manager#427's zero-replica estimate at the declared batch cap.
	saturation.SwitchBatchCapZeroReplica: nil,
	// ev-shindin/llm-scaling-manager#276's spread of output lengths in the KV per request. It moved no
	// golden until P2's ttft-three-pods, the first whose recorded output
	// histogram spreads (250 tokens out, three decode pods): there the
	// decode demand moves by a few parts in 100 million on about 80 cycles.
	saturation.SwitchKVPerRequestOutputDispersion: {
		"ttft-three-pods/composite-results.csv", "ttft-three-pods/composite-roles.csv",
		"ttft-three-pods/results.csv", "ttft-three-pods/variant-capacities.csv",
		"throughput-sweep-restart/composite-release.csv",
		"throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/composite-roles.csv",
		"throughput-sweep-restart/composite-variants.csv",
		"throughput-sweep-restart/results.csv",
		// Not its store-records: with the windowed k2 on, the window's median
		// absorbs the few-parts-in-100-million move.
		"throughput-sweep-restart/variant-capacities.csv",
		"throughput-sweep-restart/warm-pool-pressure.csv",
		"throughput-sweep/composite-release.csv",
		"throughput-sweep/composite-results.csv",
		"throughput-sweep/composite-roles.csv",
		"throughput-sweep/composite-variants.csv",
		"throughput-sweep/results.csv",
		"throughput-sweep/variant-capacities.csv",
		"throughput-sweep/warm-pool-pressure.csv",
	},
	// Issue ev-shindin/llm-scaling-manager#431 routes the forget-learned-state annotation to the slo
	// analyzer's line, one switch, recorded as an event of its own
	// (slo.ForgetVariant). It moves no golden, measured: the acceptance and
	// engine recordings were taken again for it, and each carries one
	// slo.ForgetVariant (and nothing else new), with no output moved with the
	// switch on or off. Their forget lands at 09:31:30, on cycle 7, before the
	// slo line's first fit on cycle 9, so it drops a raw window and the
	// accelerator memo (Dropped 2, no intercept); two cycles later the clock
	// jumps a day and that window would have aged out anyway. No cluster
	// recording forgets. Its unit tests hold it (heldBy).
	slo.SwitchITLForgetReachesTheLine: nil,
	// llm-d-incubation/llm-d-scaling-manager#131 sizes a prefill variant on
	// TTFT, the joint a₀ standing where P1 refused a: off from the
	// constructor, so every golden replay runs it off, and off alone from
	// all on moves nothing. On, it moves the slo analyzer's rows wherever a
	// prefill is priced; TestGoldens_TTFTSizesPrefillOnTheStaircases holds
	// what it moves on the staircases, and its unit tests hold it (heldBy).
	slo.SwitchTTFTSizesPrefill: nil,
	// Each role sized from its own side of the TTFT target (stage 3 of
	// docs/plans/engine/router-config-gate.md), off from the constructor.
	// It sizes only a model of one prefill and one decode variant priced
	// with a decode line, and moves only the slo analyzer's own rows, as
	// SwitchTTFTSizesPrefill does. Its unit tests hold it (heldBy).
	slo.SwitchTTFTSizesDecode: nil,
	// llm-d-incubation/llm-d-scaling-manager#169: the online latency learner
	// (latency_online.go), a figure at the running fleet every cycle and an
	// ask where the analyzer's own model left a variant no-data. Off from
	// the constructor, as SwitchTTFTSizesPrefill, so every golden replay
	// runs it off and off alone from all on moves nothing. On, it moves the
	// slo analyzer's published figures and results wherever the router
	// read; TestGoldens_OnlineLatencyOnTheStaircases holds what it publishes
	// on the staircases, and its unit tests hold it (heldBy).
	slo.SwitchOnlineLatency: nil,
	// ev-shindin/llm-scaling-manager#277 prices a resident request at the KV it is measured to hold,
	// between the prefix-cache hit rate's discount and none. It moves the
	// derived mu, and the decode demand the floor prices from it, in the two
	// fixtures whose derived mu the KV binds rather than the batch cap.
	//
	// Since ev-shindin/llm-scaling-manager#275 it moves the shape an aggregated line is fitted at too
	// (ITLLineShapes in the acceptance and engine exports): g is priced from
	// the KV a request holds, which ev-shindin/llm-scaling-manager#277 bounds (g 257.14 on, 281.25 off).
	saturation.SwitchKVPerRequestHitsResident: {
		"acceptance/learned-state.csv",
		"e1-tuned/results.csv", "e1-tuned/variant-capacities.csv",
		"e1/results.csv", "e1/variant-capacities.csv",
		"engine/learned-state.csv",
	},
	// ev-shindin/llm-scaling-manager#432 fits an ITL line for an aggregated (unlabeled, RoleBoth) variant,
	// as for decode, and reports the mu it derives without pricing it; its
	// line is shared only with other aggregated variants (a physics key
	// ending in |both). It moves the acceptance and engine fixtures, the two
	// whose models run aggregated variants (model-01's variant-01 and
	// variant-02, model-02's variant-03); no other fixture has one. As ev-shindin/llm-scaling-manager#432
	// measured it, all off against all on:
	//
	//   - lines.csv: model-01's variant-01 publishes a line under its |both
	//     key on its first fit (09:32:00), and variant-02, on the same engine
	//     configuration, borrows it on three cycles. No decode line moves.
	//   - learned-state.csv: that line, variant-01's intercept and its held
	//     slope join the two exports (three rows each); since ev-shindin/llm-scaling-manager#275 the line's
	//     shape (ITLLineShapes) too, which ev-shindin/llm-scaling-manager#275's switches need it on for.
	//   - variant-capacities.csv: 28 of 180 rows (acceptance) and 28 of 156
	//     (engine), all on the three aggregated variants: the ITL window, the
	//     line and a reported rate of 10.88/s, source derived-report-only.
	//     No demand, capacity, reason or borrow record moves.
	saturation.SwitchITLFitsAggregated: {
		"acceptance/learned-state.csv", "acceptance/lines.csv", "acceptance/variant-capacities.csv",
		"engine/learned-state.csv", "engine/lines.csv", "engine/variant-capacities.csv",
	},
})))))))))

// kvAboveContextSeamMoves is what each earlier seam, off alone from all on,
// moves since llm-d-incubation/llm-d-scaling-manager#188: its
// SwitchKVPerRequestAboveContext on in all on, and the mu-paths recording
// taken again.
//
//   - SwitchKVPerRequestHitsResident: the reading #188 prices is this
//     switch's, so off it turns #188 off too, and moves what #188 moves
//     (kvAboveContextMoves, kvAboveContextFloorMoves) past its own row.
//   - SwitchITLAggregatedShapeTerm: g is priced from the KV a request holds,
//     which #188 no longer holds at the context, so off it moves the
//     aggregated variants' mu in acceptance and engine too.
//   - The three throughput seams: on the mu-paths recording taken again for
//     #188 (yv-a measured at 3), off alone they move the throughput
//     analyzer's rows of mu-paths.
var kvAboveContextSeamMoves = map[string][]string{
	saturation.SwitchKVPerRequestHitsResident:    kvAboveContextPastHitsResident(),
	saturation.SwitchITLAggregatedShapeTerm:      {"acceptance/variant-capacities.csv", "engine/variant-capacities.csv"},
	throughput.SwitchITLKeepsWindowOnGPSMismatch: {"mu-paths/results.csv"},
	throughput.SwitchITLReadsSettle:              {"mu-paths/variant-capacities.csv"},
	throughput.SwitchITLWaitsAfterRestart:        {"mu-paths/variant-capacities.csv"},
}

// kvAboveContextPastHitsResident is what #188's switch moves that
// SwitchKVPerRequestHitsResident's own row does not name.
func kvAboveContextPastHitsResident() []string {
	own := []string{
		"acceptance/learned-state.csv", "e1-tuned/results.csv", "e1-tuned/variant-capacities.csv",
		"e1/results.csv", "e1/variant-capacities.csv", "engine/learned-state.csv",
	}
	return slices.DeleteFunc(slices.Concat(kvAboveContextMoves, kvAboveContextFloorMoves),
		func(o string) bool { return slices.Contains(own, o) })
}

// k2DerivedWindowSeamMoves is what each earlier seam, off alone from all on, moves
// beyond its own row since the windowed derived k2 is on in every run but all off
// (SwitchK2DerivedWindowMedian): the k2 key's bucket held changes which P3 readings
// a window pools, so off it moves every fixture whose decode k2 is derived and
// priced off the window. Under the per-replica lower-of rule (b56dea4b) that
// left out ols-sweep-slo and throughput-sweep, whose replicas priced their own
// reading throughout; with the rule taken after the variant's median they are
// priced off the window too, and move.
var k2DerivedWindowSeamMoves = map[string][]string{
	saturation.SwitchK2KeyBucketHeld: {
		"ols-sweep-slo/composite-results.csv", "ols-sweep-slo/composite-roles.csv",
		"ols-sweep-slo/composite-variants.csv", "ols-sweep-slo/results.csv", "ols-sweep-slo/store-records.csv",
		"ols-sweep-slo/variant-capacities.csv",
		// With slo-sizes on in all on, the slo analyzer sizes beside the
		// k2-priced saturation count on ols-sweep-slo, so the releases move too.
		"ols-sweep-slo/composite-release.csv", "ols-sweep-slo-restart/composite-release.csv",
		"throughput-sweep/composite-results.csv", "throughput-sweep/composite-roles.csv",
		"throughput-sweep/composite-variants.csv", "throughput-sweep/results.csv",
		"throughput-sweep/store-records.csv", "throughput-sweep/variant-capacities.csv",
		"ols-sweep-slo-restart/composite-results.csv", "ols-sweep-slo-restart/composite-roles.csv",
		"ols-sweep-slo-restart/composite-variants.csv", "ols-sweep-slo-restart/results.csv",
		"ols-sweep-slo-restart/store-records.csv", "ols-sweep-slo-restart/variant-capacities.csv",
		"ols-sweep-slo-restart/warm-pool-pressure.csv",
		"ols-sweep/composite-results.csv", "ols-sweep/composite-roles.csv", "ols-sweep/composite-variants.csv",
		"ols-sweep/results.csv", "ols-sweep/store-records.csv", "ols-sweep/variant-capacities.csv",
		"ols-sweep/warm-pool-pressure.csv", "throughput-sweep-restart/composite-results.csv",
		"throughput-sweep-restart/composite-roles.csv", "throughput-sweep-restart/composite-variants.csv",
		"throughput-sweep-restart/results.csv", "throughput-sweep-restart/store-records.csv",
		"throughput-sweep-restart/warm-pool-pressure.csv", "ttft-staircase-b-off/composite-results.csv",
		"ttft-staircase-b-off/composite-roles.csv", "ttft-staircase-b-off/composite-variants.csv",
		"ttft-staircase-b-off/results.csv", "ttft-staircase-b-off/store-records.csv",
		"ttft-staircase-b-off/variant-capacities.csv",
	},
}

// queueDrainSeamMoves is what each earlier seam, off alone from all on,
// moves since ev-shindin/llm-scaling-manager#520's SwitchQueuePricedAsDrain is on in all on: off,
// k2's first reading prices pd-restart's decode P differently on the cycles
// the drain price holds the role, and the role demand moves with it.
var queueDrainSeamMoves = map[string][]string{
	saturation.SwitchK2FirstReadingWaits: {"pd-restart/results.csv"},
}

// floorVariantsSeamMoves is what each earlier seam, off alone from all on,
// moves since ev-shindin/llm-scaling-manager#495's SwitchThroughputFloorRaisesVariants is on in all on:
// a seam that moves a role's demand on a cycle the floor raises it now moves
// that role's variants too. Measured at main 01049df61.
var floorVariantsSeamMoves = map[string][]string{
	// ev-shindin/llm-scaling-manager#276 already moves these fixtures' role demand; on the cycles the
	// floor raises a role, its variants now follow.
	saturation.SwitchKVPerRequestOutputDispersion: {
		"ttft-staircase-b-off/warm-pool-pressure.csv",
		"ttft-staircase-b-on/composite-variants.csv", "ttft-staircase-b-on/warm-pool-pressure.csv",
		"ttft-staircase-c-on/composite-variants.csv", "ttft-staircase-c-on/warm-pool-pressure.csv",
		"ttft-three-pods/composite-variants.csv", "ttft-three-pods/warm-pool-pressure.csv",
	},
	// ev-shindin/llm-scaling-manager#415's held mu bucket already moves throughput-sweep-restart's role
	// demand (earlierSeams); where the floor raises a role, its variants follow.
	saturation.SwitchMuKeyBucketHeld: {
		"throughput-sweep-restart/composite-variants.csv", "throughput-sweep-restart/warm-pool-pressure.csv",
	},
}

// startSeedSeamMoves is what each earlier seam, off alone from all on, moves
// in the start-seed goldens, and in start-restored. Measured at 59772fce2, the
// commit that recorded the first three, and at 9c7aa470c, the fourth's. They are the first cluster goldens with k2, mu and ITL learning on a
// simulator's fleet, so seams that move no other recording move them.
var startSeedSeamMoves = map[string][]string{
	saturation.SwitchITLAggregatedShapeTerm: {
		"start-seed/variant-capacities.csv", "start-seed-restart/learned-state.csv", "start-seed-restart/lines.csv",
		"start-seed-restart/variant-capacities.csv", "start-seed-restart-2/variant-capacities.csv",
		"start-restored/learned-state.csv", "start-restored/lines.csv", "start-restored/variant-capacities.csv",
	},
	saturation.SwitchITLFitsAggregated: {
		"start-seed/variant-capacities.csv", "start-seed-restart/learned-state.csv", "start-seed-restart/lines.csv",
		"start-seed-restart/variant-capacities.csv", "start-seed-restart-2/variant-capacities.csv",
		"start-restored/learned-state.csv", "start-restored/lines.csv", "start-restored/variant-capacities.csv",
	},
	saturation.SwitchITLWaitsAfterRestart: {
		"start-seed-restart-2/learned-state.csv", "start-seed-restart-2/lines.csv", "start-seed-restart-2/variant-capacities.csv",
	},
	saturation.SwitchK2FirstReadingWaits: {
		"start-seed/composite-variants.csv", "start-seed/learned-state.csv", "start-seed/variant-capacities.csv",
		"start-seed-restart/learned-state.csv", "start-seed-restart/variant-capacities.csv",
		"start-restored/composite-results.csv", "start-restored/learned-state.csv", "start-restored/results.csv",
		"start-restored/variant-capacities.csv",
	},
	saturation.SwitchK2KeyBucketHeld: {
		"start-seed/learned-state.csv", "start-seed/variant-capacities.csv", "start-seed-restart-2/learned-state.csv",
	},
	saturation.SwitchKVPerRequestOutputDispersion: {"start-seed-restart/learned-state.csv", "start-restored/variant-capacities.csv"},
	saturation.SwitchMuKeyBucketHeld: {
		"start-seed/composite-results.csv", "start-seed/learned-state.csv", "start-seed/results.csv", "start-seed/variant-capacities.csv",
		"start-seed-restart-2/composite-results.csv", "start-seed-restart-2/learned-state.csv",
		"start-seed-restart-2/results.csv", "start-seed-restart-2/variant-capacities.csv",
	},
	saturation.SwitchMuMarginClamp: {
		"start-seed-restart-2/composite-results.csv", "start-seed-restart-2/learned-state.csv",
		"start-seed-restart-2/results.csv", "start-seed-restart-2/variant-capacities.csv",
	},
	saturation.SwitchMuSwapFreeze: {
		"start-seed/composite-results.csv", "start-seed/learned-state.csv", "start-seed/results.csv", "start-seed/variant-capacities.csv",
		"start-seed-restart-2/composite-results.csv", "start-seed-restart-2/learned-state.csv",
		"start-seed-restart-2/results.csv", "start-seed-restart-2/variant-capacities.csv",
	},
}

// withDigests is base with more's digests added.
func withDigests(more, base map[string]string) map[string]string {
	maps.Copy(base, more)
	return base
}

// withMoves is rows with more's outputs added to rows the same switch
// already has; a name with no row panics.
func withMoves(more, rows map[string][]string) map[string][]string {
	for name, outs := range more {
		if _, ok := rows[name]; !ok {
			panic("switch tables: " + name + " has no row to add to")
		}
		rows[name] = append(rows[name], outs...)
	}
	return rows
}

// withSeams is rows with more's rows added; a name in both is a row given
// twice, and panics.
func withSeams(more, rows map[string][]string) map[string][]string {
	for name, outs := range more {
		if _, dup := rows[name]; dup {
			panic("earlierSeams: " + name + " has two rows")
		}
		rows[name] = outs
	}
	return rows
}

// heldBy is, for a switch that names no output, the unit tests that hold it:
// no committed golden moves under it, so the runs below see nothing of it,
// and a switch whose off path were dead would pass them. Each test named
// must exist (by its func declaration, in the package directory given).
// The guard checks only that; each named test must also fail with its
// switch off (each of 4a's runs the switch on and off and asserts both). A
// test that holds the same on either side is a control, not a hold, and is
// not listed here.
// gateFormHeld is the tests that hold the gate forms' switches.
var gateFormHeld = []heldTest{
	{"../slo", "TestTTFT_TheGateFormSwitches"},
	{"../../../signals/whatif", "TestGateForms_WaitingOnlyAtTodaysThresholdsIsToday"},
	{"../../../signals/whatif", "TestGateForms_EachFormReadsItsParametersAndCount"},
	{"../../../signals/whatif", "TestGateForms_AssumedIsBandedAndAMissingParameterRefused"},
	{"../../../signals/whatif", "TestGateForms_TheClosedShareReadsTheFormsCount"},
	{"../../../domain", "TestPickForm_TheDecodeStagesDetectorPicks"},
}

var heldBy = map[string][]heldTest{
	// The analytic TPOT tail (C36), one name in saturation and slo: each
	// sizes or prices a percentile objective with the switch on and as a
	// mean with it off; the model's parity with the C36 reference beside
	// them.
	saturation.SwitchTPOTAnalyticTail: {
		{"../saturation", "TestDecodeC39Readers_OnFromTheConstructor"},
		{"../slo", "TestTPOTAnalyticTail_SwitchOnFromConstructor"},
		{"../saturation", "TestTPOTAnalyticTail_SizesAtTheMeanThatMeetsThePercentile"},
		{"../saturation", "TestTPOTAnalyticTail_PolicyPercentile"},
		{"../slo", "TestTPOTAnalyticTail_MeanTarget"},
		{"../slo", "TestTPOTAnalyticTail_SpeculatingReadsMeasuredAcceptance"},
		{"../../../signals/whatif", "TestC36Parity"},
	},
	// llm-d-incubation/llm-d-scaling-manager#258: each fails with the switch
	// off.
	saturation.SwitchK2BatchAtITLTarget: {
		{"../saturation", "TestK2BatchAtITLTarget_ThroughAnalyze"},
	},
	// llm-d-incubation/llm-d-scaling-manager#220: each runs the switch on
	// and off and asserts both.
	saturation.SwitchStartHeldThroughRollout: {
		{"../saturation", "TestStartRollout_AStartDuringARolloutIsNotFolded"},
		{"../saturation", "TestStartRollout_APodCreatedDuringARolloutIsNotFoldedAfterIt"},
		{"../saturation", "TestStartRollout_AnalyzeHoldsStartsWhileRollingOut"},
		{"../saturation", "TestStartRollout_ARowWithNoReadyTimeIsHeldAfterARollout"},
		{"../saturation", "TestStartRollout_AHeldPodLeavesTheRunOfRefusedStarts"},
	},
	// llm-d-incubation/llm-d-scaling-manager#201: each runs the switch on
	// and off and asserts both.
	saturation.SwitchK2DecodeBudgetAtComputedPrompt: {
		{"../saturation", "TestK2DecodeBudget_ADecodeIsNotChargedThePromptItDidNotCompute"},
		{"../saturation", "TestK2DecodeBudget_ThroughAnalyze"},
		{"../saturation", "TestDecodeBudgetSwitches_OnFromTheConstructor"},
	},
	saturation.SwitchDecodeLandedNeedsABound: {
		{"../saturation", "TestDecodeLandedNeedsABound_ARoomyDecodeRecordsNoK2"},
		{"../saturation", "TestDecodeBudgetSwitches_OnFromTheConstructor"},
	},
	// llm-d-incubation/llm-d-scaling-manager#188: each runs the switch on
	// and off and asserts both.
	saturation.SwitchKVPerRequestAboveContext: {
		{"../saturation", "TestKVAboveContext_AReadingAboveTheContextIsPricedAsRead"},
		{"../saturation", "TestKVAboveContext_ANoHitShapeIsReadAboveItsContext"},
		{"../saturation", "TestKVAboveContext_TheCountGateTakesTheReading"},
		{"../saturation", "TestKVAboveContext_FewLongRequestsBelowTheContextAreNoReading"},
		{"../saturation", "TestKVAboveContext_RequestsPullingTheirKVHoldIt"},
		{"../saturation", "TestKVAboveContext_AFewLongPromptsAreNoReading"},
		{"../saturation", "TestKVAboveContext_ALaggingRunningCountIsNoReading"},
		{"../saturation", "TestKVAboveContext_OnFromTheConstructor"},
		{"../saturation", "TestKVHitsResident_TheReadingIsBoundedByTheHitRate"},
		{"../saturation", "TestKVHitsResident_NoHitsPricesAsBefore"},
		{"../saturation", "TestKVHitsResident_AShapeChangeKeepsTheReadingInTheNewBounds"},
	},
	// llm-d-incubation/llm-d-scaling-manager#51: the property case runs
	// the switch on and off and asserts both; the rate is held on its own.
	saturation.SwitchDecodeOwesRouterBacklog: {
		{"../saturation", "TestDecodeRouterBacklog_DecodeBoundPDIsChargedTheQueue"},
		{"../saturation", "TestDecodeRouterBacklog_PrefillBoundIsUnchanged"},
		{"../saturation", "TestDecodeRouterBacklog_OffFromTheConstructor"},
	},
	// The step down runs the switch on and off and asserts both; the step up
	// holds that it does not swap; the first holds it off from the
	// constructor.
	saturation.SwitchFloorTrustOnShrinkingQueue: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestFloorTrustOnShrinkingQueue_AStepDownPricesTheDrain"},
		{"../saturation", "TestFloorTrustOnShrinkingQueue_AStepUpStillDoesNotSwap"},
		{"../saturation", "TestFloorTrustOnShrinkingQueue_AStepUpWithALandedScaleOutHoldsTheArrivals"},
		{"../saturation", "TestBacklogShrank"},
	},
	// The growing pinned queue runs the switch on and off and asserts both,
	// and that the demand does not move; the first holds it off from the
	// constructor; the share split reads it only over budget.
	saturation.SwitchShareSplitCappedBacklog: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestShareSplitCappedBacklog_AGrowingPinnedQueueIsCapped"},
		{"../saturation", "TestShareSplitCappedBacklog_AStandingQueueHasNoClaim"},
		{"../saturation", "TestShareSplitCappedBacklog_ThroughAnalyze"},
		{"../../allocation", "TestShareSplit_UnderScarcityFollowsTheArrivalsNotTheQueue"},
		{"../../allocation", "TestShareSplit_InsideTheBudgetTheFullNeedStands"},
		{"../../allocation", "TestShareSplit_ABudgetStepMovesTheSplitByAtMostOneReplica"},
		{"../../allocation", "TestShareSplit_WholeNodeUnderScarcityFollowsTheArrivals"},
		{"../../allocation", "TestShareSplit_PDOnlyDecodeCarriesAClaim"},
		{"../../steadystate", "TestBuildCompositeDropsTheSplitClaimInAnotherFrame"},
	},
	// llm-d-incubation/llm-d-scaling-manager#302: the first holds both off
	// from the constructor; the others run the switch on and off.
	saturation.SwitchMuAtStepBudget: {
		{"../saturation", "TestStepBudgetCap_OffFromTheConstructor"},
		{"../saturation", "TestStepBudgetCap_DerivedMuAtSpeculativeTokens"},
		{"../saturation", "TestStepBudgetCap_DenseEngineUnmoved"},
	},
	saturation.SwitchPlannerCapAtStepBudget: {
		{"../saturation", "TestStepBudgetCap_OffFromTheConstructor"},
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestStepBudgetCap_PlannerCapAtTheBudgetsBatch"},
		{"../saturation", "TestStepBudgetCap_ControllerAndPlannerReadOneBatch"},
	},
	// Shared knee, step 3: the planner's decode slots held to the measured k2.
	saturation.SwitchPlannerKVAtSaturation: {
		{"../saturation", "TestPlannerKVAtSaturation_OffFromTheConstructor"},
		{"../saturation", "TestPlannerKVAtSaturation_MedianOfTheMeasured"},
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestSlotLimits_MeasuredK2"},
	},
	// Shared knee, step 6: the resource rows' caps.
	saturation.SwitchCapAtMemory: {
		{"../saturation", "TestResourceKnees_ReadFromTheConstructor"},
		{"../saturation", "TestResourceKnees_MemoryCapsFromTheConstructor"},
		{"../saturation", "TestResourceKnees_NeverReachedNeverCaps"},
	},
	saturation.SwitchCapAtCPU: {
		{"../saturation", "TestResourceKnees_ReadFromTheConstructor"},
		{"../saturation", "TestResourceKnees_CPUOnsetCapsTheRate"},
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
	},
	saturation.SwitchCapAtKVTransfer: {
		{"../saturation", "TestResourceKnees_ReadFromTheConstructor"},
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
	},
	// Shared knee, step 5: the KV transfer bandwidth.
	saturation.SwitchPlannerKVTransfer: {
		{"../saturation", "TestPlannerKVTransfer_OffFromTheConstructor"},
		{"../saturation", "TestPlannerKVTransfer_SaturatingLinkReadsAMeasuredKnee"},
		{"../saturation", "TestPlannerKVTransfer_WindowRestoresAndOldSnapshotsDoNot"},
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestKVTransfer_SaturatingLinkSetsTheKnee"},
		{"../../../signals/whatif", "TestKVTransfer_FastLinkMovesNothing"},
		{"../../../signals/whatif", "TestKVTransfer_RisingRateNeverRatchetsTheFloor"},
	},
	// llm-d-incubation/llm-d-scaling-manager#533: the replay runs it on and
	// off and asserts both; the reading's own cases are capacity's.
	saturation.SwitchStepBudgetPromptReading: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{".", "TestStateAt_StepBudgetBindsOnPromptsOverTheBudget"},
		{".", "TestStateAt_StepBudgetWithoutPromptsIsUnchanged"},
		{"../../../signals/capacity", "TestStepTokens_PromptsOverTheBudgetBindOnAnAggregatedPod"},
		{"../../../signals/capacity", "TestStepTokens_PromptsBindPastTheIterationsLastBound"},
		{"../../../signals/capacity", "TestStepTokens_ConcurrentPromptsUnderTheBudgetReadDoesNotBind"},
	},
	// llm-d-incubation/llm-d-scaling-manager#533 item 2: the replay runs it
	// on and off and asserts both; the reading's own cases are capacity's.
	saturation.SwitchStepBudgetDecodeReading: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{".", "TestStateAt_ASpeculatingDecodePoolReadsTheTokensItsStepsScheduled"},
		{".", "TestPlannerSwitches_TheStepBudgetDecodeReadingIsOn"},
		{"../../../signals/capacity", "TestStepTokens_ASpeculatingDecodePoolAtItsBudgetBinds"},
		{"../../../signals/capacity", "TestStepTokens_TheScheduledShareBindsFromNinetyPercent"},
		{"../../../signals/capacity", "TestStepTokens_TheScheduledTokensCountEverySlot"},
		{"../../../signals/capacity", "TestStepTokens_AnUnreadAcceptanceIsNoReading"},
		{"../../../signals/capacity", "TestStepTokens_TheScheduledReadingIsTheDecodePoolsOnly"},
		{"../../../signals/capacity", "TestStepTokens_TheScheduledReadingPastTheLastBound"},
		{"../../../signals/capacity", "TestStepTokens_ConcurrentPromptsUnderTheBudgetReadDoesNotBind"},
	},
	// Issue llm-d-incubation/llm-d-scaling-manager#169, audit row 3: off
	// from the constructor, and the optimizers run it on and off.
	saturation.SwitchRoleWiseScaleDown: {
		{"../saturation", "TestRoleWiseSwitches_OffFromTheConstructor"},
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../allocation", "TestRoleWiseScaleDown_DecodeReleasesWhilePrefillGrows"},
		{"../../allocation", "TestRoleWiseScaleDown_OffTheCouplingHoldsDecode"},
		{"../../allocation", "TestRoleWiseScaleDown_AGrowingRoleIsNotShed"},
		{"../../allocation", "TestRoleWiseScaleDown_TheGreedyOptimizerToo"},
	},
	// The planner's decode fallback line: off from the constructor, and the
	// line, its band and the planner's price on it run on and off.
	saturation.SwitchDecodeFallbackBandByClass: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestDecodeFallbackBandFor_ClassThenPooledThenConstant"},
		{"../../../signals/whatif", "TestFallbackBand_WideOnFewClusters"},
		{"../../../whatifapi", "TestFigureOf_AClassBandAndThePrior"},
		{"../../../../cmd/capacity-planner", "TestDecodeFallback_TheBandIsTheClasses"},
	},
	saturation.SwitchDecodeClassPrior: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestDecodeClassPrior_PricesAColdStartFromItsFirstCycle"},
		{"../saturation", "TestDecodeClassPrior_MuAtTheBandsSafeEnd"},
		{"../saturation", "TestDecodeClassPrior_NoRowNoPrior"},
		{"../../../signals/itl", "TestPriorLine_ThroughTheAnchorAtTheRatio"},
		{"../../../signals/whatif", "TestDecodeClassPriorFor_ClassThenPooled"},
		{"../../../../cmd/capacity-planner", "TestDecodeFallback_TheClassPriorWhereTheFallbackRefuses"},
	},
	saturation.SwitchPrefillLawShortGate: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestLaw_ShortGateReadsFewerMinutes"},
		{"../../../signals/prefill", "TestLaw_ShortGateReadsOnePromptSize"},
		{"../../../signals/whatif", "TestFallbackFromEstimate_WidensAShortLawsBand"},
		{"../../../../cmd/capacity-planner", "TestExtrapFlags_SetTheirSwitchesOnlyWhereGiven"},
	},
	saturation.SwitchDecodeClassPriorStacked: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/itl", "TestReadingsSpread_SpansTheUsableReadings"},
		{"../../../../cmd/capacity-planner", "TestDecodeFallback_ThePriorStandsInForStackedReadings"},
		{"../../../../cmd/capacity-planner", "TestDecodeFallback_ThePriorAnchorsOnTheFloor"},
	},
	slo.SwitchTTFTFallbackBelowFloor: {
		{"../slo", "TestTTFT_TheFallbackBelowFloorOffFromTheConstructor"},
		{"../../../signals/whatif", "TestRateForTTFT_FallbackStandsInBelowALowerBoundFloor"},
		{"../../../../cmd/capacity-planner", "TestExtrapFlags_SetTheirSwitchesOnlyWhereGiven"},
	},
	slo.SwitchAlwaysAnswer: {
		{"../slo", "TestAlwaysAnswer_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestAnswerRefused_EveryRefusalAtItsSafeEdge"},
		{"../../../../cmd/capacity-planner", "TestAlwaysAnswer_NoQuestionRefusesWithoutAFigureAndABand"},
		{"../../../../cmd/capacity-planner", "TestExtrapFlags_SetTheirSwitchesOnlyWhereGiven"},
	},
	saturation.SwitchDecodeFallbackLine: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/itl", "TestFallbackLine_ThroughTheFloorRecoversTheLine"},
		{"../../../whatifapi", "TestFigureOf_ADecodeFallbackFigureCarriesItsBand"},
		{"../../../../cmd/capacity-planner", "TestDecodeFallback_PricesADecodeWithNoFullFit"},
		{"../../../../cmd/capacity-planner", "TestDecodeFallback_LeavesAFittedOrStatedLineAlone"},
	},
	// The decode line per group at its minute-mean fill, gated on the
	// slope's error: off from the constructor, and the gate, the window,
	// the floor and the reading unit (a lockstep group, independent engines)
	// run on and off.
	saturation.SwitchITLLineMeanFillSEGate: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestITLLineMeanFillSEGate_ALockstepGroupIsOneReading"},
		{"../saturation", "TestITLLineMeanFillSEGate_IndependentEnginesAreReadOneByOne"},
		{"../../../whatifsource", "TestCapture_AnEnginePerPodGroupTeachesTheDecodeLine"},
		{"../saturation", "TestITLLineMeanFillSEGate_TheFloorIsTheGatesUnlessStated"},
		{"../../../signals/itl", "TestTracker_SlopeSEGateFitsANarrowFleet"},
		{"../../../signals/itl", "TestTracker_SlopeSEGateWindowHoldsThirtyMinutes"},
		{"../../../signals/itl", "TestTracker_SlopeSEGateRefusesAFlatNoisyFleet"},
		{"../../../signals/itl", "TestSlopeRelSE_CountsAReplicaMinuteOnce"},
		{"../../../signals/itl", "TestRefit_SlopeSEGateReadsTheKeptGate"},
	},
	// Audit row 4: off from the constructor, and the fill and the price run
	// on and off.
	saturation.SwitchDecodeAtPlannerFill: {
		{"../saturation", "TestRoleWiseSwitches_OffFromTheConstructor"},
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestDecodeAtPlannerFill_TheFillIsThePlanners"},
		{"../saturation", "TestDecodeAtPlannerFill_ThroughAnalyze"},
		{"../saturation", "TestDecodeAtPlannerFill_OnlyDecode"},
	},
	// The window on and the charge off from the constructor, and each run
	// on and off.
	saturation.SwitchK2DerivedWindowMedian: {
		{"../saturation", "TestDecodeFillMeanKVAndWindow_ConstructorDefaults"},
		{"../saturation", "TestK2DerivedWindowMedian_ASwingingReadingIsPricedAtTheWindowsMedian"},
		{"../saturation", "TestK2DerivedWindowMedian_AReadingPastTheWindowIsDropped"},
	},
	saturation.SwitchDecodeFillMeanKV: {
		{"../saturation", "TestDecodeFillMeanKVAndWindow_ConstructorDefaults"},
		{"../saturation", "TestDecodeFillMeanKV_ChargedTheMeanWhereTheFillPrices"},
		{"../saturation", "TestDecodeFillMeanKV_OnlyWhereTheFillPrices"},
	},
	// llm-d-incubation/llm-d-scaling-manager#312: off from the constructor,
	// and the reading, the planner's rows and its price run on and off.
	saturation.SwitchMoEBusiestRank: {
		{"../saturation", "TestMoEBusiestRank_OffFromTheConstructor"},
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestMoEBusiestRank_WithoutConfigTheFlagDecides"},
		{"../saturation", "TestMoEBusiestRank_LineReadAtTheBusiestRank"},
		{"../saturation", "TestBusiestRankRows"},
		{".", "TestLineSamples_BusiestRankRowsAndRatio"},
		{".", "TestLineSamples_BusiestRatioMedianOfLoadedRows"},
		{"../../../../cmd/capacity-planner", "TestBusiestRank_ReplayToPrice"},
		{"../../../../cmd/capacity-planner", "TestBusiestRankCapacity_PricesTheMeanAtTheTopOverTheRatio"},
	},
	// The capacity planner's switches: each runs the switch on and off and
	// asserts both, and the first holds all sixteen off from the constructor.
	saturation.SwitchPrefillALowLoadPerRank: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestLowLoadPerRank_AGroupOfQuietEnginesIsLowLoad"},
		{"../saturation", "TestPrefillALowLoadPerRank_AQuietGroupThroughAnalyze"},
	},
	saturation.SwitchPrefillAEngineTiming: {
		{"../saturation", "TestPrefillAEngineTiming_ABusyGroupLearnsA"},
		{"../../../signals/prefill", "TestTiming_ABusyFleetLearnsAFromEngineTiming"},
		{"../../../signals/prefill", "TestTiming_LongPromptsAreFlaggedNotRefused"},
	},
	saturation.SwitchPrefillQueueByCapacity: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestCapacity_ADeferredWaitIsNotAQueue"},
		{"../../../signals/prefill", "TestCapacity_ACapacityQueueIsStillAQueue"},
		{"../saturation", "TestPrefillQueueByCapacity_DeferredWaitsThroughAnalyze"},
		{"../../../signals/prefill", "TestCapacity_AMinuteWithNoCapacityQueueEndsTheRun"},
	},
	saturation.SwitchPrefillFBusyMinutes: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestImbalance_TheBusiestMinutesSetF"},
		{"../../../signals/prefill", "TestImbalance_TooFewBusyMinutesTakeTheBusiest"},
		{"../../../signals/prefill", "TestImbalance_BusyIsComputedTokensNotRequests"},
		{"../saturation", "TestPrefillFBusyMinutes_LightMinutesThroughAnalyze"},
	},
	saturation.SwitchStartKeepsAdmittedStarts: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestStartKeepsAdmitted_TheQuantileOfAdmittedStarts"},
		{"../saturation", "TestStartKeepsAdmitted_OffKeepsNothing"},
		{"../saturation", "TestStartKeepsAdmitted_AConfirmedChangeRestarts"},
		{"../saturation", "TestStartKeepsAdmitted_KeepsTheLastKeptStartsMax"},
		{"../saturation", "TestStartKeepsAdmitted_TheSweepDropsAStaleKey"},
		{"../saturation", "TestStartKeepsAdmitted_TheControllerStateIsUnmoved"},
		{".", "TestPlannerSwitches_TheStartLeadIsRead"},
		{"../../../whatifapi", "TestDayPlanLead_TermsAddDetectionP90AndWarmUp"},
		{"../../../whatifapi", "TestDayPlanLead_NoTermsIsTheStartAlone"},
	},
	saturation.SwitchQueueDrainFluidAfterStart: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../saturation", "TestQueueDrainFluid_TheFluidCountClearsByTheHorizon"},
		{"../saturation", "TestQueueDrainFluid_PricesTheQueueAtLanding"},
		{"../saturation", "TestQueueDrainFluid_TheHeldPriceIsCountedAtLanding"},
		{"../saturation", "TestQueueDrainFluid_APendingOrderIsCredited"},
		{"../saturation", "TestQueueDrainFluid_TheClosedLoopDoesNotRatchet"},
	},
	saturation.SwitchPrefillFPooledMinutes: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestImbalance_PooledMinutesLearnFUnderTheThreshold"},
		{"../../../signals/prefill", "TestImbalance_AMinuteAtTheThresholdIsReadAlone"},
		{"../../../signals/prefill", "TestImbalance_AMinuteAtTheThresholdAfterLightOnesIsReadAlone"},
		{"../../../signals/prefill", "TestImbalance_APoolEndsAtABreak"},
		{"../saturation", "TestPrefillFPooledMinutes_LongPromptsThroughAnalyze"},
	},
	saturation.SwitchPrefillVPFloorServed: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestCapacity_ALowerBoundIsFlooredAtTheServedPeak"},
		{"../../../signals/prefill", "TestCapacity_BusyMinutesAreNotFloored"},
		{"../../../signals/prefill", "TestCapacity_NoQueueStaysRefused"},
		{"../saturation", "TestPrefillVPFloorServed_ThroughAnalyze"},
	},
	saturation.SwitchPrefillVPServedUnqueued: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestCapacity_NoQueueTakesTheServedPeakAsALowerBound"},
		{"../../../signals/prefill", "TestCapacity_TheUnqueuedPeakIsSustained"},
		{"../../../signals/prefill", "TestCapacity_AQueuedSourceWinsOverTheUnqueuedPeak"},
		{"../saturation", "TestPrefillVPServedUnqueued_ThroughAnalyze"},
		{"../../../signals/prefill", "TestServedWork_TheBusiestStretch"},
		{"../../../signals/prefill", "TestServedWork_BrokenStretchesAreNoReading"},
	},
	saturation.SwitchPrefillVPAtServedWork: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{".", "TestStateAt_TheVPAtServedWorkSwitchReachesThePrefillState"},
		{"../../../signals/prefill", "TestServedWork_WindowPeaksKeepTheForgotten"},
		{".", "TestServedWork_TheStateReadsTheWindowWithTheSwitch"},
		{"../../../../cmd/capacity-planner", "TestTTFT_VPAtServedWorkPricesTheTTFTAtTheFlooredKnee"},
		{"../../../../cmd/capacity-planner", "TestTTFT_VPAtServedWorkLeavesOtherFleets"},
	},
	slo.SwitchTTFTPSByEngine: {
		{"../slo", "TestTTFT_ThePSByEngineOffFromTheConstructor"},
		{".", "TestStateAt_ThePSByEngineSwitchReachesThePrefillState"},
		{"../../../signals/whatif", "TestPS_ByEngineClearsTheSpread"},
		{"../../../signals/whatif", "TestPS_ByEngineFallsBackPastTheSlots"},
		{"../../../../cmd/capacity-planner", "TestTTFT_PSByEngineReadsTheFlags"},
	},
	slo.SwitchTTFTTierKVWait: {
		{"../slo", "TestTTFT_TheTierKVWaitOffFromTheConstructor"},
		{".", "TestStateAt_TheTierKVWaitSwitchReachesThePrefillState"},
		{"../../../signals/whatif", "TestPromptWindow_TierWait"},
		{"../../../../cmd/capacity-planner", "TestTTFT_TierKVWaitPricesTheMeasuredWait"},
		{"../../../../cmd/capacity-planner", "TestTTFT_TierKVWaitBelowTheTransferIsTheTransfer"},
	},
	saturation.SwitchPrefillVPWindowBest: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestCapacity_TheWindowKeepsAnOldQueuedPeak"},
		{"../../../signals/prefill", "TestCapacity_ANewerHigherPeakWins"},
		{"../../../signals/prefill", "TestCapacity_TheMemoryIsOnlyForAgedPeaks"},
	},
	saturation.SwitchPrefillVPOccupancyPlateau: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestPlateau_AFlatCurveIsVP"},
		{"../../../signals/prefill", "TestPlateau_ARisingCurveIsALowerBound"},
		{"../../../signals/prefill", "TestPlateau_UnderOneRequestInPrefillIsNoPlateau"},
		{"../../../signals/prefill", "TestPlateau_AQueueLearnedVPWins"},
		{"../../../signals/prefill", "TestPlateau_RaisesALowerBoundUnderIt"},
		{"../../../signals/prefill", "TestPlateau_ARisingPlateauIsFlooredAtTheServedPeak"},
		{"../saturation", "TestPrefillVPOccupancyPlateau_ThroughAnalyze"},
	},
	saturation.SwitchPrefillHitAtCount: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{".", "TestStateAt_TheHitAtCountSwitchReachesThePrefillState"},
		{"../../../signals/prefill", "TestHitAtCount_TheLabRunFittedOnTwoPods"},
		{"../../../signals/prefill", "TestHitAtCount_TheSameCountMovesNothing"},
		{"../../../signals/prefill", "TestHitAtCount_Edges"},
		{"../../../signals/prefill", "TestHitAtCount_TheFloor"},
		{"../../../signals/prefill", "TestHitModel_TheLabCountTransfer"},
		{"../../../signals/prefill", "TestHitAtCountOf_WithTheLaw"},
		{"../../../signals/prefill", "TestFitHitModel_RefusesWhatDoesNotCloseIt"},
		{"../../../signals/whatif", "TestComputedAtCount"},
		{"../../../signals/whatif", "TestPromptWindow_HitModel"},
	},
	saturation.SwitchPrefillVPPromptCoverage: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestPromptCoverage_BusyMinutesCarryTheirRange"},
		{"../../../signals/prefill", "TestPromptCoverage_OffCarriesNone"},
		{"../../../signals/prefill", "TestPromptCoverage_PlateauCarriesItsRange"},
		{"../../../signals/prefill", "TestPromptCoverage_LoneRateCarriesItsRange"},
		{"../../../signals/whatif", "TestPromptNotCovered_PricesNoTTFTOutsideTheRange"},
		{"../../../signals/whatif", "TestPromptNotCovered_InsideTheRangeIsPriced"},
		{"../saturation", "TestPrefillVPPromptCoverage_ThroughAnalyze"},
	},
	saturation.SwitchPrefillVPServiceLine: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestServiceLine_FillsAFleetThatNeverQueued"},
		{"../../../signals/prefill", "TestServiceLine_TheSharingIsTakenOut"},
		{"../../../signals/prefill", "TestServiceLine_AbstainsWithTooFewMinutes"},
		{"../../../signals/prefill", "TestServiceLine_RefusesPromptsThatDoNotSpread"},
		{"../../../signals/prefill", "TestServiceLine_RefusesANegativeInterceptOrSlope"},
		{"../../../signals/prefill", "TestServiceLine_RefusesAnUncertainSlope"},
		{"../../../signals/prefill", "TestServiceLine_BusyMinutesWin"},
		{"../../../signals/prefill", "TestServiceLine_APeakUnderAQueueStands"},
		{"../../../signals/prefill", "TestServiceLine_BusyMinutesOverRanksStand"},
		{"../../../signals/prefill", "TestServiceLine_TheBackPressureBoundStands"},
		{"../../../signals/prefill", "TestServiceLine_AServedPeakStandsOnlyAboveTheLine"},
		{"../../../signals/prefill", "TestServiceLine_AWindowPeakStandsWithItsAge"},
		{"../saturation", "TestPrefillVPServiceLine_ThroughAnalyze"},
	},
	saturation.SwitchPrefillFLoadCurve: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestFLoadCurve_FitsTheInverseOfTheLoad"},
		{"../../../signals/prefill", "TestFLoadCurve_NotIdentified"},
		{"../../../signals/prefill", "TestFLoadCurve_OnlyWithTheSwitch"},
		{"../../../signals/whatif", "TestFLoadCurve_TheKneeIsTheLowerRoot"},
		{"../saturation", "TestPrefillFLoadCurve_ThroughAnalyze"},
	},
	saturation.SwitchPrefillVPLoneRate: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestLoneRate_IsVPWhereTheServedPeakAgrees"},
		{"../../../signals/prefill", "TestLoneRate_ABatchingGainLeavesItALowerBound"},
		{"../../../signals/prefill", "TestLoneRate_AbstainsWithTooFewMinutes"},
		{"../../../signals/prefill", "TestLoneRate_OnlyThePromptPricedCounts"},
		{"../../../signals/prefill", "TestLoneRate_BusyMinutesWin"},
		{"../../../signals/prefill", "TestLoneRate_ADataParallelRowCountsItsRanks"},
		{"../../../signals/prefill", "TestLoneRate_AnAgedServedPeakStillBounds"},
		{"../../../signals/prefill", "TestLoneRate_RaisesALowerBoundToTheLargerOfTheTwo"},
		{"../saturation", "TestPrefillVPLoneRate_ThroughAnalyze"},
	},
	// The first holds it off from the constructor; the others run it on and
	// off and assert both, in the window, through Analyze and in the
	// planner's own windows.
	slo.SwitchTTFTHopUnqueued: {
		{"../slo", "TestTTFT_TheHopUnqueuedOnFromTheConstructor"},
		{"../slo", "TestTTFT_TheHopUnqueuedSwitch"},
		{"../../../signals/prefill", "TestHop_AQueuedPrefillWindowIsNoReading"},
		{"../../../signals/prefill", "TestHop_ADeferredWaitIsNotAQueue"},
		{".", "TestTerm_TheHopUnqueuedSwitch"},
	},
	// The first holds it off from the constructor; the others run it on and
	// off and assert both, in the window, in the term and in the planner's
	// own windows.
	slo.SwitchTTFTDecodeSpeculatingHeld: {
		{"../slo", "TestTTFT_TheDecodeSpeculatingHeldOffFromTheConstructor"},
		{"../../../signals/prefill", "TestHeld_ASpeculatingRowIsHeldWithTheSwitch"},
		{"../../../signals/prefill", "TestHeld_ARowThatDoesNotSpeculateComesFirst"},
		{"../../../signals/prefill", "TestHeld_ASpeculatingRowKeepsTheOtherGates"},
		{"../../../signals/prefill", "TestHeld_ASpeculatingDAndTheHopCountDecodeOnce"},
		{"../../../signals/whatif", "TestTermFromEstimate_ASpeculatingRow"},
		{"../../../signals/whatif", "TestTerm_ASpeculatingRowPricesTheMeasuredTTFT"},
		{".", "TestTerm_TheDecodeSpeculatingHeldSwitch"},
		{".", "TestPlannerSwitches_TheDecodeSpeculatingHeldIsOn"},
	},
	// The first two hold it off from the constructor and read k from the
	// store; the third holds the bound to the ITL line's; the others withhold
	// a reading over k in the decode cycle and in a line row's sequences,
	// read the switch from the decode series' options, reach the line rows
	// through StatesFrom and note, hold every reader to the ITL line's bound
	// at k above 0 (the parity loop), reach the slo v2 learner's cycle, and
	// hold it on in the planner.
	slo.SwitchSpecAcceptedAtMostK: {
		{"../slo", "TestSpecAcceptedAtMostK_OnFromTheConstructor"},
		{"../slo", "TestSpecAcceptedAtMostK_ReadsKFromTheStore"},
		{"../../../domain", "TestAcceptedOverMax_IsTheITLLinesBound"},
		{"../../../signals/whatif", "TestDecodeCycleAcceptedAtMost_WithholdsTheDraftsOverK"},
		{".", "TestRowSequences_WithholdsTheDraftsOverK"},
		{".", "TestDecodeSeries_ReadsTheDraftsAgainstTheFiledK"},
		{".", "TestDecodeSeriesFrom_ReadsTheSwitchFromTheOptions"},
		{".", "TestStatesFrom_LineRowsReadTheStoresK"},
		{".", "TestLineSamplesNote_ReadsKForBothRows"},
		{".", "TestParity_TheAcceptedPerStepIsOneRule"},
		{"../slo", "TestSpecAcceptedAtMostK_TheV2LearnerReadsK"},
		{".", "TestPlannerSwitches_TheSpecAcceptedAtMostKIsOn"},
	},
	// The first holds it off from the constructor; the window tests run it
	// on and off on a noisy fleet, a ramp, the held and queued gates and the
	// fit; the last runs it through the planner's own windows.
	slo.SwitchTTFTHopWindowMeans: {
		{"../slo", "TestTTFT_TheHopWindowMeansOffFromTheConstructor"},
		{"../../../signals/prefill", "TestHop_WindowMeansRecoverRUnderPerCycleNoise"},
		{"../../../signals/prefill", "TestHop_WindowMeansKeepARampOut"},
		{"../../../signals/prefill", "TestHop_WindowMeansKeepTheHeldAndQueuedGates"},
		{"../../../signals/prefill", "TestHop_WindowMeansFitIsAMedian"},
		{"../../../signals/prefill", "TestHop_WindowMeansAgreeOnASteadyFleet"},
		{".", "TestTerm_TheHopWindowMeansSwitch"},
		{".", "TestStateAt_TheHopWindowMeansSwitchReachesTheTerm"},
	},
	// The first two hold it off from the controller's constructor and on
	// the term it prices; the pricing tests run the TTFT unmoved by it, the
	// share left out behind a coordinator, the end-to-end figure, the
	// target's cap and its refusals; the mix tests read the share and output
	// length; the last runs it through the planner's own replay.
	slo.SwitchTTFTStreamSplit: {
		{"../slo", "TestTTFT_TheStreamSplitOffFromTheConstructor"},
		{"../slo", "TestTTFT_TheStreamSplitReachesTheTerm"},
		{"../../../signals/whatif", "TestStreamSplit_TheStreamedTTFTDoesNotMove"},
		{"../../../signals/whatif", "TestStreamSplit_TheCoordinatorShareLeavesTheTTFT"},
		{"../../../signals/whatif", "TestStreamSplit_E2EIsTheStreamedTTFTPlusTheGeneration"},
		{"../../../signals/whatif", "TestStreamSplit_NoTargetAddsNoReplica"},
		{"../../../signals/whatif", "TestStreamSplit_AnE2ETargetHoldsTheRate"},
		{"../../../signals/whatif", "TestStreamSplit_AnE2ETargetUnderTheFloorIsRefused"},
		{"../../../signals/whatif", "TestStreamSplit_ATargetWithNoMixSaysWhy"},
		{"../../../signals/prefill", "TestStreamMix_FromTheStreamingLabel"},
		{"../../../signals/prefill", "TestStreamMix_BehindACoordinator"},
		{".", "TestStateAt_TheStreamSplitSwitchReachesTheTerm"},
	},
	saturation.SwitchPrefillALowLoadByRate: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestLowLoadByRate_ASlowMinuteIsNotCut"},
		{"../../../signals/prefill", "TestLowLoadByRate_LoadedAndQueuedMinutesAreExcluded"},
		{"../saturation", "TestPrefillALowLoadByRate_SlowMinutesThroughAnalyze"},
	},
	saturation.SwitchPrefillAMedianOverhead: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/prefill", "TestMedianOverhead_TheTypicalMinuteNotTheLeast"},
		{"../saturation", "TestPrefillAMedianOverhead_ThroughAnalyze"},
	},
	saturation.SwitchITLFloorCapsLearnedB: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/itl", "TestTracker_TheFloorCapsALearnedB"},
		{"../../../signals/itl", "TestTracker_TheFloorRefusesAFullFitAboveIt"},
	},
	saturation.SwitchITLLineRowWeighted: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/itl", "TestFitWeighted_EqualWeightsAreFit"},
		{"../../../signals/itl", "TestFit_WeighsReadingsByTheirTokens"},
		{"../../../signals/itl", "TestTracker_RowWeightedLineFollowsTheBusyReadings"},
		{"../../../signals/itl", "TestSequenceLine_RowWeightedFollowsTheBusyGroups"},
		{"../../../signals/itl", "TestSequenceLine_RowWeightedOnEqualGroupsIsTheLine"},
		{"../saturation", "TestITLLineRowWeighted_ThroughAnalyze"},
	},
	saturation.SwitchITLHoldSteadySlope: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/itl", "TestTracker_ASteadySlopeHoldsThroughARampDown"},
		{"../../../signals/itl", "TestTracker_AnUnsteadySlopeIsNotHeld"},
		{"../../../signals/itl", "TestTracker_ASteadySlopeHoldEnds"},
		{"../saturation", "TestITLHoldSteadySlope_ARampDownThroughAnalyze"},
	},
	saturation.SwitchITLBatchTerm: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{".", "TestBatchSamples_FitsTheDecodeVariantWithTheSwitch"},
		{".", "TestBatchSamples_ASpeculatingVariantIsRefused"},
		{".", "TestBatchSamples_TheTermsRanksAreTheRows"},
		{"../../../signals/whatif", "TestFitBatchTerm_OnTheRowsOwnLine"},
		{"../../../../cmd/capacity-planner", "TestBatchTerm_ALowResampleIsReadOnTheLineAlone"},
		{".", "TestStateAt_BatchTermThroughTheReplay"},
		{"../../../signals/whatif", "TestFitBatchTerm_FindsTheTermAcrossShapes"},
		{"../../../signals/whatif", "TestBatchTerm_PricesTheStepPastTheRoof"},
		{"../../../../cmd/capacity-planner", "TestBatchTerm_DecodeVariantsPricesTheReplaysTerm"},
	},
	saturation.SwitchITLLineAtFloor: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestLiftToFloor_ALineUnderItsFloorIsRaised"},
		{"../../../signals/whatif", "TestLiftToFloor_ALineAtOrOverItsFloorIsKept"},
		{"../../../signals/whatif", "TestBootstrapLines_ResamplesAreLiftedAsTheLineIs"},
		{".", "TestITLLineAtFloor_TheStaircaseLineThroughItsFloor"},
		{".", "TestITLLineAtFloor_OnlyAPDDecodeRole"},
	},
	saturation.SwitchITLBandIntercept: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestBandInterceptOffIsTheBandBefore"},
		{"../../../signals/whatif", "TestPinnedResamplesDrawB"},
		{"../../../signals/whatif", "TestPinnedBandHoldsAndCentresItsPoint"},
		{"../../../../cmd/capacity-planner", "TestBandInterceptSwitch"},
	},
	saturation.SwitchITLBandConformal: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestCalibrateITLBand_WidensEachEdgeByTheClassRow"},
		{"../../../signals/whatif", "TestCalibrateITLBand_FallsBackToPooled"},
		{"../../../signals/whatif", "TestDefaultEnvelope_ITLBandRows"},
		{"../../../../cmd/capacity-planner", "TestBandConformalSwitch"},
	},
	saturation.SwitchITLBandHeldTier: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{".", "TestHeldBandFor_CarriesOnlyTheHeldLine"},
		{"../../../../cmd/capacity-planner", "TestBandHeldTierSwitch"},
	},
	saturation.SwitchTPOTRatioCensored: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestTPOTRatioCensored_ReadsTheBucketMassNotItsEdge"},
		{"../../../signals/whatif", "TestTPOTRatioCensored_RefusesAsTheEdgeReadDoes"},
		{"../../../signals/whatif", "TestTPOTRatioCensored_OneBucketKeepsTheEdgeReading"},
		{"../../../signals/whatif", "TestTPOTRatioCensored_PooledWindowsSetTheSpread"},
		{"../../../signals/whatif", "TestTPOTRatioCensored_ASliverDoesNotSetTheSpread"},
		{"../../../signals/whatif", "TestTPOTRatioCensored_ByFillNeverAboveTheBucketsOwnEdge"},
		{"../../../signals/whatif", "TestTPOTRatioCensored_KeepsTheMassPastTheLastEdge"},
		{"../../../../cmd/capacity-planner", "TestTPOTRatio_TheCensoredReadOnTheSwitch"},
		{"../../../../cmd/capacity-planner", "TestTPOTRatio_TheCensoredReadIsNotSwappedForACoarseEngine"},
		{"../../../../cmd/capacity-planner", "TestTPOTRatio_AFineEngineStandsOverTheFit"},
		{".", "TestDecodeSwitches_EachSetsOnlyItsOwnField"},
	},
	saturation.SwitchDecodeResidencePull: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestDecode_ResidenceHoldsTheKVFromThePull"},
		{"../../../signals/whatif", "TestDecode_ResidenceOfOneTokenIsTheTTFT"},
		{"../../../signals/whatif", "TestDecode_ResidenceRefusesABadHeldBefore"},
		{"../../../../cmd/capacity-planner", "TestDecodeResidence_TheDecodeEngineTTFTOnTheSwitch"},
		{".", "TestDecodeSwitches_EachSetsOnlyItsOwnField"},
	},
	saturation.SwitchDecodeBurstFill: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestDecode_ClusteredArrivalsRaiseTheFillARequestSees"},
		{"../../../signals/whatif", "TestDecode_RateForTPOTInvertsTheClusteredFill"},
		{"../../../signals/whatif", "TestDecode_TheClusteredFillStopsAtTheFullBatch"},
		{"../../../../cmd/capacity-planner", "TestDecodeBurst_TheStatedCa2OnTheSwitch"},
		{".", "TestDecodeSwitches_EachSetsOnlyItsOwnField"},
	},
	saturation.SwitchITLSequenceAxis: {
		{"../saturation", "TestITLSequenceAxis_OffFromTheConstructor"},
		{"../../../../cmd/capacity-planner", "TestSequenceAxis_PricesAnAggregatedFleetUnderTheBand"},
		{"../../../../cmd/capacity-planner", "TestSequenceAxis_LeavesAFillBoundFleetAsItWas"},
		{"../../../signals/itl", "TestSequenceLine_RecoversTheLineAndRefusesWhatDoesNotIdentifyIt"},
		{"../../../signals/whatif", "TestChooseSequenceAxis"},
		{".", "TestPlannerSwitches_TheSequenceAxisIsListedOff"},
	},
	saturation.SwitchITLAggregatedPrefillShare: {
		{"../saturation", "TestITLSequenceAxis_OffFromTheConstructor"},
		{"../../../signals/itl", "TestSequenceLine_DeflatedRecoversTheDecodeStep"},
		{"../../../signals/whatif", "TestPrefillShare_StretchesAtTheRateItPrices"},
		{".", "TestNoteSequences_KeepsThePerTokenITLAndTheAggregatedPrefill"},
	},
	saturation.SwitchKVResidentOwnContext: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../../cmd/capacity-planner", "TestResidentKV_AStatedShapeScalesByTheReadingsOwnRows"},
		{"../../../../cmd/capacity-planner", "TestResidentKV_NoOwnContextIsTheParentsPrice"},
		{".", "TestResidentOf_TheOverheadIsReadOnItsOwnRows"},
		{".", "TestPlannerSwitches_TheResidentContextIsItsRows"},
		{".", "TestOwnContextFor_TheSpeculatingClassOnly"},
		{".", "TestStateFrom_TheResidentFactorReadsTheSpeculatingDecodeOnly"},
	},
	saturation.SwitchBacktestStepOutputDispersion: {
		{"../saturation", "TestPlannerSwitches_OffFromTheConstructor"},
		{"../../../../cmd/capacity-planner", "TestStepOutputDispersion_TheStepsSpreadOnTheSwitch"},
		{"../../../whatifapi", "TestBacktestStep_ReadsItsOwnOutputSpread"},
		{".", "TestPlannerSwitches_TheStepOutputDispersionIsOn"},
		{".", "TestSeries_TheDecodeRowsOutputSpread"},
		{".", "TestDecodeSwitches_EachSetsOnlyItsOwnField"},
	},
	saturation.SwitchITLBaselineFromFloor: {
		{"../saturation", "TestITLBaselineFromFloor_OnFromTheConstructor"},
		{".", "TestPlannerSwitches_TheFloorBIsOffInThePlanner"},
		{"../saturation", "TestITLBaselineFromFloor_AnalyzePinsAtTheFloorByDefault"},
		{"../saturation", "TestITLBaselineFromFloor_TheFitLineIsUnchangedOff"},
		{"../../../signals/itl", "TestTracker_BaselineFromFloorPinsAnUnlearnedKey"},
		{"../../../signals/itl", "TestTracker_ALearnedBaselineEndsTheFloor"},
		{"../../../signals/itl", "TestTracker_TheFloorReadsSteadyRowsOnly"},
		{"../../../signals/itl", "TestTracker_SweepForgetsTheFloor"},
		{"../../../signals/itl", "TestTracker_ForgetFloorsDropsEveryFloor"},
		{"../../../signals/itl", "TestTracker_ARolloutClearsTheFloor"},
		{"../../../signals/itl", "TestTracker_AShapeMoveClearsTheFloor"},
		{"../../../signals/itl", "TestTracker_TheFloorAgesOut"},
		{"../../../signals/itl", "TestTracker_AHoldKeepsItsSlopesB"},
		{"../../../signals/itl", "TestHeldSlope_PinsTheBItWasFittedThrough"},
		{"../../../signals/itl", "TestTracker_AFloorSlopeIsExportedWithItsB"},
		{"../../../signals/itl", "TestTracker_ARestoredFloorSlopeHoldsItsLine"},
		{"../../../signals/itl", "TestTracker_ForgetFloorDropsOneKey"},
		{"../../../signals/itl", "TestDwellTier_ComparesTheHeldSlopeThroughItsB"},
		{"../saturation", "TestITLBaselineFromFloor_AForgetDropsTheFloors"},
		{"../saturation", "TestITLBaselineFromFloor_AShapeChangeDropsADecodeFloor"},
		{"../saturation", "TestITLBaselineFromFloor_ASnapshotKeepsTheFloorSlope"},
		{"../../../signals/itl", "TestBelowBandPoint_ReadsOnlyUnderTheBandNow"},
		{"../../../signals/itl", "TestFloorIntercept_NeedsTheGap"},
		{".", "TestGoldens_ITLBaselineFromFloorReplicas"},
	},
	saturation.SwitchITLFloorBaselineHeld: {
		{"../saturation", "TestITLFloorBaselineHeld_OnFromTheConstructor"},
		{"../saturation", "TestITLFloorBaselineHeld_AnalyzeHoldsTheFloorThroughAnHourInTheBand"},
		{"../saturation", "TestITLFloorBaselineHeld_ASnapshotKeepsTheStamp"},
		{"../../../signals/itl", "TestTracker_AFleetHeldInTheBandKeepsItsFloorB"},
		{"../../../signals/itl", "TestTracker_ANewerFloorReplacesTheHeldB"},
		{"../../../signals/itl", "TestTracker_EvidenceAgainstTheHeldBEndsIt"},
		{"../../../signals/itl", "TestTracker_AFullFitOverridesTheHeldB"},
		{"../../../signals/itl", "TestTracker_ARestoredHeldBHoldsAfterARestart"},
		{"../../../signals/itl", "TestTracker_ASweepForgetsTheHeldB"},
		{"../../../signals/itl", "TestTracker_ARolloutOrShapeMoveEndsTheHeldB"},
		{"../../../signals/itl", "TestTracker_ARefusedFloorUnderTheHeldBEndsIt"},
		{"../../../signals/itl", "TestHeldFloorContradicted_ReadsAQuantile"},
		{"../../../signals/itl", "TestTracker_TheHeldBAgesOutAtTheSlopeHold"},
		{".", "TestGoldens_ITLFloorBaselineHeldReplicas"},
	},
	saturation.SwitchITLAdaptiveBandFloor: {
		{"../saturation", "TestITLAdaptiveBandFloor_ALowFillFleetLearnsItsLine"},
		{"../saturation", "TestITLAdaptiveBandFloor_TheRule"},
		{"../saturation", "TestITLAdaptiveBandFloor_ReleaseHasHysteresis"},
		{"../saturation", "TestITLAdaptiveBandFloor_HeldThenReleasedThroughAnalyze"},
	},
	// llm-d-incubation/llm-d-scaling-manager#97: runs the switch on and off
	// and asserts both (the share capped at one doubling on, whole off).
	saturation.SwitchLowerBoundCapsRouterShare: {
		{"../saturation", "TestPrefillOnALowerBoundKeepsTheRouterShareCapped"},
	},
	// Issue ev-shindin/llm-scaling-manager#397: each runs the switch on and off and asserts both (the
	// n-dependence cases pass on and fail every seed off; a fleet the bound
	// grew grows at most once on and stays put off).
	saturation.SwitchPrefillBoundHeldConfidence: {
		{"../saturation", "TestPrefillBoundHeld_TheClearedLedgerCasesFailWithTheSwitchOff"},
		{"../saturation", "TestPrefillBoundHeld_TheBiasAtTheMeasuredNoise"},
		{"../saturation", "TestPrefillBoundHeld_AFleetTheBoundGrewGrowsOnceUnderNoise"},
	},
	// ev-shindin/llm-scaling-manager#495's one slow pod: each test runs its switch on and off and asserts
	// both (the ledger cases fail off, as on the parent; the credit moves the
	// sample and the probe's fleet).
	saturation.SwitchMuWeighsFleet: {
		{"../saturation", "TestMuSlowPod_TheClearedLedgerCasesFailWithTheirSwitchOff"},
	},
	saturation.SwitchMuYieldCappedAtMeasurement: {
		{"../saturation", "TestMuSlowPod_TheClearedLedgerCasesFailWithTheirSwitchOff"},
		{"../saturation", "TestMuSlowPod_TheYieldNeverPricesAboveTheMeasurement"},
	},
	saturation.SwitchMuUnreadAtTarget: {
		{"../saturation", "TestMuSlowPod_TheCreditReachesTheSample"},
		{"../saturation", "TestClosedLoopProbe_ASlowReplicaInsideTheServedBoundStaysUnderTheBound"},
	},
	// The weighing's band: each runs it on and off and asserts both (the
	// bare tolerance flaps on the excursion, and seals the probe at 0.65).
	saturation.SwitchMuWeighingBand: {
		{"../saturation", "TestWeighingBand_OneChangePerExcursion"},
		{"../saturation", "TestWeighingBand_ALateSlowReplicaStaysInsideTheProbesBound"},
	},
	// ev-shindin/llm-scaling-manager#495: the first two run the switch on and off and assert both (the
	// variants read the role's spare on; their occupancy, sparer, off).
	saturation.SwitchThroughputFloorRaisesVariants: {
		{"../saturation", "TestFloorRaisesVariants_TheDecodeVariantReadsTheRolesSpare"},
		{"../saturation", "TestFloorRaisesVariants_TheSwitchOffLeavesTheVariants"},
		{"../saturation", "TestFloorRaisesVariants_TwoDecodeVariantsSplitBySupply"},
		// The hot-rank interaction, which moves a role and the model total
		// and which no recording holds: on, the hold adds nothing to a
		// floored decode; off, it adds the hot replica's want on top.
		{"../saturation", "TestFloorRaisesVariants_TheHotRankHoldDoesNotCountTheFloorTwice"},
		// The warm pool's publisher reading a floored result, on and off.
		{"../../steadystate", "TestVariantPressure_AFlooredRoleIsReadAtTheRolesSpare"},
	},
	// Runs the switch on and off and asserts both.
	slo.SwitchTTFTQuietTransfer: {{"../slo", "TestTTFT_TheQuietTransferSwitch"}, {"../slo", "TestTTFT_TheHeldTransferAgesOut"}},
	// Issue llm-d-incubation/llm-d-scaling-manager#301: the window's reading on
	// and off, in the analyzer and in the planner's replay, and the planner's
	// KV pull at the staircase's load on and off.
	slo.SwitchTTFTPullWork: {
		{"../../../signals/prefill", "TestTransferWindow_PullWorkTakesTheStretchOut"},
		{"../slo", "TestTTFT_ThePullWorkSwitch"},
		{".", "TestStateAt_ThePullWorkSwitchReachesTheTransfer"},
		{"../../../../cmd/capacity-planner", "TestAtReplicas_PullWorkPricesTheMeasuredPull"},
	},
	// llm-d-incubation/llm-d-scaling-manager#302: off from the constructor,
	// and the price's cap on and off.
	slo.SwitchCapAtStepBudget: {{"../slo", "TestCapAtStepBudget_TheSwitch"}},
	// Shared knee, step 4: the tier's limit on the prefill knee.
	slo.SwitchPlannerKVTier: {
		{"../slo", "TestPlannerKVTier_TheSwitch"},
		{"../../../signals/whatif", "TestPrefillKnee_TierWhoseHitFallsLowersIt"},
		{"../../../signals/whatif", "TestPrefillKnee_TierWhoseHitHoldsMovesNothing"},
		{"../../../signals/whatif", "TestTierKnee_SmallTierLowersTheKnee"},
		{"../../../signals/whatif", "TestTierKnee_LargeTierHoldsTheKnee"},
	},
	// ev-shindin/llm-scaling-manager#276 on the slo line: it runs the switch on and off through Analyze and
	// asserts both (the replica's rate halved at D 2 on, as it was off).
	slo.SwitchKVPerRequestOutputDispersion: {
		{"../slo", "TestKVOutputDispersion_TheSwitch"},
	},
	// The decode term: the first prices one fleet on and off and asserts both
	// (the term and its flags on, the old sum unflagged off); the second runs
	// the switch through Analyze (a window kept on, none off). The third has
	// no window to read with the switch off.
	slo.SwitchTTFTDecodeTerm: {
		{"../slo", "TestTTFT_TheDecodeTermSwitch"},
		{"../slo", "TestTTFT_TheDecodeTermWindow"},
		{"../slo", "TestTTFT_TheDecodeTermSwitchOnALine"},
		{"../slo", "TestTTFT_TheRouterMeanReachesTheWindow"},
	},
	// Processor sharing: the first prices one fleet on and off and asserts
	// both (the pull a stage on, the first-come wait off); the second runs the
	// switch through Analyze (the published figures differ).
	slo.SwitchTTFTProcessorSharing: {
		{"../slo", "TestTTFT_TheProcessorSharingSwitch"},
		{"../slo", "TestTTFT_TheProcessorSharingSwitchOnALine"},
	},
	// The router's wait: it prices one fleet above the prefill onset with the
	// switch on and off through priceTTFT and asserts both flags and verdicts.
	slo.SwitchTTFTRouterWait: {
		{"../slo", "TestTTFT_TheRouterWaitSwitch"},
	},
	// The router's wait inside the prefill price (issue #367): the first runs
	// the switch off from the constructor and on through Analyze to the
	// priced fleet; the second prices one fleet with it on and off and holds
	// it on to the planner's price at its defaults.
	slo.SwitchTTFTRouterWaitInPrefill: {
		{"../slo", "TestTTFT_TheRouterWaitInPrefillSwitchReachesTheFleet"},
		{"../slo", "TestTTFT_TheRouterWaitInPrefillSwitchIsThePlannersPrice"},
	},
	// The onset switches: it prices one fleet with both on and off through
	// priceTTFT, and asserts the onsets, the shared rate and the verdicts.
	slo.SwitchTTFTPSOnsets: {
		{"../slo", "TestTTFT_TheOnsetSwitches"},
	},
	slo.SwitchTTFTDecodeGateCharge: {
		{"../slo", "TestTTFT_TheOnsetSwitches"},
	},
	// Each form's switch: off and another form's on are today's fleet, on
	// prices the form at the gate's values; whatif holds each form's count.
	slo.SwitchGateFormA:            gateFormHeld,
	slo.SwitchGateFormAPrime:       gateFormHeld,
	slo.SwitchGateFormAConcurrency: gateFormHeld,
	slo.SwitchGateFormB1:           gateFormHeld,
	slo.SwitchGateFormB3:           gateFormHeld,
	// It prices one fleet with the switch on and off and asserts both (f at
	// three pods 1.5 off, the curve through two pods' f on).
	slo.SwitchTTFTImbalanceAcrossCounts: {
		{"../slo", "TestTTFT_TheImbalanceAcrossCountsSwitch"},
		{"../slo", "TestTTFT_TheImbalanceAcrossCountsDefault"},
	},
	// The first and fourth run the switch on and off and assert both; the
	// others hold the on side (the hold's age, unread rows) and the
	// constructor's off. The staircase test replays the four staircase
	// recordings both ways.
	slo.SwitchTTFTLowLoadDecodeTTFT: {
		{"../slo", "TestTTFT_TheLowLoadDecodeTTFTSwitch"},
		{"../slo", "TestTTFT_TheLowLoadDecodeTTFTHoldAgesOut"},
		{"../slo", "TestTTFT_TheLowLoadDecodeTTFTOffFromTheConstructor"},
		{"../slo", "TestTTFT_TheLowLoadDecodeTTFTThroughAnalyze"},
		{"../slo", "TestTTFT_TheLowLoadDecodeTTFTMixedFleet"},
		{"../slo", "TestTTFT_TheLowLoadDecodeTTFTUnreadDropsTheHold"},
		{"../slo", "TestTTFT_TheLowLoadDecodeTTFTUnreadRows"},
		{".", "TestGoldens_TTFTLowLoadDecodeTTFTOnTheStaircases"},
	},
	// The first and last run the switch on and off and assert both; the
	// others hold the constructor's off and the two halves alone.
	// The first runs the switch off from the constructor and on through
	// Analyze at light load; the next two hold the sizing to the upper bound
	// and to no scale-down on a prior or an anchor, each with its negative
	// control; the golden row replays the staircases off and on.
	slo.SwitchOnlineLatency: {
		{"../slo", "TestOnlineLatency_PublishesAtLightLoadOnlyWithTheSwitch"},
		{"../slo", "TestOnlineLatency_SizesUpOnlyOnTheUpperBound"},
		{"../slo", "TestOnlineLatency_NeverScalesDownOnAPriorOrAnAnchor"},
		{"../slo", "TestOnlineLatency_TTFTStretchesByProcessorSharing"},
		{".", "TestGoldens_OnlineLatencyOnTheStaircases"},
	},
	slo.SwitchTTFTSizesPrefill: {
		{"../slo", "TestTTFT_TheSizesPrefillSwitch"},
		{"../slo", "TestTTFT_TheSizesPrefillOffFromTheConstructor"},
		{"../slo", "TestTTFT_WithJointFixedLatency"},
		{"../slo", "TestTTFT_PrefillAsk"},
		{"../slo", "TestTTFT_SizePrefill"},
		{".", "TestGoldens_TTFTSizesPrefillOnTheStaircases"},
	},
	// The pair, the grow-first hold, decode's floor and what is written; the
	// shared search in whatif holds the cost split and the band.
	slo.SwitchTTFTSizesDecode: {
		{"../slo", "TestRoles_TheBindingRoleGrowsFirst"},
		{"../slo", "TestRoles_DecodesOwnNeedIsItsFloor"},
		{"../slo", "TestRoles_SizeRolesWritesThePublishedPair"},
		{"../slo", "TestTTFT_TheSizesDecodeOffFromTheConstructor"},
		{"../../../signals/whatif", "TestSizeRoles_DecodeBindsAndPrefillPaysWhereBeyondItsBand"},
		{"../../../signals/whatif", "TestSizeRoles_ASlackInsideItsBandIsKept"},
		{"../../../signals/whatif", "TestSizeRoles_TheSplitFollowsTheGPUCost"},
	},
	// The first runs the switch on and off through Analyze and asserts both;
	// the model row replays the staircase goldens with it on.
	slo.SwitchTTFTJointInputs: {
		{"../slo", "TestTTFTJoint_TheInvertedVPStandsWhereP1Refused"},
		{"../slo", "TestTTFTJoint_PublishedBesideP1"},
		{".", "TestGoldens_TTFTJointModelRow"},
	},
	// The first runs the switch off from the constructor and on, and asserts
	// both; the second holds the engine to asking the collector only when on.
	slo.SwitchV2Inputs: {
		{"../slo", "TestObserveModelInputs_ReportsWhereEachModelStands"},
		{"../../steadystate", "TestSLOV2Inputs_NamesEveryNamespaceWhenOn"},
	},
	// Each runs the switch off from the constructor and on, and asserts
	// both.
	slo.SwitchV2EmptyGateAbstains: {
		{"../slo", "TestModelLearners_AnEmptyGateAbstainsWithTheSwitch"},
		{"../slo", "TestModelLearners_AnEmptyGateWithNoFitInUse"},
	},
	// The first holds it off from the constructor and on for the planner;
	// the second runs the controller's report-only v2 figures off and on;
	// the others run a backtest and a plan with it off and on, and assert
	// both.
	slo.SwitchLatencyEstimates: {
		{"../slo", "TestLatencyEstimates_OffFromTheConstructor"},
		{"../slo", "TestLatencyEstimates_TheV2FiguresCarryThePlannersBand"},
		{"../../../whatifapi", "TestBacktestEstimates_OnlyWithTheSwitch"},
		{"../../../whatifapi", "TestPlanEstimates_OnlyWithTheSwitch"},
	},
	// The first runs each switch off from the constructor and on and
	// asserts the fit it asks for; the others hold what each does.
	slo.SwitchV2MeasuredShape: {
		{"../slo", "TestModelLearners_TheTailSwitchesReachTheFit"},
		{"../../../signals/whatif", "TestMeasuredShape_HoldsEveryStepsMean"},
	},
	slo.SwitchV2FitP90Closure: {
		{"../slo", "TestModelLearners_TheTailSwitchesReachTheFit"},
		{"../../../signals/whatif", "TestFitP90Closure_ClosesTheWindowsOwnP90"},
	},
	slo.SwitchV2KVWaitMean: {
		{"../slo", "TestModelLearners_TheTailSwitchesReachTheFit"},
		{"../../../signals/whatif", "TestKVWaitMean_HoldsTheMeasuredQueueMean"},
	},
	slo.SwitchV2CoordinatorParts: {
		{"../slo", "TestModelLearners_TheCoordinatorPartsSwitchReachesTheFit"},
		{"../../../signals/whatif", "TestFitRankMixtureNL_CoordinatorParts"},
		{"../../../signals/whatif", "TestFitRankMixtureNL_CoordinatorPartsLeaveOtherWindowsAlone"},
	},
	slo.SwitchV2PerRequestSlope: {
		{"../slo", "TestModelLearners_TheTailSwitchesReachTheFit"},
		{"../../../signals/whatif", "TestPerRequestSlope_ReadsTheWithinStepRelation"},
		{"../../../signals/whatif", "TestPerRequestSlope_HoldsEveryStepsMean"},
	},
	slo.SwitchV2SlowestPod: {
		{"../slo", "TestModelLearners_TheTailSwitchesReachTheFit"},
		{"../../../signals/whatif", "TestSlowestPod_ReadsTheQuantilesAtTheSlowestPod"},
	},
	slo.SwitchV2Structural: {
		{"../slo", "TestModelLearners_TheTailSwitchesReachTheFit"},
		{"../../../signals/whatif", "TestStructural_ReadsTheWithinStepCosts"},
		{"../../../signals/whatif", "TestStructural_GatesEachCostOnItsNEff"},
	},
	slo.SwitchV2AggChunked: {
		{"../slo", "TestModelLearners_TheAggregatedChunkedTTFT"},
		{"../../../signals/whatif", "TestFitAggChunked_TheWindowsMinimumIsInDataTerms"},
		{"../../../signals/whatif", "TestAggChunked_KneeIsTheLeastOfItsLimits"},
	},
	slo.SwitchV2StructuralLevel: {
		{"../slo", "TestModelLearners_TheStructuralLevelSwitchReachesTheFit"},
		{"../../../signals/whatif", "TestStructuralLevel_MeanIsTheStructuralTTFTsTailIsV2s"},
	},
	// The first runs the switch off from the constructor; the others with
	// it on, against the window of cycles and across a restart.
	slo.SwitchV2WindowEvidence: {
		{"../slo", "TestModelWindowEvidence_OffFromTheConstructor"},
		{"../slo", "TestModelWindowEvidence_FitsAsTheCyclesFit"},
		{"../slo", "TestModelWindowEvidence_ARestartAtEveryCycleRefitsTheSame"},
		{".", "TestModelWindowEvidence_ARestartAtEveryCycleOfARecording"},
		{"../../steadystate", "TestModelWindowStore_SurvivesARestart"},
	},
	// The first runs the switch off from the constructor and on and asserts
	// the fit is asked for it; the others fit it on a window whose
	// imbalance falls with the load, off and on, and hold it to v2.
	slo.SwitchV2ShareLoadCurve: {
		{"../slo", "TestModelLearners_TheShareLoadCurveSwitchReachesTheFit"},
		{"../../../signals/whatif", "TestShareLoadCurve_ALightLoadPricesTheLightRatio"},
		{"../../../signals/whatif", "TestShareLoadCurve_V2Only"},
	},
	slo.SwitchV2HeldOutFoldSpread: {
		{"../slo", "TestModelLearners_TheFoldSpreadSwitchReachesTheFit"},
		{"../../../signals/whatif", "TestRankMixtureHeldOutFoldSpread_NoScoredP90SetsTheSpread"},
		{"../../../signals/whatif", "TestRankMixtureHeldOutFoldSpread_TheWindowFitDispatches"},
	},
	// The first runs each switch off from the constructor and on and
	// asserts the fit is asked for its field alone; the second fits the
	// three on against the planner's main view on a recording.
	slo.SwitchV2NLLine: {
		{"../slo", "TestModelLearners_ThePlannerRecipeReachesTheFit"},
		{"../../../../cmd/capacity-planner", "TestV2Parity_TheNLLineRecipeAgreesOnTheRecording"},
	},
	slo.SwitchV2KVHold: {
		{"../slo", "TestModelLearners_ThePlannerRecipeReachesTheFit"},
		{"../../../../cmd/capacity-planner", "TestV2Parity_TheNLLineRecipeAgreesOnTheRecording"},
	},
	// The first runs the switch off from the constructor and on and
	// asserts the published mean; the second reads the controller's floor
	// below the band on recordings against the planner's, and the mean
	// through it.
	slo.SwitchTPOTBelowBand: {
		{"../slo", "TestTPOTBelowBand_TheMeanReadsTheFloorOnlyWithTheSwitch"},
		{"../../../../cmd/capacity-planner", "TestTPOTMeanParity_TheControllerReadsThePlannersMean"},
	},
	slo.SwitchV2RemainderSpread: {
		{"../slo", "TestModelLearners_ThePlannerRecipeReachesTheFit"},
		{"../slo", "TestModelLearners_TheProcessingHistogramIsKeptOnlyForTheSpread"},
		{"../../../../cmd/capacity-planner", "TestV2Parity_TheNLLineRecipeAgreesOnTheRecording"},
		{"../../../../cmd/capacity-planner", "TestV2Parity_TheRemainderSpreadReadsTheHistogram"},
	},
	// The first and third run the switch off and on and assert both; the
	// second holds, with it on, that a fallback never replaces a held fit;
	// the parity tests fit both sides of the same recordings with it on, and
	// off as a negative control.
	slo.SwitchClassTable: {
		{"../slo", "TestClassTable_TheLearnersFitTheTablesChain"},
		{"../slo", "TestClassTable_AFallbackNeverReplacesAHeldFitOfTheChosenModel"},
		{"../slo", "TestClassTable_TheFiguresNameTheModel"},
		{"../../../../cmd/capacity-planner", "TestClassTableParity_PDWindows"},
		{"../../../../cmd/capacity-planner", "TestClassTableParity_Goldens"},
	},
	// It runs the switch on and off through Analyze and asserts both.
	saturation.SwitchITLClearsOnNewRevision: {
		{"../saturation", "TestITLWindow_ANewRevisionClearsIt"},
	},
	// It runs the switch on and off and asserts both.
	throughput.SwitchITLKeepsPresentVariants: {
		{"../throughput", "TestRollout_APresentVariantKeepsItsState"},
	},
	// ev-shindin/llm-scaling-manager#495: each runs with the switch on, and the last with it off.
	slo.SwitchITLFilesReports: {
		{"../slo", "TestLearner_ALineFilesItsReport"},
		{"../slo", "TestLearner_TheSwitchOffFilesNothing"},
	},
	throughput.SwitchITLFilesReports: {
		{"../throughput", "TestLearnerReports_ALineFilesItsReport"},
		{"../throughput", "TestLearnerReports_TheSwitchOffFilesNothing"},
	},
	// ev-shindin/llm-scaling-manager#495: it runs the switch on and off and asserts both (a window of
	// refusals on, read at once off).
	saturation.SwitchK2WaitsAfterRollout: {
		{"../saturation", "TestK2Rollout_ANewRevisionWaitsAWindow"},
	},
	// Each runs the switch on and off and asserts both (the window's median
	// on; the lower-of rule's price off).
	saturation.SwitchK2DerivedMedianAlone: {
		{"../saturation", "TestK2DerivedMedianAlone_ASwingingReadingIsPricedAtTheWindowsMedian"},
		{"../saturation", "TestK2DerivedMedianAlone_AFallingK2WaitsForTheMedian"},
	},
	// Each prices a decode replica with the switch on and off and asserts both
	// (the running sequences' context on; the peak, as shipped, off).
	saturation.SwitchDecodeDemandAtRunning: {
		{"../saturation", "TestDecodeDemandAtRunning_ChargedTheSequencesItRuns"},
		{"../saturation", "TestDecodeDemandAtRunning_OnlyLowers"},
	},
	// ev-shindin/llm-scaling-manager#481: each runs the switch on and off through Analyze and asserts both.
	throughput.SwitchITLRolloutGuard: {
		{"../throughput", "TestRollout_ThePublishedRolloutOffersNoRows"},
		{"../throughput", "TestRollout_MixedRevisionsOfferTheNewestOnly"},
		{"../throughput", "TestRollout_AnOldPodIsNotJudgedAgainstTheNewCap"},
	},
	throughput.SwitchITLForgetsOnNewArguments: {
		{"../throughput", "TestRollout_NewArgumentsForgetTheLine"},
	},
	slo.SwitchITLRolloutGuard: {
		{"../slo", "TestRollout_ThePublishedRolloutOffersNoRows"},
		{"../slo", "TestRollout_MixedRevisionsOfferTheNewestOnly"},
	},
	// ev-shindin/llm-scaling-manager#495: each runs the switch on and off and asserts both (the keys
	// reported and the logged value gone on; neither off).
	saturation.SwitchMuForgetReported: {
		{"../saturation", "TestMuLearner_ForgetReportsItsKeysAndClearsWhatWasLogged"},
		{"../saturation", "TestMuLearner_EvictionIsReported"},
	},
	// P1's prefill observation: it runs the switch on and off through
	// Analyze and asserts both (a line per cycle on, none off).
	saturation.SwitchPrefillCapacityObserve: {
		{"../saturation", "TestPrefillObserve_TheSwitchLogsTheObservation"},
		{"../saturation", "TestPrefillObserve_AnSGLangVariantIsRefusedVP"},
	},
	// P1's busy minutes: the first runs the switch on and off through
	// Analyze and asserts both (V_P from busy minutes on, the peak under a
	// queue off); the other three fail with it off (no busy minute, no
	// lower-bound reason, no KV-full pod passed).
	saturation.SwitchPrefillBusyMinutes: {
		{"../saturation", "TestPrefillBusy_BusyMinutesRecoverVP"},
		{"../saturation", "TestPrefillBusy_AnEmptiedOrUnreadMinuteIsNotBusy"},
		{"../saturation", "TestPrefillBusy_AKVFullMinuteIsNotBusy"},
		{"../saturation", "TestPrefillBusy_ADataParallelPodIsALowerBound"},
	},
	// P1's curved fit of a: each runs the switch on and off through Analyze
	// and asserts both. The first replays runs 3 and 4 of the TTFT
	// recordings (the curve's 7.95 ms on, the line's refusal off); the
	// second a synthetic sweep (2.8 ms on, refused off).
	saturation.SwitchPrefillAQuadratic: {
		{"../saturation", "TestPrefillAQuad_TheRecordingsThroughAnalyze"},
		{"../saturation", "TestPrefillAQuad_TheSwitchFitsTheCurve"},
	},
	// Q1's measured spread: the first runs the switch on and off through
	// Analyze, and asserts the flag and that the price moves.
	slo.SwitchTTFTMeasuredSpread: {
		{"../slo", "TestTTFT_TheMeasuredSpreadSwitch"},
		{"../slo", "TestTTFT_AMeasuredSpreadThroughAnalyze"},
	},
	// Q1's transfer term: on, a real reading clears TransferOmitted; off, or
	// with no reading, it stands.
	slo.SwitchTTFTMeasuredTransfer: {
		{"../slo", "TestTTFT_TransferOmittedStandsUntilAReading"},
	},
	// The prompt's support: the second runs the switch on and off and
	// asserts both; the whatif tests hold what the bound prices.
	// The prompt body at the step budget: off from the constructor, the
	// body's reading, its price against the two-class queue worked by hand,
	// and the planner reading it at the engines' budget.
	slo.SwitchTTFTChunkedTailPS: {
		{"../slo", "TestTTFTChunkedTailPS_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestReadPromptBody_SplitsAtTheFirstBoundPastTheCut"},
		{"../../../signals/whatif", "TestReadPromptBody_NoTailIsNoBody"},
		{"../../../signals/whatif", "TestChunkedTail_AWholeBodyPricesAsBefore"},
		{"../../../signals/whatif", "TestChunkedTail_MeanIsTheBodyQueueBehindTheTail"},
		{"../../../signals/whatif", "TestChunkedTail_PercentilesStretchTheOwnTime"},
		{"../../../signals/whatif", "TestChunkedTail_ProcessorSharingPriceUnmoved"},
		{"../../../signals/whatif", "TestChunkedTail_RefusesAnInvalidBody"},
		{"../../../whatifapi", "TestChunkedTailCut_OnlyWhereThePricerPricesABody"},
		{"../../../whatifapi", "TestPromptBodyOf_PoolsTheStepOnItsGrids"},
		{"../../../../cmd/capacity-planner", "TestChunkedTailPS_TheBodyAtTheStepBudget"},
	},
	// The measured prompt sizes' queue: off from the constructor, the sizes'
	// reading, the price against its parts worked by hand and against a
	// simulation of the pods it models, and the planner reading the sizes
	// at the engines' budget.
	// The prefill side's v3 parts: off from the constructor; the joint law
	// never falls with the load and recovers its terms; each part keeps the
	// mean and widens the tail; the occupancy at the fitted prefill time.
	slo.SwitchTTFTPrefillV3: {
		{"../slo", "TestTTFTPrefillV3_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestLawV3_TheQueueNeverFallsWithTheLoad"},
		{"../../../signals/whatif", "TestLawV3_RecoversAJointLaw"},
		{"../../../signals/whatif", "TestV3_ThePromptTermWidensAndKeepsTheMean"},
		{"../../../signals/whatif", "TestV3_TheDecodeShapeWidensAndKeepsTheMean"},
		{"../../../signals/whatif", "TestV3_TheQueueRankWidensAndKeepsTheMean"},
		{"../../../signals/whatif", "TestFitQueueRank_RecoversTheWeight"},
		{"../../../signals/whatif", "TestMeasuredTail_ReadsTheOccupancyAtTheFittedPrefillTime"},
		{"../../../signals/prefill", "TestRestPromptSlope_RatioThenLineHeldToTheRatio"},
	},
	slo.SwitchTTFTPrefillQueueTail: {
		{"../slo", "TestTTFTPrefillQueueTail_OffFromTheConstructor"},
		{"../../../signals/whatif", "TestReadPromptSizes_HoldsTheMeasuredSharesAndMean"},
		{"../../../signals/whatif", "TestReadPromptSizes_NoneWithoutAHistogram"},
		{"../../../signals/whatif", "TestQueueTail_OnePodIsPollaczekKhinchine"},
		{"../../../signals/whatif", "TestQueueTail_AgainstASimulation"},
		{"../../../signals/whatif", "TestFrontQueueWindow_FitsTheLaws"},
		{"../../../signals/whatif", "TestConvolve_KeepsMassAndMean"},
		{"../../../signals/whatif", "TestQueueTail_FrontAndQueueConvolved"},
		{"../../../signals/whatif", "TestQueueTail_MixesThePods"},
		{"../../../signals/whatif", "TestQueueTail_TakesThePlaceOfBothQueues"},
		{"../../../signals/whatif", "TestQueueTail_RefusesInvalidSizes"},
		{"../../../whatifapi", "TestPricesQueueTail_OnlyWhereThePricerSaysSo"},
		{"../../../whatifapi", "TestPromptSizesOf_PoolsTheStepOnItsGrid"},
		{"../../../../cmd/capacity-planner", "TestQueueTail_TheSizesAtTheEnginesBudget"},
	},
	slo.SwitchTTFTPromptSupport: {
		{"../slo", "TestTTFT_ThePromptSupportOffFromTheConstructor"},
		{"../slo", "TestTTFT_ThePromptSupportSwitch"},
		{"../../../signals/whatif", "TestTTFT_ThePromptsSupportDecidesProcessorSharing"},
		{"../../../signals/whatif", "TestOwnTime_HeldAtTheLongestPrompt"},
	},
	// A prefix hit's cost: off from the constructor, the switch reaching the
	// planner's prefill state, the rescale it prices, and the planner's
	// prefill work and transfer on and off.
	slo.SwitchTTFTPrefixAttention: {
		{"../slo", "TestTTFT_ThePrefixAttentionOffFromTheConstructor"},
		{".", "TestStateAt_ThePrefixAttentionSwitchReachesThePrefillState"},
		{"../../../signals/whatif", "TestVPRescale_PrefixAttentionReadsTheCachedContext"},
		{"../../../signals/whatif", "TestVPRescale_PrefixAttentionTakesTheCachedTokensFromTheHit"},
		{"../../../../cmd/capacity-planner", "TestTTFT_PrefixAttentionPricesThePrefillVariantsHit"},
		{"../../../../cmd/capacity-planner", "TestTTFT_PrefixAttentionAStatedHitGovernsThePrefill"},
		{"../../../../cmd/capacity-planner", "TestTTFT_PrefixAttentionMovesTheTransferByTheDecodeHit"},
	},
	slo.SwitchTTFTCachedTokenCost: {
		{"../slo", "TestTTFT_TheCachedTokenCostOffFromTheConstructor"},
		{".", "TestStateAt_TheCachedTokenCostSwitchReachesThePrefillState"},
		{"../../../whatifapi", "TestFitCachedTokenCost_RecoversAKnownCost"},
		{"../../../whatifapi", "TestFitCachedTokenCost_TooFewSteps"},
		{"../../../whatifapi", "TestFitCachedTokenCost_SkipsStepsPastTheKnee"},
		{"../../../../cmd/capacity-planner", "TestTTFT_CachedTokenCostAddsTheLoad"},
		{"../../../../cmd/capacity-planner", "TestTTFT_CachedTokenCostNeedsACachedShare"},
		{"../../../../cmd/capacity-planner", "TestCachedTokenCost_SyntheticRecording"},
	},
	slo.SwitchTTFTComputedHit: {
		{"../slo", "TestTTFT_TheComputedHitOffFromTheConstructor"},
		{".", "TestStateAt_TheComputedHitSwitchReachesThePrefillState"},
		{"../../../signals/whatif", "TestPromptWindow_ComputedHit"},
		{"../../../../cmd/capacity-planner", "TestTTFT_ComputedHitNetsTheWholePrompt"},
		{"../../../../cmd/capacity-planner", "TestTTFT_ComputedHitAStatedHitGoverns"},
		{"../../../../cmd/capacity-planner", "TestTTFT_ComputedHitNeedsAMaterialHit"},
		{"../../../../cmd/capacity-planner", "TestTTFT_ComputedHitTheLoadShapeMatchesTheMeasured"},
	},
	slo.SwitchTTFTFallbackBand: {
		{"../slo", "TestTTFT_TheFallbackBandOffFromTheConstructor"},
		{"../slo", "TestTTFT_TheFallbackBandPricesARefusedEstimate"},
		{".", "TestStateAt_TheFallbackBandSwitchReachesThePrefillState"},
		{"../../../signals/whatif", "TestTTFTAt_FallbackAnswersWhereTheModelRefuses"},
		{"../../../signals/whatif", "TestTTFTAt_FallbackForARefusedEstimate"},
		{"../../../signals/whatif", "TestRateForTTFT_FallbackSizesOnTheSafeSide"},
	},
	slo.SwitchTTFTTierLoad: {
		{"../slo", "TestTTFT_TheTierLoadOffFromTheConstructor"},
		{".", "TestStateAt_TheTierLoadSwitchReachesThePrefillState"},
		{"../../../signals/whatif", "TestPromptWindow_TierLoad"},
		{"../../../signals/whatif", "TestTTFT_TierLoadIsOwnLatency"},
		{"../../../signals/whatif", "TestShapedVP_CachedContextSpan"},
		{"../../../../cmd/capacity-planner", "TestTTFT_TierLoadMatchesTheInjectedLoad"},
		{"../../../../cmd/capacity-planner", "TestTTFT_TierLoadUnmeasuredIsFlagged"},
		{"../../../../cmd/capacity-planner", "TestTTFT_TierLoadLowLoadAHoldsTheMeasuredLoad"},
		{"../../../../cmd/capacity-planner", "TestTTFT_TierLoadAttentionSpanFromTheComputedHit"},
	},
	// Issue ev-shindin/llm-scaling-manager#275's lift: an aggregated figure sizes once the GPS check has
	// agreed. Both run the switch on and fail with it off: the first checks
	// the lifted rate against a run with it off, the second needs the lift
	// before the shape moves.
	saturation.SwitchITLAggregatedSizes: {
		{"../saturation", "TestAggregatedShape_ALiftedLineSizesAtTheCorrectedRate"},
		{"../saturation", "TestAggregatedShape_AnOldLineDoesNotPriceAHeavierShape"},
	},
	// Issue ev-shindin/llm-scaling-manager#438's data-parallel ranks at zero replicas.
	saturation.SwitchZeroReplicaDataParallel: {
		{"../saturation", "TestZeroReplicaDataParallel_AnEightRankDecodeIsPricedAtEveryRank"},
		{"../saturation", "TestZeroReplicaDataParallel_AWholeNodePodWithNoDeclaredCap"},
		{"../saturation", "TestZeroReplicaDataParallel_TheClampsStillBound"},
		{"../saturation", "TestZeroReplicaDataParallel_AGroupIsPricedAtItsLeadersRanks"},
		{"../saturation", "TestZeroReplicaDataParallel_TheColdStartBudgetIsEveryRanks"},
		{"../saturation", "TestZeroReplicaDataParallel_UnknownPodsNeedTheGPUsToMatch"},
	},
	// The forget of the throughput line.
	throughput.SwitchITLForgetReachesTheLine: {
		{"../throughput", "TestForget_TheAnnotationForgetsTheLine"},
		{"../throughput", "TestForget_TakesTheHeldSlope"},
		{"../throughput", "TestForget_TakesTheAboveBandFallback"},
		{"../throughput", "TestForget_AtTheCapALineIsPricedOneSidedAgain"},
		{"../throughput", "TestForget_ReportsEachForgottenKey"},
	},
	// Issue ev-shindin/llm-scaling-manager#459's long gap on the slo analyzer's own tracker: it runs the
	// switch on and off through Analyze, with EvictStale first, between the
	// two models, and never, and asserts both.
	slo.SwitchITLLongGapFirstSeen: {
		{"../slo", "TestSettle_AfterALongGapTheAnalyzerAloneReadsEveryModelAlike"},
		{"../slo", "TestSettle_AfterALongGapWithTheSwitchOffEvictionOrderStillMatters"},
	},
	// Issue ev-shindin/llm-scaling-manager#511's backdate on the own trackers: each runs the switch on and
	// off through Analyze and reads the tracker, and the slo one the prefill
	// share it feeds.
	slo.SwitchITLOwnSettleBackdates: {
		{"../slo", "TestSettle_TheOwnTrackerBackdatesAFirstSighting"},
		{"../slo", "TestTTFT_TheAnalyzerAloneReadsItsFirstCycleSettled"},
	},
	throughput.SwitchITLOwnSettleBackdates: {
		{"../throughput", "TestITLSettle_TheOwnTrackerBackdatesAFirstSighting"},
		{"../throughput", "TestITLSettle_TheOwnTrackerInventsNoRowAtTheBackdate"},
	},
	// Issue ev-shindin/llm-scaling-manager#431's forget of the slo line.
	slo.SwitchITLForgetReachesTheLine: {
		{"../slo", "TestForget_TheAnnotationForgetsTheLine"},
		{"../slo", "TestForget_DropsTheAcceleratorMemo"},
		{"../slo", "TestForget_ReportsEachForgottenKey"},
	},
	// Learner PR 4b-2's throughput line on the engine's settle tracker: each
	// test runs the switch on and off through Analyze on the engine's rig.
	// The move names no output; its tests hold its two own rules directly
	// (a rollout under the same name, a gap between cycles).
	throughput.SwitchITLReadsSettle: {
		{"../throughput", "TestITLSettle_ANewRevisionUnderTheSameNameStartsTheSettle"},
		{"../throughput", "TestITLSettle_AGapBetweenCyclesPastTheToleranceSettlesAgain"},
	},
	throughput.SwitchITLWaitsAfterRestart: {
		{"../throughput", "TestITLSettle_AControllerRestartWaitsTheSettle"},
		{"../throughput", "TestITLSettle_AfterAControllerRestartTheLineIsSilentForTheSettle"},
		{"../throughput", "TestThroughputPropertySettleMutants"},
		{"../throughput", "TestThroughputProbe_AControllerRestartOnTheEngineTrackerWaitsItsSettle"},
	},
	throughput.SwitchITLKeepsSettleThroughMissingRow: {
		{"../throughput", "TestITLSettle_OneMissingRowKeepsTheSettle"},
	},
	throughput.SwitchITLRestartUnderName: {
		{"../throughput", "TestITLSettle_ANewReadyTimeUnderTheSameNameStartsTheSettle"},
	},
	throughput.SwitchITLIdleOnEvidence: {
		{"../throughput", "TestITLSettle_AScrapeThatReadNothingIsNotIdle"},
	},
	throughput.SwitchITLReadsFinitePodMean: {
		{"../throughput", "TestITLSettle_APodWithAnAbsentRankIsNoReading"},
	},
	// Learner PR 4b-3's cap admission on the throughput line: each runs the
	// switch on and off through Analyze (the property cases' mutant is the
	// switch off).
	throughput.SwitchITLAdmitsAtSequenceCap: {
		{"../throughput", "TestITLCap_AReplicaAtItsStatedCapIsAReading"},
		{"../throughput", "TestITLCap_AVariantAtItsCapPricesFromTheBandNotTheFallback"},
		{"../throughput", "TestITLCap_WhatIsNotAtTheCapIsNotAReading"},
		{"../throughput", "TestThroughputCapPropertyMutants"},
		{"../throughput", "TestThroughputProbe_AReplicaAtItsCapWithSiblingsBelowTheBandPricesFromTheBand"},
	},
	saturation.SwitchITLKeepsSettleThroughMissingRow: {
		{"../saturation", "TestITLSettle_OneMissingRowKeepsTheSettle"},
	},
	saturation.SwitchITLReadsFinitePodMean: {
		{"../saturation", "TestITLSettle_APodWithAnAbsentRankIsNoReading"},
	},
	slo.SwitchITLKeepsSettleThroughMissingRow: {
		{"../slo", "TestSettle_OneMissingRowKeepsTheSettle"},
	},
	slo.SwitchITLReadsFinitePodMean: {
		{"../slo", "TestSettle_APodWithAnAbsentRankIsNoReading"},
	},
	saturation.SwitchITLRestartUnderName: {
		{"../saturation", "TestITLSettle_ANewReadyTimeUnderTheSameNameStartsTheSettle"},
	},
	saturation.SwitchITLIdleOnEvidence: {
		{"../saturation", "TestITLSettle_AScrapeThatReadNothingIsNotIdle"},
	},
	slo.SwitchITLRestartUnderName: {
		{"../slo", "TestSettle_ANewReadyTimeUnderTheSameNameStartsTheSettle"},
	},
	slo.SwitchITLIdleOnEvidence: {
		{"../slo", "TestSettle_AScrapeThatReadNothingIsNotIdle"},
	},
	saturation.SwitchBatchCapZeroReplica: {
		{"../saturation", "TestBatchCapZeroReplica_TheEstimateIsPricedAtTheDeclaredCap"},
		{"../saturation", "TestBatchCapZeroReplica_ADeclaredCapAbove256RaisesTheEstimate"},
		{"../saturation", "TestBatchCapZeroReplica_TheFlagsWinAndTheDefaultIsNamed"},
		{"../saturation", "TestBatchCapZeroReplica_TheSwitchPicksTheSource"},
		{"../saturation", "TestBatchCapZeroReplica_APrefillVariantKeepsTheFlagsOrTheDefault"},
		{"../saturation", "TestBatchCapZeroReplica_ALearnedCapIsNeverRead"},
	},
	saturation.SwitchITLPerToken: {
		{"../saturation", "TestITLPerToken_TheLineIsFittedPerAcceptedToken"},
		{"../saturation", "TestITLPerToken_AMissingCounterUnderSpeculativeFlagsWithholdsTheReading"},
		{"../saturation", "TestITLPerToken_AStepTimeLineIsNotLentToASpeculatingVariant"},
		{"../saturation", "TestITLPerToken_AStepTimeSnapshotIsNotRestoredForASpeculatingVariant"},
		{"../saturation", "TestITLPerToken_AnAcceptedCountAboveTheDraftLengthIsWithheld"},
		{"../saturation", "TestITLPerToken_AWithheldReadingIsLoggedOncePerChange"},
	},
	saturation.SwitchKVPerRequestOutputDispersion: {
		{"../saturation", "TestKVOutputDispersion_TheDerivedK2HoldsTheSpread"},
		{"../saturation", "TestKVOutputDispersion_TheDerivedMuFitsFewerSequences"},
		{"../saturation", "TestKVOutputDispersion_AZeroReplicaVariantIsPricedWithTheSpread"},
		{"../saturation", "TestKVOutputDispersion_AZeroReplicaEstimateIsRequestWeighted"},
	},
	saturation.SwitchBatchCapITLAdmission: {
		{"../saturation", "TestBatchCapReaders_TheITLWindowTakesAReplicaAtItsDeclaredCap"},
		{"../saturation", "TestBatchCapReaders_ALearnedCapIsNotAnITLCap"},
		{"../saturation", "TestBatchCapReaders_TheITLAdmissionSwitchPicksTheSource"},
		{"../saturation", "TestBatchCapReaders_ADeclaredCapAbove256"},
	},
	saturation.SwitchBatchCapDecodeView: {
		{"../saturation", "TestBatchCapReaders_APDDecodeAtItsDeclaredCapKeepsTheFullQueue"},
		{"../saturation", "TestBatchCapReaders_TheDecodeViewSwitchPicksTheSource"},
		{"../saturation", "TestBatchCapReaders_ALearnedCapIsNotADecodeViewCap"},
	},
	saturation.SwitchBatchCapDerivedMu: {
		{"../saturation", "TestBatchCapReaders_TheDerivedMuIsCappedAtTheDeclaredCap"},
		{"../saturation", "TestBatchCapReaders_TheDerivedMuSwitchPicksTheSource"},
		{"../saturation", "TestBatchCapReaders_ALearnedCapLowersTheDerivedMu"},
		{"../saturation", "TestBatchCapReaders_ADeclaredCapAbove256"},
	},
	slo.SwitchBatchCapAdmission: {
		{"../slo", "TestBatchCap_TheLineTakesAReplicaAtItsDeclaredCap"},
		{"../slo", "TestBatchCap_TheAdmissionSwitchPicksTheSource"},
	},
	slo.SwitchBatchCapPerRank: {
		{"../slo", "TestBatchCap_AReplicaIsPricedAtItsDeclaredCap"},
		{"../slo", "TestBatchCap_ThePerRankSwitchPicksTheSource"},
		{"../slo", "TestBatchCap_TheLogNamesThePricedCap"},
		{"../slo", "TestBatchCap_ADeclaredCapAbove256RaisesThePrice"},
	},
	saturation.SwitchIdleBand: {
		{"../saturation", "TestIdleBand_ARunStartsUnderTheLineAndEndsAtTheTop"},
		{"../saturation", "TestIdleBand_TheSwitchOffHoldsEveryReadingToTheLine"},
	},
	saturation.SwitchK2KeyBucketHeld: {
		{"../saturation", "TestK2KeyBucket_TheSmoothedLengthLeavesPastTheMargin"},
		{"../saturation", "TestK2KeyBucket_ASwapMovesItTheSameWayBothWays"},
		{"../saturation", "TestK2KeyBucket_OneReadingNeverMovesIt"},
		{"../saturation", "TestK2KeyBucket_APendingSwapHoldsTheBucket"},
		{"../saturation", "TestK2KeyBucket_AMovedKeyIsPricedFromTheBucketItLeft"},
		{"../saturation", "TestK2KeyBucket_TheSwitchPicksTheLength"},
	},
	saturation.SwitchMuKeyBucketHeld: {
		{"../saturation", "TestMuKeyBucket_TheSwitchPicksTheLength"},
		{"../saturation", "TestMuKeyBucket_TheKeysShareABucket"},
		{"../saturation", "TestMuKeyBucket_AMovedKeyIsCarriedLowerOnly"},
		{"../saturation", "TestMuKeyBucket_TheCarryPricesThroughAnalyze"},
	},
	saturation.SwitchMuSwapFreeze: {
		{"../saturation", "TestMuKeyBucket_APendingSwapFreezesTheWindow"},
		{"../saturation", "TestMuKeyBucket_APendingSwapLeavesPrefillWriting"},
	},
	saturation.SwitchMuMarginClamp: {
		{"../saturation", "TestMuKeyBucket_AMarginMoveNeverRaisesTheWindow"},
		{"../saturation", "TestMuKeyBucket_TheClampWritesNothingToAnEmptyWindow"},
	},
	saturation.SwitchK2ReadsSettle: {
		{"../saturation", "TestSettleView_TheTrackerSwitchMovesTheAbsenceRule"},
		{"../saturation", "TestSettleView_TheTrackerSwitchKeepsTheSettleThroughAZeroReadyTime"},
	},
	saturation.SwitchMuRepeatIsUse: {
		{"../saturation", "TestMuRepeat_IsUseNotAWrite"},
		{"../saturation", "TestMuRepeat_AFrozenSeriesLetsTheEpisodeEnd"},
		{"../saturation", "TestMuRepeat_OverDerivedDoesNotKeepTheMeasurementFresh"},
	},
	saturation.SwitchMuUnknownAgeSafe: {
		{"../saturation", "TestMuUnknownAge_UnderDerivedKeepsTheLowHold"},
		{"../saturation", "TestMuUnknownAge_NoTimeAtAllIsHeld"},
	},
	saturation.SwitchBatchCapDeclared: {
		{"../saturation", "TestBatchCapSwitch_DeclaredOffPricesTheDefault"},
	},
	saturation.SwitchBatchCapLearned: {
		{"../saturation", "TestBatchCapSwitch_LearnedOffLearnsNothing"},
		{"../saturation", "TestBatchCap_SwitchesOffReproduceTheIssue"},
	},
	// ev-shindin/llm-scaling-manager#526: the first runs the switch on and off and asserts both, at the
	// measured rate noise; the second states the reaction time either way.
	saturation.SwitchMuLatchReadsSmoothedRatio: {
		{"../saturation", "TestMuLatchBand_OneChangePerExcursionAtTheMeasuredNoise"},
		{"../saturation", "TestMuLatchBand_AStaleStepLatchesWithinTheStatedTime"},
		{"../saturation", "TestMuLatchBand_ARatioSmoothedWhileFreshLatchesWhenStale"},
	},
	// Issue #55: each runs the switch on and off and asserts both, at the
	// measured rate noise, and on a fill.
	saturation.SwitchMuRereadTakesLatest: {
		{"../saturation", "TestRereadFold_TheBiasAtTheMeasuredNoise"},
		{"../saturation", "TestRereadFold_TheCasesFailWithTheSwitchOff"},
		{"../saturation", "TestRereadFold_AFillKeepsTheFullestWindow"},
		{"../saturation", "TestRereadFold_AnExitKeepsTheLastSaturatedReading"},
	},
	saturation.SwitchMuLatchRestoresSafe: {
		{"../saturation", "TestMuLatch_ARestoredMeasurementOverDerivedComesBackLatched"},
		{"../saturation", "TestMuLatch_TheRestoredLatchIsKnownAfterItsFirstChoice"},
		{"../saturation", "TestMuLatch_AWindowRestoredAfterARefusedReadingComesBackLatched"},
		{"../saturation", "TestMuLatch_AWindowBroughtBackFromTheStashComesBackLatched"},
		{"../saturation", "TestMuLatch_AWindowRestoredAsAPriorAfterARefusedReadingComesBackLatched"},
	},
	// Learner PR 5b's start guard on distinct Pods across a run: each runs
	// the switch on and fails with it off; (a) to (d) and the lines' also
	// run it off and assert the parent's figure.
	saturation.SwitchStartConfirmsByDistinctPod: {
		{"../saturation", "TestStartConfirm_OnePodRepeatingNeverOpensTheGuard"},
		{"../saturation", "TestStartConfirm_AOneReplicaVariantLearnsASlowerImage"},
		{"../saturation", "TestStartConfirm_ARestoredEstimateIsCorrectedByRollouts"},
		{"../saturation", "TestStartConfirm_TwoSteadyPodsAndALaterThirdOpenIt"},
		{"../saturation", "TestStartConfirm_ALargeStepReachesTheNewLevel"},
		{"../saturation", "TestStartConfirm_TheMedianIgnoresABlipInTheRun"},
		{"../saturation", "TestStartConfirm_ARunPodBackInRangeLeavesTheRunOpen"},
		{"../saturation", "TestStartConfirm_TheLinesCountDistinctPods"},
		{"../saturation", "TestStartConfirm_TheMedianOfTheRun"},
		{"../saturation", "TestStartConfirm_ARestartDropsTheRun"},
		{"../saturation", "TestStartConfirm_ThroughAnalyze"},
	},
	// Issue ev-shindin/llm-scaling-manager#467's slo switch: each runs it on and off through the line's
	// pricing (priceVariant) and asserts both (off, the line through the
	// default B, which meets the target above the truth's fill).
	slo.SwitchITLOneSidedAtCap: {
		{"../slo", "TestOneSided_TheBiasTableAtTheTarget"},
		{"../slo", "TestOneSided_TheHeldSlopeKeepsThePriceAndEndsWithTheHold"},
		{"../slo", "TestOneSided_TheSwitchPicksTheLine"},
	},
	// Learner PR 5d's first sight through a restart: no committed recording
	// holds a settle.Restore event, so no golden moves. The settle tests run
	// the tracker on and off; the saturation ones are the design's negative
	// control and the line's wait, each asserted on and off.
	settle.SwitchFirstSightRestored: {
		{"../../../signals/settle", "TestFirstSightSwitch_OffIsTheParent"},
		{"../saturation", "TestFirstSight_ARestartWithTheSnapshotDoesNotWait"},
		{"../saturation", "TestFirstSight_TheITLLineDoesNotWaitAgain"},
		{"../saturation", "TestFirstSight_TheLearnerStartLine"},
	},
	// Learner PR 5c's seed as the prior: each runs the switch on and off
	// and asserts both (the floor projects over the seed and share pacing
	// reads it on; nothing is projected off).
	saturation.SwitchStartReadsSeed: {
		{"../saturation", "TestStartSeed_AnUnmeasuredSeededVariantIsSizedAtTheSeed"},
		{"../saturation", "TestStartSeed_ThroughAnalyzeTheFloorProjectsOverTheSeed"},
		{"../saturation", "TestStartBlend_OffTheFirstSampleIsTheEstimate"},
		{"../saturation", "TestStartBlend_TheMeasuredLineNamesTheBlend"},
		{"../saturation", "TestStartSeed_TheGaugeNamesTheSource"},
	},
	// Issue ev-shindin/llm-scaling-manager#520: each runs the switch on and off and asserts both.
	saturation.SwitchQueuePricedAsDrain: {
		{"../saturation", "TestQueueDrain_BeforeTwoReadingsPricesTheQueueAsDrain"},
		{"../saturation", "TestQueueDrain_TheHaircutHoldsUntilTheOrderLands"},
		{"../saturation", "TestQueueDrain_StartProbesOnAndOff"},
		// PR ev-shindin/llm-scaling-manager#533's review: each runs the switch on and off.
		{"../saturation", "TestQueueDrain_ANonFiniteLambdaPricesNothing"},
		{"../saturation", "TestQueueDrain_AHoldEndsWithAReplicaThatNeverLands"},
		{"../saturation", "TestQueueDrain_StartingReplicasEarnNoCredit"},
		{"../saturation", "TestThroughputFloor_AGrowingQueueIsPricedAtTheTrueArrivals"},
	},
}

// Every switch the saturation and slo hooks accept has a row: this PR's, or
// an earlier PR's seam still in the code. A seam with no row is a switch no
// run drives.
func TestGoldens_EverySwitchHasARow(t *testing.T) {
	names := append(append(saturation.ReplaySwitchNames(), slo.ReplaySwitchNames()...), throughput.ReplaySwitchNames()...)
	names = append(names, settle.ReplaySwitchNames()...)
	for _, name := range names {
		_, mine := replaySwitches[name]
		_, earlier := earlierSeams[name]
		require.True(t, mine || earlier, "%s is accepted by SetSwitchesForReplay and is in neither replaySwitches nor earlierSeams", name)
	}
	for name := range mergedRows() {
		require.Contains(t, names, name, "%s's seam is gone: delete its row", name)
	}
}

// heldTest is a test function, and the package directory that declares it.
type heldTest struct{ dir, name string }

// A switch that names no golden output names the unit tests that hold it,
// and they exist.
func TestGoldens_ASwitchNoGoldenMovesIsHeldByItsTests(t *testing.T) {
	for name, outs := range mergedRows() {
		if len(outs) > 0 {
			continue
		}
		tests := heldBy[name]
		require.NotEmpty(t, tests, "%s moves no golden: name the unit tests that hold it in heldBy", name)
		for _, h := range tests {
			files, err := filepath.Glob(filepath.Join(h.dir, "*_test.go"))
			require.NoError(t, err)
			found := false
			for _, f := range files {
				b, err := os.ReadFile(f)
				require.NoError(t, err)
				if strings.Contains(string(b), "func "+h.name+"(t *testing.T)") {
					found = true
					break
				}
			}
			require.True(t, found, "%s is held by %s, which %s does not declare", name, h.name, h.dir)
		}
	}
}

// mergedRows is replaySwitches and earlierSeams together (mergeRows).
func mergedRows() map[string][]string {
	return mergeRows(replaySwitches, earlierSeams)
}

// mergeRows is mine and earlier together, on a copy; a name in both is a
// switch with two rows, this PR's and an earlier one's, and panics, as
// withSeams does: the row it kept would decide which outputs the switch may
// move.
func mergeRows(mine, earlier map[string][]string) map[string][]string {
	return withSeams(maps.Clone(mine), maps.Clone(earlier))
}

// A switch in both replaySwitches and earlierSeams panics, and the tables
// as they stand do not.
func TestGoldens_ASwitchWithTwoRowsPanics(t *testing.T) {
	require.Panics(t, func() { mergeRows(map[string][]string{"x": nil}, map[string][]string{"x": nil}) })
	require.NotPanics(t, func() { mergedRows() })
}

// k2DerivedWindowMoves is the outputs SwitchK2DerivedWindowMedian alone
// moves from all off. Since the lower-of rule (b56dea4b) the window prices
// below a replica's own reading only while k2 rises past its median. Since
// the rule is taken over the variant's readings, after the median, a reading
// that falls back into readings the fall window already holds is priced at
// the median: ols-sweep-slo and throughput-sweep, whose derived k2 dips
// below its cap and back, move again, and so do ttft-open-loop-long's
// results.
var k2DerivedWindowMoves = []string{
	"ols-sweep-slo/composite-results.csv", "ols-sweep-slo/composite-roles.csv",
	"ols-sweep-slo/composite-variants.csv", "ols-sweep-slo/results.csv", "ols-sweep-slo/store-records.csv",
	"ols-sweep-slo/variant-capacities.csv", "ols-sweep-slo/warm-pool-pressure.csv",
	"throughput-sweep/composite-results.csv", "throughput-sweep/composite-roles.csv",
	"throughput-sweep/composite-variants.csv", "throughput-sweep/results.csv", "throughput-sweep/store-records.csv",
	"throughput-sweep/variant-capacities.csv", "throughput-sweep/warm-pool-pressure.csv",
	"ttft-open-loop-long/results.csv",
	"ols-sweep-slo-restart/composite-results.csv", "ols-sweep-slo-restart/composite-roles.csv",
	"ols-sweep-slo-restart/composite-variants.csv", "ols-sweep-slo-restart/results.csv",
	"ols-sweep-slo-restart/store-records.csv", "ols-sweep-slo-restart/variant-capacities.csv",
	"ols-sweep-slo-restart/warm-pool-pressure.csv",
	"ols-sweep/composite-results.csv", "ols-sweep/composite-roles.csv", "ols-sweep/composite-variants.csv",
	"ols-sweep/results.csv", "ols-sweep/store-records.csv", "ols-sweep/variant-capacities.csv",
	"ols-sweep/warm-pool-pressure.csv", "pd-restart/composite-results.csv", "pd-restart/composite-roles.csv",
	"pd-restart/composite-variants.csv", "pd-restart/store-records.csv", "pd-restart/variant-capacities.csv",
	"pd-restart/warm-pool-pressure.csv", "throughput-sweep-restart/composite-results.csv",
	"throughput-sweep-restart/composite-roles.csv", "throughput-sweep-restart/composite-variants.csv",
	"throughput-sweep-restart/results.csv", "throughput-sweep-restart/store-records.csv",
	"throughput-sweep-restart/variant-capacities.csv", "throughput-sweep-restart/warm-pool-pressure.csv",
	"ttft-open-loop-long/composite-results.csv", "ttft-open-loop-long/composite-roles.csv",
	"ttft-open-loop-long/composite-variants.csv",
	"ttft-open-loop-long/store-records.csv", "ttft-open-loop-long/variant-capacities.csv",
	"ttft-open-loop-short/composite-results.csv", "ttft-open-loop-short/composite-roles.csv",
	"ttft-open-loop-short/composite-variants.csv", "ttft-open-loop-short/results.csv",
	"ttft-open-loop-short/store-records.csv", "ttft-open-loop-short/variant-capacities.csv",
	"ttft-open-loop-short/warm-pool-pressure.csv", "ttft-saturated/composite-results.csv",
	"ttft-saturated/composite-roles.csv", "ttft-saturated/composite-variants.csv", "ttft-saturated/results.csv",
	"ttft-saturated/store-records.csv", "ttft-saturated/variant-capacities.csv", "ttft-saturated/warm-pool-pressure.csv",
	"ttft-staircase-a-off/composite-results.csv", "ttft-staircase-a-off/composite-roles.csv",
	"ttft-staircase-a-off/composite-variants.csv", "ttft-staircase-a-off/store-records.csv",
	"ttft-staircase-a-off/variant-capacities.csv", "ttft-staircase-a-off/warm-pool-pressure.csv",
	"ttft-staircase-b-off/composite-results.csv", "ttft-staircase-b-off/composite-roles.csv",
	"ttft-staircase-b-off/composite-variants.csv", "ttft-staircase-b-off/results.csv",
	"ttft-staircase-b-off/store-records.csv", "ttft-staircase-b-off/variant-capacities.csv",
}

// switchBase is the sha256 of each output a switch of this PR names, as the
// base commit's goldens hold it (main at 891c071c4, learner PR 4b-2 merged;
// the same bytes as at 1c9a34fe8, since 4b-2 moved none). It also holds the
// base digests of the outputs a throughput switch could move that the
// expectation does not name, so the measured rows need no new lookup.
//
// Every composite-variants.csv digest is the all-off replay's after
// fix/sizing-audit-planner-labels gave each composite variant its
// Contributors, the analyzers that sized it, with no switch: each is the
// earlier digest's file with that field added to every row, and nothing
// else.
var switchBase = withDigests(staircaseBase, map[string]string{
	// slo.SwitchSLOSizes' outputs no other switch names, at the base, where
	// the slo analyzer only observed: no composite held or released there.
	"ols-sweep-slo-restart/composite-holds.csv":   "978e82e489d5db3ec72a436b754ef9fa57eb72f3363ced51f41630f5ebfe84ad",
	"ols-sweep-slo-restart/composite-release.csv": "978e82e489d5db3ec72a436b754ef9fa57eb72f3363ced51f41630f5ebfe84ad",
	"ols-sweep-slo/composite-holds.csv":           "978e82e489d5db3ec72a436b754ef9fa57eb72f3363ced51f41630f5ebfe84ad",
	"ols-sweep-slo/composite-release.csv":         "978e82e489d5db3ec72a436b754ef9fa57eb72f3363ced51f41630f5ebfe84ad",
	// The windowed derived k2's outputs that no other switch names, at the
	// base: feat/k2-smooth-and-recipe-mean-kv 17ca91a3, where it was off
	// from the constructor.
	"ols-sweep-slo-restart/store-records.csv":    "7bdaf751f9de5ecfa1ce3387ddde48e0c1a24b454bd09e3ded468ab11e0d1587",
	"ols-sweep-slo/store-records.csv":            "4ce217f3ba5cee32e69dfa77de0b9857f430be022cb51614d007d01413591ac6",
	"ols-sweep/store-records.csv":                "a51a2495c09631dff657fa8bbf5b544c7738d04b4eee96331fbb1a6e29025821",
	"throughput-sweep-restart/store-records.csv": "45c221f7b5cd1d269740fad5de7b81e3cfd9839ce0e5eafc7b11f368bf510926",
	"throughput-sweep/store-records.csv":         "9c9eb3a63ef11159a29fb68f0a80343bb4a290ba0b7ae7410079a2c6ffe28eac",
	"ttft-staircase-a-off/store-records.csv":     "c4f1f8d2f0b9321156b9341d7028a3aa78aec170fb9811f5ee5134144e3495a2",
	"ttft-staircase-b-off/store-records.csv":     "22acfbb98514297b0c767d036dfddd55bec9ef02c9ecef7480c9315b8ffcfd94",
	// llm-d-incubation/llm-d-scaling-manager#201's budget switch, at main
	// 22745c3, where it was off from the constructor.
	"ttft-open-loop-long/store-records.csv":  "898a6947e053f7f89eeb8a944ea43ecd7ff1d38250763f576efe42c847a076df",
	"ttft-open-loop-short/store-records.csv": "8a16f127a4de2ab2c877c39fae242c2e1bd25c2c71b6b5702cb449c40a88eed0",
	"ttft-saturated/store-records.csv":       "79ba58cb43e4653b9c2f02ec09ca29f27319921f69ff3be79d83984748f82e54",

	// mu-paths' variant-capacities and learned-state below are the all-off
	// replay of the recording taken again for
	// llm-d-incubation/llm-d-scaling-manager#188 (kvAboveContextMoves).
	// Its results digest is that replay's too, though no row here names
	// that output.

	"acceptance/results.csv":            "7aef7e7391f761fe984f89720d61b0583048b330989c449098dce8ec2d285981",
	"acceptance/variant-capacities.csv": "47ad82ad3c017924b6cc5398d9578ddd28ab95fdc547adcec6decb69abcc91b3",
	"engine/composite-holds.csv":        "ce02c822639f90959858c2ddc1e4681dc5b65d281a13d033520cfaa9945d3e0c",
	"engine/composite-release.csv":      "f796638c7d8c1f0544cd3ab0d9850a206a470b166cad3b2318ea323f4ed03eaf",
	"engine/composite-variants.csv":     "24dc56fd092f8765e0e722fa611dfcdb2b16453708bf43167f44fb385866ae01",
	"engine/results.csv":                "fdef165cd21f47deb81d73870af4953c05d9c303180975e713e39e4a138845e9",
	"engine/variant-capacities.csv":     "bded174c24f569874299866fb541e7f4ac4cc72294adbaf8e626f1e9ea06712f",
	"mu-paths/results.csv":              "91a410e98c0de050c229df70a3339988b1ac208353a7f710ec1dd4bb4d13c586",
	"mu-paths/variant-capacities.csv":   "909488d5913a0ad5a62375837dbe36873cb80a22ff27adacc29b715b5701c79a",

	// Issue ev-shindin/llm-scaling-manager#467's saturation switch, as main holds them at 602054e98.
	// The results and variant-capacities digests are the all-off replay's
	// once a cycle with no resident KV reading prices the last one held
	// (saturation/prefix_cache_kv.go withHeldResidentKV, a fix with no
	// switch); lines.csv does not move.
	"e1/lines.csv":                    "d2691a9743301a74e2fdff1b301d2e7f5349edf987604ecadc52a8bddc44fd58",
	"e1/results.csv":                  "5e785625236fdc432ad193db1b88245bd9faa1326eedb8dbc1ac51ac40c11977",
	"e1/variant-capacities.csv":       "e684f1b295a27bcfc11413a37941653914fea1dceaf760e9ac7a9aff45e21865",
	"e1-tuned/lines.csv":              "eadedb4b3076f0c9ce1d998f6719004c26bf790155fe7bd5c390a85a959f507e",
	"e1-tuned/results.csv":            "efc0643ff8508090f606d2a0ce07701426b4f56ffa16c44c28a6d0d50abc7c61",
	"e1-tuned/variant-capacities.csv": "ef0e5b0037325eb474dd7866264b4dcc468ae976f3be25c9b9866b293e11ad91",

	// Learner PR 5c's outputs (SwitchStartBlendsFirstSamples), at main
	// 602054e98, 5b merged. e1-tuned/results.csv is ev-shindin/llm-scaling-manager#467's row above, the same digest.
	// The three learned-state digests are the all-off replay's after the
	// decode windows went into the export with no switch
	// (LearnedState.PriorWindows, saturation/step_share_pool.go). The same
	// change adds a PriorWindows row to every export of the committed
	// goldens and changes no other row.
	"acceptance/learned-state.csv":                "47e678ffeadef5b54c1dc7851d0d354ce3f8d815c22b7a69ac6becd89e601654",
	"engine/learned-state.csv":                    "133d4ceda6a337f4c1c2e443b92d4a4693d05126cda0dbcbf0a385677a854f8e",
	"mu-paths/learned-state.csv":                  "afb7f6df0aef95ef3ceebe72be4fa019ce0f806ec5b7cab3f8176a8c66dab92e",
	"ols-sweep/composite-results.csv":             "d8a462aaa27a4c08077f8974172dd140d11a5ed2d675b932c632659d752db432",
	"ols-sweep/results.csv":                       "06edf09352f73434d7a519884cccd872f8a68152d83b7b926b78c937052482a5",
	"ols-sweep-slo/composite-results.csv":         "e7fbf20c0e73f463cb6c772129a2b97ed5664dc77103abef83a9b550ba660ce1",
	"ols-sweep-slo/results.csv":                   "5929aa0e195a10310472e0849337e1457f91814c1b8366efe542ea161986291c",
	"ols-sweep-slo-restart/composite-results.csv": "4ee9847180ddc44dfdefe11699931a5b0a224fa51cab950ed39c29937c3f5b75",
	"ols-sweep-slo-restart/results.csv":           "49a51c8b1bdbcbfd2401b05b383113727ec51384867dfa49c31e17349d60ae47",
	"pd-restart/composite-results.csv":            "7cd3bf0237b97c5ec7ec2a26e4c096701275ca79d622ad064c1ce06e3734b3f2",
	"pd-restart/results.csv":                      "1f7f9e64e4fa1cb7aa467e70358fd74778c45045f7f5460791bd5861e9234637",

	// llm-d-incubation/llm-d-scaling-manager#169 item 1's lines.csv outputs
	// no other switch names, at main 051086c, where it was off from the
	// constructor.
	"pd-restart/lines.csv":           "978e82e489d5db3ec72a436b754ef9fa57eb72f3363ced51f41630f5ebfe84ad",
	"ttft-staircase-b-off/lines.csv": "b7daf594ce9cbedbf413ed4169ec1ca5c26f1b17ad4742719053ff003baff923",
	"ttft-staircase-c-on/lines.csv":  "c3c81e8a3fd0e144020f407286eb4cbc43859fd386bf2ed1804410d6666ce1dc",
	"ttft-three-pods/lines.csv":      "c631b79aade5b2c83e32c35424637b82bf8add7b12bc7039721dca798c3076af",

	// ttft-saturated as ev-shindin/llm-scaling-manager#482 added it, before 5c (1ffdb6ad8).
	"ttft-saturated/composite-results.csv": "a94dd5a36fea549888a525795b152e7199969f46319e25d95bf2f5c8211688bd",
	"ttft-saturated/results.csv":           "4c1da5e9d1ecb5f7c084703c99c1907811de56e7974fc62b6d96ec965f05b7d7",

	// S1's outputs (slo.SwitchTTFTPrice), at main 59772fce2.
	"ols-sweep-slo/slo-published.csv":         "24b0954e3b5811850a2fcc460cf46b7790d478081cb9bee49db1e38847bb3446",
	"ols-sweep-slo-restart/slo-published.csv": "e9b48abe22e4d484e861290c5f417edb5f28b652ceeb21c89d8aaeb2dd516008",

	// ev-shindin/llm-scaling-manager#495's slow-pod outputs not named above, at main 2f02cdbbe, the same
	// bytes as the all-off replay.
	"start-seed-restart-2/composite-results.csv":  "f480bd7e4261f38c4bdeef64fb03b0162dd85c42c56b00a4d3bc51b014f13247",
	"start-seed-restart-2/results.csv":            "fb1768ede3cb1665c71f5574054132c4e7cbe1086833cfbaa10bff676203bfe0",
	"start-seed-restart-2/variant-capacities.csv": "adaec2e4376b0aa6b6b769a71cf3b01d1085dbe72b90ab3718e6bb0a345d33d0",
	"ttft-staircase-b-off/composite-roles.csv":    "39aa1d59563b2e138667ac5f7e1e7c76f879faf13322bf4aceb32bebd0bde905",
	"ttft-staircase-b-off/variant-capacities.csv": "2d65b800d14aee4a8f9a8c12c86dfba2157292ef04e0400dc45771d6779b8ff9",

	// The start-seed goldens have no base commit: each digest is the output
	// replayed with every switch of replaySwitches off, at 59772fce2.
	"start-seed/composite-results.csv":       "2c3b9c87e8540ac2281582ac49f0d740458109bca6c2f63f4b30c319fb4543dd",
	"start-seed/learned-state.csv":           "860fbdbd8559d29d4caf900c85802657bbacd811bf816175ae21c6d574f06346",
	"start-seed/results.csv":                 "84c0d2fee77414c2816bb49818aa0466ddbc51501e29dbc621430c7b21bb7265",
	"start-seed-restart/learned-state.csv":   "ae524f09cd431c1bd754cc903d0870d0d32e9b9b39b9a2a2999595e4cf7c4eb4",
	"start-seed-restart-2/learned-state.csv": "099f2c638296ba7f62820ed86fbfdcaf30dfcfc1e6d069bbc8b80080414a835d",

	// start-restored has no base commit either: every switch of
	// replaySwitches off, at 9c7aa470c.
	"start-restored/composite-results.csv": "9838f3fcbd4a6d6f1aa2786eb7c24ba97c1da456d976903eb9307c7f363eab9e",
	"start-restored/learned-state.csv":     "7bcb943f4f131f080ab70e27571c1dcffaad974d840ddb11954f9ef79d88afee",
	"start-restored/results.csv":           "6b7a8e062c42203b92eff8e2a1738a98aafb91c69a29c229dbcbfd3b5821cc0d",
	// The throughput-sweep goldens, replayed with this PR's switches all off.
	// composite-release and variant-capacities here, and
	// mu-paths/variant-capacities.csv above, are read with the throughput
	// supply held to the stated batch cap: a fix with no switch, so it moves
	// them with every switch off too.
	"throughput-sweep-restart/composite-holds.csv":    "e753e8d995badf84c780c9ae9e7f077ef0a6e0d738a1b6e46d330d10964d9092",
	"throughput-sweep-restart/composite-release.csv":  "8c280fc7b72adf8312c8ab9d1db615eba738ff93d692d61149da54c4d46fe158",
	"throughput-sweep-restart/composite-results.csv":  "16c8a61ca02f5a3778ad229b050c859e2890b3defeb148b3b7fa183025dfbd80",
	"throughput-sweep-restart/composite-roles.csv":    "59600bea0bc8d602c87e06e7578bcf9c5d24b6ee25eb160dd37c4662518e7e45",
	"throughput-sweep-restart/composite-variants.csv": "5bd805cc4f62504e2a1816d0ce507540109b36b7ced12d7566d6c97268ebbd01",
	"throughput-sweep-restart/results.csv":            "c76fd421028227104c9f50de695dc8fdda959958c2547b1919827157269153cf",
	"throughput-sweep-restart/variant-capacities.csv": "e03fd0ad2f1aefd7a9a19d7506fba8aff7ba563d76d089c503d60f11b5fda244",
	"throughput-sweep/composite-results.csv":          "dde3434231c8217840247e6b379be47cd730063d362a8d2d6eb93a926b48c68a",
	"throughput-sweep/results.csv":                    "95273482cb748258383bb0dfb1c1f8001eb6dcd3cc1248d62b7d840cef60f241",

	// Issue ev-shindin/llm-scaling-manager#495's outputs, replayed with every switch of replaySwitches off,
	// at main f7130a9cb.
	"ols-sweep-slo-restart/composite-roles.csv":       "19ca7b5ed5edb46e8d77b26cc5fc2b25d3f332f4e4e1ee9a99b8da5540760bb7",
	"ols-sweep-slo-restart/composite-variants.csv":    "6777258c254712d7b88d864e6945d53643ebf5675622f3d068bd52bd0f319459",
	"ols-sweep-slo-restart/lines.csv":                 "d57bac14f3570627b940a4aebb2bad673ae1a7f2dcd6a68f5ff6832cb394b9f1",
	"ols-sweep-slo-restart/variant-capacities.csv":    "7859ce9a4526b5e6558d4b4e7094b205027d6e9c72ef81f57aaddedb632b1872",
	"ols-sweep-slo-restart/warm-pool-pressure.csv":    "b50942466953102df51e05ca2f94367ba7c952a49bfe9a766157019b7c63b67c",
	"ols-sweep-slo/composite-roles.csv":               "a6e3878b9c4df4237965025a5d81fe8e65b5876fd93f82d5ee248a3284eccf9d",
	"ols-sweep-slo/lines.csv":                         "657312612417a55b2313c3758380ebeec849e3ed2a0be0d98e136f5722e39da6",
	"ols-sweep-slo/variant-capacities.csv":            "6931d17981035b609cdd0a26d5e1dceb3fe4d3aa786d5485c80b1f1e07026831",
	"ols-sweep/composite-roles.csv":                   "c29583bd2858bbcdf67deb0df87ef4c13b86a54a98c13f1d24dcb7b8b7925983",
	"ols-sweep/lines.csv":                             "38457d55462d53de7665a0a2c70136020e4da6baeaa4bf7830d4da8f3ab370e9",
	"ols-sweep/variant-capacities.csv":                "c5b622c36980999cfa1558042a63a7f0b44f4f61372e80347f4e1ae01dc8797d",
	"throughput-sweep-restart/lines.csv":              "88c5c372c11f2b6e92a37cfa05a54ee2ed80c7d91eb8bc1647214cfc7776f657",
	"throughput-sweep-restart/warm-pool-pressure.csv": "dc95671008d49554221c2e34bad5819ee76b02511c1f4df914be429f51a547f2",
	"throughput-sweep/composite-release.csv":          "22aeac7a7c690134aae83be69045ddcd6a4c77bcd7cc8abef5b21c91fa2bfe7c",
	"throughput-sweep/composite-roles.csv":            "93a2acd663fd77b8635a5a8a13c363761fd27aa06ddebe3d7c101b3e9e03c635",
	"throughput-sweep/composite-variants.csv":         "f0fb819f16b47c6a483c50ab3a25da5d86bc81bc46d693440f8cff3387d27e5a",
	"throughput-sweep/lines.csv":                      "f55781cb4b727f97f56ab8e1611213f0e92f4c11f76a816323877d1ff101e834",
	"throughput-sweep/variant-capacities.csv":         "4dddae1473f723feaeabe6ce16b5cc8e3cce8e188df255a08ab1ba2a5808db3e",
	"throughput-sweep/warm-pool-pressure.csv":         "87ea51257f009bbc7fc85aefda7bd014568a94ccdc29093596a4083b455e979b",
	// Issue ev-shindin/llm-scaling-manager#495's staircase outputs, every switch of replaySwitches off, at bef629924;
	// composite-results.csv and results.csv with RoleTTFTHold added since (staircaseBase).
	"ttft-staircase-b-on/composite-results.csv":  "018dcee9f17e6e1139f96713ca36d99dc7b772ce0f8d3aef763d75a8bbe10f1f",
	"ttft-staircase-b-on/composite-roles.csv":    "c0999d6fc719769dd88a3fc937fdc5c2d2961d24ccedafaadc24fa068cb4b130",
	"ttft-staircase-b-on/lines.csv":              "38728de29b3e63458dfdb0c7293dfeef385402fb353ce28cd88df33ba232d22d",
	"ttft-staircase-b-on/results.csv":            "36726ee646dbdac125782d1729d0068acd7dbb973a3d1862bcef099949655adc",
	"ttft-staircase-b-on/variant-capacities.csv": "09678501f4e7741c4f861742e8a06d04345acf50bf5bb3dd68a8c57e332ee08a",

	// ev-shindin/llm-scaling-manager#495's floor-raises-variants outputs not named above, at main
	// 01049df61: no other switch of replaySwitches moves them, so all off is
	// the committed golden.
	"ols-sweep-slo/composite-variants.csv":        "d50fa40d36e7131dbbabae6c7e1a3554f13515db920e7698821767b01374fae0",
	"ols-sweep-slo/warm-pool-pressure.csv":        "78a110a8111a300386c666c3b0a870638cd2bb2953f6682d0e28375da8f654b6",
	"ols-sweep/composite-variants.csv":            "ca335d94a94117f82b0f9b808c7fc1b25c6bb7f2947b064195569b0753c9cc4d",
	"ols-sweep/warm-pool-pressure.csv":            "c8ccafc83dac49c19f6dd30c22369fda2f12fc8a48dc2435729e0e9304cbc52a",
	"pd-restart/composite-variants.csv":           "fec32b268bbae7b21c644afd07750101d0ab89ae5e9ee63c3c963c32a1f1b369",
	"pd-restart/variant-capacities.csv":           "f09dacf3f464643a688dea5b6fb57b7834e59477319d7d6de7e107908f06faf1",
	"pd-restart/warm-pool-pressure.csv":           "1a7b144dcae1121ea79eefc28932afcd101191c54bc6c05ace5af390ddd2b764",
	"ttft-saturated/composite-variants.csv":       "b56cba891b9ffefa5aa90e2b024f38daedce3478920029bd87658374632a4b5a",
	"ttft-saturated/variant-capacities.csv":       "7dec1b8fd2a4f2e3d01a76bb772b34220349ab1697fc0bfe8f02ca1bd679b073",
	"ttft-saturated/warm-pool-pressure.csv":       "898b79cde97f32f60d385ae95f8232b5b92a714f4bb9d2ddb259ccbd53982044",
	"ttft-staircase-b-off/composite-variants.csv": "3315e7d164d7fa814f3ecb7c1456181a0c3bd1b908f15fc11ecb245fa06e6886",
	"ttft-staircase-b-off/warm-pool-pressure.csv": "20ac4d5726282b31d120ae70e5cfb61cc859bff7bd47f1cd4a3b32d1f8a8514e",
	"ttft-staircase-b-on/composite-variants.csv":  "602b27dbbb662353187c4de2edb5ae15c103d88314ae329eadc5aecac66f996f",
	"ttft-staircase-b-on/warm-pool-pressure.csv":  "c2e562c85ef1a1034b7416d2d7f0c0b534eb13f28b0f462e1c83d53ef84199f1",
	"ttft-staircase-c-on/composite-variants.csv":  "7182331e1a361c0ff9b97341498319a5bbf6c6cca7574b592c59b73b44316204",
	"ttft-staircase-c-on/variant-capacities.csv":  "7b7215a3a7d468422e820879c2000a94d04277f77f9f0f04130df50cb888f683",
	"ttft-staircase-c-on/warm-pool-pressure.csv":  "445735e179267b0b75afacacbb115637c569ac74a15dc5eca42aaaba28abe2a7",
	"ttft-three-pods/composite-variants.csv":      "5c82ce35bdc61fce11da94f2ef28a4f3de759c850e6f51623b8420719aebc171",
	"ttft-three-pods/variant-capacities.csv":      "7d68c9e1678b68410d5bf6a0915a37203e12ef265a14a0d742c5bb4dff78cf0a",
	"ttft-three-pods/warm-pool-pressure.csv":      "56504bb5742a691393ebb6b33642a5d29fb3518f2bc70588376baee370a90fb4",
	// Issue ev-shindin/llm-scaling-manager#520's outputs no earlier switch names, as main holds them at
	// 98ac6fc22.
	"start-seed-restart/composite-results.csv": "fdd5b5d08bd3a1f00808059dd69ace8f2ea4663b8fb4644954466457201ad479",
	"start-seed-restart/results.csv":           "bb9aa0f3e3c65b6238d347078e77f676b0177fa5cd4c1eff7f655a51c1810704",
	"ttft-staircase-c-on/composite-roles.csv":  "44e0041034ff19752af38d25962b7ee8fe4c4f3fe647a597472fcac1e75e4633",

	// ev-shindin/llm-scaling-manager#392's joined-clock outputs not named above, at main 39551b9be: no
	// other switch of replaySwitches moves them, so all off is main's golden.
	// pd-restart/composite-roles.csv is ev-shindin/llm-scaling-manager#520's too, at the same digest.
	"pd-restart/composite-roles.csv": "b6629b4b25d4b0d8d20246ec2319ce6e6c596482def6d1fe7634977798918e07",
	"pd-restart/store-records.csv":   "5f97bd429a7f97b77ea04146f204c2a310c2bd7f8decf32b993db398e99edd46",

	// llm-d-incubation/llm-d-scaling-manager#54's output no earlier switch
	// names, as main holds it at 17c3970; issue #55's too.
	"ttft-saturated/composite-roles.csv": "b66979a9a955650878efd5c410dbdd4cddc08638e1fd58d310c4bb67d29b78d3",
	// Issue #55's other outputs no earlier switch names, as main holds them
	// at 17c3970.
	"start-restored/variant-capacities.csv":     "60110dafe6b3cfabbfff6e77817d6f20a08a437f55c860cc6995a96f4e3f4571",
	"start-seed-restart/variant-capacities.csv": "a51d5988cc6f7cd34659fca3d492dc53727bbd73c34916a46b30a0127cb78a09",
	"start-seed/variant-capacities.csv":         "6a99f3797ea08c447a5eb25933c93607f073b7adf819b9188cced35bde1eb3ce",

	// llm-d-incubation/llm-d-scaling-manager#97's outputs no earlier switch
	// names, as main holds them at e83f33477.
	"engine/composite-results.csv":                "f7233378ea38340c09d645e9e092bddf7a1d572b08d49c756af732ad2a2d972b",
	"engine/composite-roles.csv":                  "b845ffd3ff9c44ad1d49336b9e8beb82f7c1a3d3c14104c9244f7ff083c0cc27",
	"engine/warm-pool-pressure.csv":               "b21d22185b8cf0edf619b520e4c99492cf290f1d53d9dc33958e2d54ac321db1",
	"ttft-open-loop-long/composite-results.csv":   "15d527988a105f14abb88b9d85b3015eb56e5202cc266fb68c72a51f1981f361",
	"ttft-open-loop-long/composite-roles.csv":     "725f74488dc0adbda2dda2df3af0a60fa94639c4c4f76b5c5816362550f77b91",
	"ttft-open-loop-long/composite-variants.csv":  "0b6d45922b505516608b98f51bca654c46c29a63cea3c6f03c3944da1bdbf91c",
	"ttft-open-loop-long/results.csv":             "3fa5e42dcf9f74c6a241337493b602165c5ccdb5af49f044119b424f02a2c98e",
	"ttft-open-loop-long/variant-capacities.csv":  "bbe3fc9e402b4c12338f843d212bcc5a1669c2cf3f4913e14768b80dc279012c",
	"ttft-open-loop-long/warm-pool-pressure.csv":  "8ce588002d05ccface7a81db0b9e9ddc739ea972ad3652160ad65a50c23a5de4",
	"ttft-open-loop-short/composite-results.csv":  "f415a0d5935a6982d933952c4c50e45b9da993f8255f81a831b2e8f67afb06fa",
	"ttft-open-loop-short/composite-roles.csv":    "229f9d1d6069edf42156a7d46808eb5cefa0e3441b20b940e57934dd3111ce8f",
	"ttft-open-loop-short/composite-variants.csv": "aa67473ed2a989e87065bead786d01e577d73b1173fa7a157dc096602a7597fe",
	"ttft-open-loop-short/results.csv":            "c71728bc2433df3ecae11288cd34970ddd1328c7154e2e8e4329fee7b75e5085",
	"ttft-open-loop-short/variant-capacities.csv": "d3b868a24dc02e5b598b2791562a0f09d160d50df72f54a8a531c636ddc4f992",
	"ttft-open-loop-short/warm-pool-pressure.csv": "c0c9ef5c5f218c2792574dd4da57ad145c0d3dc4a3fdd937af0dad40ad9eac39",
	"ttft-staircase-a-off/composite-roles.csv":    "05e1586cea1e89a93b67d1a90a638ca5766757522d9176f38433b1224f2ce575",
	"ttft-staircase-a-off/composite-variants.csv": "bcc6dcae0e25dfeb090082b5de869bc661a191547088b9b2ca7ea532633952ab",
	"ttft-staircase-a-off/variant-capacities.csv": "e8e8156231fb3a0a2963b1bbb453bc4bda484269f65361d5c87048acfd70aecf",
	"ttft-staircase-a-off/warm-pool-pressure.csv": "64d5258686a35dc489b95be2c428087149d6c4c5e705342e754b9d6d3f9d0f5d",
	"ttft-three-pods/composite-results.csv":       "64bac89a52b8f0e074071f0e0589af0ce2eb90fe695710b799fe3d70aa313d22",
	"ttft-three-pods/composite-roles.csv":         "2c3a760244cf8716819c5df0cc8ae50a33a5ce0beecede41dd641a17c9c6cb4b",
	"ttft-three-pods/results.csv":                 "71710411b93d1e1004983761847dc3ebc31589e7cdb4ea68ab6b9bc33259cf87",
})

// The slow tests of this package run in parallel with each other (each
// marked "reads the goldens, writes only to its own copies"): each replays
// with analyzers of its own and writes only under t.TempDir. The one test
// that swaps the registered engine replayer
// (TestEngineGoldens_NoEngineRegisteredIsAProblem) is not
// parallel, so it has restored it before any of them starts. Run in turn,
// the package took about 330 s with coverage, past the CI job's 10 min on a
// runner half as fast; this test alone took 139 s of it.
func TestGoldens_TheSwitchRuns(t *testing.T) {
	t.Parallel() // reads the goldens, writes nowhere
	m, err := ReadManifest(goldenDir)
	require.NoError(t, err)
	named := map[string]bool{}
	for _, outs := range replaySwitches {
		for _, o := range outs {
			named[o] = true
			require.Contains(t, switchBase, o, "an output a switch names needs its base digest")
		}
	}
	for _, in := range switchInteractions {
		for _, o := range in.outputs {
			named[o] = true
			require.Contains(t, switchBase, o, "an output two switches move together needs its base digest")
		}
	}
	set := func(on ...string) map[string]bool {
		sw := map[string]bool{}
		for name := range replaySwitches {
			sw[name] = slices.Contains(on, name)
		}
		return sw
	}
	allOn := func() map[string]bool { return set(slices.Collect(maps.Keys(replaySwitches))...) }

	// Every run the rule asks for, replayed up front: all off, each of this
	// PR's switches alone, all on, and each earlier seam off alone from all
	// on. Each run is independent of the others (its own analyzers, store
	// and settle tracker), so the replays run in parallel, one per fixture
	// per run, bounded by GOMAXPROCS; the comparisons below then read them
	// in the order the rule states.
	mine := slices.Sorted(maps.Keys(replaySwitches))
	earlier := slices.Sorted(maps.Keys(earlierSeams))
	sets := make([]map[string]bool, 0, len(mine)+len(earlier)+2)
	sets = append(sets, set())
	for _, name := range mine {
		sets = append(sets, set(name))
	}
	sets = append(sets, allOn())
	for _, name := range earlier {
		sw := allOn()
		sw[name] = false
		sets = append(sets, sw)
	}
	for _, in := range switchInteractions {
		sets = append(sets, set(in.switches...))
	}
	runs := replaySets(t, m, sets)
	off, alone, on := runs[0], runs[1:1+len(mine)], runs[1+len(mine)]
	earlierOff := runs[2+len(mine) : 2+len(mine)+len(earlier)]
	together := runs[2+len(mine)+len(earlier):]

	// moved is the outputs that differ between two runs, sorted, each
	// logged with the replay's one-line summary of how.
	moved := func(name string, from, to map[string][]byte) []string {
		var out []string
		for _, f := range slices.Sorted(maps.Keys(to)) {
			d, err := compareOutput(f, from[f], to[f])
			require.NoError(t, err)
			if d != nil {
				out = append(out, f)
				t.Logf("%s: %s", name, d)
			}
		}
		return out
	}

	// The all-off and all-on checks read the outputs in order and name
	// every output that fails before they fail, so a tree fails the same
	// way on every run: read in map order and stopping at the first, a run
	// named whichever failing output it met first.
	require.Empty(t, allOffMisses(t, off, named), "all off: each of these is not the base commit's golden, or moved and no switch names it")
	for i, name := range mine {
		got := moved(name, off, alone[i])
		// Exactly what it names: a named output that does not move is an off
		// path that went dead.
		require.ElementsMatch(t, replaySwitches[name], got, "%s alone must move exactly the outputs it names", name)
		t.Logf("%s alone moves %d outputs: %v", name, len(got), got)
	}
	require.Empty(t, committedMisses(t, on), "all on: each of these is not the committed golden")
	for i, name := range earlier {
		got := moved(name, on, earlierOff[i])
		require.ElementsMatch(t, earlierSeams[name], got, "%s off alone must move exactly the outputs its PR named", name)
		t.Logf("%s off alone moves %d outputs: %v", name, len(got), got)
	}
	// An output switches move only together is in none of their rows, since
	// none alone moves it; together, on from all off, they move exactly
	// their rows and the outputs named for them.
	for i, in := range switchInteractions {
		label := strings.Join(in.switches, "+")
		got := moved(label, off, together[i])
		want := slices.Clone(in.outputs)
		for _, name := range in.switches {
			for _, o := range replaySwitches[name] {
				if !slices.Contains(want, o) {
					want = append(want, o)
				}
			}
		}
		require.ElementsMatch(t, want, got, "%s together must move exactly their rows and the outputs named for them", label)
		for _, name := range in.switches {
			for _, o := range in.outputs {
				require.NotContains(t, replaySwitches[name], o, "%s is %s's alone: not an interaction", o, name)
			}
		}
	}
}

// switchInteraction is outputs switches of replaySwitches move only
// together: none of their rows may name them (each alone must move exactly
// its row), so they are named here, the switches run on together from all
// off.
type switchInteraction struct {
	switches []string
	outputs  []string
}

// switchInteractions is every set of switches in replaySwitches that moves
// outputs none of them moves alone.
//
// llm-d-incubation/llm-d-scaling-manager#97's busy-share bound raises
// prefill's role demand on fixtures where no other switch gives prefill a
// floor, and SwitchThroughputFloorRaisesVariants lifts a raised role's
// variants: on these fixtures the prefill variant's composite-variants and
// warm-pool-pressure rows move only with both on. The other fixtures' variant
// outputs are already in SwitchThroughputFloorRaisesVariants' row.
var switchInteractions = []switchInteraction{{
	switches: []string{saturation.SwitchPrefillBusyShareBound, saturation.SwitchThroughputFloorRaisesVariants},
	outputs: []string{
		"engine/composite-variants.csv", "engine/warm-pool-pressure.csv",
		"ttft-open-loop-long/composite-variants.csv", "ttft-open-loop-long/warm-pool-pressure.csv",
		"ttft-open-loop-short/composite-variants.csv", "ttft-open-loop-short/warm-pool-pressure.csv",
		"ttft-staircase-a-off/composite-variants.csv", "ttft-staircase-a-off/warm-pool-pressure.csv",
	},
}}

// replaySets replays every fixture of m once per switch set, and returns,
// per set, its outputs by fixture/file. Each fixture's recording is read
// once; the replays run on GOMAXPROCS workers, since each builds its own
// analyzers and touches no state another shares.
// allOffMisses is each output of off, the all-off run, that fails its check,
// sorted: a named output whose digest is not its switchBase digest, or an
// output no switch names that is not the committed golden. Each is logged
// with what moved.
func allOffMisses(t *testing.T, off map[string][]byte, named map[string]bool) []string {
	t.Helper()
	var miss []string
	for _, f := range slices.Sorted(maps.Keys(off)) {
		if named[f] {
			sum := sha256.Sum256(off[f])
			if got := hex.EncodeToString(sum[:]); got != switchBase[f] {
				miss = append(miss, f)
				t.Logf("all off: %s digest %s, base %s", f, got, switchBase[f])
			}
			continue
		}
		if d := committedDiff(t, f, off[f]); d != nil {
			miss = append(miss, f)
			t.Logf("all off: %s: %s", f, d)
		}
	}
	return miss
}

// committedMisses is each output of run that is not the committed golden,
// sorted, each logged with what moved.
func committedMisses(t *testing.T, run map[string][]byte) []string {
	t.Helper()
	var miss []string
	for _, f := range slices.Sorted(maps.Keys(run)) {
		if d := committedDiff(t, f, run[f]); d != nil {
			miss = append(miss, f)
			t.Logf("%s: %s", f, d)
		}
	}
	return miss
}

// committedDiff is how output f, as a run replayed it, differs from the
// committed golden, nil when it does not.
func committedDiff(t *testing.T, f string, b []byte) *OutputDiff {
	t.Helper()
	committed, err := os.ReadFile(filepath.Join(goldenDir, filepath.FromSlash(f)))
	require.NoError(t, err)
	d, err := compareOutput(f, committed, b)
	require.NoError(t, err)
	return d
}

// A replay is a function of its recording and switches: every golden
// replayed twice at once, all off and all on, gives the same bytes. The
// switch runs replay many recordings in parallel and compare each output to
// a digest, so a replay that read the host's clock or a map's order, or
// shared state across replays, would fail them on a different output each
// run.
func TestGoldens_AReplayRepeatsItself(t *testing.T) {
	t.Parallel() // reads the goldens, writes nowhere
	m, err := ReadManifest(goldenDir)
	require.NoError(t, err)
	set := func(on bool) map[string]bool {
		sw := map[string]bool{}
		for name := range replaySwitches {
			sw[name] = on
		}
		return sw
	}
	sets := []map[string]bool{set(false), set(false), set(true), set(true)}
	runs := replaySets(t, m, sets)
	for i, label := range []string{"all off", "all on"} {
		a, b := runs[2*i], runs[2*i+1]
		require.NotEmpty(t, a, "%s: a replay with no outputs compares nothing", label)
		require.ElementsMatch(t, slices.Collect(maps.Keys(a)), slices.Collect(maps.Keys(b)), label)
		var differ []string
		for _, f := range slices.Sorted(maps.Keys(a)) {
			if !bytes.Equal(a[f], b[f]) {
				differ = append(differ, f)
			}
		}
		require.Empty(t, differ, "%s, replayed twice: these outputs differ", label)
		t.Logf("%s: %d outputs replayed twice, byte for byte the same", label, len(a))
	}
}

func replaySets(t *testing.T, m *Manifest, sets []map[string]bool) []map[string][]byte {
	t.Helper()
	recs := make([][]byte, len(m.Goldens))
	for i, g := range m.Goldens {
		gz, err := os.ReadFile(filepath.Join(goldenDir, filepath.FromSlash(g.Recording)))
		require.NoError(t, err)
		recs[i], err = gunzip(gz)
		require.NoError(t, err)
	}
	type job struct{ set, golden int }
	type result struct {
		job
		outs map[string][]byte
		err  error
	}
	jobs := make(chan job)
	results := make(chan result)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				outs, err := replayGolden(recs[j.golden], m.Goldens[j.golden].Name, sets[j.set])
				results <- result{job: j, outs: outs, err: err}
			}
		}()
	}
	go func() {
		for s := range sets {
			for g := range m.Goldens {
				jobs <- job{set: s, golden: g}
			}
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()
	out := make([]map[string][]byte, len(sets))
	for i := range out {
		out[i] = map[string][]byte{}
	}
	var errs []error
	for r := range results {
		if r.err != nil {
			errs = append(errs, r.err)
			continue
		}
		for _, f := range m.Goldens[r.golden].Outputs {
			out[r.set][f] = r.outs[path.Base(f)]
		}
	}
	require.NoError(t, errors.Join(errs...))
	return out
}

// replayGolden replays one fixture's recording with the switches set, and
// returns its outputs by file.
func replayGolden(rec []byte, name string, sw map[string]bool) (map[string][]byte, error) {
	byPkg := map[string]map[string]bool{}
	for n, on := range sw {
		pkg := switchPackage(n)
		if byPkg[pkg] == nil {
			byPkg[pkg] = map[string]bool{}
		}
		byPkg[pkg][n] = on
	}
	// A run without the throughput analyzer has none of its switches: off
	// and on are the same run there.
	if _, ok := byPkg[PackageThroughput]; ok {
		read, err := learnrec.Read(rec)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		var start learnrec.Start
		if err := read.Events[0].DecodeData(&start); err != nil {
			return nil, fmt.Errorf("%s: start: %w", name, err)
		}
		if !start.Throughput {
			delete(byPkg, PackageThroughput)
		}
	}
	rep, err := Replay(context.Background(), rec, Options{Mode: Normal, Switches: byPkg})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if f := rep.Failed(); len(f) > 0 {
		return nil, fmt.Errorf("%s: the replay failed: %v", name, f)
	}
	return Outputs(rep.Recording)
}

// sloSizesMoves is what slo.SwitchSLOSizes alone moves from all off: the
// composite of each fixture whose policy lists the slo analyzer with a
// target, and only where another sizer reads the variant
// (steadystate sloBesideOthers).
//
//   - engine: the slo analyzer joins the contributors of model-01's
//     variant-01 (composite-variants), and adds analyzer-in-grace:slo to
//     model-03's holds, which held both ways already (no listed analyzer
//     sized the role); the demand and the replica counts stay.
//   - ols-sweep-slo and ols-sweep-slo-restart: decode is sized at the TPOT
//     target where that asks more than saturation (decode demand +3.2 % on
//     the first changed cycle of ols-sweep-slo), its variants read
//     C0-agree, and saturation's held decode demand, replaced by the larger
//     need, holds the role against scale-down (saturation-holds-role, 13 and
//     11 cycles) with the release frames to match.
var sloSizesMoves = []string{
	"engine/composite-holds.csv", "engine/composite-release.csv", "engine/composite-variants.csv",
	"ols-sweep-slo-restart/composite-holds.csv", "ols-sweep-slo-restart/composite-release.csv",
	"ols-sweep-slo-restart/composite-results.csv", "ols-sweep-slo-restart/composite-roles.csv",
	"ols-sweep-slo-restart/composite-variants.csv", "ols-sweep-slo-restart/warm-pool-pressure.csv",
	"ols-sweep-slo/composite-holds.csv", "ols-sweep-slo/composite-release.csv",
	"ols-sweep-slo/composite-results.csv", "ols-sweep-slo/composite-roles.csv",
	"ols-sweep-slo/composite-variants.csv", "ols-sweep-slo/warm-pool-pressure.csv",
}
