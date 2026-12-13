package slo

import (
	"math"
	"slices"
	"time"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
)

// TTFT in shadow (S1 of docs/proposals/slo-tiers.md, "Phase 2: TTFT"). Each
// prefill variant of a P/D model whose policy sets a TTFT target is priced by
// the model in internal/signals/whatif: the TTFT predicted at the current rate,
// and the rate per replica at which the bounded TTFT meets the target. Both go
// to llmsm_slo_* series and the cycle log, and nothing else: the analyzer's result
// is unchanged, a prefill variant stays no-data, so no replica count moves
// (SwitchTTFTSizesPrefill, off by default, sizes it; ttft_prefill_ask.go).
// Aggregated variants wait for the what-if M1.
//
// The prediction is not a bound, and which way it errs depends on the prompt
// spread. On the prefill-stress recordings' light-load points, at p90 and p95
// (docs/proposals/slo-capacity-planner-ttft.md, "As built (P3 after P2)"): at
// the assumed cv 2 it reads high, over the router at 13 of 14, and at the
// spread the load generator sent it reads low, under at 9 of 14.
// constants.SLOTTFTPredictionCaveat has the worst of each, and a test holds it
// to the frozen table.

// SwitchTTFTPrice is the replay switch for the shadow TTFT pricing: on, each
// prefill variant is priced against the TTFT target; off, as before, none is
// and the snapshot's TTFT stays nil.
const SwitchTTFTPrice = "slo-ttft-price"

// SwitchTTFTDecodeTerm is the replay switch for the decode term: on, decode's
// part of a TTFT on a decode line is whatif.DecodeTerm, D(I, ITL(k)) + R learned
// per variant and flagged when assumed; off, as before, the sum T_xfer + ITL(k)
// with ITL clamped to the band.
const SwitchTTFTDecodeTerm = "slo-ttft-decode-term"

// SwitchTTFTProcessorSharing is the replay switch for how the prefill pod and
// the KV pull are priced: on, each is a processor-sharing stage
// (whatif.TTFTFleet.ProcessorSharing), a prompt sharing its prefill pod and a
// pull sharing its decode pod, D's per-token part net of the pull; off, as
// before, a first-come queue on the busiest prefill pod and the pull at its
// unloaded time inside D. The staircase measured prefill queue time 0 ms at
// every step and both stages stretching as S/(1 - rho); the old shape read
// p90 11 % short at bucket B's operating rate and promised 1.15-1.22 times
// the rate the client held (docs/proposals/slo-capacity-planner-ttft.md, "As
// built: processor sharing").
const SwitchTTFTProcessorSharing = "slo-ttft-processor-sharing"

// SwitchTTFTRouterWait is the switch for whatif.TTFTFleet.PriceRouterWait:
// on, a TTFT above the prefill flow-control onset carries the gate as a stage
// (its wait at the router and behind the burst it releases), flagged
// FlowControlWaitPriced and read by its figure (whatif.TTFTMeets); off, as
// before, it is flagged AboveFlowControlOnset and is a miss however low the
// figure. Off from the constructor, at whatif.DefaultPriceRouterWait, the
// CLI's --price-router-wait default, so the analyzer and the CLI answer the
// same; a replay turns it on. It moves figures only above the prefill
// onset (docs/proposals/slo-capacity-planner-ttft.md, "As built: the router
// stage").
const SwitchTTFTRouterWait = "slo-ttft-router-wait"

// SwitchTTFTRouterWaitInPrefill is the replay switch for
// whatif.TTFTFleet.RouterWaitInPrefill: on, the router's wait past the
// prefill flow-control onset is taken as already inside the
// processor-sharing prefill price, as the capacity planner's
// --router-wait-in-prefill (on by default there,
// whatif.DefaultRouterWaitInPrefill) and the planner API's
// assume.routerWait inPrefill take it. The figure does not move: where the
// switch takes (processor sharing at a prompt spread up to
// whatif.MaxPSPromptCV, a rate up to whatif.MaxRouterWaitKneeShare of the
// prefill knee), the TTFT is flagged FlowControlWaitPriced in place of
// AboveFlowControlOnset and read by its figure (whatif.TTFTMeets), and the
// published rate may stand past the onset. Off, as before, the wait is
// flagged AboveFlowControlOnset and is a miss however low the figure. Off
// from the constructor, so the controller's verdict does not move until a
// live check with the controller turns it on; a replay turns it on (issue
// llm-d-incubation/llm-d-scaling-manager#367). Measured on llm-d-router
// v1.0.0 only (#287); on v0.11.0 the figure reads short past the onset. With
// SwitchTTFTRouterWait on too, the gate stage takes, as in the planner.
const SwitchTTFTRouterWaitInPrefill = "slo-ttft-router-wait-in-prefill"

// SwitchTTFTPSOnsets is the replay switch for whatif.TTFTFleet.PSOnsets: on,
// the prefill flow-control onset is placed on the processor-sharing stage
// the price runs on, a pod's prompts past its running cap counted as
// waiting. The analyzer reads no running cap, so the onset is the lower of
// processor sharing's at a cap of 1 and the first-come one: never above the
// onset with the switch off. Off, as before, a first-come waiting count.
// Off from the constructor, at whatif.DefaultPSOnsets, the CLI's
// --ps-onsets default; only SetSwitchesForReplay turns it on. It moves the
// prefill onset, so the cap on the published rate (BoundPrefillOnset) and
// the AboveFlowControlOnset verdict.
const SwitchTTFTPSOnsets = "slo-ttft-ps-onsets"

// SwitchTTFTImbalanceAcrossCounts is the replay switch for f at a prefill
// pod count P1 has not learned (whatif.ImbalanceReadings.At): on, the curve
// fitted to the counts P1 learned and the current count's raw share, at
// least whatif.FreshImbalance with no count learned, and at the current
// count at least the raw share. Off, as before, min(N,
// max(whatif.ImbalanceFloor, f)). A count P1 learned prices at its own f
// either way, and any other is flagged AssumedImbalance, as is any f read
// from rows of several engine ranks (prefill.Estimate.FMultiRank). Off
// from the constructor, at whatif.DefaultImbalanceAcrossCounts; only
// SetSwitchesForReplay turns it on. The capacity planner's
// --imbalance-across-counts is on by default
// (whatif.DefaultPlannerImbalanceAcrossCounts). It moves only the f of an
// unlearned count.
const SwitchTTFTImbalanceAcrossCounts = "slo-ttft-imbalance-across-counts"

// SwitchTTFTLowLoadDecodeTTFT is the replay switch for the decode engine's
// measured TTFT (whatif.TTFTFleet.DecodeTTFT, priced where no decode line
// prices): on, the window's largest is read off its calm cycles only, those
// that carry no decode backlog (prefill.DecodeBacklog, carried for
// prefill.DecodeTTFTLag), and with none calm the latest calm figure is held
// for prefill.HeldDecodeAge; past that, the window's largest, as before.
// Off, as before, the window's largest, which after an overload is the
// queue's wait: 6 to 21 s on two staircase recordings, against 0.15 to
// 0.23 s at low load, priced at every rate. While the window holds a cycle
// with a decode row that has no capacity series, it reads as off and holds
// no calm figure. The capacity planner refuses a decode TTFT read under a
// backlog (whatif.DecodeTTFTUnderLoad) and names a calmer cycle to answer at;
// the analyzer cannot answer at another cycle, so it holds a calm figure. Off from the constructor; only SetSwitchesForReplay turns
// it on (llm-d-incubation/llm-d-scaling-manager#169). It moves no golden: no
// committed recording's cycle reaches a priced fleet.
const SwitchTTFTLowLoadDecodeTTFT = "slo-ttft-low-load-decode-ttft"

// SwitchTTFTHopUnqueued is the replay switch for the router hop R of the
// decode term (prefill.DecodeTermCycle.HopUnqueued): on, a router window
// counts for R only when no prefill row in it held requests waiting for
// compute. Off, as before, a window whose prefill pods queued counts too, and
// its R is the queue's timing, not the hop: on the Qwen3-32B staircase's
// warm-up it put 0.31 s of hop on every 8k prompt, about 0.3 s over the
// router's measured TTFT at low load. On from the constructor (v0.14.1:
// the controller's TTFT only reports) and in the capacity planner's
// replay (learnreplay.PlannerSwitches)
// (llm-d-incubation/llm-d-scaling-manager#281).
const SwitchTTFTHopUnqueued = "slo-ttft-hop-unqueued"

// SwitchTTFTDecodeSpeculatingHeld is the replay switch for a decode engine
// that speculates (MTP or a draft model), whose rows D's fit never reads:
// their AvgITL is a step, not a token. On, such a row, quiet by every other
// gate, is read for the held D where no row that does not speculate is
// (prefill.DecodeTermCycle.SpeculatingHeld): the decode engine's own measured
// TTFT, the KV pull, the wait for it and its first steps, from its TTFT
// histogram, with no step time in it. Its ITL is the point the assumed slope
// climbs from, read per accepted token where the line is (the planner's,
// saturation.SwitchITLPerToken), and the slope per second of the step. Off,
// as before, a fleet whose every decode row speculates has no D, and the old
// sum T_xfer + ITL(k) stands for it: on a P/D recording with MTP on every
// decode pod, a fraction of the decode engine's measured TTFT. Planner-only:
// off from the constructor; the capacity planner's replay turns it on
// (learnreplay.PlannerSwitches). The slo analyzer's line is per step, so it
// reads the ITL as it is.
const SwitchTTFTDecodeSpeculatingHeld = "slo-ttft-decode-speculating-held"

// SwitchTTFTHopWindowMeans is the replay switch for how the router hop R of
// the decode term is read (prefill.DecodeTermCycle.HopWindowMeans, where the
// rule is): on, a router window is admitted on its means, the rate and prompt
// held steady between its halves rather than cycle by cycle, with no cycle
// held by the router and no prefill row queued, and R is the median of at
// least prefill.MinHopMeanWindows windows, flagged. Off, as before: on a
// production P/D fleet no window passed the per-cycle gates, and the router's
// remainder past both engines was priced at the assumed 20 ms. Planner-only:
// off from the constructor, so the controller never runs it.
const SwitchTTFTHopWindowMeans = "slo-ttft-hop-window-means"

// SwitchTTFTStreamSplit is the replay switch for whatif.DecodeTerm.StreamSplit:
// on, the requests sent with no stream never enter the TTFT, which is the
// streamed requests' alone and sized against the TTFT target, and their
// end-to-end time is priced beside it from the share and output length the
// decode term's window learns (prefill.StreamMixFit): read off the EPPs'
// streaming="false" TTFT series where the router exports them, else off a
// coordinator's client TTFT. It is judged, and holds the rate down, only
// against an end-to-end target the policy sets (config.SLOPolicy.E2E). Off,
// as before: behind a coordinator its share is mixed into the TTFT. On a
// fleet with no non-streamed series and no coordinator it moves no figure.
// Planner-only: off from the constructor, so the controller prices as
// before until it is validated (issue llm-d-incubation/llm-d-scaling-manager#169
// tracks the backport).
const SwitchTTFTStreamSplit = "slo-ttft-stream-split"

// SwitchTTFTDecodeGateCharge is the replay switch for
// whatif.TTFTFleet.ChargeDecodeGate: on, the published rate is charged the
// share of time the decode flow-control gate is closed below its onset, in
// the objective's tail, or for a mean capped where it reaches
// whatif.MaxDecodeGateClosedShare (whatif.BoundDecodeGateCharge, which
// decodeBound does not read as decode-bound). Off, as before, the rate
// stands up to the decode onset. Off from the constructor, at
// whatif.DefaultChargeDecodeGate, the CLI's --charge-decode-gate default;
// only SetSwitchesForReplay turns it on. It moves only the published rate,
// never met/unmet.
const SwitchTTFTDecodeGateCharge = "slo-ttft-decode-gate-charge"

// SwitchTTFTMeasuredSpread is the replay switch for the measured prompt
// spread: on, the pricing reads cv from the rows' computed-token histogram
// where they carry one, over the variant's prompt window
// (whatif.PromptWindow). Off, cv is the assumed
// whatif.AssumedPromptCV, flagged, as production read before the collector
// issued the histogram. It moves no golden: no committed recording carries
// the histogram. A recording made since replays both ways, so what Q1 moved
// on it can be read.
const SwitchTTFTMeasuredSpread = "slo-ttft-measured-spread"

// SwitchTTFTPromptSupport is the replay switch for the prompt's support: on,
// the longest prompt the computed-token histogram allows
// (whatif.PromptSpread.MaxRatio) is priced (whatif.Prefill.PromptMaxRatio):
// the prompt is a gamma held at that bound, not one that runs past it, and a
// bound at whatif.MaxPSPromptSupport or under prices processor sharing alone
// whatever the cv read, at arrivals no burstier than Poisson. The cv a
// histogram reads is the widest its buckets allow: every 8000-token prompt in
// a (5000, 10000] bucket read 0.31, flagged
// every 8k answer SpreadBeyondProcessorSharing although processor sharing
// held there, and its gamma put 19.8% of the prompts above 10000 (issue
// llm-d-incubation/llm-d-scaling-manager#304). Off, the gamma runs on and the
// cv alone decides, as before. Planner-only: off from the constructor, and
// not turned on in the planner's replay either (learnreplay.PlannerSwitches
// says why).
const SwitchTTFTPromptSupport = "slo-ttft-prompt-support"

// SwitchTTFTChunkedTailPS is the replay switch for the prompt tail under
// chunked prefill: on, the computed-prompt histogram is split at the prefill
// engines' step budget (max_num_batched_tokens, the release's default where
// the flag is unset), the first-come prefill wait is priced from the body's
// spread alone, and the prompts past the budget as processor sharing, a
// share of the pod (whatif.Prefill.ChunkedTail, whatif.ReadPromptBody). Off,
// the whole mix's spread prices the wait, as before. Planner-only: off from
// the constructor, and the controller prices no body (issue
// llm-d-incubation/llm-d-scaling-manager#169 tracks the backport); the
// capacity planner's --prefill-chunked-tail-ps turns it on.
const SwitchTTFTChunkedTailPS = "slo-ttft-chunked-tail-ps"

// SwitchTTFTPrefillQueueTail is the replay switch for the prefill side
// priced from the measured prompt sizes: on, the computed-prompt
// histogram is read as a size distribution (whatif.ReadPromptSizes),
// never a fitted gamma; each prompt's own time is priced at its size, the
// prompts past the prefill engines' step budget (max_num_batched_tokens)
// as processor sharing holding the engine's slots (max_num_seqs a rank),
// and the slot wait as a mixture of no wait and an exponential a state,
// the percentiles the quantiles of their convolution
// (whatif.Prefill.QueueTail). Off, the queue models price as before.
// Planner-only: off from the constructor, and the controller prices no
// sizes (issue llm-d-incubation/llm-d-scaling-manager#169 tracks the
// backport); the capacity planner's --prefill-queue-tail turns it on.
const SwitchTTFTPrefillQueueTail = "slo-ttft-prefill-queue-tail"

// SwitchTTFTPrefillV3 is the replay switch for the prefill side's v3
// parts, on top of SwitchTTFTPrefillQueueTail (whatif.Prefill.V3): a
// request's whole prompt prices its front and the rest's prompt-linear
// steps together, the decode pod's TTFT is priced in its measured shape,
// and the engine queue is one law on the occupancy and the load path's
// busy share together, ranked with the prompt. Off, the queue-tail
// pricing stands as before. Planner-only: off from the constructor; the
// controller learns the rest's prompt slope in the shared decode-term
// window and prices no sizes (issue
// llm-d-incubation/llm-d-scaling-manager#169 tracks the backport); the
// capacity planner's --prefill-v3 turns it on with
// SwitchTTFTPrefillQueueTail.
const SwitchTTFTPrefillV3 = "slo-ttft-prefill-v3"

// SwitchTTFTPrefixAttention is the replay switch for a prefix hit's cost in
// the capacity planner (issue llm-d-incubation/llm-d-scaling-manager#311).
// On: V_P's rescale along the curve reads the attention over the cached
// tokens, I_eff + 2h, not I_eff alone (whatif.Prefill.PrefixAttention); the
// prefill work is the prompt net of the prefill variant's hit, not the
// decode variant's; and the KV transfer moves the prompt net of the decode
// variant's hit. h, the cached context, is the whole prompt less the
// computed one where the prefill rows read both (whatif.Prefill
// .CachedContextRead), every tier's hits counted, and the prefix-cache hit
// rate only where they do not: that rate counts the GPU's hits alone, and a
// token served from a host, disk or peer tier is attended over all the same
// (issue llm-d-incubation/llm-d-scaling-manager#383). A backtest's step
// states the prompt its prefill pods computed beside its whole prompt
// (whatifapi.Knobs.PrefillComputedTokens), priced at that computed prompt
// with the switch on or off; on, the rest of the whole prompt is its cached
// context too. Planner-only: off from the constructor, and
// not in learnreplay.PlannerSwitches, so it is off in the planner too until
// a backtest turns it on. The analyzer itself reads no whole prompt and
// prices nothing with it; the planner reads it through the replay
// (learnreplay.PrefillState.PrefixAttention). No committed recording has a
// prefix hit, so on or off it moves no golden.
const SwitchTTFTPrefixAttention = "slo-ttft-prefix-attention"

// SwitchTTFTComputedHit is the replay switch for the hit a whole prompt is
// netted by in the capacity planner. On: a whole prompt priced for the
// prefill pods (--assume-input-tokens, --shape load, a stated shape with no
// hit, a backtest or day-plan step) is netted by the prefill variant's
// computed-token hit, 1 - computed tokens / whole prompt tokens over the
// prefill rows' one-minute rates (whatif.PromptWindow.ComputedHit), where it
// or the hit it replaces is above whatif.MaterialPrefixHitMove.
// vllm:prefix_cache_hits counts the GPU prefix cache alone, so a hit from an
// offload tier or a KV connector reads as computed there, and the prefill
// work as more than the engines' own computed-token counter shows; V_P is
// read from that counter. A hit stated by the question still governs. Off,
// as before, but for the load's shape (--shape load, the report's default):
// its hit is read, not stated, and on a P/D fleet it is the decode
// variant's, so the planner nets it by the computed-token hit either way.
// Planner-only: off from the constructor; the analyzer prices no stated
// prompt.
const SwitchTTFTComputedHit = "slo-ttft-computed-hit"

// SwitchTTFTTierLoad is the replay switch for a cached prompt token from a
// tier outside the GPU in the capacity planner. vllm:prefix_cache_hits counts
// the GPU prefix cache alone; a hit from a host, disk or peer tier is loaded
// into the GPU first, and the price took it as free. On, where the prefill
// rows read the cached tokens by tier (domain.ReplicaMetrics
// .CachedTokenRateBySource) and the KV transfers (KVTransferRates), a
// request's TTFT carries the load of its cached tokens from outside the GPU
// (whatif.Prefill.TierLoadSeconds): the tokens each tier served times the
// bytes a token moved over the bandwidth the transfer read,
// whatif.PromptWindow.TierLoad, with no overlap with the request's own
// prefill (the OffloadingConnector loads before the request is scheduled),
// so an upper bound where a connector overlaps it. The attention over every
// tier's cached context is SwitchTTFTPrefixAttention's.
//
// A tier serving whatif.MinTierShare of the prompt or more with no transfer
// reading, or no split by tier where the computed-token hit is material,
// leaves the load out and flags it: no bandwidth is assumed. Off, as
// before. Planner-only: off from the constructor; the analyzer prices no
// tier.
const SwitchTTFTTierLoad = "slo-ttft-tier-load"

// SwitchTTFTFallbackBand is the replay switch for the TTFT fallback
// (whatif.TTFTFleet.Fallback): on, where the TTFT model refuses for want of
// V_P (NoPrefillCapacity, a V_P that is only the served peak included) or a
// (NoFixedLatency), or past a knee priced from a lower bound of V_P
// (PastLowerBoundKnee), the TTFT is priced with V_P and a from the per-rank
// request-time law (prefill.Law), flagged whatif.TTFTFallback and the
// refusal it stands in for, with whatif.TTFTFallbackBand's band; a rate is
// sized on the band's upper side. The law is read where the engine's timed
// minutes are kept (saturation.SwitchPrefillAEngineTiming), so in the
// analyzer it needs that switch too. Off, the refusal stands, as before.
// Where the model answers nothing moves either way. On in the planner
// (learnreplay.PlannerSwitches), off from the constructor. Provisional;
// reads low (0.71-0.80 of measured on DEV); the band under-covers (its
// pre-registered coverage and safe-edge bars failed; the answered share
// passed). It stands only where the model refuses: where
// slo-ttft-prefill-v3 prices, v3's own law answers and the fallback does
// not.
const SwitchTTFTFallbackBand = "slo-ttft-fallback-band"

// SwitchTTFTFallbackBelowFloor is the replay switch for the TTFT fallback
// standing in for TargetBelowFloor where the fleet's V_P is a lower bound
// (whatif.FallbackPrefill.BelowFloor): a lower bound of V_P prices the
// prompt's own work, and so the floor, high, so a floor it refused on is no
// measurement of the fleet's. On, with SwitchTTFTFallbackBand, the rate is
// the fallback's, flagged whatif.FallbackForTargetBelowFloor. Off, the
// refusal stands, as before. Off from the constructor and in the planner
// until scored.
const SwitchTTFTFallbackBelowFloor = "slo-ttft-fallback-below-floor"

// SwitchAlwaysAnswer is the replay switch for a rate the model refuses
// answered anyway at its band's safe edge (whatif.AnswerRefused): 0 where
// the target is below the floor, else the role's at-least rate over
// whatif.AlwaysAnswerFactor, flagged whatif.AnsweredRefusal and the
// refusal's reason, its band widened; a latency at its higher safe edge
// (whatif.AnswerRefusedLatency). Off from the constructor and in the
// planner: the safe-edge rule failed its pre-registered safety gate (its
// under-provisioning share rose), so it waits for a better fit. On, in the
// controller it answers the TTFT asks (prefillAsk,
// onlineModel.ask) where no count within the search meets the target: the
// largest count searched, never below the running count, and the
// composite takes it with saturation's need, the larger (ResolveSO), so it
// never asks fewer replicas than without it. A cycle with no figure at all
// is no evidence, not a refusal: it asks nothing, and the composite reads
// saturation's need (composite_signal_gate.go). The published TTFT readings
// (priceTTFT) are not changed: their reason names the refusal.
const SwitchAlwaysAnswer = "slo-always-answer"

// SwitchTTFTTierKVWait is the replay switch for what a request pays for its
// cached KV, with SwitchTTFTTierLoad on: on, the engine's measured wait for
// it (whatif.TierLoad.WaitPerRequest, the queue time on prefill rows with no
// request waiting for capacity), where it is above the transfer's own
// seconds; off, the transfer's seconds, as SwitchTTFTTierLoad prices them.
// A loaded request is scheduled at a step boundary after its load, so it
// waits longer than the transfer runs: the prefill queue time is a step
// boundary or more past the load counter's seconds, and follows the deferred
// requests by Little's law. Planner-only: off from the constructor; the
// analyzer prices no tier.
const SwitchTTFTTierKVWait = "slo-ttft-tier-kv-wait"

// SwitchTTFTPSByEngine is the replay switch for how the planner prices the
// prefill queue: on, where the prefill engine's arguments say it shares its
// steps (chunked prefill with --max-num-seqs above 1; a step budget, where
// read, at least the mean computed prompt measured), it is processor sharing
// whatever the prompt's spread or the prompt priced (whatif.QueueProcessorSharing), falling back to the larger of that and
// first come where the busiest pod likely holds more prompts than its
// max_num_seqs times its data-parallel ranks. Off, as before: past
// whatif.MaxPSPromptCV the price is the larger of the two. An engine that
// runs several prompts a rank in chunked steps shares its steps: its prefill
// time rises with load as processor sharing predicts and its capacity queue
// stays near empty, while a first-come price puts a queue's wait on every
// request. Planner-only: off from the constructor; the analyzer prices no
// fleet with it.
const SwitchTTFTPSByEngine = "slo-ttft-ps-by-engine"

// SwitchTTFTCachedTokenCost is the replay switch for the cost of a cached
// prompt token in the capacity planner. On: a request's own latency on a
// prefill pod carries phi x cached / V_P beside its computed prompt, the
// cached tokens being the whole prompt less the computed one, over every
// tier (the prefill variant's computed-token hit,
// whatif.PromptWindow.ComputedHit). phi, in [0, 1], is one figure per
// fleet, fitted on the source's own steps (whatifapi.FitCachedTokenCost): a
// token loaded from a host tier or a peer is not computed, but it is not
// free either. The load is priced in the request's own latency only, never
// in the pod's work: V_P is read from busy pods whose loads overlapped their
// compute, so it already holds what the loads take of the pod. Where phi is
// not fitted (too few steps, a V_P not learned under a queue, no material
// cached share) it is 0, and nothing moves. Off, as before. Planner-only:
// off from the constructor; the analyzer fits no phi.
const SwitchTTFTCachedTokenCost = "slo-ttft-cached-token-cost"

// SwitchTTFTMeasuredTransfer is the replay switch for the KV transfer term:
// on, the pricing reads AvgKVTransferTime from the decode rows that carry one
// (transferPerToken). Off, it reads none and raises whatif.TransferOmitted, as
// production read before the collector issued the query on every cycle. The
// recordings have always carried the field, so a replay read it already, and
// off is the way to read what production published until Q1. It moves no
// golden.
const SwitchTTFTMeasuredTransfer = "slo-ttft-measured-transfer"

// SwitchTTFTQuietTransfer is the replay switch for which rows the transfer is
// read from: on, prefill.TransferWindow: the fleet's quiet cycles, held through a
// busy stretch for at most prefill.HeldDecodeAge and flagged whatif.TransferHeld
// meanwhile, then every row's figure, and past that none. Off, every row of the
// cycle, as before. A pod behind on its pulls read 0.34 s at 8000 tokens where it
// read about 0.03 s quiet, and through the old sum that floored the priced TTFT at
// 414 ms (docs/proposals/slo-capacity-planner-ttft.md, "As built: the staircase
// tooling"). The floor returns once the quiet figure ages out, and it should: a
// fleet saturated that long has no quiet figure to speak of. A change of
// accelerator or of engine arguments sweeps the window. It moves no golden, since
// no committed recording prices a line; its unit tests hold it.
const SwitchTTFTQuietTransfer = "slo-ttft-quiet-transfer"

// SwitchTTFTPullWork is the replay switch for what the transfer window reads of
// each decode row (prefill.TransferWindow.PullWork): on, the KV pull's own work,
// the row's measured NIXL transfer time with the processor-sharing stretch at the
// row's request rate taken out, T/(1 + lambda T); off, the time as measured, as
// before. The pull is priced as a processor-sharing stage on the decode pods, so
// a time measured under load priced as the work stretches the pull twice: on the
// public P/D staircase with flow control on, the window's last cycles read 60 ms
// at 21 r/s a decode pod, the pull priced at utilization 0.93 at 30.8 r/s, and
// 0.78 s of a mean TTFT of 1.02 s was that wait, where the router measured 0.17 s
// and the rows' transfer read 40 ms (issue
// llm-d-incubation/llm-d-scaling-manager#301). Read as work, the rows read
// 25-28 ms at every load of that ladder. The analyzer reads it in the window it
// prices from (noteTransfer); off from the constructor.
const SwitchTTFTPullWork = "slo-ttft-pull-work"

const (
	// decodeBoundRatio is how far the prefill side's own rate must exceed
	// the full rate for decode to count as setting it: any decode wait lowers
	// the full rate a little, and reading that as a hold would stop S2
	// growing prefill on almost every P/D fleet. Stated, not measured.
	decodeBoundRatio = 1.1
	// kneeTolerance is how close a rate must be to a knee to stand at it.
	kneeTolerance = 1e-9
)

// ttftReasons maps the model's refusals to the published reason, in kebab
// case. FlowControlUnknown is not among them: the thresholds are always passed.
var ttftReasons = map[whatif.Reason]string{
	whatif.NoPrefillCapacity: constants.SLOTTFTReasonNoPrefillCapacity,
	whatif.NoFixedLatency:    constants.SLOTTFTReasonNoFixedLatency,
	whatif.NoImbalance:       constants.SLOTTFTReasonNoImbalance,
	whatif.NoPrefillReplicas: constants.SLOTTFTReasonNoPrefillReplicas,
	whatif.NoDecodeReplicas:  constants.SLOTTFTReasonNoDecodeReplicas,
	whatif.NoCapacity:        constants.SLOTTFTReasonNoCapacity,
	whatif.NoBatchCap:        constants.SLOTTFTReasonNoBatchCap,
	whatif.AboveDecodeOnset:  constants.SLOTTFTReasonAboveDecodeOnset,
	whatif.Saturated:         constants.SLOTTFTReasonSaturated,
	whatif.TargetBelowFloor:  constants.SLOTTFTReasonTargetBelowFloor,
	whatif.TargetNearFloor:   constants.SLOTTFTReasonTargetNearFloor,
	whatif.NoTraffic:         constants.SLOTTFTReasonNoTraffic,
	whatif.TooManySlots:      constants.SLOTTFTReasonTooManySlots,
	whatif.InvalidInput:      constants.SLOTTFTReasonInputInvalid,
}

// ttftReason is the published reason of a refusal; input-invalid for one that
// has no reason of its own, so it never reads as priced.
func ttftReason(u whatif.Unanswerable) string {
	if r, ok := ttftReasons[u.Reason]; ok {
		return r
	}
	return constants.SLOTTFTReasonInputInvalid
}

// ttftPricing is one prefill variant's two answers, and what they publish.
type ttftPricing struct {
	reason string
	// rate is RateForTTFT's answer at the current count, which sets the
	// reason; at is TTFTAt's at the current rate, the shadow prediction. Each
	// is nil when the call was refused (rateRefused, atRefused) or not made.
	rate        *whatif.Answer
	rateRefused *whatif.Unanswerable
	at          *whatif.TTFT
	atRefused   *whatif.Unanswerable
	// predicted and perReplica are NaN when absent.
	predicted, perReplica float64
	unmet                 bool
	// f is the imbalance priced at.
	f     float64
	flags []whatif.Flag
}

// priceTTFT prices one variant at its current count and the model's whole
// rate (ttftInputs.otherPods says why whole). RateForTTFT sets the reason and the per-replica rate. TTFTAt is scored
// against the router and says whether the target is met now: a refusal there
// (at or over the prefill knee, at or over the decode onset) only blanks the
// prediction, since the rate is past what the fleet serves at any TTFT, which
// is a miss and not a hold.
func priceTTFT(in ttftInputs, rate float64, target whatif.TTFTTarget) ttftPricing {
	out := ttftPricing{predicted: math.NaN(), perReplica: math.NaN()}
	fl, own := ttftFleet(in, in.pods)
	out.f = fl.Prefill.Imbalance
	switch r := whatif.RateForTargetTTFT(fl, target).(type) {
	case whatif.Answer:
		out.rate = &r
	case whatif.Unanswerable:
		out.rateRefused = &r
	}
	at := whatif.TTFTAt(fl, rate, target.Percentile)
	switch r := at.(type) {
	case whatif.TTFT:
		out.at = &r
	case whatif.Unanswerable:
		out.atRefused = &r
	}
	met, known := whatif.TTFTMeets(at, target)
	out.unmet = known && !met

	var flags []whatif.Flag
	switch {
	case out.rate != nil:
		out.reason = answeredReason(fl, *out.rate, in)
		flags = out.rate.Flags
		if out.reason == constants.SLOTTFTReasonPriced {
			out.perReplica = out.rate.Value / float64(fl.Prefill.Replicas)
		}
		if out.at != nil {
			out.predicted = out.at.Seconds
		}
	case out.rateRefused != nil:
		out.reason = ttftReason(*out.rateRefused)
		if out.at != nil {
			flags = out.at.Flags
		}
		// What the refusal rests on: its term's flags (publishedFlags takes
		// each once).
		flags = slices.Concat(flags, out.rateRefused.Flags)
		// No fleet meets the target, so it is missed at any rate, whatever
		// the prediction reads there. Not where an assumed term alone put the
		// floor over the target: that says nothing of the fleet, and a
		// prediction above the target rests on the same term. A rate past what
		// the fleet serves is still a miss.
		if out.rateRefused.Reason == whatif.TargetBelowFloor {
			out.unmet = !out.rateRefused.AssumedTermDecides || out.atRefused != nil && out.unmet
		}
		// At the floor, inside its band (whatif.TargetNearFloor): no count
		// is shown to meet the target either.
		if out.rateRefused.Reason == whatif.TargetNearFloor {
			out.unmet = true
		}
	}
	if out.rate != nil || out.at != nil || len(flags) > 0 {
		out.flags = append(slices.Clone(flags), own...)
	}
	return out
}

// answeredReason is the reason of a rate the model gave: decode-bound when
// decode sets it, routing-bound when one pod takes the work, priced otherwise.
func answeredReason(fl whatif.TTFTFleet, rate whatif.Answer, in ttftInputs) string {
	if decodeBound(fl, rate) {
		return constants.SLOTTFTReasonDecodeBound
	}
	if bound, _ := in.routing(); bound {
		return constants.SLOTTFTReasonRoutingBound
	}
	return constants.SLOTTFTReasonPriced
}

// decodeBound reports whether decode sets the rate: the decode onset binds, the
// prefill side alone allows more than decodeBoundRatio times the rate, or the
// prefill side alone stands at a decode knee below the prefill knee, where it
// cannot show more. The decode gate's charge (whatif.BoundDecodeGateCharge)
// is not decode-bound: it trims the target's margin, and the rate is still
// published.
func decodeBound(fl whatif.TTFTFleet, rate whatif.Answer) bool {
	if slices.Contains(rate.Basis.BoundBy, whatif.BoundDecodeOnset) {
		return true
	}
	t := rate.Basis.TTFT
	if t == nil {
		return false
	}
	if t.PrefillOnlyRate > decodeBoundRatio*rate.Value {
		return true
	}
	knee, ok := whatif.PrefillKnee(fl.Prefill).(whatif.Answer)
	return ok && fl.Decode != nil && t.KneeRate < knee.Value*(1-kneeTolerance) &&
		t.PrefillOnlyRate >= t.KneeRate*(1-kneeTolerance)
}

// publishedFlags is the flags as the snapshot holds them: in
// constants.SLOTTFTFlags order, so a golden does not depend on the order
// they were raised in.
func publishedFlags(flags []whatif.Flag) []string {
	var out []string
	for _, name := range constants.SLOTTFTFlags {
		if slices.Contains(flags, whatif.Flag(name)) {
			out = append(out, name)
		}
	}
	return out
}

// vpSource is where V_P came from: P1's source, or none when it refused.
func vpSource(est prefill.Estimate) string {
	if est.VP > 0 && est.VPRefused == "" && slices.Contains(constants.SLOTTFTVPSources, string(est.VPSource)) {
		return string(est.VPSource)
	}
	return constants.SLOTTFTVPNone
}

// ttftDecodeLine is a decode variant as its pricing left it.
type ttftDecodeLine struct {
	state  domain.VariantReplicaState
	detail pricingDetail
}

// ttftDecode is the decode side of the model's prefill variants: the model's
// one decode variant, when its line prices. Nil with several decode variants,
// which one a prefill variant hands to not being known, or with a line that is
// not measured.
func (a *Analyzer) ttftDecode(input domain.AnalyzerInput, fleet fleetReading, lines []ttftDecodeLine) *whatif.Decode {
	if len(lines) != 1 {
		return nil
	}
	v, d := lines[0].state.VariantName, lines[0].detail
	if d.source != constants.SLOSourceOwn && d.source != constants.SLOSourcePinned {
		return nil
	}
	line := d.line.Model
	if !itl.ValidModel(line.A, line.B) || !whatif.Finite(line.B) || !(line.B > 0) {
		return nil
	}
	// BelowBand is left unset on purpose: the controller's TTFT prices a
	// fill below the band at the band's bottom; only the planner reads the
	// line there (TestTTFTDecode_OnlyAMeasuredLinePrices holds it). The
	// TPOT mean reads it under SwitchTPOTBelowBand (tpot_mean.go).
	dec := a.decodeOf(input, fleet, v, d)
	return &dec
}

// decodeOf is variant v's decode as its pricing d left it: its line, band
// and tier, the fleet's capacity, KV per request and output length, and its
// batch cap over its engine ranks. BelowBand is left unset.
func (a *Analyzer) decodeOf(input domain.AnalyzerInput, fleet fleetReading, v string, d pricingDetail) whatif.Decode {
	params := a.engineParams(input.Namespace, input.ModelID, v)
	batchCap, _ := a.pricedBatchCap(params)
	eps := a.stepShare(input, v)
	return whatif.Decode{
		Line: stepShareLine(d.line, d.line.Model, eps), Band: d.band, CapacityTokens: fleet.capacityTokens(v, params),
		KVPerRequest: fleet.shape.KVreq, OutputTokens: fleet.shape.AvgOutputTokens,
		ReplicaCap: batchCap * fleet.engineRanks(v), Replicas: fleet.ready[v], Tier: d.line.Tier,
		SingleStepShare: eps, StepEngines: a.stepEngines(input, v),
	}
}

// rowsOf is the rows of the named variants.
func rowsOf(rows []domain.ReplicaMetrics, variants []string) []domain.ReplicaMetrics {
	var out []domain.ReplicaMetrics
	for _, rm := range rows {
		if slices.Contains(variants, rm.VariantName) {
			out = append(out, rm)
		}
	}
	return out
}

// priceTTFTVariants prices every prefill variant of the model against the TTFT
// target and logs each; nil with no target or the switch off. With
// SwitchTTFTSizesPrefill on, asks is each priced variant's least pod count
// the model prices under the target (prefillAsk); nil otherwise. With
// SwitchTTFTSizesDecode on, roles is what the model's one prefill variant was
// priced from, for sizeRoles; nil otherwise.
//
// The estimate is read before any lock of this analyzer is taken, and the
// windows lock a.mu for themselves (prefill_estimates.go, the lock order).
func (a *Analyzer) priceTTFTVariants(logger logr.Logger, input domain.AnalyzerInput, cfg *config.ScalingPolicy,
	fleet fleetReading, lines []ttftDecodeLine, router *domain.RouterLatency, now time.Time) ([]metrics.SLOTTFTReading, map[string]int, *roleInputs) {
	if !a.ttftPrice || cfg.SLO == nil || cfg.SLO.TTFT == nil {
		return nil, nil, nil
	}
	var prefills, decodes, both []string
	readyPrefill := 0
	for _, vs := range fleet.variants {
		switch domain.CanonicalRole(vs.Role) {
		case domain.RolePrefill:
			prefills = append(prefills, vs.VariantName)
			readyPrefill += fleet.ready[vs.VariantName]
		case domain.RoleDecode:
			decodes = append(decodes, vs.VariantName)
		case domain.RoleBoth:
			both = append(both, vs.VariantName)
		}
	}
	statistic := cfg.SLO.TTFTStatistic()
	if len(prefills) == 0 {
		return aggregatedUnsupported(both, statistic), nil, nil
	}
	target := whatif.TTFTTarget{Seconds: cfg.SLO.TTFT.Target.Seconds(), Percentile: float64(cfg.SLO.TTFTPercentile()) / 100}
	flow, mismatch := flowControlState(cfg.SLO, input.FlowControlSeries())
	if mismatch {
		logger.V(logging.VERBOSE).Info("slo.flowControl contradicts the router's flow-control series; priced as declared",
			"modelID", input.ModelID, "namespace", input.Namespace, "declared", string(cfg.SLO.FlowControl),
			"seriesPresent", flow.State == whatif.FlowControlOff)
	}
	// The router's own gate, read from its series and its configuration
	// (collector.CollectRouterGate), the router's defaults where not read.
	gateRead := input.RouterGate.FlowControlRead()
	flow = GateFlowControl(flow, gateRead)
	if flow.State == whatif.FlowControlOn {
		logger.V(logging.VERBOSE).Info("Router flow-control gate",
			"modelID", input.ModelID, "namespace", input.Namespace, "eppRole", gateRead.Role,
			"detectors", gateRead.Detectors, "gate", gateRead.Words(), "assumed", gateRead.Assumed)
	}
	decode := a.ttftDecode(input, fleet, lines)
	decodeVariant := "none"
	if decode != nil {
		decodeVariant = lines[0].state.VariantName
		decode.Served = decodeServed(input, cfg.SLO, router, servingRows(input, decodeVariant), decode.Replicas)
	}

	prefillRows := rowsOf(fleet.rows, prefills)
	decodeRows := rowsOf(fleet.rows, decodes)
	// The decode term's ITL per token, as the line's (itl_per_token.go).
	for _, v := range decodes {
		decodeRows = perTokenRows(decodeRows, v, a.engineParams(input.Namespace, input.ModelID, v))
	}
	modelPrompt, _ := prefill.MeanEffectivePrompt(prefillRows, a.sglang(input, prefills))
	// One decode variant's measured TTFT, with no decode line to price:
	// several behind one prefill variant are not told apart.
	var measured whatif.DecodeTTFT
	if len(decodes) == 1 {
		var cycle whatif.DecodeTTFT
		if s, ok := decodeEngineTTFT(decodeRows); ok && modelPrompt > 0 {
			cycle = whatif.DecodeTTFT{Seconds: s, PromptTokens: modelPrompt}
		}
		var unread bool
		if a.ttftLowLoadDecodeTTFT {
			// Read on every cycle, one with no TTFT too: the backlog is
			// carried past the queue's drain (prefill.DecodeBacklogCarry).
			// A row with no capacity series cannot say it is calm, and the
			// fleet's mean holds its TTFT: the cycle carries a backlog of
			// at least 1, held for prefill.DecodeTTFTLag like any other,
			// and the window reads as off while it holds the cycle. The
			// planner only flags the same rows (BacklogUnread).
			var waiting int
			waiting, unread = prefill.DecodeBacklogOf(decodeRows)
			if unread {
				waiting = max(waiting, 1)
			}
			cycle.Waiting = waiting
		}
		measured = a.noteDecodeTTFTRead(ttftWindowKey(input.Namespace, input.ModelID, decodes[0]), cycle, unread, now)
	}
	// With several decode variants no one window holds the transfer.
	decodeKey, accelerator, engineArgs := "", "", ""
	if len(decodes) == 1 {
		decodeKey = ttftWindowKey(input.Namespace, input.ModelID, decodes[0])
		engineArgs = a.engineParams(input.Namespace, input.ModelID, decodes[0]).ArgsTag()
		for _, vs := range fleet.variants {
			if vs.VariantName == decodes[0] {
				accelerator = vs.AcceleratorName
			}
		}
	}
	transfer := a.noteTransfer(decodeKey, accelerator, engineArgs, decodeRows, now)
	var term *whatif.DecodeTerm
	if len(decodes) == 1 && a.ttftDecodeTerm {
		est := a.noteDecodeTerm(decodeKey, accelerator, engineArgs, prefill.DecodeTermCycle{
			Now: now, Prefill: prefillRows, Decode: decodeRows, PromptTokens: modelPrompt, Router: router,
			Settled:         &prefill.Settle{View: a.settleView(), Model: utils.GetNamespacedKey(input.Namespace, input.ModelID)},
			RouterHeld:      input.SchedulerQueue != nil && input.SchedulerQueue.QueueSize > 0,
			HopUnqueued:     a.ttftHopUnqueued,
			SpeculatingHeld: a.ttftDecodeSpeculatingHeld,
			HopWindowMeans:  a.ttftHopWindowMeans,
			// The rest is learned as the planner learns it, forgetting in
			// minutes (prefill.DefaultRestHalfLife).
		})
		t := whatif.TermFromEstimate(est)
		t.StreamSplit = a.ttftStreamSplit
		term = &t
	}
	arrival := modelArrival(input, fleet)
	joint := a.noteJoint(input, fleet, prefills, decodes, prefillRows, decodeRows, arrival, term, now)

	view := &prefill.Settle{View: a.settleView(), Model: utils.GetNamespacedKey(input.Namespace, input.ModelID)}
	// A model the v2 models run for publishes the mean, p90 and p95 beside
	// the objective's percentile (model_published.go).
	statistics := a.modelObserved(input.Namespace, input.ModelID)
	var out []metrics.SLOTTFTReading
	var asks map[string]int
	var roles *roleInputs
	for _, v := range prefills {
		pods := fleet.ready[v]
		rows := rowsOf(fleet.rows, []string{v})
		est, fresh := a.prefillEstimate(input.Namespace, input.ModelID, v, now)
		est = withInvertedVP(est, joint)
		var aFromJoint bool
		if a.sizesPrefill() {
			est, aFromJoint = withJointFixedLatency(est, joint)
		}
		var estimateAt time.Time
		if fresh {
			estimateAt = now
		}
		share, shareOK := rawShare(rows, view, now)
		prompt, _ := prefill.MeanEffectivePrompt(rows, a.sglang(input, []string{v}))
		in := ttftInputs{
			fallback: a.ttftFallbackBand, fallbackBelowFloor: a.ttftFallbackBelowFloor,
			est: est, estimateAt: estimateAt, pods: pods, otherPods: readyPrefill - pods, percent: cfg.SLO.TTFTPercentile(),
			prompt: prompt, spread: a.promptSpread(ttftWindowKey(input.Namespace, input.ModelID, v), rows, now,
				contextTokens(a.engineParams(input.Namespace, input.ModelID, v))),
			shares:   a.noteShare(ttftWindowKey(input.Namespace, input.ModelID, v), pods, share, shareOK, now),
			transfer: a.transferPerToken(transfer, decodeRows, prompt), decode: decode, decodeVariant: decodeVariant,
			transferHeld: a.ttftMeasuredTransfer && a.ttftQuietTransfer && transfer.Held,
			decodeTTFT:   measured, term: term, legacyDecodeSum: !a.ttftDecodeTerm, flow: flow, mismatch: mismatch,
			processorSharing: a.ttftProcessorSharing, routerWait: a.ttftRouterWait, routerWaitInPrefill: a.ttftRouterWaitInPrefill,
			psOnsets: a.ttftPSOnsets, decodeGateCharge: a.ttftDecodeGateCharge,
			gate: input.RouterGate, gateForms: a.gateForms,
			acrossCounts: a.ttftImbalanceAcrossCounts, aFromJoint: aFromJoint, always: a.alwaysAnswer,
		}
		in.tier = a.tierHit(ttftWindowKey(input.Namespace, input.ModelID, v), pods)
		in.outputSpreadUnread = a.outputSpreadUnread(fleet)
		in.e2e = e2eTarget(cfg.SLO)
		p := gateOrPrice(&in, fresh, arrival, target)
		if onTTFTPriced != nil {
			onTTFTPriced(in, arrival, target)
		}
		if a.sizesPrefill() && p.reason == constants.SLOTTFTReasonPriced {
			if n, ok := prefillAsk(in, arrival, target); ok {
				if asks == nil {
					asks = map[string]int{}
				}
				asks[v] = n
			}
		}
		if a.ttftSizesDecode && len(prefills) == 1 && len(decodes) == 1 && in.decode != nil && fresh && in.base.VP > 0 {
			roles = &roleInputs{in: in, rate: arrival, target: target, prefill: v, decode: decodes[0]}
		}
		reading := metrics.SLOTTFTReading{
			Variant: v, Statistic: statistic, Predicted: p.published(), PerReplica: p.perReplica,
			Unmet: p.unmet, VPSource: vpSource(est), Reason: p.reason, Refused: p.currentRefusal(),
			Flags: publishedFlags(p.flags), Joint: joint.reading(),
		}
		if statistics && !math.IsNaN(reading.Predicted) {
			reading.Statistics = defaultTTFTStatistics(in, arrival)
		}
		out = append(out, reading)
		logTTFT(logger, input, v, in, p, arrival, target)
		logJoint(logger, input, v, joint)
	}
	return out, asks, roles
}

// aggregatedUnsupported is a TTFT objective's reading on each aggregated
// variant of a model with no prefill role: no prediction, reason
// aggregated-unsupported (issue #636), so the objective's TTFT reads as
// unsupported, not absent. Nil with none.
func aggregatedUnsupported(variants []string, statistic string) []metrics.SLOTTFTReading {
	if len(variants) == 0 {
		return nil
	}
	out := make([]metrics.SLOTTFTReading, 0, len(variants))
	for _, v := range variants {
		out = append(out, metrics.SLOTTFTReading{Variant: v, Statistic: statistic, Predicted: math.NaN(), PerReplica: math.NaN(),
			Reason: constants.SLOTTFTReasonAggregatedUnsupported})
	}
	return out
}

// onTTFTPriced, when set, is called with each variant's inputs, rate and
// target once they are priced. It is a test hook, nil outside tests, which
// run serially.
var onTTFTPriced func(in ttftInputs, rate float64, target whatif.TTFTTarget)

// promptSpreadWindow is a prefill variant's prompt window, kept once a row has
// carried a histogram: until then it could only read assumed.
type promptSpreadWindow struct {
	window whatif.PromptWindow
	seen   time.Time
}

// promptSpread folds the cycle's rows into the variant's prompt window and
// reads its spread, the what-if CLI's reading of the same traffic; assumed
// with SwitchTTFTMeasuredSpread off. The cycle's mean is not what cv is read
// at: the window's is, so the mean and the histogram cover the same cycles.
// window is the engines' context window, which holds the mass past the
// histogram's last bound (whatif.PromptWindow.SpreadWithin); 0 where unknown.
func (a *Analyzer) promptSpread(key string, rows []domain.ReplicaMetrics, now time.Time, window float64) whatif.PromptSpread {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.prompts[key]
	if w == nil {
		if len(whatif.PoolComputedBuckets(nil, rows)) == 0 {
			return whatif.ReadPromptSpread(nil, 0)
		}
		w = &promptSpreadWindow{}
		a.prompts[key] = w
	}
	w.seen = now
	w.window.Note(rows, int(a.cycle), now)
	if !a.ttftMeasuredSpread {
		return whatif.ReadPromptSpread(nil, 0)
	}
	s := w.window.SpreadWithin(window)
	if !a.ttftPromptSupport {
		s.MaxRatio = 0
	}
	return s
}

// contextTokens is the engines' context window, tokens, from their
// arguments (--max-model-len): 0 with none read, or one the parser could
// not read, as the planner's contextOf reads it.
func contextTokens(params *capacity.EngineParams) float64 {
	if params == nil || params.MaxModelLen <= 0 || slices.Contains(params.Unresolved, "max_model_len") ||
		slices.Contains(params.Unresolved, "context_length") {
		return 0
	}
	return float64(params.MaxModelLen)
}

// transferPerToken is the transfer the pricing reads: 0 with
// SwitchTTFTMeasuredTransfer off, the window's figure with SwitchTTFTQuietTransfer
// on, and the cycle's rows with it off.
func (a *Analyzer) transferPerToken(r prefill.TransferReading, rows []domain.ReplicaMetrics, prompt float64) float64 {
	switch {
	case !a.ttftMeasuredTransfer:
		return 0
	case !a.ttftQuietTransfer:
		return transferPerToken(rows, prompt)
	case !(prompt > 0):
		return 0
	}
	return r.Figure() / prompt
}

// currentRefusal is the model's refusal of the current rate because the rate
// is past what the fleet serves, one of constants.SLOTTFTRefusedReasons, or ""
// with no such refusal. It stands behind an absent prediction with unmet set;
// the reason stays the answer at the target.
func (p ttftPricing) currentRefusal() string {
	if p.atRefused == nil {
		return ""
	}
	if r := ttftReason(*p.atRefused); slices.Contains(constants.SLOTTFTRefusedReasons, r) {
		return r
	}
	return ""
}

// published is the prediction as the series holds it: only with a reason that
// has an answer behind it, so a refusal reads as a reason and not as a number.
func (p ttftPricing) published() float64 {
	if p.rate == nil {
		return math.NaN()
	}
	return p.predicted
}

// gateOrPrice is the variant's pricing, or S1's own reason not to price: no
// estimate from this cycle, or flow control on with no decode side, above whose
// onset TTFT is not priced at all. A variant with no Ready replica goes to the
// model, which names that.
func gateOrPrice(in *ttftInputs, fresh bool, rate float64, target whatif.TTFTTarget) ttftPricing {
	gated := ttftPricing{predicted: math.NaN(), perReplica: math.NaN()}
	if in.pods > 0 {
		switch {
		case !fresh:
			gated.reason = constants.SLOTTFTReasonNoEstimate
			return gated
		case in.flow.State == whatif.FlowControlOn && in.decode == nil:
			gated.reason = constants.SLOTTFTReasonNoDecodeSide
			return gated
		}
		base, refused := whatif.PrefillFromEstimate(in.est)
		if refused != nil {
			fb, ok := fallbackBase(in.fallback, in.est)
			if !ok {
				gated.reason = ttftReason(*refused)
				gated.rateRefused = refused
				return gated
			}
			base, in.fallbackRefused = fb, refused
		}
		in.base = base
	}
	return priceTTFT(*in, rate, target)
}

// sglang reports whether any of the named variants runs SGLang, whose prompt
// P1 reads another way.
func (a *Analyzer) sglang(input domain.AnalyzerInput, variants []string) bool {
	for _, v := range variants {
		if p := a.engineParams(input.Namespace, input.ModelID, v); p != nil && p.Engine == inferenceengine.EngineSGLang {
			return true
		}
	}
	return false
}

// ttftWindowKey is a variant's key in the TTFT windows: namespace|model|variant.
func ttftWindowKey(namespace, modelID, variant string) string {
	return namespace + "|" + modelID + "|" + variant
}

// flowControlName is the flow-control state on the log line.
func flowControlName(s whatif.FlowControlState) string {
	switch s {
	case whatif.FlowControlOn:
		return "on"
	case whatif.FlowControlNoSeries:
		return "no-series"
	}
	return "off"
}

// logTTFT is the variant's line in the cycle log: what was priced, from what,
// and both calls' refusals.
func logTTFT(logger logr.Logger, input domain.AnalyzerInput, variant string, in ttftInputs, p ttftPricing, rate float64, target whatif.TTFTTarget) {
	log := logger.V(logging.VERBOSE)
	if !log.Enabled() {
		return
	}
	var term whatif.DecodeTerm
	if in.term != nil {
		term = *in.term
	}
	nan := math.NaN()
	bound, independent, pooled, floor, beta, rho, theta := nan, nan, nan, nan, nan, nan, nan
	knee, onsetPrefill, onsetDecode := nan, nan, nan
	engineWait, kvPullWait := nan, nan
	// steps is the TTFT step by step (whatif.TTFT.Steps), the planner's
	// rows, and fixedSeconds the fixed steps' sum that came off the target
	// first: on the rate, or on its refusal where they alone reach it.
	var steps string
	fixedSeconds := nan
	if t := p.at; t != nil {
		steps = whatif.StepsWords(t.Steps)
	}
	if r := p.rate; r != nil && r.Basis.TTFT != nil && r.Basis.TTFT.FixedSeconds > 0 {
		fixedSeconds = r.Basis.TTFT.FixedSeconds
	} else if u := p.rateRefused; u != nil && u.Band != nil {
		fixedSeconds = u.Band.Lo
	}
	if t := p.at; t != nil {
		bound, independent, pooled, floor, beta = t.Seconds, t.Independent, t.Pooled, t.Floor, t.DecodeShare
		rho, theta, knee = t.PrefillUtilization, t.WaitScale, t.PrefillKnee
		onsetPrefill, onsetDecode = t.Onsets.Prefill, t.Onsets.Decode
		engineWait, kvPullWait = t.Parts.EngineWait, t.Parts.KVPullWait
		if in.processorSharing && t.WaitScale == 0 {
			// Priced as processor sharing: no first-come wait, so no wait
			// scale. Past a wide prompt spread the answer can be the
			// first-come queue's, which has one.
			theta = nan
		}
	}
	// decodeBaseNet and decodePerTokenNet are D's parts as priced at the
	// prompt: under processor sharing with a decode line, net of the pull,
	// which is its own stage (whatif.DecodeTerm.EngineAt); otherwise the fit
	// read at the prompt.
	var pull float64
	if in.processorSharing && in.decode != nil {
		pull = in.transfer
	}
	decodeBaseNet, decodePerTokenNet := term.EngineAt(in.prompt, pull)
	fleetRate, prefillRate := nan, nan
	var boundBy []whatif.Bound
	if r := p.rate; r != nil {
		fleetRate, boundBy = r.Value, r.Basis.BoundBy
		if r.Basis.TTFT != nil {
			prefillRate = r.Basis.TTFT.PrefillOnlyRate
			if math.IsNaN(knee) {
				knee = r.Basis.TTFT.KneeRate
			}
		}
	}
	refusal := func(u *whatif.Unanswerable) string {
		if u == nil {
			return ""
		}
		return u.Error()
	}
	_, _, fSource := in.imbalance(in.pods)
	cvSource := cvSourceMeasured
	if in.spread.Assumed {
		cvSource = cvSourceAssumed
	}
	log.Info("slo-ttft-variant",
		"modelID", input.ModelID, "namespace", input.Namespace, "variant", variant,
		"reason", p.reason, "target", target.Seconds, "percentile", target.Percentile,
		"rate", rate, "pods", in.pods, "unmet", p.unmet,
		// The model's figures.
		"bound", bound, "independent", independent, "pooled", pooled, "floor", floor, "beta", beta,
		"rho", rho, "theta", theta, "processorSharing", in.processorSharing,
		"engineWait", engineWait, "kvPullWait", kvPullWait, "steps", steps, "fixedSeconds", fixedSeconds,
		"fleetRate", fleetRate, "perReplicaRate", p.perReplica,
		"prefillOnlyRate", prefillRate, "boundBy", boundBy, "knee", knee,
		"onsetPrefill", onsetPrefill, "onsetDecode", onsetDecode, "flags", p.flags,
		// The inputs.
		"vp", in.est.VP, "vpSource", vpSource(in.est), "vpPromptTokens", in.est.VPPromptTokens,
		"estimateAt", in.estimateAt, "a", in.est.A, "aSource", aSource(in.est, in.aFromJoint), "f", p.f, "fSource", fSource, "fRaw", in.shares.largest,
		"fRawLeast", in.shares.least, "fRawWindowFull", in.shares.full, "otherPrefillPods", in.otherPods,
		"prompt", in.prompt, "cv", in.spread.CV, "cvSource", cvSource, "transferPerToken", in.transfer,
		"decodeVariant", in.decodeVariant, "decodeTTFT", in.decodeTTFT.Seconds,
		"decodeTTFTPrompt", in.decodeTTFT.PromptTokens, "flowControl", flowControlName(in.flow.State),
		// The decode term as priced: on no fit, base is the held D, read at
		// heldPrompt and fromITL.
		"decodeBase", term.Engine.Base, "decodePerToken", term.Engine.PerToken, "decodePerStep", term.PerStep,
		"decodeBaseNet", decodeBaseNet, "decodePerTokenNet", decodePerTokenNet,
		"decodeHeldPrompt", term.Engine.HeldPromptTokens, "decodeFromITL", term.FromITL,
		"decodeTermRefused", string(term.EngineRefused), "hopBase", term.Hop.Base, "hopPerToken", term.Hop.PerToken,
		"hopHeldPrompt", term.Hop.HeldPromptTokens, "hopRefused", string(term.HopRefused),
		// Both calls' refusals.
		"rateRefused", refusal(p.rateRefused), "ttftRefused", refusal(p.atRefused))
	if p.at != nil && p.at.NonStreamed != nil {
		logNonStreamed(log, input, variant, *p.at.NonStreamed)
	}
}

// e2eTarget is the policy's end-to-end target for the requests sent with no
// stream, zero with none (config.SLOPolicy.E2E).
func e2eTarget(s *config.SLOPolicy) whatif.E2ETarget {
	if s == nil || s.E2E == nil {
		return whatif.E2ETarget{}
	}
	return whatif.E2ETarget{Seconds: s.E2E.Target.Seconds(), Percentile: float64(s.E2EPercentile()) / 100}
}

// logNonStreamed is the variant's non-streamed requests beside its TTFT line
// (whatif.TTFT.NonStreamed): their share and output length as learned,
// their end-to-end time at the current rate, and the end-to-end target's
// verdict where the policy sets one. Its own line, so the TTFT line keeps
// its fields.
func logNonStreamed(log logr.Logger, input domain.AnalyzerInput, variant string, ns whatif.NonStreamed) {
	nan := math.NaN()
	target, percentile, at := nan, nan, nan
	var unmet bool
	if ns.Target.Set() {
		target, percentile = ns.Target.Seconds, ns.Target.Percentile
		if ns.Refused == "" {
			at, unmet = ns.AtTarget, !ns.Met
		}
	}
	log.Info("slo-ttft-nonstreamed",
		"modelID", input.ModelID, "namespace", input.Namespace, "variant", variant,
		"share", ns.Share, "outputTokens", ns.OutputTokens, "source", ns.Source, "measured", ns.MeasuredSeconds,
		"generation", ns.Generation, "mean", ns.Mean, "p50", ns.P50, "p90", ns.P90, "p95", ns.P95,
		"e2eTarget", target, "e2ePercentile", percentile, "e2eAtTarget", at, "e2eUnmet", unmet, "refused", ns.Refused)
}
