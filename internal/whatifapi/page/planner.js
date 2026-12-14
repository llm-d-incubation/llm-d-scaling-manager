// The capacity planner's page (docs/proposals/capacity-planner.md, "The
// screen"). It holds no model: every figure it shows is one the API returned
// (it computes only the axes' ranges, and which of the two knees is lower to
// place them), and a refused figure is shown as its reason, never as a number.
// Every string from the API goes into the page through esc. Plain JavaScript,
// no library, no request to any origin but the one that served it, by paths
// relative to the page, so that a proxy may serve it under a prefix.
"use strict";

// FLAG_WORDS is every flag the engine raises, in plain words, and what clears
// it. A flag missing here is shown by its name (TestPageNamesEveryFlag).
const FLAG_WORDS = {
  AnsweredRefusal: ["The model refused this figure; it is answered at its band's safe edge (fewer requests a second, more latency, more replicas), and the refusal is named beside it as Refused<reason>.", "the reading the refusal names"],
  SLOBelowFloor: ["The target is under the floor at this replica count: no rate is known to meet it here, so the rate is 0 and a size moves to more replicas.", "a target above the floor"],
  AtLeastFromKnee: ["The rate is the role's lowest known capacity divided by 1.57, the widest band a rate carries: the model refused the figure itself.", "the reading the refusal names"],
  NothingKnown: ["Nothing bounds this figure: a rate is 0 and a latency is unbounded, so no target is met here.", "the reading the refusal names"],
  SLOUnmetAtMax: ["No replica count within the bound meets the targets: this is the largest count searched, and the need is above it.", "a higher bound, a smaller rate or looser targets"],
  LatencyAtLeast: ["The latency is 1.57 times what the model prices at a lower rate, a lower bound of this one: the model refused the figure itself.", "the reading the refusal names"],
  FallbackForTargetBelowFloor: ["The TTFT fallback stands in for a target under a floor that was priced from a lower bound of V_P.", "learn V_P: run at a load that keeps a prefill pod busy for a minute"],
  FallbackSafeSideUnmet: ["No rate met the target on the fallback band's upper side, so this rate's band runs from 0 to it.", "a looser TTFT target, or learn V_P and a"],
  FallbackInterceptClamped: ["The fallback's timing law had an intercept below zero, held at 0.", "timed minutes over a spread of prompt sizes"],
  FallbackLawShort: ["The fallback's timing law rests on fewer timed minutes than its gate, so its band is widened by the shortfall.", "more timed minutes of prefill"],
  FallbackSinglePrompt: ["The fallback's timing law ran one prompt size, so its a is the pod's overhead alone, a lower bound.", "timed minutes over a spread of prompt sizes"],
  SinglePromptBound: ["The prefill was timed at one prompt size: at that size it is priced as measured, at any other on the side that costs more.", "timed minutes over a spread of prompt sizes"],
  FallbackAnchored: ["The fallback's band is held against the TTFT measured at the operating point: up to the prefill work per pod measured there, its upper side is what the measurement says, widening back to the full band by twice that work.", "a measured TTFT at a load nearer this one"],
  LatencyUnbounded: ["The latency has no upper bound here (past capacity, or nothing known): it misses every target.", "fewer requests a second or more replicas"],
  MeasuredTTFTOverTarget: ["The model finds a replica to spare, but the router measured the TTFT over its target here: a fleet that missed its TTFT target has nothing to spare, so no verdict is given.", "a TTFT within its target as measured"],
  ShapeLoadMismatch: ["The measured shape (the last cycles') is more than 20% off the shape of the cycles the load was read from: the load is priced at traffic other than the traffic that made it.", "ask the shape load to price the load at its own cycles' shape"],
  UnvalidatedTTFT: ["The TTFT model is not validated, and its figures are not a bound. On the validation recordings (not this fleet) it read high at an assumed prompt spread and up to 33% low at the spread actually sent; the banner gives the figures.", "a fresh frozen staircase run that validates the model"],
  AssumedVP: ["V_P, the prefill token rate, is the value you typed, not a learned one.", "learn V_P: run at a load that keeps a prefill pod busy for a minute"],
  VPLowerBound: ["V_P comes from a lower bound (the peak under a queue): the limits under-promise.", "a window where a prefill pod is busy without a queue"],
  ExperimentalTTFT: ["Priced with the experimental TTFT model (experimentalTTFT, --experimental-ttft): processor sharing by engine config, router hop from window means, prefill speed raised to the served work. For demonstration, not validated, so every figure on it is outside the validated region.", "the default model: leave experimentalTTFT off"],
  RankMixtureTTFT: ["Priced with the experimental rank-mixture TTFT model (--experimental-ttft=v2): limited processor sharing per prefill rank, mixed over the ranks' measured shares, a fitted KV-deferral wait and a cost per prompt token. Not validated, so every figure reads outside the validated region.", "a validated run of the model"],
  RankMixtureAbstained: ["The experimental rank-mixture model was asked for and abstained: one of its identifiability checks failed, so this TTFT is the planner's own.", "a fit window that identifies the model: 12 h or more, prompts that spread, each rank's own rate and max-num-seqs recorded"],
  RankMixtureShortFitWindow: ["The experimental TTFT model was fitted on a window shorter than 12 hours, because the minimum was lowered (--rank-mixture-min-fit-window) or the identifiability rule was on (--rank-mixture-ident-spread): its own checks read fewer hours and loads than the default asks.", "a recording of 12 hours or more"],
  LimitedPSHeavyTraffic: ["A prefill rank's utilization is above 0.9, where the limited processor sharing approximation is not taken to hold.", "fewer requests a rank, or more ranks"],
  LPSHeavyTail: ["The busiest prefill rank is at a utilization of 0.7 or more and its prompts' tail is heavy (a sojourn tail index under 2): the limited processor sharing form rests on two moments, and its error at so heavy a tail is not known. The figure is priced as before.", "fewer requests a rank, or more ranks"],
  OnsetUnvalidated: ["This resource row's onset (CPU, KV transfer or KV tier) comes from an onset detector that lab curves refuted: it missed a transfer saturation and read a CPU onset that was not there. Reported only; no cap reads it.", "a validated onset detector"],
  MemoryNearLimit: ["A pod's memory is within 15% of its cliff, the limit less 5%: past the limit the pod is killed, not slowed.", "raise the memory limit, or price fewer requests a pod"],
  KVTierOverMemoryLimit: ["The KV offload tier's stated size alone is over the engine container's memory limit less 5%: the tier is charged to the container when it is allocated, so the pod is killed.", "a smaller tier, or a higher memory limit"],
  KVTierOverShm: ["The KV offload tier's stated size is over the /dev/shm emptyDir's sizeLimit, or no memory emptyDir is mounted at /dev/shm: the engine creates the tier there, so it fails at start-up.", "mount an emptyDir of medium Memory at /dev/shm with a sizeLimit above the tier"],
  RelaxationLong: ["The busiest prefill rank takes more than a tenth of the step to settle, so the step's rate is not one it ran at steadily.", "a longer step, or a lighter load"],
  KVDeferralOutside: ["The ranks' utilization is outside the range the KV-deferral wait was fitted over.", "a fit window that covers this load"],
  RankMixtureMeasuredShape: ["The experimental TTFT model drew its non-queue part's shape from the measured parts (the prefill engine's pre-queue overhead, the decode engine's first token and the router's remainder) at its own fitted level, so the step's mean is unchanged and only its spread moved (--rank-mixture-measured-shape). Not validated.", "a scored check of the measured shape"],
  RankMixtureFitP90Closed: ["The experimental TTFT model closed its fit window's own p90 gap after calibrating its spread, with its constant floored at the fixed latency the window measures outside the prefill queue (--rank-mixture-fit-p90-closure). Not validated.", "a scored check of the p90 closure"],
  RankMixturePerRequestSlope: ["The experimental TTFT model moved each request's non-queue part with its own prompt at the slope its fit window's steps show within them, not at the slope between steps, which sets only the level, so the step's mean is unchanged (--rank-mixture-per-request-slope). Not validated.", "a scored check of the per-request slope"],
  RankMixtureSlowestPod: ["The experimental TTFT model read its p90 and p95 at the slowest pod, by how far its fit window measured that pod's TTFT above the pool, not over the pooled pods; the mean is unchanged (--rank-mixture-slowest-pod). Not validated.", "a scored check of the slowest-pod read"],
  RankMixtureStructural: ["The experimental TTFT model priced the TTFT as a fixed latency, the router's hop, the step's measured engine queue and a cost for each uncached, device-cached and host-cached token, the costs fitted across the prefill pods within each step, in place of its constant, its prompt slope and its KV-deferral wait (--rank-mixture-structural). Not validated.", "a scored check of the structural TTFT"],
  RankMixtureStructuralLevel: ["The experimental TTFT model moved its mean onto the structural TTFT level (a fixed latency, the router hop, the step measured engine queue and a cost for each uncached, device-cached and host-cached token, fitted across the prefill pods within each step), and each quantile by the same ratio, so its quantiles over the mean are its own (--rank-mixture-structural-level, on by default in v2 backtests). Provisional: client CV, confirmation pending.", "a scored check of the structural level"],
  RankMixtureStructuralHeld: ["The structural TTFT held a per-token cost at the value of the fit in use, because its fit window did not vary that tier's tokens enough between pods to fit it (learner replay only: the planner's backtest holds no cost).", "a fit window whose pods differ more in that tier's tokens"],
  RankMixtureKVWaitMean: ["The experimental TTFT model fitted its KV-deferral wait to the engines' measured mean queue time and the share waiting over 0.3 s, in place of the 0.3 s and 1 s edges alone (--rank-mixture-kv-wait-mean). Not validated.", "a scored check of the KV-wait mean"],
  RankMixtureSpreadUnidentified: ["The experimental TTFT model's self-check folds did not solve for its spread, so it was priced at a spread of 1 instead of abstaining (--rank-mixture-ident-spread).", "a fit window whose loads identify the spread"],
  RankMixtureLoadExtrapolated: ["The experimental TTFT model priced this step at a rate above the highest rate its fit window was fitted at: priced all the same, past the loads the fit saw.", "a fit window that reaches this load"],
  AggregatedAtCompletions: ["The aggregated model priced this step at what the pods completed, because the step read no router arrival rate: a load past the knee reads there as one at about the knee, and is not refused.", "a recording with the router's arrival rate"],
  AggregatedTPOTLine: ["Priced with the experimental aggregated TPOT line (--agg-tpot-line): the aggregated pods' step time read from their own ITL against the KV fill or the running sequences and the prefill tokens a step, at each pod's share of the rate, over one plus its accepted drafts a step. Off by default and never validated, so the figure is outside the validated region.", "nothing: drop --agg-tpot-line for the planner's own mean TPOT"],
  RankMixtureAggStructural: ["Priced with the aggregated model's experimental structural level (--rank-mixture-agg-structural): a fixed latency plus the step's measured router processing and engine queue plus seconds a prompt token, fitted across the pods within each step. Off by default and never validated, so the figure is outside the validated region.", "nothing: drop --rank-mixture-agg-structural for the aggregated model's own level"],
  RemainderRestPastFit: ["Most of the router's remainder is a part no series measures, and this rate is past the fit window's top: that part is a line read over the fit window's loads only.", "a fit window that covers this load"],
  TPOTDistribution: ["Priced with the experimental per-request TPOT distribution (--experimental-tpot=v2): lognormal around the planner's mean TPOT, spread by the decode replicas' differences and by how few speculative steps a short request takes. Not validated, so every figure reads outside the validated region.", "a validated run of the model"],
  TPOTDistributionShortFit: ["The experimental TPOT distribution was fitted on fewer than 24 five-minute steps, because the minimum was lowered (--tpot-dist-min-fit-steps): its renewal coefficient and self-check folds read fewer steps than the default asks.", "a fit window of two hours or more"],
  TPOTDistributionAbstained: ["The experimental TPOT distribution was asked for and did not price: max-num-seqs was not read, sequences would wait for a slot, the fit window was too short, or its spread was not identified. This percentile is the planner's own.", "a fit window of two hours or more with the router's TPOT histogram, the decode pods' output lengths and max-num-seqs recorded"],
  VPFromPlateau: ["V_P comes from the occupancy plateau, with no queue: experimental (prefillVPPlateau, --prefill-vp-plateau) and never validated, so every figure on it is outside the validated region.", "a window where a prefill pod queues for compute"],
  VPAboveSlopeBound: ["V_P is above what the low-load fit allows: one of the two readings is wrong.", "more low-load readings, or a busy-minutes reading of V_P"],
  VPScaledToPrompt: ["V_P was read at another prompt length and rescaled along the fitted curve.", "a V_P reading at this prompt length"],
  VPShapeMoved: ["V_P was read at a prompt length far from this one and held: on longer prompts it over-promises.", "a V_P reading at this prompt length"],
  PrefixHitAtCount: ["The prefix-cache hit was measured at another prefill pod count. With fewer pods each pod's cache holds less of the shared prompts, so the hit is priced lower, at a safe floor, and each request computes more prompt tokens.", "a recording at this prefill pod count"],
  PrefixHitHeld: ["The prefix-cache hit was measured at fewer prefill pods and is kept as it was. With more pods each pod's cache holds more of the shared prompts, so the real hit is likely higher and the capacity shown is likely low.", "a recording at this prefill pod count"],
  VPPromptNotCovered: ["The prefill speed was learned at different prompt lengths, more than 1.2 times away from this one: no TTFT is priced from it, and the knee is outside the validated region.", "a V_P reading at this prompt length"],
  AssumedImbalance: ["The load imbalance f between prefill pods is assumed, not learned.", "a window with per-pod prefill load"],
  AssumedPromptSpread: ["The prompt-length spread (cv) is assumed, not read from a histogram.", "a prompt-length histogram (recorder R1)"],
  SpreadBeyondProcessorSharing: ["The prompt spread is wider than processor sharing was validated at: TTFT is the larger of the processor-sharing and first-come prices.", "nothing: a property of the traffic"],
  ChunkedTailShared: ["The first-come prefill wait is priced from the prompts up to the engines' step budget; the longer ones, computed a chunk a step, are priced as sharing the pod. Not validated.", "leave --prefill-chunked-tail-ps off"],
  PrefillQueueTail: ["The prefill side is priced from the measured prompt sizes: each prompt's own time stretched by its pod's load, behind each pod's queue wait, mixed over the pods. Not validated.", "leave --prefill-queue-tail off"],
  PrefillV3: ["The prefill side's v3 parts: each request's whole prompt through its front and the router's prompt-linear steps, the decode pod's TTFT in its measured shape, and the queue as one law on the load and the tier share, ranked with the prompt. Not validated.", "leave --prefill-v3 off"],
  QueueRankPrior: ["The queue's rank with the prompt is the prior, not a fit: too few rows read it. The band is widened.", "leave --prefill-v3 off"],
  TransferOmitted: ["The KV transfer time is not in the TTFT: it over-promises by it.", "collect nixl_xfer_time_seconds"],
  TransferHeld: ["The KV transfer time was read on earlier cycles and held.", "a quiet reading of the transfer at this load"],
  DecodeSideOmitted: ["Decode's part of the TTFT (its admission wait and first token) is left out: the TTFT over-promises.", "a decode ITL line or the decode engine's TTFT"],
  DecodeTTFTUnmeasured: ["Decode's TTFT was not measured, so the KV pull and first token are left out (25% to 65% on the recordings).", "the decode engine's TTFT histogram"],
  DecodeQueueUnread: ["The decode engine does not say why requests wait, so a decode TTFT measured while decode was queueing is not caught: the floor may be a queue.", "vLLM v0.20.0 or later, which reports the capacity wait"],
  DecodeEngineMeasured: ["Decode's part of the TTFT is the decode engine's measured TTFT, in place of the admission wait.", "a decode ITL line"],
  DecodeTermOmitted: ["The decode engine's TTFT has no fit: the older, smaller sum stands for it, and the TTFT over-promises.", "readings of the decode engine's TTFT across load"],
  DecodeStepSlopeAssumed: ["The decode term rises with an assumed slope from where it was measured.", "readings of the decode engine's TTFT across load"],
  DecodeTermStepLaw: ["Decode's TTFT is the step law: a fixed part and the KV transfer, learned on this deployment, plus k decode steps at the priced load, k pooled across deployments.", "nothing: the law is learned"],
  DecodeStepCountPrior: ["The step law's k, the decode steps before the first token, is the prior read from data on other fleets.", "readings of the decode engine's TTFT across load"],
  DecodeTermFloored: ["The decode term read under the older sum, which stands in its place: its fit does not hold here.", "readings of the decode engine's TTFT at this prompt"],
  DecodeTermPrefixHits: ["Prefix-cache hits are high: the decode term reads low.", "nothing: a property of the traffic"],
  RouterHopAssumed: ["The router-to-engine hop is an assumed constant, not a fit.", "a settled fit of the router hop"],
  RouterRestLearned: ["The router hop has no fit: the time outside both engines is the router's measured rest, a level no replica count changes.", "a settled fit of the router hop, or --assume-router-hop"],
  OutputSpreadUnread: ["The output-length spread was not read: KV per request may over-promise by 7% to 44%.", "an output-length histogram"],
  FlowControlThresholdsAssumed: ["The router's flow-control gate was not given: its defaults (queue 5, KV 0.8) are assumed.", "--router-config with your EPP configuration"],
  GateFormAssumed: ["The decode stage's gate form is assumed: the router's decode-stage detector was not read.", "--router-config with your EPP configuration"],
  FlowControlInferredOff: ["Flow control is taken as off because its queue series is missing (a scrape gap looks the same).", "scrape the router's flow-control series"],
  AboveFlowControlOnset: ["The rate is past where the router starts holding requests: the TTFT there is priced per pod and is not proven conservative.", "a lower rate, or more prefill replicas"],
  FlowControlWaitPriced: ["The router's wait is priced with the experimental switch: argued, not measured.", "a staircase step with a real router wait"],
  HeldByDecodeAdmission: ["Decode admission's wait holds the prefill limit down: add a decode replica, not a prefill one.", "one more decode replica"],
  DecodeOnsetUnchecked: ["The decode gate's onset could not be placed: the answer may stand above it.", "price with the decode role"],
  AssumedTPOTRatio: ["The TPOT percentile is the mean times a ratio R_q you assumed.", "the router's per-request TPOT histogram (recorder R1)"],
  AnalyticTPOTTail: ["The TPOT percentile is the mean times R_q from the decode's own state (its line, its fill and, on a speculating engine, the measured acceptance), not from a TPOT histogram; a replica answer adds a calibrated margin.", "nothing: it needs no histogram"],
  CoarseTPOTBucket: ["R_q was read off a histogram bucket wider than a quarter of the mean: the bucket grid sets it.", "finer TPOT histogram buckets"],
  EngineTPOTHistogram: ["R_q comes from the engine's TPOT histogram, not the router's.", "the router's per-request TPOT histogram"],
  MeanBoundedTPOTPercentile: ["R_q was read below its coarse histogram bucket's edge, at the most the window's mean allows: never below the true percentile, but still wide.", "finer TPOT histogram buckets"],
  P90BoundedTPOTPercentile: ["this percentile reads the p90's R_q off the same coarse histogram bucket: priced at the p90's ratio, an upper bound, not the percentile itself.", "finer TPOT histogram buckets"],
  GlobalTPOTRatio: ["Too few windows were read at this fill: R_q is the one read over every fill.", "readings at this load"],
  BelowFittedBand: ["The fill is below the band the ITL line was fitted over: TPOT is read at the band's bottom, a safe floor.", "readings at lower fill"],
  KVBoundSlots: ["Decode slots are set by KV capacity, an approximation.", "nothing: a property of the fleet"],
  DecodeServedFloor: ["Decode's knee is held to at least the rate the decode pods served stably (every request served, none preempted, TPOT within target), scaled by the count: the line alone read it lower. Past the line's own knee the fill is the slots' full one; no TPOT is read lower.", "nothing: a measurement of the fleet"],
  BorrowedLine: ["The ITL line was borrowed from another variant with the same engine configuration.", "this variant's own readings"],
  TTFTFallback: ["The TTFT model refused for want of an input it reads only under a capacity queue or at low load: the TTFT is priced with V_P and a from the per-rank request-time law, with a calibrated band; rates are sized on the band's upper side.", "a V_P read under a capacity queue and a fixed latency read at low load"],
  FallbackForNoPrefillCapacity: ["The TTFT fallback stands in for a refused V_P: the pods never queued for capacity, so V_P is the law's capacity (or the served peak where higher).", "minutes queued for capacity"],
  FallbackForNoFixedLatency: ["The TTFT fallback stands in for a refused fixed latency a: a is the law's intercept plus the engine's overhead.", "low-load minutes, or timed minutes whose prompts spread"],
  FallbackForPastLowerBoundKnee: ["The TTFT fallback prices a rate past a knee read from a lower bound of V_P.", "minutes queued for capacity"],
  FallbackAboveServed: ["The rate asks a pod for more prefill work than any pod was seen to serve: the law is extrapolated and the band's upper side widened by the ratio.", "a window that served this load"],
  FallbackVPAtServedPeak: ["The pods served more than the law's capacity: the fallback's V_P is the served peak, a lower bound, so the prompt's work and the queue read high.", "minutes queued for capacity"],
  FallbackSlopeUncertain: ["The law's per-token slope has a standard error above a tenth of it.", "more timed minutes with spread prompts"],
  FallbackLawHeld: ["The minutes kept read no law (their prompts do not spread): the last law read stands.", "timed minutes whose prompts spread"],
  DecodeFallbackLine: ["No full ITL line fits: decode is priced on a line through the floor read below the band with its readings' slope, provisional, with a calibrated band (its model class's, shown with the figure).", "a window where decode ran at more than one load"],
  DecodeFallbackHeld: ["The decode readings that drew the fallback line aged out (a reading is taken only at a fill at or above the band's floor and is kept 30 minutes), so the last line they gave is held.", "decode run at a fill at or above the band's floor"],
  DecodeClassPrior: ["Too few readings for any decode line of its own: decode is priced on its model class's prior, a line through the latest readings at the slope its class holds, provisional, with the prior's calibrated band.", "a few minutes of decode readings at its load"],
  HeldLine: ["The ITL line was held from an earlier fit: the window had too few readings.", "a window with more steady readings"],
  TierUnstable: ["Resamples fit the ITL line at another tier and move the answer by more than 5%.", "more steady readings"],
  LineNearGate: ["The ITL line sits near the tracker's gate; the answer does not care which side (informational).", "nothing"],
  ExtrapolatedFill: ["The fill is above the highest fill the ITL line was read at: extrapolated.", "readings at higher load"],
  PastMeasuredSequences: ["Each decode replica would run more sequences than any replica was measured to run, times the class's edge band (the narrowest of its class prior's band, its class's fallback band and its line's): the TPOT is the line read past its data, an estimate within that band, and no count is sized there.", "a replica measured running this many sequences"],
  ExtrapolatedBelowFloor: ["Each replica runs fewer sequences than any reading of the floor below the band ran: the figure is held to that floor extended down to this count, an extrapolation.", "readings at this light a load"],
  AtTPOTFloor: ["At its floor: more decode pods do not lower TPOT at this load. Each pod already runs at the lowest step time its readings show for this many sequences.", "nothing: a property of the model at this load"],
  TPOTPercentileUnresolved: ["The TPOT percentile target lies inside the histogram bucket the floor's percentile is read from: the floor is that bucket's upper edge, so the target may be met, and the planner cannot tell. It is not said to be unreachable.", "a target at or above the bucket's upper edge, or a histogram with finer buckets around the target"],
  TargetWithinFloorError: ["The TPOT target is under the lowest TPOT measured by less than the ITL line's own error: the two cannot be told apart. The rate is read between that floor and the floor extended below the loads it was measured at, so the decode it sizes can run at the floor, above the target: the target is not met as priced.", "a target at or above the floor, or readings at fewer sequences a pod"],
  AssumedShape: ["Priced at a prompt or output length you set, not the measured one.", "price at the current mix"],
  ExtrapolatedShape: ["The request shape is outside the prompt and output lengths the source saw: the figures extrapolate the learned lines past the traffic they were fitted on.", "a source that served this shape"],
  DecodeOnly: ["The prefill side is not priced: the report judged decode alone, gives no fleet rate at the SLO, and never calls the fleet over-provisioned.", "a learned or assumed prefill speed (--assume-vp)"],
  TailPastPromptHistogram: ["A TTFT percentile above p95 on a prompt spread no histogram measured: the tail rests on the assumed spread.", "a source with a computed-prompt histogram"],
  EdgeBeyondContext: ["A bucket's edge is past the engines' context window (--max-model-len): they refuse prompts that long, and this \"if all traffic were\" line prices traffic they would not serve.", "an edge within the context window"],
  PullUnseen: ["The prefill load is past the pull table's highest bucket: the pull reads low.", "readings at higher prefill load"],
  OverheadMeasured: ["The fixed overhead comes from the prefill pods' histograms.", "nothing (informational)"],
  AssumedPoissonArrivals: ["Arrivals are taken as Poisson: on bursty traffic the TTFT over-promises.", "a stated arrival burstiness (Ca²)"],
  AssumedArrivalCV2: ["The arrival burstiness Ca² is a value you set.", "nothing: a stated assumption"],
  AssumedA: ["a, the fixed latency, is the value you typed, not a learned one.", "a low-load window that fits a"],
  AFromEngineTiming: ["a, the fixed latency, was fitted from the engine's own prefill timing on a fleet too busy for low-load minutes, not from quiet minutes.", "a low-load window that fits a"],
  AssumedITLB: ["The decode ITL line's intercept B, its latency per token with the cache empty, is the value you typed or the one the floor below the band gives, not a measured one; the slope was refitted through it.", "a recording whose decode line measured its own B (a full fit)"],
  BusiestRankFill: ["The decode ITL line, its band and every fill named were read at the busiest rank of a data-parallel MoE engine, whose ranks step in lockstep; a replica holds the sequences of its mean fill, the busiest rank's over the ratio read.", "a recording of the engine at data parallelism one, or the switch off"],
  ITLSequenceAxis: ["The decode KV fill of this fleet cannot carry the ITL line (latent attention, a batch cap that binds before the KV, or a cache that never fills into the band), so the decode ITL was read from a line against the running sequences a pod holds, at the KV a request holds as priced.", "a fleet whose KV fill spans the ITL band"],
  ITLPrefillShare: ["The aggregated pods' decode line was fitted with the prefill they interleave taken out, and stretched at the prefill share of the rate priced, from the pods' own low-load prefill cost a token.", "a fleet whose pods serve one role"],
  ITLBatchTerm: ["The decode ITL was read as the line plus a term that grows with the batch per engine rank past a roofline, fitted on the line's residuals over the running request counts.", "a recording whose rows cannot tell the term from the line's slope"],
  VPFromEarlierInWindow: ["V_P is a peak under a prefill queue read earlier in the recording than the 6 hours the controller keeps; the assumed line says when. It is a lower bound.", "a prefill queue in the last 6 hours"],
  KneeAtServedWork: ["The prefill knee rests on a lower bound of V_P and was raised to the rate the prefill pods' sustained computed-token work serves at the prompt priced: the knee is at least that rate.", "a V_P learned under a prefill queue, or --assume-vp"],
  ServedWorkUnsteady: ["The prefill knee rests on a lower bound of V_P and was not raised: the prefill pods served at this count only with their backlog growing, which is not a rate they hold.", "five minutes at this prefill count with the prefill backlog steady"],
  VPAtServedWork: ["V_P was raised for the TTFT with a prefill knee floored at the prefill pods' sustained work: the TTFT is priced from the V_P that knee rests on, still a lower bound.", "a V_P learned under a prefill queue, or --assume-vp"],
  PSByEngineConfig: ["The prefill queue was priced as processor sharing because the prefill engine's flags say it shares its steps: chunked prefill with several prompts at once.", "slo-ttft-ps-by-engine off, or flags that say otherwise"],
  PSSlotsExceeded: ["At this rate the busiest prefill pod likely holds more prompts than it runs at once, so the price is the larger of processor sharing's and first come's.", "a rate further under the knee"],
  AdaptedBandFloor: ["The decode ITL line was read over a KV-fill band whose floor the replay lowered to the fleet's fill, below the policy's floor.", "readings at the policy's fill floor or above"],
  TierLoadUnmeasured: ["The prefill pods served part of the prompt from a host, disk or peer cache tier, and no KV transfer series priced loading it: TTFT leaves that load out and reads low by it.", "a recording with the KV offload, tiering or NIXL transfer series on the prefill pods"],
  TierSplitUnread: ["The prefill pods computed much less than the whole prompt, and the recording has no cached tokens by tier: TTFT leaves out the load of any hit from outside the GPU.", "a recording with vllm:prompt_tokens_cached_by_source on the prefill pods"],
  ResidenceUnread: ["The decode residence leaves out the KV pull: the decode engine read no TTFT, read it with requests waiting for decode capacity, or did not say why its requests waited (an engine without num_requests_waiting_by_reason), so the decode reads a lower fill than it holds.", "a decode engine TTFT read with no decode backlog, from an engine that reports why requests wait"],
  PromptSpreadAbovePeak: ["The prompt cv is past the peak for this percentile: a larger cv can price a shorter floor and a higher rate.", "a measured prompt spread"],
  PromptSpreadClamped: ["The measured prompt spread was clamped at its stop.", "a prompt histogram with wider bounds"],
  RoutingBound: ["One prefill pod takes most of the work: more pods would mostly sit idle behind the router.", "fix the routing, not the replica count"],
  ImbalanceNotSustained: ["The imbalance f was high but has not held over the window: priced at it, the cautious side.", "a longer window"],
  FlowControlMismatch: ["The declared flow-control setting disagrees with the router's series: priced as declared.", "match the policy to the router"],
  LineMismatch: ["The recording's readings do not support the ITL line: the figure is printed, flagged.", "a window with readings across the load"],
  MoEDataParallel: ["A MoE engine with expert parallelism and several data-parallel ranks: the ranks step together at the busiest one's pace, but the fill priced is their mean, so the busiest rank can run out of KV first.", "nothing yet: the busiest rank is not modeled"],
  StepBudgetBindsBatch: ["The batch priced, times the tokens each sequence takes a step (1 plus the speculative tokens), is past the engine's step token budget: the engine runs fewer sequences than the knee assumes.", "a larger --max-num-batched-tokens, or --batch-cap at the budget's batch"],
  PastCUDAGraphCeiling: ["The batch priced is past the largest the engine captures a CUDA graph for, or the engine runs no graphs: those steps run eager and slower than the line.", "a capture size at or above the batch"],
  HybridAttention: ["The model mixes full attention with sliding-window, chunked or linear layers: the KV a request holds and the ITL line are not those of full attention.", "nothing yet: hybrid attention is not modeled"],
  MLAAttention: ["The model uses multi-head latent attention: KV is small, so the batch cap or the step budget, not the KV, usually bounds the batch. The CLI's flags line says which.", "nothing (informational)"],
  HostBoundTPOTTail: ["The engine's latency per token with an empty cache is under 5 ms: the TPOT percentile's tail is host jitter and reads low.", "a mean TPOT target"],
  KVConnectorUnmodeled: ["A KV connector other than NIXL: the transfer was modeled on NIXL only.", "nothing yet"],
  KVOffload: ["KV offloading past GPU memory: capacity is priced on the GPU's KV only, and a request served from the offload tier is slower than the line.", "nothing yet"],
  SGLangNoMixedChunk: ["An aggregated SGLang pod without --enable-mixed-chunk: a prefill step stalls every running sequence.", "--enable-mixed-chunk"],
  ExtensibleKVCache: ["vLLM's extensible KV cache: the KV capacity read at start-up can grow while the engine runs.", "--no-enable-extensible-kv-cache, or a recording of the grown cache"],
  DefaultBatchCapBelowRelease: ["The batch cap priced is the parser's default of 256, but this vLLM release runs 1024 on this accelerator: the decode figures can ask for up to 4 times too many replicas.", "--max-num-seqs on the engine, or --batch-cap"],
  BatchCapUnresolved: ["The engine sets --max-num-seqs, but its value could not be read, so the batch cap priced is the parser's default: the engine may run fewer sequences, and the decode figures can ask for too few replicas.", "--batch-cap with the engine's value, or --max-num-seqs as a plain number"],
  DecodeLoopGain: ["The KV fill this load holds feeds the decode ITL back into itself (the loop gain), so a slope 5% off moves this TPOT by a quarter or more: the figure is priced all the same, but it rests on the slope.", "a lower load, or a recording measured at this load"],
  KVFewFullContexts: ["An engine rank's KV cache holds at least one request at max_model_len but fewer than two: vLLM starts it, and a second request of the full context preempts the first.", "more KV memory a rank, or a lower --max-model-len"],
  BatchBeyondFit: ["At this load a decode pod runs more sequences than the most the rows its ITL line was fitted on held: ITL also rises with the batch, which the line does not carry, so TPOT may read low and the decode knee high. The figure is priced all the same.", "a recording that runs this many sequences a pod"],
};

// BUCKET_NOTE is what the per-bucket lines are, every time they are drawn.
const BUCKET_NOTE = "If all traffic were bucket b: each line is its own fleet's answer, every prompt at the bucket's upper edge. Not the mix; no limit is read from it.";

// TERM_NAMES are the inputs' names as the page shows them.
const TERM_NAMES = {
  vp: "V_P", a: "a", imbalance: "f", promptTokens: "prompt", promptCV: "prompt cv",
  transferSecondsPerToken: "KV transfer", routerHop: "router hop", itlA: "ITL a", itlB: "ITL b",
  itlLine: "ITL line", itlBFloor: "ITL b from the floor", capacityTokens: "KV capacity", kvPerRequest: "KV per request", batchCap: "batch cap", maxModelLen: "context window",
  tpotRatio: "R_q", prefill: "prefill",
};

// PAGE_TTFT and PAGE_TPOT, the objectives set where the policy sets none,
// are panelcore.js's: the capacity panel sets the same.

const TTFT_STATS = ["mean", "p50", "p90", "p95", "p99"];
const TPOT_STATS = ["mean", "p50", "p90", "p95", "p99"];

// state is the page's: the sources, the inputs loaded, the knobs, the last
// plan drawn, the question asked (mode: "plan", what a fleet serves, or
// "size", what fleet a rate needs), the last size answered, the plan pinned
// as A to compare against (pin), whether the last price or size failed
// (priceFailed), and the link whose knobs a load is to apply (link).
const state = {sources: null, inputs: null, plan: null, k: null, inFlight: false, dirty: false, seq: 0, dragging: false,
  mode: "plan", modeSeq: 0, size: null, abort: null, pin: null, priceFailed: false, link: null};

// SIZE_BOUND is the replicas a role a size searches up to unless you set
// another: the API's default.
const SIZE_BOUND = 32;

const el = id => document.getElementById(id);

// esc, which every string from the API passes through on its way into the
// page, is in scenario.js, loaded first.

// val is a figure's value, or null where it is refused or absent.
function val(f) {
  return f && !f.refused && typeof f.value === "number" ? f.value : null;
}

// why is a refused figure's reason, with its detail.
function why(f) {
  if (!f) return "not priced";
  if (!f.refused) return "";
  if (f.refused.reason === "NoPrefillCapacity") return noPrefillWords(f.refused);
  return f.refused.reason + (f.refused.detail ? ": " + f.refused.detail : "");
}

function fmtRate(v) {
  if (v == null) return "refused";
  const a = Math.abs(v);
  return v.toFixed(a >= 100 ? 0 : a >= 10 ? 1 : 2) + " r/s";
}

function fmtSec(v) {
  if (v == null) return "refused";
  if (v < 1) {
    const ms = v * 1000;
    return ms.toFixed(ms >= 100 ? 0 : 1) + " ms";
  }
  return v.toFixed(2) + " s";
}

function fmtNum(v) {
  if (Math.abs(v) >= 1000) return Math.round(v).toLocaleString("en-US");
  return String(Number(v.toPrecision(4)));
}

// figPlain is a figure as plain text: the number, or "refused (reason)". A
// figure whose estimate is a bound (a TTFT near an uncertain knee) is the
// bound, "≥ x", never its own value as a point.
function figPlain(f, fmt) {
  const v = val(f);
  if (v != null && f.estimate && f.estimate.bound && typeof f.estimate.value === "number") return estimatePlain(f.estimate, fmt);
  if (v != null && f.estimate && f.estimate.source === "model-near-knee") return fmt(v) + ", near an uncertain knee: " + estimatePlain(f.estimate, fmt);
  if (v != null) return fmt(v) + estimateBandPlain(f.estimate, fmt);
  if (f && f.estimate && typeof f.estimate.value === "number") return estimatePlain(f.estimate, fmt);
  return "not estimated" + (f && f.refused ? " (" + plainReasonWord(f.refused) + ")" : "");
}

// ESTIMATE_SOURCE is each estimate source in plain words (Figure.estimate).
const ESTIMATE_SOURCE = {model: "model", trend: "trend fit of the measured steps",
  bound: "past the load measured: the trend at its edge", "model-near-knee": "model near an uncertain knee"};

// estimateBandPlain is an estimate's band as "±40 %" for a point, or the
// side a bound's band reaches: "" with none. A "±" is printed only where
// the band carries a spread, a point's: a bound's band is one-sided, and a
// point with no spread (a headroom, which can be 0 or below) is its two
// ends. A band too wide to plan on (band.wide) is named so, as a range, and
// an at-most bound with one is said not to be reliable. fmt is the unit's
// format: seconds for a latency (the default), r/s for a limit.
function estimateBandPlain(e, fmt = fmtSec) {
  const b = e && e.band;
  if (!b) return "";
  const cov = Math.round(b.coverage * 100) + " %";
  const times = "×" + fmtNum(b.factor);
  const hi = typeof b.hi === "number" ? fmt(b.hi) : "unbounded";
  if (e.bound === "atLeast") return " (" + cov + ": at least " + fmt(b.lo) + (b.wide ? "; band too wide to plan on" : "") + ")";
  if (e.bound === "atMost") {
    if (b.wide) return ", not reliable: held-out figures exceeded such a bound by up to " + times;
    return " (" + cov + ": at most " + hi + ")";
  }
  if (b.wide) return " (band too wide to plan on: between " + fmt(b.lo) + " and " + hi + ")";
  if (typeof b.spread !== "number") return typeof b.hi === "number" ? " (" + cov + ": between " + fmt(b.lo) + " and " + hi + ")" : "";
  return " ±" + Math.round(b.spread * 100) + " %";
}

// estimatePlain is a refused figure's estimate in plain words: "≈ 2.1 s
// ±40 % (trend fit of the measured steps; model refused: no prefill speed
// learned)", "≥" or "≤" for a bound.
function estimatePlain(e, fmt) {
  const sign = e.bound === "atLeast" ? "≥ " : e.bound === "atMost" ? "≤ " : "≈ ";
  // A refused fleet limit read off a role the model priced is that role's
  // figure, not the model's for the fleet.
  const why = [e.source === "model" && e.modelRefused ? "the model's figure for the lower role" : ESTIMATE_SOURCE[e.source] || e.source];
  if (e.modelRefused) why.push("model refused: " + plainReasonWord({reason: e.modelRefused}));
  if (e.band && e.band.calibration === "own-fit") why.push("band from the recording's own steps only");
  if (e.band && e.band.calibration === "untested") why.push("band not yet tested on held-out recordings");
  if (e.band && e.band.calibration === "span") why.push("band from the model's span over V_P and f, not tested on held-out figures");
  if (!e.band) why.push("no calibrated band");
  return sign + fmt(e.value) + estimateBandPlain(e, fmt) + " (" + why.join("; ") + ")";
}

// figText is figPlain escaped, for HTML.
function figText(f, fmt) {
  return esc(figPlain(f, fmt));
}

// spanPlain is a figure's span over V_P and f, for a rate, as plain text.
function spanPlain(f) {
  const s = f && f.sensitivity;
  if (!s) return "";
  const lo = s.lo != null ? fmtRate(s.lo) : "refused (" + s.loRefused + ")";
  const hi = s.hi != null ? fmtRate(s.hi) : "refused (" + s.hiRefused + ")";
  // Ends that print the same are one figure: V_P and f do not move it.
  if (lo === hi) return lo + " whatever the prefill speed and load imbalance";
  return lo + " to " + hi + " over the uncertainty range";
}

// spanText is spanPlain escaped, for HTML.
function spanText(f) {
  return esc(spanPlain(f));
}

// shapeOf is what the plan was priced at, in words, read from the scenario
// the API priced, never from the knobs: the current mix, or a stated shape.
function shapeOf(p) {
  const m = p.scenario.mix;
  if (!m || m === "observed") return "the current mix";
  const parts = [];
  if (m.promptTokens) parts.push(`a ${fmtNum(m.promptTokens)}-token prompt`);
  if (m.outputTokens) parts.push(`a ${fmtNum(m.outputTokens)}-token output`);
  const flagged = (p.limits.fleet.flags || []).includes("AssumedShape") ? ", AssumedShape" : "";
  return parts.join(" and ") + " (stated shape" + flagged + ")";
}

// SHOWN_FLAGS change how far to trust a figure, so they are shown beside it;
// the rest are counted there and listed in the flags drawer. UnvalidatedTTFT
// is the banner, on every TTFT figure.
const SHOWN_FLAGS = new Set(["AboveFlowControlOnset", "FlowControlWaitPriced", "SpreadBeyondProcessorSharing", "HeldByDecodeAdmission",
  "AssumedTPOTRatio", "AssumedVP", "AssumedA", "AssumedShape", "AssumedPromptSpread", "AssumedImbalance", "AssumedArrivalCV2",
  "BatchBeyondFit", "AtTPOTFloor", "TargetWithinFloorError"]);

// flagChips is a figure's flags: the ones that change its trust by name,
// with their words on hover, and how many more the drawer lists.
function flagChips(f) {
  const flags = (f && f.flags) || [];
  const shown = flags.filter(n => SHOWN_FLAGS.has(n)), rest = flags.filter(n => !SHOWN_FLAGS.has(n) && n !== "UnvalidatedTTFT");
  return shown.map(n => `<span class="chip flagged" title="${esc(flagTitle(n, f))}">${esc(n)}</span>`).join(" ") +
    // The rest are in the Flags drawer: no "+N more" chip beside a figure.
    "";
}

// flagTitle is a flag's words on hover, with the batches a BatchBeyondFit
// figure carries.
function flagTitle(n, f) {
  const words = (FLAG_WORDS[n] || [n])[0], b = f && f.batchBeyondFit;
  if (n !== "BatchBeyondFit" || !b) return words;
  return batchFitWords(b, "this load") + ". " + words;
}

// setStatus writes the status line, which a screen reader announces. While
// the rate is dragged it holds its news until the release, but for errors.
function setStatus(text, error) {
  if (state.dragging && !error) return;
  el("status").textContent = text;
  el("status").classList.toggle("error", !!error);
}

// ---- The source ----

async function start() {
  wire();
  showBuildVersion(document);
  try {
    state.sources = await api("GET", "v1/sources");
  } catch (e) {
    setStatus("Could not list the sources: " + e.message, true);
    return;
  }
  const s = state.sources;
  el("ns").innerHTML = s.namespaces.map(n => `<option${n === s.namespace ? " selected" : ""}>${esc(n)}</option>`).join("");
  s.uploads = s.uploads || [];
  el("rec").innerHTML = s.recordings.map(n => `<option value="${esc(n)}">${esc(recordingLabel(n, s.uploads))}</option>`).join("");
  el("rectrunc").hidden = !s.recordingsTruncated;
  el("kprom").disabled = !s.prometheus;
  el("krec").disabled = s.recordings.length === 0;
  el("upfield").hidden = !s.upload;
  if (s.upload) {
    el("uphint").textContent = `.jsonl or .jsonl.gz, at most ${mib(s.upload.maxBytes)}. The server keeps the last 4 until it restarts; everyone who opens this page sees them, with their file names.`;
  }
  // A server in replay mode (replay.js) plays its recording back: the page
  // follows its cursor, and loads no other source.
  if (typeof replayStart === "function" && await replayStart(replayPage(), s)) return;
  // The page opens on a Prometheus window, the last hour ending now; a
  // server with recordings alone opens on its first.
  let kind = s.prometheus ? "prometheus" : s.recordings.length ? "recording" : "";
  // A link naming a source this server does not read is refused, as Open
  // refuses it: no other source is loaded in its place.
  const refused = linked.get("recording") || linked.get("namespace") ? sourceProblem(linked.toString(), s) : "";
  if (!refused) kind = linkSource() || kind;
  showScenarios();
  if (!kind && s.upload) {
    setStatus("Upload a recording to start.");
    el("source").open = true;
    return;
  }
  if (!kind) {
    setStatus("This server reads no source: start it with --prometheus or --recordings.", true);
    el("source").open = true;
    return;
  }
  (kind === "prometheus" ? el("kprom") : el("krec")).checked = true;
  const to = new Date(), from = new Date(to.getTime() - 3600e3);
  el("from").value = localInput(from);
  el("to").value = localInput(to);
  showKind();
  if (refused) {
    setStatus(`The link was not opened: ${refused}. Pick a source and Load.`, true);
    el("source").open = true;
    return;
  }
  state.link = {seq: null, restore: null};
  loadInputs();
}

// replayPage is this page's part of replay mode (replay.js, REPLAY_PAGE):
// the form says the recording, a snapshot loads as a reopen, and the Live
// tab reads and draws the window.
function replayPage() {
  return {
    take() {
      el("kprom").checked = false;
      el("krec").checked = true;
      showKind();
      el("source").open = false;
    },
    async load(asked) {
      if (asked && asked.source) {
        el("rec").value = asked.source.name;
        el("cycle").value = asked.source.cycle;
      }
      await loadInputs(asked);
      return state.inputs && state.inputs.source ? state.inputs.source.cycle : null;
    },
    live: runLive,
    redraw() { if (panel.day) renderLive(); },
  };
}

// localInput is t as a datetime-local input's value.
function localInput(t) {
  const p = n => String(n).padStart(2, "0");
  return `${t.getFullYear()}-${p(t.getMonth() + 1)}-${p(t.getDate())}T${p(t.getHours())}:${p(t.getMinutes())}`;
}

function kindNow() {
  return el("kprom").checked ? "prometheus" : "recording";
}

function showKind() {
  const k = kindNow();
  document.querySelectorAll("[data-kind]").forEach(f => { f.hidden = f.dataset.kind !== k; });
  el("from").disabled = el("to").disabled = el("lasthour").checked;
}

// sourceRequest is the source the form names, or an error saying what the
// form lacks.
function sourceRequest() {
  if (kindNow() === "recording") {
    if (!el("rec").value) throw new Error("pick a recording");
    return {kind: "recording", name: el("rec").value, cycle: Math.max(0, Math.floor(+el("cycle").value || 0))};
  }
  const src = {kind: "prometheus", namespace: el("ns").value};
  if (!el("lasthour").checked) {
    const from = new Date(el("from").value), to = new Date(el("to").value);
    if (isNaN(from) || isNaN(to)) throw new Error("give both From and To, or tick the last hour");
    src.from = from.toISOString().replace(/\.\d{3}Z$/, "Z");
    src.to = to.toISOString().replace(/\.\d{3}Z$/, "Z");
  }
  return src;
}

// loadInputs resolves the source the form names. A response that a later
// load overtook is dropped. The link's knobs (state.link: the page's own
// link, or a scenario opened) are applied by one load, as linkAtLoadStart and
// linkAtLoadEnd decide: the newest load takes the link over; the page's link
// waits for the first load that succeeds; a scenario whose load fails puts
// back what was there, and no later load applies it.
async function loadInputs(asked) {
  const seq = ++state.seq;
  state.link = linkAtLoadStart(state.link, seq);
  el("load").disabled = true;
  let tick = 0;
  let source = null;
  try {
    // asked, when given, is the whole request (replay mode's snapshot,
    // replay.js), sent as it is so that it is a reopen.
    const req = asked ? Object.assign({}, asked) : {source: sourceRequest()};
    source = req.source;
    if (!asked && el("model").value.trim()) req.model = el("model").value.trim();
    if (!asked && el("pvariant").value.trim()) req.prefillVariant = el("pvariant").value.trim();
    if (!asked && el("dvariant").value.trim()) req.decodeVariant = el("dvariant").value.trim();
    const loading = req.source.kind === "prometheus" ? "Reading the Prometheus window (seconds to a minute)" :
      "Replaying the recording (a day-long one takes a minute or two)";
    setStatus(loading + "...");
    const t0 = Date.now();
    // The sticky bar says the load runs and lets you cancel it. The server
    // reports no share done, so the bar runs without one.
    const ctl = new AbortController();
    const show = () => progress(`${req.source.kind === "prometheus" ? "Reading the Prometheus window" : "Replaying the recording"} · ` +
      `${Math.round((Date.now() - t0) / 1000)} s (a day-long recording takes a minute or two)`, null, () => ctl.abort());
    show();
    tick = setInterval(() => {
      if (seq === state.seq) {
        setStatus(`${loading}... ${Math.round((Date.now() - t0) / 1000)} s`);
        show();
      }
    }, 1000);
    const inputs = await api("POST", "v1/inputs", req, ctl.signal);
    progress("");
    clearInterval(tick);
    if (seq !== state.seq) return;
    setInputs(inputs);
    const end = linkAtLoadEnd(state.link, seq, state.seq, true);
    state.link = end.link;
    if (end.apply) applyLink();
    el("source").open = false;
    plan();
  } catch (e) {
    clearInterval(tick);
    if (seq === state.seq) progress("");
    const msg = e.name === "AbortError" ? "cancelled" : e.message;
    const end = linkAtLoadEnd(state.link, seq, state.seq, false);
    state.link = end.link;
    let opened = "";
    if (end.restore) {
      restorePage(end.restore);
      opened = " The scenario was not opened; the page keeps the one before.";
    }
    // An upload pushed out by newer ones is no longer offered.
    if (source && source.kind === "recording" && source.name.startsWith("upload:") &&
        e.message.startsWith("400:") && e.message.includes("no such upload")) {
      forgetUpload(source.name);
    }
    setStatus("Could not load the inputs: " + msg + opened, true);
    el("source").open = true;
  } finally {
    el("load").disabled = false;
  }
}

// PLAN_FIGURES are the elements a plan fills: the limits, the bars, the +1
// steps, the points at the rate, the charts and the tables.
const PLAN_FIGURES = ["fleet", "fleetn", "chosen", "bars", "barsdesc", "limits", "marginal", "ratenote", "concnote", "limitsfor",
  "ttftat", "tpotat", "rationote", "ttftchart", "ttftlegend", "ttftpoints", "buckettable",
  "tpotchart", "tpotlegend", "tpotpoints", "curvetable", "flags", "flagcount"];

// clearPlan takes the last plan off the page. A new source, or a plan that
// failed, must not leave another scenario's figures on screen as if current.
function clearPlan() {
  state.plan = null;
  for (const id of PLAN_FIGURES) el(id).textContent = "";
  el("bannerbox").hidden = true;
  el("notice").hidden = true;
  el("refusal").hidden = true;
}

// mib is n bytes in MiB, for the upload's words.
function mib(n) {
  return `${Math.round(n / 1048576)} MiB`;
}

// uploadRecording sends the file picked to the server (POST v1/recordings),
// showing how much of it has gone, then picks it as the recording and loads
// it. The server names it by its bytes; the file's own name is sent as a
// label (?filename=), listed beside it and never used on disk.
// XMLHttpRequest, not fetch: only it reports an upload's progress.
function uploadRecording() {
  const file = el("upfile").files[0];
  if (!file) {
    setStatus("Pick a file to upload.", true);
    return;
  }
  const max = state.sources.upload.maxBytes;
  if (file.size > max) {
    setStatus(`${file.name} is ${mib(file.size)}, more than this server takes (${mib(max)}).`, true);
    return;
  }
  el("upload").disabled = el("load").disabled = true;
  const done = () => { el("upload").disabled = el("load").disabled = false; };
  // A server taking another upload answers 503: tried again as api() does.
  const send = attempt => {
    const xhr = new XMLHttpRequest();
    xhr.open("POST", "v1/recordings?filename=" + encodeURIComponent(file.name));
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.upload.onprogress = e => {
      if (e.lengthComputable) setStatus(`Uploading ${file.name}: ${Math.floor(100 * e.loaded / e.total)}%`);
    };
    xhr.upload.onload = () => setStatus(`Checking ${file.name}: the server reads every line once...`);
    xhr.onerror = () => { done(); setStatus(`Could not upload ${file.name}: the connection failed.`, true); };
    xhr.onload = () => {
      const wait = retryDelay(xhr.status, xhr.getResponseHeader("Retry-After"), attempt);
      if (wait >= 0) {
        setStatus(`The server is taking another upload; sending ${file.name} again in ${Math.round(wait / 1000)} s...`);
        setTimeout(() => send(attempt + 1), wait);
        return;
      }
      uploaded(xhr);
    };
    xhr.send(file);
  };
  const uploaded = xhr => {
    done();
    let doc = null;
    try { doc = JSON.parse(xhr.responseText); } catch (e) { doc = null; }
    if (xhr.status !== 200 && xhr.status !== 201) {
      setStatus(`Could not upload ${file.name}: ${xhr.status}: ${(doc && doc.error) || xhr.statusText}`, true);
      return;
    }
    if (!doc || typeof doc.name !== "string" || !doc.name) {
      setStatus(`Could not upload ${file.name}: the server's answer was not the upload's name.`, true);
      return;
    }
    const s = state.sources;
    s.uploads = [{name: doc.name, fileName: doc.fileName, bytes: doc.bytes, uploadedAt: doc.uploadedAt},
      ...s.uploads.filter(u => u.name !== doc.name)];
    s.recordings = [doc.name, ...s.recordings.filter(n => n !== doc.name)];
    const rec = el("rec");
    for (const o of Array.from(rec.options)) {
      if (o.value === doc.name) o.remove();
    }
    rec.insertAdjacentHTML("afterbegin", `<option value="${esc(doc.name)}">${esc(recordingLabel(doc.name, s.uploads))}</option>`);
    el("rec").value = doc.name;
    el("cycle").value = 0;
    el("krec").disabled = false;
    el("krec").checked = true;
    showKind();
    setStatus(`Uploaded ${file.name} as ${recordingLabel(doc.name, s.uploads)}.`);
    loadInputs();
  };
  send(0);
}

// forgetUpload removes an upload the server no longer keeps from the
// recordings offered.
function forgetUpload(name) {
  const s = state.sources;
  s.recordings = s.recordings.filter(n => n !== name);
  s.uploads = (s.uploads || []).filter(u => u.name !== name);
  const rec = el("rec");
  for (const o of Array.from(rec.options)) {
    if (o.value === name) o.remove();
  }
  el("krec").disabled = s.recordings.length === 0;
}

// setInputs starts a session from the inputs: the recorded replicas, the
// policy's SLO and headroom, the observed mix. The rate starts at the
// operating point the first plan returns: the source carries no rate.
function setInputs(inputs) {
  const badge = selfCheckBadge(inputs.selfCheck);
  el("sccheck").hidden = !badge;
  el("scbox").hidden = el("scdetails").hidden = !badge;
  if (badge) {
    el("sccheck").textContent = badge.text;
    el("sccheck").className = "chip selfcheck " + badge.cls;
    el("scbox").innerHTML = selfCheckHTML(inputs.selfCheck);
  }
  el("rrun").disabled = false;
  state.reportGen = (state.reportGen || 0) + 1;
  el("rresult").hidden = true;
  el("rstatus").textContent = "";
  state.inputs = inputs;
  // The executive panel's questions are asked again for every inputs loaded.
  execAbort(state.exec);
  clearTimeout(execTimer);
  state.exec = {};
  progress("");
  el("exec").hidden = true;
  el("trustchip").hidden = true;
  // A day plan of the inputs before is dropped, a run of them cancelled.
  dayCancel(true);
  state.day = null;
  state.dayAsked = state.dayReq = state.dayCancelled = null;
  state.reportUsed = null;
  state.vpOpened = false;
  el("daystale").hidden = true;
  el("dayout").hidden = true;
  el("dayrun").disabled = !inputs.fleet.prefill;
  // The bucket starts where the window cuts into no more than
  // DAY_BUCKETS_AIMED of them, unless one was picked that still fits.
  el("daystep").value = dayStepFor(state.dayStepPicked);
  el("dayrun").title = inputs.fleet.prefill ? "" : "A day plan sizes a P/D fleet: the source has no prefill variant";
  state.bt = null;
  el("btout").hidden = true;
  el("btrun").disabled = el("btstart").disabled = !inputs.fleet.prefill;
  // Nothing is checked at load: the check view says so and offers the check.
  el("btnotrun").hidden = !inputs.fleet.prefill;
  el("btrun").title = inputs.fleet.prefill ? "" : "A backtest prices a P/D fleet: the source has no prefill variant";
  const loaded = inputs.source && inputs.source.name;
  const others = (state.sources ? state.sources.recordings : []).filter(n => n !== loaded).map(n => `<option>${esc(n)}</option>`).join("");
  el("bttest").innerHTML = others;
  el("bpwindow").innerHTML = others;
  el("bcmeasured").innerHTML = (state.sources ? state.sources.recordings : []).map(n => `<option>${esc(n)}</option>`).join("");
  el("bprun").disabled = !inputs.fleet.prefill;
  el("bpout").textContent = "";
  state.priceFailed = false;
  clearPlan();
  state.size = null;
  const p = inputs.policy || {};
  // With no policy objective the page sets one, and says so beside the
  // limits until you set your own (ttftDefault, tpotDefault).
  const ttft = p.ttft || PAGE_TTFT, tpot = p.tpot || PAGE_TPOT;
  state.k = {
    prefill: inputs.fleet.prefill ? Math.max(1, inputs.fleet.prefill.replicas) : 0,
    decode: Math.max(1, inputs.fleet.decode.replicas),
    rate: null, concurrency: null,
    ttftStat: ttft.statistic, ttftTarget: ttft.seconds, ttftDefault: !p.ttft,
    tpotStat: tpot.statistic, tpotTarget: tpot.seconds, tpotDefault: !p.tpot,
    ratio: null, headroom: p.headroom || 0.85,
    priceAs: "mix", outputTokens: val(inputs.observed.outputTokens),
    perBucket: false, edges: "",
    assume: {},
    maxRep: SIZE_BOUND, sizeLow: false,
  };
  const k = state.k;
  showLearned(inputs);
  fillStats("ttftstat", TTFT_STATS, k.ttftStat);
  fillStats("tpotstat", TPOT_STATS, k.tpotStat);
  slider("ttft", k.ttftTarget * 1000, 1);
  slider("tpot", k.tpotTarget * 1000, 0.1);
  const prompt = val(inputs.observed.promptTokens);
  el("priceas").innerHTML = `<option value="mix">the current mix${prompt != null ? " (mean prompt " + esc(fmtNum(prompt)) + " tokens)" : ""}</option>` +
    inputs.observed.buckets.map(b => `<option value="${esc(b.name)}">a ${esc(fmtNum(b.upperTokens))}-token prompt (stated shape)</option>`).join("");
  el("outnote").textContent = k.outputTokens != null ? "observed " + fmtNum(k.outputTokens) : "";
  el("outtok").value = k.outputTokens != null ? Math.round(k.outputTokens) : "";
  el("headroom").value = k.headroom;
  el("perbucket").checked = false;
  el("bucketedges").value = "";
  el("pnow").textContent = inputs.fleet.prefill ? "now " + inputs.fleet.prefill.replicas : "no prefill variant";
  el("dnow").textContent = "now " + inputs.fleet.decode.replicas;
  el("ratio").value = "";
  el("ratio").dataset.learned = "";
  refreshBoxes();
  showSource(inputs);
  showInputs(inputs);
  syncControls();
  showScenarios(el("scenlist").value);
  // The Live view and the tied traffic boxes start again from this source.
  panelTieReset(inputs, k);
  panel.day = panel.bt = panel.grid = null;
  renderLive();
  renderTie();
  el("liverun").disabled = false;
}

// ASSUMABLE are the terms a scenario may type: the box, the API's key, the
// inputs' term, and the box's unit per the term's (ms for seconds). refusedAs
// is the term the inputs name instead when the source refused it: ITL B is
// refused with the whole line (PinnedDefaultB), and floor is the term giving
// the B the floor below the band would price at.
const ASSUMABLE = [
  {box: "vp", key: "vp", term: "vp", scale: 1},
  {box: "a", key: "a", term: "a", scale: 1000},
  {box: "cv", key: "promptCV", term: "promptCV", scale: 1},
  {box: "hop", key: "routerHop", term: "routerHop", scale: 1000},
  {box: "itlb", key: "itlB", term: "itlB", refusedAs: "itlLine", floor: "itlBFloor", scale: 1000},
];

// showLearned puts each assumable term's learned value, or its refusal,
// beside its box, and opens the box when the source refused one of them.
function showLearned(inputs) {
  let refused = false;
  for (const a of ASSUMABLE) {
    el("a-" + a.box).value = "";
    el("a-" + a.box).dataset.learned = "";
    // A line refused for any other reason (NoLine) has no B to state.
    const t = inputs.terms.find(x => x.name === a.term) ||
      (a.refusedAs && inputs.terms.find(x => x.name === a.refusedAs && x.refused && x.refused.reason === "PinnedDefaultB"));
    let text = "not read";
    if (t && t.refused) {
      text = "refused: " + t.refused.reason;
      const floor = a.floor && inputs.terms.find(x => x.name === a.floor && x.value != null);
      if (floor) text += "; the floor below the band gives " + fmtNum(floor.value * a.scale);
      refused = true;
    } else if (t) {
      text = "learned " + fmtNum(t.value * a.scale);
      // The box shows the learned value, muted: it is the source's, not
      // an assumption, and is not sent (refreshBoxes).
      el("a-" + a.box).dataset.learned = String(learnedShown(t.value * a.scale));
    }
    el("l-" + a.box).textContent = text;
  }
  if (inputs.terms.some(x => x.name === "prefill" && x.refused)) refused = true;
  // A V_P from the served peak alone is a lower bound: the prefill pods never
  // queued, so prefill's limit is unknown and a day plan sizes decode alone.
  // The box opens and says so: a stated V_P is what prices prefill.
  if (vpLowerBound(inputs)) {
    const vp = inputs.terms.find(x => x.name === "vp");
    el("l-vp").textContent = `learned ${fmtNum(vp.value)}, only a lower bound: the prefill pods never queued, so the real speed is likely higher ` +
      "and prefill's limit is unknown. The box shows it but sends nothing: type a V_P to size prefill.";
    refused = true;
  }
  el("a-lar").checked = false;
  el("assumebox").open = refused;
  el("assumecount").textContent = "none typed";
}

// learnedShown is a learned value as its box shows it: whole above 100, else
// four significant digits. The box sends nothing while it holds it, so the
// server prices the exact value.
function learnedShown(x) {
  return Math.abs(x) >= 100 ? Math.round(x) : Number(x.toPrecision(4));
}

// markBox shows whose value a box holds: "learned" or "lowerBound" (the
// source's, muted, not sent), "assumed" (typed, flagged and sent), or ""
// (empty, or nothing learned). Where a learned value exists and the box
// holds another, "Use learned" puts it back.
function markBox(id, how) {
  const box = el(id), learned = box.dataset.learned;
  box.classList.toggle("learned", how === "learned" || how === "lowerBound");
  const tag = el("t-" + id);
  tag.textContent = {learned: "learned", lowerBound: "lower bound", assumed: "assumed"}[how] || "";
  tag.className = "tag" + (how ? " " + how : "");
  el("r-" + id).hidden = !(how === "assumed" && learned !== undefined && learned !== "");
}

// refreshBoxes puts in each box whose value the source learned either the
// value typed (an assumption, sent) or the learned one (not sent), and says
// which. A box being edited keeps what is in it, but its tag says whose value
// is used now (a spinner or Enter commits with the box still focused); it is
// refilled when it loses focus.
function refreshBoxes() {
  const k = state.k, inputs = state.inputs;
  if (!k || !inputs) return;
  const active = document.activeElement;
  const put = (id, typed) => {
    const box = el(id), learned = box.dataset.learned;
    const how = typed != null ? "assumed" : !learned ? "" : id === "a-vp" && vpLowerBound(inputs) ? "lowerBound" : "learned";
    if (box !== active) box.value = typed != null ? String(typed) : learned || "";
    markBox(id, how);
  };
  for (const a of ASSUMABLE) put("a-" + a.box, k.assume[a.key] != null ? Number((k.assume[a.key] * a.scale).toPrecision(6)) : null);
  const observed = val(inputs.observed.outputTokens);
  el("outtok").dataset.learned = observed != null ? String(Math.round(observed)) : "";
  put("outtok", k.outputTokens != null && (observed == null || Math.abs(k.outputTokens - observed) >= 0.5) ? Math.round(k.outputTokens) : null);
  put("ratio", k.ratio != null ? k.ratio : null);
}

// typedOrLearned reads a box a source learned a value for: null where it
// is empty or holds the learned value (the source's stands), else the
// number typed. An emptied box shows the learned value again. Two learned
// values are not the source's when typed: a V_P that is only a lower bound
// (typed, it is your statement, and prices prefill), and an R_q learned at
// another percentile than the one asked now.
function typedOrLearned(id) {
  const box = el(id), raw = box.value;
  let learned = box.dataset.learned;
  if (id === "a-vp" && vpLowerBound(state.inputs)) learned = "";
  if (id === "ratio" && box.dataset.learnedAt !== state.k.tpotStat) learned = "";
  if (raw === "" || (learned && +raw === +learned)) return null;
  return +raw;
}

// vpLowerBound says the inputs' V_P is a lower bound alone: learned from the
// highest rate a pod served, queued or not (source served-peak, or flagged
// VPLowerBound), never from a pod that held a queue.
function vpLowerBound(inputs) {
  const vp = (inputs.terms || []).find(x => x.name === "vp");
  return !!vp && !vp.refused && (/served-peak/.test(vp.source || "") || (vp.flags || []).includes("VPLowerBound"));
}

function fillStats(id, stats, current) {
  const all = stats.includes(current) ? stats : stats.concat([current]);
  el(id).innerHTML = all.map(s => `<option${s === current ? " selected" : ""}>${esc(s)}</option>`).join("");
}

// A target's slider is on a log scale: its value is log10 of the target in
// ms, in steps of SLIDER_STEP (about 2.3%), so 50 ms and 50 s are equally
// easy to reach and a tenfold range is the same length anywhere.
const SLIDER_STEP = 0.01;

// sliderMs is the target, in ms, a target's slider stands at, rounded to the
// box's step (1 ms for TTFT, 0.1 ms for TPOT).
function sliderMs(id, step) {
  const ms = Math.pow(10, +el(id).value);
  return Math.max(step, Math.round(ms / step) * step);
}

// setSlider puts a target's slider at v (ms) and says the value in words for
// a screen reader. The browser snaps the position to the step: the position
// it took is kept, so a release where it stands keeps v exactly
// (sliderTarget).
function setSlider(id, v) {
  el(id).value = Math.log10(v);
  el(id).dataset.pos = el(id).value;
  el(id).dataset.ms = v;
  el(id).setAttribute("aria-valuetext", fmtSec(v / 1000));
}

// sliderTarget is the target, in ms, a released slider sets: the one it was
// put at where it was not moved, else where it stands.
function sliderTarget(id, step) {
  const r = el(id);
  return r.dataset.pos !== undefined && r.value === r.dataset.pos ? +r.dataset.ms : sliderMs(id, step);
}

// slider sets a target's slider around v (ms) and the floor (ms, or null):
// from a twentieth of the lower to ten times the higher, so every position
// past the floor is one the slider reaches. The number box takes any value.
// max is set before value: a value set first is clamped to the old range.
// min is a whole number of steps, and a range snaps its value to min plus
// whole steps, so a typed 150 stands near 150, not at it: setSlider keeps the
// target it was put at, so touching the slider without moving it keeps 150.
function slider(id, v, step, floor) {
  const r = el(id), lo = floor > 0 ? Math.min(v, floor) : v, hi = floor > 0 ? Math.max(v, floor) : v;
  r.step = SLIDER_STEP;
  r.min = Number((Math.floor(Math.log10(Math.max(step, lo / 20)) / SLIDER_STEP) * SLIDER_STEP).toFixed(2));
  r.max = Number((Math.ceil(Math.log10(hi * 10) / SLIDER_STEP) * SLIDER_STEP).toFixed(2));
  setSlider(id, v);
  el(id + "box").value = Number(v.toFixed(step < 1 ? 1 : 0));
}

// fitSlider re-derives a target's slider when the target or the floor (ms)
// lies outside its range: a value the browser would clamp to the range's end
// is a target the next touch of the slider would replace.
function fitSlider(id, v, step, floor) {
  // Compared in the slider's own log units, within half a step: the end of
  // the slider, rounded to the box's step, is inside it.
  const r = el(id), tol = SLIDER_STEP / 2;
  const outside = x => x > 0 && (r.min === "" || r.max === "" || Math.log10(x) < +r.min - tol || Math.log10(x) > +r.max + tol);
  if (outside(v) || outside(floor)) slider(id, v, step, floor);
  else setSlider(id, v);
}

// FLOOR_MARGIN is how far above the floor a page default is raised: a
// target at the floor itself is met only with no load at all.
const FLOOR_MARGIN = 1.5;

// readableUp is the least of 1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8 times a power
// of ten that is at least ms, and at least step.
function readableUp(ms, step) {
  if (!(ms > step)) return step;
  const p = Math.pow(10, Math.floor(Math.log10(ms)));
  for (const m of [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]) {
    if (m * p >= ms * (1 - 1e-9)) return Number((m * p).toPrecision(6));
  }
  return 10 * p;
}

// raiseDefaults raises a target the page set (no policy objective, no link,
// not yours) that sits under FLOOR_MARGIN times the floor the plan priced to
// a readable value above it, once a load, and says so (k.ttftRaised,
// k.tpotRaised, renderAtTarget). A policy's or your target is never moved:
// under the floor it is flagged. It is true when a target was raised.
function raiseDefaults() {
  const k = state.k;
  let raised = false;
  for (const [id, step] of [["ttft", 1], ["tpot", 0.1]]) {
    const floor = targetFloor(id), was = k[id + "Target"] * 1000;
    if (!k[id + "Default"] || k[id + "Raised"] || floor == null || was >= floor * FLOOR_MARGIN) continue;
    const v = readableUp(floor * FLOOR_MARGIN, step);
    k[id + "Raised"] = {from: was, floor, to: v};
    k[id + "Target"] = v / 1000;
    slider(id, v, step, floor);
    raised = true;
  }
  return raised;
}

// targetFloor is the plan's floor for a target's slider ("ttft" or "tpot"),
// in ms: the least latency any load gives at the statistic priced; null
// with no plan or no floor.
function targetFloor(id) {
  const p = state.plan;
  const f = !p ? null : id === "ttft" ? val(p.ttft && p.ttft.line && p.ttft.line.floor) : val(p.tpot && p.tpot.floor);
  return f != null ? f * 1000 : null;
}

function showSource(inputs) {
  const s = inputs.source;
  let text;
  if (s.kind === "prometheus") {
    const t = d => new Date(d).toISOString().slice(0, 16).replace("T", " ");
    text = `Prometheus window ${t(s.from)} to ${t(s.to)} UTC`;
  } else {
    text = `Recording ${s.name}` + (s.cycle && s.cycle !== s.totalCycles ? `, up to cycle ${s.cycle} of ${s.totalCycles}` : "");
  }
  el("srcsum").textContent = text;
  el("srcchip").textContent = text;
  el("srcchip").hidden = false;
  // The window the source covers, first cycle to last, in UTC.
  const day = d => d ? new Date(d).toISOString().slice(0, 16).replace("T", " ") : "";
  el("winchip").textContent = s.firstAt && s.lastAt ? `Window ${day(s.firstAt)} to ${day(s.lastAt)} UTC` : "";
  el("winchip").hidden = !(s.firstAt && s.lastAt);
  const fleet = inputs.fleet;
  el("what").textContent = `${inputs.model} · namespace ${inputs.namespace} · ` +
    (fleet.prefill ? `prefill ${fleet.prefill.variant}, decode ${fleet.decode.variant}` : `decode ${fleet.decode.variant}`);
}

// showInputs is the provenance chips: every term with its source as the API
// names it, its flags, or its refusal. The API marks no term "assumed" by
// itself: a term with flags is drawn flagged, and the source's assumptions
// are listed below in the API's words.
function showInputs(inputs) {
  let refused = 0, flagged = 0;
  el("terms").innerHTML = inputs.terms.map(t => {
    const name = TERM_NAMES[t.name] || t.name;
    let cls = "learned", text, title = t.source || "";
    if (t.refused) {
      cls = "refused"; refused++;
      text = `${esc(name)} <b>refused</b> ${esc(t.refused.reason)}`;
      title = t.refused.detail;
    } else {
      if (t.flags && t.flags.length) { cls = "flagged"; flagged++; }
      text = `${esc(name)} <b>${esc(fmtNum(t.value))}</b>${t.unit ? " " + esc(t.unit) : ""}` + (t.source ? ` · ${esc(t.source)}` : "");
      if (t.flags && t.flags.length) title += " | " + t.flags.join(", ");
    }
    return `<span class="chip ${cls}" title="${esc(title)}">${text}</span>`;
  }).join("");
  el("assumed").innerHTML = (inputs.assumed || []).map(a => `<li>assumed: ${esc(a)}</li>`).join("");
  const s = inputs.source;
  state.inputSum = `${inputs.terms.length} terms, ${refused} not learned, ${flagged} flagged, ` +
    `${(inputs.assumed || []).length} assumed by the source`;
  showTyped();
}

// showTyped counts the terms you typed, beside their boxes and in the inputs'
// summary.
function showTyped() {
  const n = state.k ? Object.keys(state.k.assume).length + (state.k.ratio != null && state.k.tpotStat !== "mean" ? 1 : 0) : 0;
  el("assumecount").textContent = n ? n + " typed" : "none typed";
  el("inputsum").textContent = (state.inputSum || "") + `, ${n} typed by you`;
}

// ---- The link ----

// The URL's fragment carries the source and the knobs, so a link reopens the
// same scenario: #recording=run.jsonl.gz&prefill=2&rate=6&ttft=0.8 and so on.
// Seconds are seconds, as the API takes them.
// A saved or imported scenario is opened by replacing it.
let linked = new URLSearchParams(location.hash.slice(1));

// linkSource puts the source the link names into the source form: the
// recording and its cycle, or the namespace, and the model and variants. It is
// the source's kind, or "" where the link names none this server reads.
function linkSource() {
  const s = state.sources;
  let kind = "";
  if (linked.get("recording") && s.recordings.includes(linked.get("recording"))) {
    kind = "recording";
    el("rec").value = linked.get("recording");
    el("cycle").value = +linked.get("cycle") || 0;
  } else if (linked.get("namespace") && s.prometheus && s.namespaces.includes(linked.get("namespace"))) {
    kind = "prometheus";
    el("ns").value = linked.get("namespace");
  }
  el("model").value = linked.get("model") || "";
  el("pvariant").value = linked.get("prefillVariant") || "";
  el("dvariant").value = linked.get("decodeVariant") || "";
  return kind;
}

// applyLink sets the knobs the link names, once, on the first inputs loaded.
function applyLink() {
  const k = state.k, g = n => linked.get(n), num = n => (g(n) !== null && g(n) !== "" && isFinite(+g(n)) ? +g(n) : null);
  for (const [n, key] of [["prefill", "prefill"], ["decode", "decode"], ["rate", "rate"], ["ttft", "ttftTarget"], ["tpot", "tpotTarget"],
    ["ratio", "ratio"], ["headroom", "headroom"], ["out", "outputTokens"]]) {
    if (num(n) != null) k[key] = num(n);
  }
  if (g("ttftStat")) k.ttftStat = g("ttftStat");
  if (g("tpotStat")) k.tpotStat = g("tpotStat");
  // A link's objectives are its author's, not the page's defaults.
  if (num("ttft") != null || g("ttftStat")) k.ttftDefault = false;
  if (num("tpot") != null || g("tpotStat")) k.tpotDefault = false;
  // A bucket the inputs do not name prices the current mix.
  k.priceAs = state.inputs.observed.buckets.some(b => b.name === g("priceAs")) ? g("priceAs") : "mix";
  // Edges the link names are used as parseEdges reads them, and the link is
  // rewritten in their canonical form; edges it cannot read are said.
  const le = linkedEdges(g("edges"));
  k.edges = le.edges;
  state.linkNote = le.note;
  for (const a of ASSUMABLE) if (num(a.key) != null) k.assume[a.key] = num(a.key);
  if (g("loadAwareRouter") === "1") k.assume.loadAwareRouter = true;
  if (num("max") != null) k.maxRep = Math.min(64, Math.max(1, Math.round(num("max"))));
  k.sizeLow = g("low") === "1";
  // A scenario opened in the other mode switches the question. The
  // per-bucket view is the plan's: a size link carries none, and the view
  // stays off when you switch to the plan from it.
  if (g("mode") === "size" && state.inputs.fleet.prefill) {
    k.perBucket = false;
    enterSize();
    state.size = null;
  } else {
    enterPlan();
    k.perBucket = g("perBucket") === "1";
  }
  fillStats("ttftstat", TTFT_STATS, k.ttftStat);
  fillStats("tpotstat", TPOT_STATS, k.tpotStat);
  slider("ttft", k.ttftTarget * 1000, 1);
  slider("tpot", k.tpotTarget * 1000, 0.1);
  el("priceas").value = k.priceAs;
  if (k.outputTokens != null) el("outtok").value = Math.round(k.outputTokens);
  el("headroom").value = k.headroom;
  el("perbucket").checked = k.perBucket;
  el("bucketedges").value = k.edges;
  el("ratio").value = k.ratio != null ? k.ratio : "";
  for (const a of ASSUMABLE) if (k.assume[a.key] != null) el("a-" + a.box).value = Number((k.assume[a.key] * a.scale).toPrecision(6));
  el("a-lar").checked = !!k.assume.loadAwareRouter;
  // A value the link carries is typed: an assumption, as before.
  refreshBoxes();
  showTyped();
  syncControls();
}

// writeLink puts the source and the knobs in the URL's fragment.
function writeLink() {
  history.replaceState(null, "", "#" + linkParams().toString());
}

// linkParams is the scenario as the link carries it: the source and the
// knobs. A saved and an exported scenario are this same text.
function linkParams() {
  const k = state.k, s = state.inputs.source, p = new URLSearchParams();
  if (s.kind === "recording") {
    p.set("recording", s.name);
    if (s.cycle) p.set("cycle", s.cycle);
  } else {
    p.set("namespace", state.inputs.namespace);
  }
  if (el("model").value.trim()) p.set("model", el("model").value.trim());
  if (el("pvariant").value.trim()) p.set("prefillVariant", el("pvariant").value.trim());
  if (el("dvariant").value.trim()) p.set("decodeVariant", el("dvariant").value.trim());
  // A size's replica counts are its answer, not a setting: the link carries
  // the question, and the bound when it is not the default.
  if (state.mode === "size") {
    p.set("mode", "size");
    if (k.maxRep !== SIZE_BOUND) p.set("max", k.maxRep);
    if (k.sizeLow) p.set("low", "1");
  } else {
    if (state.inputs.fleet.prefill) p.set("prefill", k.prefill);
    p.set("decode", k.decode);
  }
  if (k.rate != null) p.set("rate", Number(k.rate.toFixed(3)));
  // The page's default objectives are left out, so they stay marked as such.
  if (!k.ttftDefault) {
    p.set("ttftStat", k.ttftStat);
    p.set("ttft", k.ttftTarget);
  }
  if (!k.tpotDefault) {
    p.set("tpotStat", k.tpotStat);
    p.set("tpot", k.tpotTarget);
  }
  if (k.ratio != null) p.set("ratio", k.ratio);
  p.set("headroom", k.headroom);
  if (k.priceAs !== "mix") p.set("priceAs", k.priceAs);
  if (k.outputTokens != null) p.set("out", Math.round(k.outputTokens));
  for (const a of ASSUMABLE) if (k.assume[a.key] != null) p.set(a.key, k.assume[a.key]);
  if (k.assume.loadAwareRouter) p.set("loadAwareRouter", "1");
  if (k.perBucket) p.set("perBucket", "1");
  if (k.edges) p.set("edges", k.edges);
  return p;
}

// showEdgesBox marks the bucket edges box invalid, with why under it, for
// as long as its text is not the edges the lines show: a later status line
// or plan does not clear it.
function showEdgesBox() {
  const box = el("bucketedges"), why = state.k ? edgesBoxProblem(box.value, state.k.edges) : "";
  box.setAttribute("aria-invalid", why ? "true" : "false");
  box.classList.toggle("invalid", !!why);
  el("bucketedgeserr").textContent = why;
}

// contextWindow is the inputs' context window in tokens, or null.
function contextWindow() {
  const t = state.inputs && (state.inputs.terms || []).find(x => x.name === "maxModelLen");
  return t ? val(t) : null;
}

// ---- The plan ----

// planRequest is the scenario the knobs set. A knob left where the inputs
// put it is not sent, so the server applies its own default.
function planRequest() {
  const k = state.k, inputs = state.inputs;
  const req = {inputsId: inputs.inputsId, headroom: k.headroom,
    slo: {ttft: {statistic: k.ttftStat, target: k.ttftTarget}, tpot: {statistic: k.tpotStat, target: k.tpotTarget}}};
  const e2e = linkedE2E();
  if (e2e) req.slo.e2e = e2e;
  const fleet = {};
  if (inputs.fleet.prefill && k.prefill !== inputs.fleet.prefill.replicas) fleet.prefill = k.prefill;
  if (k.decode !== inputs.fleet.decode.replicas) fleet.decode = k.decode;
  if (Object.keys(fleet).length) req.fleet = fleet;
  const traffic = {};
  // A concurrency typed is a rate only on a given fleet: a plan translates
  // it, and a size, whose fleet is the answer, takes the rate it gave.
  if (k.concurrency != null && state.mode !== "size") traffic.classes = {critical: {concurrency: k.concurrency}};
  else if (k.rate != null) traffic.classes = {critical: {rate: k.rate}};
  const mix = {};
  const bucket = inputs.observed.buckets.find(b => b.name === k.priceAs);
  if (bucket) mix.promptTokens = bucket.upperTokens;
  const observedOut = val(inputs.observed.outputTokens);
  if (k.outputTokens != null && (observedOut == null || Math.abs(k.outputTokens - observedOut) >= 0.5)) mix.outputTokens = k.outputTokens;
  // The tied traffic boxes state a prompt and a hit where they were moved
  // off the source's own (panel.js).
  panelTieMix(mix, panel.tie);
  if (Object.keys(mix).length) traffic.mix = mix;
  if (Object.keys(traffic).length) req.traffic = traffic;
  const assume = Object.assign({}, k.assume);
  if (k.tpotStat !== "mean" && k.ratio != null) assume.tpotRatio = k.ratio;
  if (Object.keys(assume).length) req.assume = assume;
  if (k.perBucket) req.views = {allTrafficPerBucket: true};
  // The edges shape only the per-bucket view. k.edges is always parseEdges'
  // text (scenario.js), so it reads back.
  const edges = parseEdges(k.edges).edges;
  if (k.perBucket && edges.length) req.bucketEdges = edges;
  return req;
}

// growthSizeRequest is the size the panel asks for a grown load: the plan's
// scenario at that rate, the fleet the answer, the bound the size mode's.
function growthSizeRequest(rate) {
  const req = planRequest();
  delete req.fleet;
  delete req.views;
  delete req.bucketEdges;
  req.maxReplicas = {prefill: state.k.maxRep, decode: state.k.maxRep};
  req.traffic = Object.assign({}, req.traffic, {classes: {critical: {rate}}});
  return req;
}

// sizeRequest is the size the knobs ask: the plan's scenario but the fleet,
// which is the answer, and the per-bucket view, with the bound searched.
function sizeRequest() {
  const req = planRequest();
  delete req.fleet;
  delete req.views;
  req.maxReplicas = {prefill: state.k.maxRep, decode: state.k.maxRep};
  if (state.k.sizeLow) req.sizeOn = "low";
  return req;
}

// enterSize and enterPlan switch the question. A size prices the mix line
// alone, so the per-bucket view is unticked while sizing and put back after.
function enterSize() {
  if (state.mode === "size") return;
  state.mode = "size";
  state.modeSeq++;
  state.size = null;
  state.k.perBucketBefore = state.k.perBucket;
  state.k.perBucket = false;
}

function enterPlan() {
  if (state.mode === "plan") return;
  state.mode = "plan";
  state.modeSeq++;
  state.size = null;
  state.k.perBucket = !!state.k.perBucketBefore;
}

// plan prices the knobs, or in size mode sizes the fleet for them. One
// request is in flight at a time; a knob moved meanwhile is priced when it
// returns, so the last move always lands.
let planTimer = null;
function schedule(ms) {
  reportStale();
  // A common control changed with the day plan on screen plans it again.
  if (dayStale()) dayAgain();
  clearTimeout(planTimer);
  planTimer = setTimeout(plan, ms);
}

async function plan() {
  if (!state.inputs) return;
  if (state.inFlight) {
    state.dirty = true;
    // A size takes seconds: a newer question cancels it, and the server
    // stops pricing it, rather than waiting it out.
    if (state.abort) state.abort.abort();
    return;
  }
  state.inFlight = true;
  state.dirty = false;
  const seq = state.seq, inputsId = state.inputs.inputsId;
  const t0 = performance.now();
  const sizing = state.mode === "size";
  const slow = setTimeout(() => setStatus("Pricing (a new fleet or view can take seconds)..."), 300);
  // While a size runs, the last answer is dimmed and the status counts the
  // seconds.
  let ticker = null;
  if (sizing) {
    clearTimeout(slow);
    state.abort = new AbortController();
    renderCompare();
    el("sizebox").classList.add("stale");
    const tick = () => setStatus(`Sizing ${fmtRate(state.k.rate || 0)}: ${Math.round((performance.now() - t0) / 1000)} s ` +
      "(a search over replica counts, then the plan at the answer; a cold one can take 20 s or more)...");
    tick();
    ticker = setInterval(tick, 1000);
  }
  // A response priced against inputs a later load replaced, or for a
  // question since switched, is dropped.
  const modeSeq = state.modeSeq;
  const stale = () => seq !== state.seq || !state.inputs || inputsId !== state.inputs.inputsId || modeSeq !== state.modeSeq;
  try {
    if (sizing) {
      const signal = state.abort.signal;
      // A size needs a rate: with none yet, the operating point a plan of
      // the recorded fleet starts at.
      if (state.k.rate == null) {
        const first = await api("POST", "v1/plan", planRequest(), signal);
        if (stale()) return;
        state.k.rate = first.limits.chosen.rate;
      }
      const out = await api("POST", "v1/size", sizeRequest(), signal);
      if (stale()) return;
      // Answered: nothing left to cancel, and the answer may be pinned.
      state.abort = null;
      state.priceFailed = false;
      state.size = out;
      if (out.answer) {
        state.k.prefill = out.answer.fleet.prefill;
        state.k.decode = out.answer.fleet.decode;
        // A fleet with no prefill role is sized with no plan (the size's
        // aggregated): the plan is asked at the answer's pods.
        state.plan = out.answer.plan || await api("POST", "v1/plan", planRequest(), signal);
        if (stale()) return;
        render();
      } else {
        syncControls();
        fitRateSlider(null);
        renderSize();
        renderRefusal();
        renderFlags();
        renderCompare();
        // The panel's report and growth are the targets', not the fleet's.
        execKnobs();
        renderExec();
      }
      writeLink();
      clearInterval(ticker);
      const what = out.answer ? `${fleetPlain(out.answer.fleet)}` : `no fleet within the bound (${plainReasonWord(out.unmet.refused)})`;
      setStatus(`Sized ${fmtRate(out.rate)} in ${((performance.now() - t0) / 1000).toFixed(1)} s: ${what}; ` +
        `${out.searched} fleet${out.searched === 1 ? "" : "s"} searched` + (out.answer ? ", then the plan at the answer." : "."));
      return;
    }
    const out = await api("POST", "v1/plan", planRequest());
    clearTimeout(slow);
    if (stale()) return;
    panel.lastMs = performance.now() - t0;
    panel.lastHeader = apiLast.serverTiming;
    state.plan = out;
    state.priceFailed = false;
    if (state.k.rate == null || state.k.concurrency != null) state.k.rate = out.limits.chosen.rate;
    render();
    writeLink();
    setStatus(`Updated in ${Math.round(performance.now() - t0)} ms.`);
    // A link's edges the page could not use are said once, after the plan
    // that priced the default buckets in their place.
    if (state.linkNote) {
      setStatus(state.linkNote, true);
      state.linkNote = null;
    }
  } catch (e) {
    clearTimeout(slow);
    clearInterval(ticker);
    // A size a newer question cancelled is no error: the newer one follows.
    // Any other failure clears the older scenario's plan off the page, its
    // figures and the compare table's current column: they are not this
    // scenario's.
    if (e.name !== "AbortError") {
      setStatus((sizing ? "Could not size the fleet: " : "Could not price the plan: ") + e.message +
        ". Nothing is shown until a plan prices: type a rate, or change the replicas, targets or assumed terms, to price again.", true);
      if (!stale()) {
        state.priceFailed = true;
        if (sizing) state.abort = null;
        clearPlan();
        renderCompare();
      }
    }
  } finally {
    clearInterval(ticker);
    if (sizing) {
      el("sizebox").classList.remove("stale");
      state.abort = null;
      pinControls();
    }
    state.inFlight = false;
    if (state.dirty) plan();
  }
}

// quickCheckNote says how the answer panel's quick check differs from this
// one, where the server ran it: "" otherwise.
function quickCheckNote() {
  const h = state.inputs && state.inputs.ttftModel && state.inputs.ttftModel.heldOut;
  if (!h || !(h.steps > 0)) return "";
  return `Before this check ran, the answer panel quoted the server's quick check: TTFT ${h.statistic || "mean"} within 20% in ${h.within || 0} of ${h.steps} steps. ` +
    "It is a different check: two held-out folds, refit at 50% and 75% of the window, each scoring its own steps; this one fits once on the split above.";
}

// prefillShown is prefill's limit as the page shows it (prefillAtLeast): a
// lower bound under the busiest load the fleet carried reads as that load.
function prefillShown(m) {
  const r = state.exec && state.exec.report, p = state.plan;
  const n = p && p.scenario && p.scenario.fleet ? p.scenario.fleet.prefill : null;
  return prefillAtLeast(m && m.prefillKnee, r && r.load, n, r && r.fleet ? r.fleet.prefill : null);
}

// prefillWords is that limit in words: "at least X (lower bound)", or
// "at least X (carried without queuing)" where raised to the load carried.
function prefillWords(s) {
  return `at least ${fmtRate(s.value)} (${s.raised ? "carried without queuing" : "lower bound"})`;
}

// lowerKnee is the lower of the plan's knees, or null.
function lowerKnee(m) {
  const ks = [prefillShown(m).value, val(m.decodeKnee)].filter(v => v != null);
  return ks.length ? Math.min(...ks) : null;
}

// syncControls puts the knobs into the controls.
// In size mode the steppers are the answer: they show it, read only, and
// show nothing while no fleet within the bound serves the rate.
function syncControls() {
  const k = state.k, sizing = state.mode === "size";
  const unmet = sizing && state.size && !state.size.answer;
  el("mplan").checked = !sizing;
  el("msize").checked = sizing;
  el("msize").disabled = !state.inputs.fleet.prefill;
  el("modenote").textContent = sizing ? "Set the rate and the targets; the page finds the fleet of the fewest GPUs (replicas, where the source states no GPUs) that meets them." :
    "Set the replicas; the page prices the most they serve.";
  el("maxrow").hidden = !sizing;
  el("maxrep").value = k.maxRep;
  el("prefill").value = unmet ? "" : k.prefill;
  el("prefill").disabled = el("pdec").disabled = el("pinc").disabled = !state.inputs.fleet.prefill || sizing;
  el("decode").value = unmet ? "" : k.decode;
  el("decode").disabled = el("ddec").disabled = el("dinc").disabled = sizing;
  // A size prices the mix line alone: the per-bucket view is the plan's.
  el("perbucket").disabled = sizing;
  el("perbucket").checked = k.perBucket;
  el("bucketedges").disabled = sizing || !k.perBucket;
  showEdgesBox();
  el("sizelow").checked = k.sizeLow;
  if (k.rate != null) {
    el("rate").value = k.rate;
    el("ratebox").value = Number(k.rate.toFixed(2));
  }
  el("ratiorow").hidden = k.tpotStat === "mean";
}

// fitRateSlider runs the rate slider to 1.2 times the lower knee, or with no
// knee to hand (a size no fleet within the bound serves) to where it ran,
// and always past the rate set.
function fitRateSlider(knee) {
  const rate = state.k.rate;
  const rmax = Math.max(knee != null ? knee * 1.2 : (+el("rate").max || 10), rate * 1.1);
  el("rate").max = rmax.toFixed(2);
  el("rate").step = (rmax / 400).toFixed(3);
  el("rate").value = rate;
  el("ratebox").value = Number(rate.toFixed(2));
}

function render() {
  const p = state.plan;
  syncControls();
  // The targets' sliders reach the floor this plan priced, and the targets.
  fitSlider("ttft", state.k.ttftTarget * 1000, 1, targetFloor("ttft"));
  fitSlider("tpot", state.k.tpotTarget * 1000, 0.1, targetFloor("tpot"));
  // A page default under the floor is raised above it, and priced again.
  if (raiseDefaults()) schedule(0);
  // Prefill unpriced for a V_P that is only a lower bound: the assumptions
  // open, once a load, at the box that prices it.
  const pk = p.ttft.markers.prefillKnee;
  if (!state.vpOpened && pk && pk.refused && pk.refused.reason === "NoPrefillCapacity" &&
      (pk.refused.flags || []).includes("VPLowerBound") && state.k.assume.vp == null) {
    el("assumebox").open = true;
    state.vpOpened = true;
  }
  el("banner").textContent = p.banner;
  el("bannerbox").hidden = !p.banner;
  renderNotice(p.flags, p.banner);
  fitRateSlider(lowerKnee(p.ttft.markers));
  el("ratenote").textContent = rateNote(p.limits.chosen.rateSource);
  el("concnote").textContent = concurrencyNote(p.limits.chosen, lowerKnee(p.ttft.markers));
  el("limitsfor").textContent = `(at ${shapeOf(p)})`;
  renderSize();
  renderAtTarget();
  renderLimits();
  renderTTFT();
  renderTPOT();
  renderTables();
  renderFlags();
  renderCompare();
  renderRefusal();
  execKnobs();
  renderExec();
  startExecutive();
  renderTie();
}

// rolesText is roles as a sentence's subject: "prefill binds", "prefill and
// decode bind".
function rolesText(roles, verb) {
  const r = roles || [];
  return r.join(" and ") + " " + verb + (r.length > 1 ? "" : "s");
}

// fleetPlain is replica counts in words, and fleetText the same escaped.
function fleetPlain(n) {
  return `${n.prefill} prefill, ${n.decode} decode`;
}

function fleetText(n) {
  return esc(fleetPlain(n));
}

// boundText is a figure's bounds, verbatim, or nothing.
function boundText(f) {
  return f && f.boundBy ? "bound by " + f.boundBy.join(", then ") : "";
}

// lowNote says what the answer's limit is at its worst corner of V_P and f,
// where that falls under the rate sized for: the fleet then meets the rate at
// the learned V_P and f, not at every corner the span sweeps.
function lowNote(limit, z) {
  const s = limit.sensitivity;
  if (!s) return "";
  if (s.loRefused) {
    return `<div class="miss">At one end of the uncertainty range this fleet's limit is refused (${esc(s.loRefused)}).` +
      (z.sizeOn === "low" ? "" : " Tick \"size for the worst corner\" to size on it.") + `</div>`;
  }
  if (s.lo == null || s.lo >= z.rate * (1 - 1e-9)) return "";
  return `<div class="miss">At one end of the uncertainty range this fleet serves only ${fmtRate(s.lo)}, under the rate. ` +
    `Tick "size for the worst corner" to size on it.</div>`;
}

// renderSize is the size's answer above the plan of the fleet it found: the
// fleet, its limit and headroom over the rate, the role that binds, and why
// one replica fewer of each role is not enough; or, with no fleet within the
// bound, the refusal and the figure the bound reached, and no plan.
function renderSize() {
  const z = state.mode === "size" ? state.size : null;
  el("sizebox").hidden = !z;
  el("planview").hidden = !!(z && !z.answer);
  el("limitstitle").textContent = z && z.answer ? "What that fleet serves under these SLOs" : "The most the fleet serves under these SLOs";
  if (!z) return;
  const rate = fmtRate(z.rate);
  if (z.answer) {
    const a = z.answer, f = a.fleet, h = val(a.headroom), by = boundText(a.limit);
    const low = z.sizeOn === "low";
    el("sizetitle").textContent = `The fleet ${rate} needs`;
    el("sizeanswer").innerHTML = `<div class="v">${fleetText(f)}</div>` +
      `<div>The ${a.gpus != null ? "fewest GPUs" : "fewest replicas"} whose fleet limit reaches ${rate}` + (low ? " at the worst case of the uncertainty range" : "") +
      (a.gpus != null ? ` (${a.gpus} GPUs at ${a.gpusPerReplica.prefill} a prefill and ${a.gpusPerReplica.decode} a decode replica; ` +
        `of two as few, the one with fewer replicas, then fewer decode). ` :
        ` (the fewest in all; of two as few, the one with fewer decode replicas). `) +
      `Fleet limit <b>${figText(a.limit, fmtRate)}</b>, <span class="ok">headroom +${h != null ? fmtRate(h) : "refused"}</span> over the rate` +
      (low ? " at the worst corner" : "") + `; ${esc(rolesText(a.binding, "bind"))}${by ? ", " + esc(by) : ""}. ${flagChips(a.limit)}</div>` +
      lowNote(a.limit, z) + heldNote(a);
    el("fewer").innerHTML = fewerLine("prefill", a.fewerPrefill, low) + fewerLine("decode", a.fewerDecode, low);
    return;
  }
  const u = z.unmet, s = u.atBound, lim = val(s.limit), short = val(s.headroom);
  // With no plan to draw, the size says what a plan would: the banner, and
  // nothing under the targets from a fleet no longer on screen.
  el("banner").textContent = z.banner;
  el("bannerbox").hidden = !z.banner;
  el("ttftat").textContent = el("tpotat").textContent = "";
  el("sizetitle").textContent = `No fleet within the bound serves ${rate}`;
  el("sizeanswer").innerHTML = `<div class="v miss" title="${esc(u.refused.reason)}">${esc(plainReasonWord(u.refused).replace(/^./, c => c.toUpperCase()))}</div><div>${esc(unmetAdvice(z))}</div>` +
    `<div class="hint">Searched up to ${fleetText(z.maxReplicas)}; the role that falls short: ${esc(u.role)}.` +
    (UNMET_SAID.has(u.refused.reason) ? "" : ` The server says: ${esc(u.refused.detail)}`) + `</div>`;
  const shortText = short != null ? `, ${fmtRate(-short)} short` + (z.sizeOn === "low" ? " at the worst case of the uncertainty range" : "") :
    (s.headroom && s.headroom.refused ? `, refused at the worst case of the uncertainty range (${esc(s.headroom.refused.reason)})` : "");
  el("fewer").innerHTML = `<li>At the bound (${fleetText(s.fleet)}), the fleet limit: ` +
    (lim == null ? `not known: ${esc(why(s.limit))}` : `<b>${fmtRate(lim)}</b>${shortText}`) +
    (boundText(s.limit) ? ", " + esc(boundText(s.limit)) : "") + ` ${flagChips(s.limit)}</li>`;
}

// fewerLine is one replica fewer of a role: the rate it serves, how far short
// of the rate, and what binds. Sized on the worst corner, the low end is the
// figure that falls short, so it is the one in bold, with the limit beside it
// when the two differ.
function fewerLine(role, s, low) {
  if (!s) return `<li>One ${role} replica fewer: none, the answer has one.</li>`;
  const lim = val(s.limit), short = val(s.headroom), b = boundText(s.limit);
  const binds = `${b ? ", " + esc(b) : ""}; ${esc(rolesText(s.binding, "bind"))}`;
  let what;
  if (lim == null) {
    what = `<span class="miss">refused: ${esc(why(s.limit))}</span>`;
  } else if (short == null) {
    what = `<span class="miss"><b>${fmtRate(lim)}</b>, refused at the worst case of the uncertainty range (${esc(why(s.headroom))})</span>${binds}`;
  } else if (low && s.limit.sensitivity && s.limit.sensitivity.lo != null && fmtRate(s.limit.sensitivity.lo) !== fmtRate(lim)) {
    what = `<span class="miss"><b>${fmtRate(s.limit.sensitivity.lo)}</b> at the worst case of the uncertainty range (${fmtRate(lim)} at the learned ones), ` +
      `${fmtRate(-short)} short</span>${binds}`;
  } else {
    what = `<span class="miss"><b>${fmtRate(lim)}</b>, ${fmtRate(-short)} short</span>${binds}`;
  }
  return `<li>One ${role} replica fewer (${fleetText(s.fleet)}): ${what}</li>`;
}

// heldNote says, where decode admission holds the prefill limit down, that
// decode replicas are what lift it.
function heldNote(a) {
  const held = (f => f && (f.flags || []).includes("HeldByDecodeAdmission"));
  if (!held(a.limit) && !held(a.plan.limits.prefill)) return "";
  return `<div class="hint">Decode admission holds the prefill limit down here: more decode replicas lift it more than ` +
    `more prefill replicas do, and the answer weighs the two.</div>`;
}

// UNMET_SAID are the refusals unmetAdvice says in the page's own words; the
// server's detail, written for the API and the CLI, is shown for the rest.
const UNMET_SAID = new Set(["NoPrefillCapacity", "NoTPOTHistogram", "TargetBelowFloor", "ReplicaBoundReached"]);

// unmetAdvice is what to change when no fleet within the bound serves the
// rate, in the page's words: the box to raise, the term to type, or the
// target to loosen. A floor no replica count lowers, and a cap the targets
// do not set, are said so.
function unmetAdvice(z) {
  const u = z.unmet, reason = u.refused.reason, low = z.sizeOn === "low";
  const untick = low ? ', or untick "Size for the worst case of the uncertainty range"' : "";
  switch (reason) {
  case "NoPrefillCapacity":
    return noPrefillWords(u.refused) + ' Type a prefill speed under "Assume a term the source did not learn", or load a busier window.';
  case "NoTPOTHistogram":
    return "The source learned no TPOT percentile ratio R_q: type an assumed ratio under the TPOT target, or pick the mean.";
  case "TargetBelowFloor": {
    const which = u.role === "decode" ? "TPOT" : "TTFT";
    return `The ${which} target is under the floor` + (low ? " at the worst case of the uncertainty range" : "") +
      `, the least ${which} any fleet gives. More replicas do not lower a floor: raise the ${which} target above it${untick}.`;
  }
  case "ReplicaBoundReached": {
    const by = (u.atBound.limit.boundBy || []).join(" ");
    const loosen = [];
    if (/TTFT/.test(by)) loosen.push("TTFT");
    if (/TPOT/.test(by)) loosen.push("TPOT");
    const atMax = z.maxReplicas.prefill >= 64 && z.maxReplicas.decode >= 64;
    const parts = [atMax ? "lower the rate (64 replicas a role is the most the page searches)" : 'raise "Search up to" (at most 64)'];
    if (!atMax) parts.push("lower the rate");
    if (loosen.length) parts.push(`loosen (raise) the ${loosen.join(" and ")} target${loosen.length > 1 ? "s" : ""}`);
    if (/operating-point cap/.test(by)) parts.push("raise the headroom (the cap is headroom times the knee; no target moves it)");
    return "No fleet up to the bound serves the rate. " + parts.join(", or ").replace(/^./, c => c.toUpperCase()) + untick + ".";
  }
  }
  return "No fleet up to the bound serves the rate.";
}

// renderAtTarget says, under each target, what the rate set gives.
function renderAtTarget() {
  const p = state.plan, rate = fmtRate(p.limits.chosen.rate);
  const at = (fig, target) => {
    const v = val(fig);
    if (v == null && fig && fig.estimate && typeof fig.estimate.value === "number") {
      return `<span class="miss" title="${esc(fig.estimate.reason || "")}">not priced at ${rate}; estimated ${esc(estimatePlain(fig.estimate, fmtSec))}</span>`;
    }
    if (v == null) return `<span class="miss">not known at ${rate}: ${esc(fig && fig.refused ? plainReasonWord(fig.refused) : "not estimated")}</span>`;
    const near = fig.estimate && fig.estimate.source === "model-near-knee"
      ? ` Near an uncertain knee: ${esc(estimatePlain(fig.estimate, fmtSec))}.` : "";
    return `<span class="${v <= target ? "ok" : "miss"}">${fmtSec(v)} at ${rate}, ${v <= target ? "meets it" : "misses"}.${near}</span>`;
  };
  el("ttftat").innerHTML = at(p.ttft.line.atRate.figure, p.ttft.line.target) + targetNote("ttft", "TTFT", PAGE_TTFT, p.ttft.line.target) +
    nonStreamedNote(p.ttft.line.atRate.figure, rate);
  el("tpotat").innerHTML = p.tpot ? at(p.tpot.atRate.figure, p.tpot.target) + targetNote("tpot", "TPOT", PAGE_TPOT, p.tpot.target) : "";
  const k = state.k, set = [];
  if (k.ttftDefault) set.push(`TTFT ${k.ttftStat} ${fmtSec(k.ttftTarget)}`);
  if (k.tpotDefault) set.push(`TPOT ${k.tpotStat} ${fmtSec(k.tpotTarget)}`);
  el("pagetargets").textContent = set.length ? `Targets set by the page, not the policy: ${set.join(", ")}. Set your own above.` : "";
  // The answer panel's SLO line says it once; the controls prompt for yours.
  el("pagetargets").hidden = true;
  const ratio = p.tpot && p.tpot.ratio;
  let note = "";
  if (ratio && ratio.refused) note = "R_q is not learned (" + ratio.refused.reason + "): type a ratio, or pick the mean.";
  else if (ratio && ratio.value != null) note = `R_q ${fmtNum(ratio.value)} (${ratio.source || "?"})`;
  el("rationote").textContent = note;
  // The R_q the plan priced, where it is the source's and not typed, is
  // the ratio box's learned value.
  // It is remembered with its percentile: a ratio typed later at another
  // percentile is not that one's learned value.
  if (state.k.ratio == null) {
    el("ratio").dataset.learned = val(ratio) != null ? String(Number(val(ratio).toPrecision(3))) : "";
    el("ratio").dataset.learnedAt = state.k.tpotStat;
  }
  refreshBoxes();
}

// nonStreamedNote is, beside the TTFT at the rate, the requests sent with no
// stream (Figure.nonStreamed): the TTFT above is the streamed ones' alone,
// and theirs is end to end, set side by side with their share. "" where the
// plan prices none.
function nonStreamedNote(fig, rate) {
  const ns = fig && fig.nonStreamed;
  if (!ns) return "";
  const e = ns.e2e, v = val(fig);
  if (ns.refused) {
    return `<div class="ns">Requests sent with no stream: not priced (${esc(ns.refused)})` +
      (e ? `; their end-to-end ${esc(e.statistic)} target ${fmtSec(e.target)} is not judged` : "") + ".</div>";
  }
  let s = `<div class="ns"><span class="nscol">Streamed TTFT <b>${fmtSec(v)}</b></span>` +
    `<span class="nscol">Sent with no stream (${(100 * ns.share).toFixed(1)}% of requests, ${Math.round(ns.outputTokens)} output tokens), ` +
    `end to end: p50 <b>${fmtSec(ns.p50)}</b>, p90 <b>${fmtSec(ns.p90)}</b>, p95 <b>${fmtSec(ns.p95)}</b>` +
    (ns.measured != null ? `, measured mean ${fmtSec(ns.measured)}` : "") + ` at ${rate}.</span> `;
  if (e && e.value != null) {
    s += `<span class="${e.met ? "ok" : "miss"}">End-to-end ${esc(e.statistic)} target ${fmtSec(e.target)}: ${fmtSec(e.value)}, ${e.met ? "meets it" : "misses"}.</span>`;
  } else {
    s += `<span class="hint">They are not in the TTFT, and with no end-to-end target no replica is added for them.</span>`;
  }
  return s + "</div>";
}

// linkedE2E is the link's end-to-end target for the requests sent with no
// stream (#e2e=30 or #e2e=30@p95, seconds), null with none: the page has no
// control for it.
function linkedE2E() {
  const v = new URLSearchParams(location.hash.slice(1)).get("e2e");
  if (!v) return null;
  const [t, stat] = v.split("@");
  const target = Number(t);
  return target > 0 ? {statistic: stat || "p90", target} : null;
}

// targetNote is what the page says under a target: whose it is, why a page
// default was raised above the floor, and a target under the floor, which no
// load meets, whoever set it.
function targetNote(id, name, page, target) {
  const k = state.k, floor = targetFloor(id), r = k[id + "Raised"];
  let s = "";
  if (floor != null && target * 1000 < floor) {
    s += ` <span class="miss">Under this model's floor (${esc(fmtSec(floor / 1000))}): no load meets it.</span>`;
  }
  if (k[id + "Default"] && r) {
    s += ` <span class="hint">The policy sets no ${name} target, and the page's ${esc(fmtSec(page.seconds))} is ${r.from < r.floor ? "under" : "close to"} this model's floor ` +
      `(${esc(fmtSec(r.floor / 1000))}): it starts at ${esc(fmtSec(r.to / 1000))}, about ${FLOOR_MARGIN} times the floor. Set yours.</span>`;
  } else if (k[id + "Default"]) {
    s += ` <span class="hint">The policy sets no ${name} target: this one is the page's. Set yours.</span>`;
  }
  return s;
}

// aboveCap marks a rate the target allows past the operating-point cap: the
// fleet's limit stops at the cap, not there.
function aboveCap(p, rate) {
  const cap = val(p.ttft.markers.operatingCap);
  return rate != null && cap != null && rate > cap ? (Math.abs(p.limits.chosen.rate - cap) < 1e-6 ? ` (above your chosen rate, ${fmtRate(cap)})` : ` (above the safe load ${fmtRate(cap)})`) : "";
}

// bindsWithoutHeadroom is the role whose limit the fleet's figure without
// headroom is: the prefill limit, or decode's without the cap (its uncapped
// figure, else its limit). It compares the API's figures and computes none.
function bindsWithoutHeadroom(L) {
  const wh = val(L.fleet.withoutHeadroom);
  if (wh == null) return "";
  const roles = [];
  if (val(L.prefill) === wh) roles.push("prefill");
  if (L.decode && (L.decode.uncapped != null ? L.decode.uncapped : val(L.decode)) === wh) roles.push("decode");
  return roles.join(" and ");
}

// renderLimits is the hero, the binding bar and the +1 steps.
function renderLimits() {
  const p = state.plan, L = p.limits, f = L.fleet;
  const fv = val(f);
  // With no fleet limit the hero says what is known, never "not known":
  // the TTFT floor over its target, or what decode allows alone.
  const floor = val(p.ttft.line.floor), dv = val(L.decode);
  const floorOver = floor != null && floor > p.ttft.line.target;
  // A target under the model's floor is the user's to set, said neutrally.
  // A refused fleet limit with an estimate shows the estimate as the API
  // gives it (limits.fleet.estimate), its bound and band in r/s.
  const fe = fv == null && f.estimate && typeof f.estimate.value === "number" ? f.estimate : null;
  el("fleet").textContent = fv != null ? fmtRate(fv) : fe ? estimatePlain(fe, fmtRate) : floorOver ?
    `Your ${fmtSec(p.ttft.line.target)} TTFT target is below this model's floor (${fmtSec(floor)}) at any load` : dv != null ? `decode ${fmtRate(dv)}` : "prefill unmeasured";
  el("fleet").classList.toggle("vsentence", fv == null && (floorOver || !!fe));
  const notes = [];
  if (fe) notes.push("an estimate: the model refused the fleet's limit (" + plainReasonWord(f.refused) + ")");
  else if (fv == null) {
    notes.push(floorOver ? "set a realistic target under SLO" :
      dv != null ? "what decode carries alone; prefill's limit is not measured (see the answer panel)" : plainReasonWord(f.refused));
  }
  if (f.capApplied) {
    notes.push(`held to the safe load, ${Math.round(100 * p.scenario.headroom)}% of the limit; without that margin: ${figPlain(f.withoutHeadroom, fmtRate)}` +
      (bindsWithoutHeadroom(L) ? `, where ${bindsWithoutHeadroom(L)} binds` : ""));
  }
  if (spanPlain(f)) notes.push(spanPlain(f));
  el("fleetn").innerHTML = esc(notes.join("; ")) + (f.flags && f.flags.length ? "<br>" + flagChips(f) : "");
  // The headroom is the API's figure, as it is: the page derives no share of it.
  const h = val(L.chosen.headroom), he = L.chosen.headroom && L.chosen.headroom.estimate;
  el("chosen").innerHTML = h == null && he && typeof he.value === "number" ?
    `You chose ${fmtRate(L.chosen.rate)}: <span class="${he.value >= 0 ? "ok" : "miss"}">estimated headroom ${esc(estimatePlain(he, fmtRate))}` +
    `${he.value < 0 ? ", the SLO is likely missed" : ""}</span>` : h == null ? `You chose ${fmtRate(L.chosen.rate)}: the margin is not known while the limit is not.` :
    `You chose ${fmtRate(L.chosen.rate)}: <span class="${h >= 0 ? "ok" : "miss"}">headroom ${h >= 0 ? "+" : ""}${fmtRate(h)}` +
    `${h < 0 ? ", the SLO is missed" : ""}</span>`;

  const binding = f.binding || [];
  const held = (L.prefill.flags || []).includes("HeldByDecodeAdmission");
  // A prefill limit known only as a lower bound, or not priced for want of
  // a prefill speed, is never said to bind: nothing measured shows it first.
  const prefillLB = kneeLowerBound(p.ttft.markers.prefillKnee) || kneeLowerBound(L.prefill) ||
    !!(L.prefill && L.prefill.refused && L.prefill.refused.reason === "NoPrefillCapacity");
  const rows = [
    {name: "Prefill", what: "TTFT", fig: L.prefill, cls: "c-pre", chip: limitChip("prefill", L.prefill, binding, prefillLB)},
    {name: "Decode", what: "TPOT", fig: L.decode, cls: "c-dec", chip: limitChip("decode", L.decode, binding, prefillLB)},
  ].filter(r => r.fig);
  el("limits").innerHTML = rows.map(r => {
    // Prefill seen only as a lower bound says so, as its bar does.
    const ps = prefillShown(p.ttft.markers);
    const parts = [`<b>${r.name}</b> (${r.what}) <b>${esc(barWords(r, ps))}</b>`];
    if (r.chip) parts.push(`<span class="${r.chip === "binds" ? "binds" : "hint"}">${esc(r.chip)}</span>`);
    if (r.fig.boundBy) parts.push("bound by " + esc(plainVerdict(r.fig.boundBy.join(", then ")).replace("operating-point cap", "the safe load")));
    if (r.fig.refused) parts.push(esc(plainReasonWord(r.fig.refused)));
    if (r.fig.uncapped != null) parts.push(`${r.what} alone would allow ${fmtRate(r.fig.uncapped)}`);
    if (r.fig.prefillOnlyRate != null && val(r.fig) != null && Math.abs(r.fig.prefillOnlyRate - val(r.fig)) > 1e-9) parts.push(`the prefill side alone allows ${fmtRate(r.fig.prefillOnlyRate)}`);
    if (spanText(r.fig)) parts.push(spanText(r.fig));
    return `<li>${parts.join(" · ")} ${flagChips(r.fig)}</li>`;
  }).join("") + (held ? "<li><b>Decode admission holds the prefill limit down: add a decode replica, not a prefill one.</b></li>" : "");
  drawBars(rows, f, L.chosen.rate);

  const step = (name, s) => {
    const lim = val(s.limit), d = val(s.delta);
    if (lim == null) {
      const nr = s.limit.refused && s.limit.refused.reason === "NoPrefillCapacity";
      return `<li>+1 ${name}: ${nr ? "prefill's limit is not measured yet" : esc(s.limit.refused ? plainReasonWord(s.limit.refused) : "not estimated")}</li>`;
    }
    const dtext = d == null ? "" : d === 0 ? ` (+0: ${name} does not bind)` : ` (${d > 0 ? "+" : ""}${fmtRate(d)})`;
    const b = (s.binding || []).join(" and ");
    return `<li>+1 ${name} (${s.fleet.prefill} P / ${s.fleet.decode} D) <b>${fmtRate(lim)}</b>${dtext}${b ? ", then " + esc(b) + " binds" : ""}</li>`;
  };
  el("marginal").innerHTML = (state.inputs.fleet.prefill ? step("prefill", p.marginal.prefillPlusOne) : "") + step("decode", p.marginal.decodePlusOne);
}

// drawBars is the binding bar: each role's limit and the fleet's on one
// rate axis, with the rate set.
function drawBars(rows, fleet, rate) {
  const all = rows.concat([{name: "Fleet", what: "", fig: fleet, cls: "c-mix"}]);
  const values = all.map(r => val(r.fig)).filter(v => v != null).concat([rate]);
  if (val(fleet.withoutHeadroom) != null) values.push(val(fleet.withoutHeadroom));
  const xmax = niceMax(Math.max(...values, 0.1) * 1.08);
  const W = 960, L = 70, R = 200, rowH = 26, T = 6, pw = W - L - R;
  const H = T + all.length * rowH + 22;
  const X = v => L + pw * Math.min(v, xmax) / xmax;
  // A role's limit past the fleet's operating-point cap is drawn solid to
  // the cap and faded beyond it: the fleet serves no more than the cap.
  const opCap = state.plan ? val(state.plan.ttft.markers.operatingCap) : null;
  let s = "";
  all.forEach((r, i) => {
    const y = T + i * rowH, v = val(r.fig);
    const capped = r.name === "Fleet" && fleet.capApplied && val(fleet.withoutHeadroom) != null;
    const labelX = v == null ? 0 : (capped ? Math.max(X(v), X(val(fleet.withoutHeadroom))) : X(v)) + 6;
    s += `<text class="lbl" x="${L - 8}" y="${y + 14}" text-anchor="end">${r.name}</text>`;
    s += `<rect class="barbg" x="${L}" y="${y + 5}" width="${pw}" height="10" rx="4"/>`;
    if (v != null && opCap != null && v > opCap) {
      s += `<rect class="${r.cls}" x="${L}" y="${y + 5}" width="${Math.max(2, X(opCap) - L).toFixed(1)}" height="10" rx="4"/>` +
        `<rect class="${r.cls} beyondcap" x="${X(opCap).toFixed(1)}" y="${y + 5}" width="${Math.max(0, X(v) - X(opCap)).toFixed(1)}" height="10" rx="4"/>`;
      s += `<text class="lblp" x="${labelX}" y="${y + 14}">${esc(barWords(r))}</text>`;
    } else if (v != null) {
      s += `<rect class="${r.cls}" x="${L}" y="${y + 5}" width="${Math.max(2, X(v) - L).toFixed(1)}" height="10" rx="4"/>`;
      s += `<text class="lblp" x="${labelX}" y="${y + 14}">${fmtRate(v)}${capped ? " (without headroom " + fmtRate(val(fleet.withoutHeadroom)) + ")" : ""}</text>`;
    } else {
      s += `<text class="lbl" x="${L + 6}" y="${y + 14}">${esc(barWords(r))}</text>`;
    }
    if (capped) {
      const u = X(val(fleet.withoutHeadroom));
      s += `<line class="guide" x1="${u}" x2="${u}" y1="${y + 2}" y2="${y + 18}"/>`;
    }
  });
  const yb = T + all.length * rowH;
  for (const t of ticks(xmax, 6)) s += `<text x="${X(t)}" y="${yb + 14}" text-anchor="middle">${fmtNum(t)}</text>`;
  s += `<text x="${L + pw}" y="${yb + 14}" text-anchor="start" dx="14">r/s</text>`;
  s += `<line class="guide" x1="${X(rate)}" x2="${X(rate)}" y1="${T}" y2="${yb}"/>` +
    `<text class="lbl" x="${X(rate) + 4}" y="${T + 2}" dy="-2">you chose ${fmtRate(rate)}</text>`;
  if (opCap != null && opCap < xmax) s += `<line class="marker" x1="${X(opCap)}" x2="${X(opCap)}" y1="${T}" y2="${yb}"/>`;
  const svg = el("bars");
  svg.setAttribute("viewBox", `0 -10 ${W} ${H + 10}`);
  svg.innerHTML = s;
  // The screen-reader text says what the bars say.
  el("barsdesc").textContent = all.map(r => `${r.name} limit ${barWords(r)}`).join("; ") + `; you chose ${fmtRate(rate)}.`;
}

// barWords is what a limit's bar says: its figure (with the rate chosen
// where the limit passes the safe load), else what is known: prefill's
// lower bound, or the TTFT target under the floor.
function barWords(r, ps) {
  const p = state.plan, v = val(r.fig);
  const opCap = p ? val(p.ttft.markers.operatingCap) : null;
  if (v != null) {
    if (opCap == null || v <= opCap) return fmtRate(v);
    const chosen = p.limits.chosen.rate;
    return `${fmtRate(v)} (` + (Math.abs(chosen - opCap) < 1e-6 ? `your chosen rate: ${fmtRate(opCap)})` : `past the safe load ${fmtRate(opCap)})`);
  }
  // A refused limit with an estimate (limits.*.estimate) is the estimate,
  // ahead of what prefill alone shows: the API read it off the source's own
  // trends, and the fleet's off both roles.
  if (r.fig && r.fig.estimate && typeof r.fig.estimate.value === "number") return figPlain(r.fig, fmtRate);
  const pk = ps || prefillShown(p && p.ttft.markers);
  const fl = p && val(p.ttft.line.floor), tg = p && p.ttft.line.target;
  return r.name === "Prefill" && pk.value != null ? prefillWords(pk) :
    r.name === "Fleet" && fl != null && fl > tg ? "the TTFT target is below the floor at any rate" :
    r.name === "Fleet" && pk.value != null ? `prefill's limit not measured; ${prefillWords(pk)}` : figPlain(r.fig, fmtRate);
}

// ticks are about n round values from 0 to max.
function ticks(max, n) {
  const step = niceStep(max / n);
  const out = [];
  for (let v = 0; v <= max + step * 1e-6; v += step) out.push(Number(v.toPrecision(10)));
  return out;
}

function niceStep(raw) {
  const p = Math.pow(10, Math.floor(Math.log10(raw)));
  const m = raw / p;
  return (m <= 1 ? 1 : m <= 2 ? 2 : m <= 2.5 ? 2.5 : m <= 5 ? 5 : 10) * p;
}

function niceMax(v) {
  const s = niceStep(v / 5);
  return Math.ceil(v / s) * s;
}

// ---- The graphs ----

// pts is a curve as points: x the rate, y the figure or null where refused,
// lo and hi its band or span.
function pts(curve) {
  return curve.map(c => {
    const f = c.figure, y = val(f);
    const b = f.band || f.sensitivity;
    return {x: c.rate, y, lo: b && b.lo != null ? b.lo : null, hi: b && b.hi != null ? b.hi : null, why: y == null ? why(f) : "",
      extrapolated: !!f.extrapolated};
  });
}

// pinSeries is A's curve as a series, drawn dashed. Where it is the current
// curve (sameCurve) it is drawn under it, unseen, and the legend says so.
function pinSeries(what, curve, current) {
  const p = pts(curve), same = sameCurve(p, pts(current));
  return {cls: "c-pin", pin: true, pts: p, name: same ? `A: same as current (${what}, ${state.pin.what})` : `A: ${what}, ${state.pin.what}`};
}

// pinDot is A's point B, the highest rate that meets A's target, labelled
// with that rate, and "(cap)" where A's operating-point cap holds its limit
// under it. Where it is the current point B, it carries no label of its own.
function pinDot(rate, target, curRate, curTarget) {
  const same = target === curTarget && curRate != null && fmtRate(rate) === fmtRate(curRate);
  return {x: rate, y: target, cls: "c-pin", filled: true, small: true, side: "right",
    label: same ? "" : `A: ${fmtRate(rate)}` + (aboveCap(state.pin.plan, rate) ? " (cap)" : "")};
}

function renderTTFT() {
  const p = state.plan, t = p.ttft, k = state.k;
  const m = t.markers, knee = lowerKnee(m);
  // Priced by the experimental TTFT model, the mix line is solid up to the
  // highest load measured and dashed beyond it.
  // It is dashed from the top of the tested range too, where the held-out
  // check ends below the highest load measured: past it is an extrapolation.
  const held = state.inputs && state.inputs.ttftModel && state.inputs.ttftModel.heldOut;
  const testedTo = held && held.rateTo != null ? held.rateTo : null;
  const mix = measuredSplit(pts(t.line.curve).map(q => Object.assign(q, {extrapolated: q.extrapolated || (testedTo != null && q.x > testedTo)})));
  const label = t.model && t.model.priced ? t.model.label + ", " : "";
  const series = [{cls: "c-mix", name: `${label}${shapeOf(p)} (the limits are read here)`, pts: mix.measured, band: true}];
  if (mix.beyond.length) {
    series.push({cls: "c-mix", extra: " extrap", pts: mix.beyond, band: true,
      name: testedTo != null ? `extrapolated (above the tested ${fmtRate(testedTo)})` : `extrapolated (${t.model ? t.model.beyond : ""})`});
  }
  const dots = [];
  const buckets = t.perBucket || [];
  // The lines follow the plan's edges, up to 8: past five the colours
  // repeat, and the bucket table names each line.
  // Lines from the sixth on are dashed, and a line past the context window
  // is dimmed and dotted, with the reason in its legend entry.
  for (const [n, l] of buckets.entries()) {
    const beyond = beyondContext(l), st = bucketSeries(n, beyond);
    series.push({cls: st.cls, extra: st.extra, thin: true, pts: pts(l.curve),
      name: `if all traffic were ${l.bucket}` + (beyond ? ` (${contextNote(contextWindow())})` : "")});
    const b = val(l.atTarget.rate);
    if (b != null) dots.push({x: b, y: l.atTarget.seconds, cls: st.cls, filled: true, small: true});
  }
  // A, the pinned plan, is drawn dashed: its mix line, and its filled point
  // at its own target.
  const a = state.pin && state.pin.plan.ttft.line;
  let pinTarget = null;
  if (a) {
    series.push(pinSeries(`TTFT ${state.pin.plan.ttft.statistic}`, a.curve, t.line.curve));
    const ab = val(a.atTarget.rate);
    if (ab != null) dots.push(pinDot(ab, a.target, val(t.line.atTarget.rate), t.line.target));
    if (a.target !== t.line.target) pinTarget = a.target;
  }
  const targets = [t.line.target].concat(buckets.map(l => l.target), pinTarget != null ? [pinTarget] : []);
  const floor = val(t.line.floor);
  // The axis holds the curve up to the rate set, so a curve that starts over
  // its target is drawn, not clipped at three times the target; at most ten
  // times the target, past which the curve is clipped.
  const upTo = series[0].pts.concat(series[1] && series[1].extra === " extrap" ? series[1].pts : [])
    .filter(q => q.y != null && q.x <= (p.limits.chosen.rate || 0) * 1.1).map(q => q.y);
  const seen = upTo.length ? Math.min(Math.max(...upTo) * 1.15, 10 * Math.max(...targets)) : 0;
  const ymax = Math.max(3 * Math.max(...targets), floor != null ? floor * 1.3 : 0, seen);
  const B = val(t.line.atTarget.rate), A = val(t.line.atRate.figure);
  const belowFloor = t.line.atTarget.rate.refused && t.line.atTarget.rate.refused.reason === "TargetBelowFloor";
  // On a rising curve, below-right of A and above-left of B are off the line.
  const aSide = "right";
  if (A != null) dots.push({x: t.line.atRate.rate, y: A, cls: "c-mix", label: `${fmtSec(A)} at ${fmtRate(t.line.atRate.rate)}`, below: true, side: aSide});
  if (B != null) dots.push({x: B, y: t.line.target, cls: "c-mix", filled: true, label: `${fmtRate(B)} meets it${aboveCap(p, B)}`, side: aSide === "left" ? "right" : "left"});
  const markers = [];
  const pkLB = kneeLowerBound(m.prefillKnee), ps = prefillShown(m);
  if (ps.value != null) markers.push({x: ps.value, label: pkLB ? "prefill limit at least" : "prefill limit", after: pkLB ? (ps.raised ? " r/s (carried)" : " r/s (lower bound)") : ""});
  if (val(m.decodeKnee) != null) markers.push({x: val(m.decodeKnee), label: "decode limit"});
  if (val(m.operatingCap) != null) markers.push({x: val(m.operatingCap), label: "safe load"});
  let onset = null;
  if (m.onsets && m.onsets.prefill != null) onset = m.onsets.prefill;
  if (m.onsets && m.onsets.decode != null) markers.push({x: m.onsets.decode, label: "decode onset"});
  const rate = p.limits.chosen.rate;
  const xmax = Math.max(knee != null ? knee * 1.2 : 10, rate * 1.1, pinXmax());
  el("ttfttitle").textContent = `TTFT ${t.statistic} against the request rate`;
  // A short caption: the model's label and evidence; what is dashed is in
  // the legend, and the rest of the model's note in the Flags drawer.
  // The caption quotes the score at the chart's own statistic: the page's
  // check where it ran, else the held-out mean, saying where the rest is.
  const scored = state.bt ? btVerdictCard(state.bt, t.statistic, state.k.tpotStat)[0] : null;
  el("ttftcap").textContent = buckets.length ? BUCKET_NOTE : !t.model ? modelsReason("ttft") :
    scored && scored.chip.startsWith(`TTFT ${t.statistic} `) ? `${t.model.label}: held-out ${scored.chip} (Check the planner).` :
    ttftModelNote(Object.assign({}, t.model, {rightEnd: "", measuredUpTo: null})) + (t.statistic !== "mean" ? " " + (state.bt ? `The check in Check the planner gave no TTFT ${t.statistic} score.` : fullCheckNotRun(t.statistic)) : "");
  if (!buckets.length && t.model) el("ttftcap").textContent += provisionalNote("ttft");
  chart(el("ttftchart"), {W: 640, H: 340, xmax, ymax, series, target: t.line.target, belowFloor, floor: belowFloor ? floor : null,
    rate, dots, markers, knee, kneeLB: pkLB && knee === ps.value, onset, pinTarget, clip: "clip-ttft", ytitle: `TTFT ${t.statistic}`});
  el("ttftlegend").innerHTML = legend(series, onset != null);
  el("ttftpoints").innerHTML =
    `<div>Open circle, the TTFT at your rate: <b>${figText(t.line.atRate.figure, fmtSec)}${dagger(t.line.atRate.figure)}</b> ${flagChips(t.line.atRate.figure)}</div>` +
    `<div>Filled circle, the rate at ${fmtSec(t.line.target)}: <b>${val(t.line.floor) != null && val(t.line.floor) > t.line.target ? "none: the target is below the floor" : figText(t.line.atTarget.rate, fmtRate)}${dagger(t.line.atTarget.rate)}</b>${esc(aboveCap(p, val(t.line.atTarget.rate)))}` +
    ` ${flagChips(t.line.atTarget.rate)}</div>` +
    `<div>Floor: ${figText(t.line.floor, fmtSec)}</div>`;
}

// modelsReason is which model priced one latency ("ttft" or "tpot") and
// why, as the inputs say it (inputs.models: asked, earned by the fleet's
// class, or classic), "" where they do not.
function modelsReason(key) {
  const m = state.inputs && state.inputs.models && state.inputs.models[key];
  return m && m.reason ? `Model: ${m.reason}.` : "";
}

// provisionalNote is the inputs' reason for one latency ("ttft" or "tpot")
// where a provisional entry of the class table chose its model, " " before
// it; "" otherwise. The caption that names the model then says what the
// entry rests on.
function provisionalNote(key) {
  const m = state.inputs && state.inputs.models && state.inputs.models[key];
  return m && m.provisional ? " " + modelsReason(key) : "";
}

// TPOT_CAP is the TPOT figure's caption, as the page is served.
const TPOT_CAP = "Time per output token on the decode replicas, for the mix.";

// tpotCapNote is what the TPOT caption says of its model, " " before it. A
// mean where the class chose TPOT v2 is the classic model's, since TPOT v2
// prices the percentiles alone: it says so, as the Live panel does
// (PANEL_CLASSIC_MEAN), and not the provisional reason of a model that did
// not price it.
function tpotCapNote(t) {
  if (!(t && t.model)) return modelsReason("tpot") ? " " + modelsReason("tpot") : "";
  const sel = state.inputs && state.inputs.models && state.inputs.models.tpot;
  if (!t.model.priced && t.statistic === "mean" && sel && typeof PANEL_TPOT_V2 !== "undefined" && PANEL_TPOT_V2[sel.model]) return ` Model: ${PANEL_CLASSIC_MEAN}.`;
  return " " + tpotModelNote(t.model) + provisionalNote("tpot");
}

function renderTPOT() {
  const p = state.plan, t = p.tpot;
  el("tpotcap").textContent = TPOT_CAP + tpotCapNote(t);
  if (!t) {
    el("tpottitle").textContent = "TPOT";
    el("tpotchart").innerHTML = "";
    el("tpotlegend").innerHTML = "";
    el("tpotpoints").textContent = "No TPOT target: decode has no limit of its own.";
    return;
  }
  const knee = val(t.markers.decodeKnee), rate = p.limits.chosen.rate;
  const lk = lowerKnee(p.ttft.markers);
  const xmax = Math.max(lk != null ? lk * 1.2 : 10, rate * 1.1, pinXmax());
  const floor = val(t.floor);
  // Priced by the experimental TPOT model, the line is solid up to the
  // highest load measured and dashed beyond it, as the TTFT line is.
  const line = measuredSplit(pts(t.curve));
  const label = t.model && t.model.priced ? t.model.label + ", " : "";
  const series = [{cls: "c-mix", name: `${label}TPOT ${t.statistic}`, pts: line.measured, band: true}];
  if (line.beyond.length) series.push({cls: "c-mix", extra: " extrap", pts: line.beyond, band: true, name: `extrapolated (${t.model.beyond})`});
  const dots = [];
  const a = state.pin && state.pin.plan.tpot;
  let pinTarget = null;
  if (a) {
    series.push(pinSeries(`TPOT ${a.statistic}`, a.curve, t.curve));
    const ab = val(a.atTarget.rate);
    if (ab != null) dots.push(pinDot(ab, a.target, val(t.atTarget.rate), t.target));
    if (a.target !== t.target) pinTarget = a.target;
  }
  const ymax = Math.max(3 * Math.max(t.target, pinTarget || 0), floor != null ? floor * 1.3 : 0);
  const A = val(t.atRate.figure), B = val(t.atTarget.rate);
  const aSide = "right";
  if (A != null) dots.push({x: rate, y: A, cls: "c-mix", label: `${fmtSec(A)} at ${fmtRate(rate)}`, below: true, side: aSide});
  const floorWords = tpotFloorWords(t.atTarget.rate, t.target);
  if (B != null) dots.push({x: B, y: t.target, cls: "c-mix", filled: true, label: `${fmtRate(B)} ${floorWords ? "at the floor, above it" : "meets it"}${aboveCap(p, B)}`, side: aSide === "left" ? "right" : "left"});
  const belowFloor = t.atTarget.rate.refused && t.atTarget.rate.refused.reason === "TargetBelowFloor";
  const markers = [];
  if (knee != null) markers.push({x: knee, label: "decode limit"});
  const cap = val(p.ttft.markers.operatingCap);
  if (cap != null) markers.push({x: cap, label: "safe load"});
  el("tpottitle").textContent = `TPOT ${t.statistic} against the request rate`;
  chart(el("tpotchart"), {W: 460, H: 340, xmax, ymax, series, target: t.target, belowFloor, floor: belowFloor ? floor : null,
    rate, dots, markers, knee: lk, kneeLB: kneeLowerBound(p.ttft.markers.prefillKnee) && lk === prefillShown(p.ttft.markers).value,
    pinTarget, clip: "clip-tpot", ytitle: `TPOT ${t.statistic}`});
  el("tpotlegend").innerHTML = legend(series, false);
  const u = t.atTarget.rate.uncapped;
  el("tpotpoints").innerHTML =
    `<div>Open circle, the TPOT at your rate: <b>${figText(t.atRate.figure, fmtSec)}${dagger(t.atRate.figure)}</b> ${flagChips(t.atRate.figure)}</div>` +
    `<div>Filled circle, the rate at ${fmtSec(t.target)}: <b>${figText(t.atTarget.rate, fmtRate)}${dagger(t.atTarget.rate)}</b>${esc(aboveCap(p, val(t.atTarget.rate)))}` +
    (u != null ? ` (TPOT alone would allow ${fmtRate(u)})` : "") +
    (t.atTarget.rate.refused ? " " + esc(plainReasonWord(t.atTarget.rate.refused)) : "") + ` ${flagChips(t.atTarget.rate)}</div>` +
    (floorWords ? `<div class="warn">${esc(floorWords)}</div>` : "") +
    `<div>Floor: ${figText(t.floor, fmtSec)}</div>`;
}

// tpotFloorWords is, where a rate at a TPOT target is under the measured
// floor within the line's error (TargetWithinFloorError), that in plain
// words: the floor (floorAtCount) priced against the target, and that the
// target is not met as priced. "" otherwise. The day plan's buckets say
// the same (tpotFloor.words).
function tpotFloorWords(f, target) {
  const flags = (f && f.flags) || [];
  if (!flags.includes("TargetWithinFloorError")) return "";
  const ms = v => v != null && v > 0 ? (1000 * v).toFixed(2) + " ms" : "unknown";
  const floor = f.floorAtCount != null ? f.floorAtCount : f.floor;
  return `The lowest TPOT this fleet has been measured at is ${ms(floor)}; adding decode will not lower it according to the data. The ${ms(target)} target is within the measurement error of it, and not met as priced.`;
}

// legend names every series and the guides, so that no line is told by its
// colour alone.
function legend(series, onsets) {
  const sw = (cls, dash, thin, pin, extra) => `<svg viewBox="0 0 18 10" aria-hidden="true"><line class="${dash ? "guide" : "line " + cls + (thin ? " thin" : "") + (pin ? " pin" : "") + (extra || "")}" x1="1" x2="17" y1="5" y2="5"/></svg>`;
  const box = cls => `<svg viewBox="0 0 18 10" aria-hidden="true"><rect class="${cls}" x="1" y="1" width="16" height="8"/></svg>`;
  return series.map(s => `<span>${sw(s.cls, false, s.thin, s.pin, s.extra)}${esc(s.name)}</span>`).join("") +
    `<span>${sw("", true)}target / your rate</span><span>${box("band")}uncertainty range</span>` +
    `<span>${box("sat")}overloaded</span>` + (onsets ? `<span>${box("onset")}the router queues</span>` : "");
}

// chart draws one graph: the curves (gaps where refused), the target and the
// rate as dashed lines, the two points, the knees and the cap, and the
// saturated region shaded.
function chart(svg, o) {
  const {W, H} = o, L = 52, R = 16, T = 38, Bm = 34, pw = W - L - R, ph = H - T - Bm;
  const X = v => L + pw * v / o.xmax, Y = v => T + ph * (1 - v / o.ymax);
  const yms = o.ymax < 2;
  const yfmt = v => yms ? fmtNum(v * 1000) : fmtNum(v);
  let s = `<defs><clipPath id="${o.clip}"><rect x="${L}" y="${T}" width="${pw}" height="${ph}"/></clipPath></defs>`;
  if (o.onset != null && o.onset < o.xmax) s += `<rect class="onset" x="${X(o.onset)}" y="${T}" width="${L + pw - X(o.onset)}" height="${ph}"/>`;
  if (o.knee != null && o.knee < o.xmax) {
    // Past a knee priced from a lower bound of V_P the fleet is not known to
    // saturate: the true knee may be higher.
    // The zone's name is drawn where it collides with nothing: only when the
    // rate set lies well left of it (the legend names it otherwise).
    const zone = o.kneeLB ? "past a lower-bound limit" : "overloaded";
    s += `<rect class="${o.kneeLB ? "satlb" : "sat"}" x="${X(o.knee)}" y="${T}" width="${L + pw - X(o.knee)}" height="${ph}"><title>${zone}</title></rect>` +
      (X(o.rate) < X(o.knee) - 8 && L + pw - X(o.knee) > 7 * zone.length ? `<text x="${L + pw - 4}" y="${T + ph - 8}" text-anchor="end">${zone}</text>` : "");
  }
  for (const v of ticks(o.ymax, 5)) {
    if (v > o.ymax) continue;
    s += `<line class="${v ? "gridl" : "axisl"}" x1="${L}" x2="${L + pw}" y1="${Y(v)}" y2="${Y(v)}"/>` +
      `<text x="${L - 8}" y="${Y(v) + 4}" text-anchor="end">${yfmt(v)}</text>`;
  }
  for (const v of ticks(o.xmax, 6)) {
    if (v > o.xmax) continue;
    s += `<text x="${X(v)}" y="${T + ph + 16}" text-anchor="middle">${fmtNum(v)}</text>`;
  }
  s += `<text x="${L + pw / 2}" y="${H - 4}" text-anchor="middle">request rate, r/s</text>` +
    `<text x="12" y="${T + ph / 2}" transform="rotate(-90 12 ${T + ph / 2})" text-anchor="middle">${esc(o.ytitle || "")} (${yms ? "ms" : "s"})</text>`;
  // The knees and the cap, labelled along the top, staggered when close.
  // A label is staggered up a row when it would touch the one before it,
  // whose half width is about 3.3 px a character at the chart's font.
  let lastX = -1e9, lastHalf = 0, row = 0;
  for (const mk of o.markers.slice().sort((a, b) => a.x - b.x)) {
    if (mk.x > o.xmax) continue;
    const text = `${mk.label} ${fmtNum(mk.x)}${mk.after || ""}`, half = 3.3 * text.length;
    row = X(mk.x) - lastX < lastHalf + half + 6 ? (row + 1) % 2 : 0;
    lastX = X(mk.x);
    lastHalf = half;
    s += `<line class="marker" x1="${X(mk.x)}" x2="${X(mk.x)}" y1="${T - 4}" y2="${T + ph}"/>` +
      `<text x="${X(mk.x)}" y="${row ? T - 21 : T - 8}" text-anchor="middle">${esc(text)}</text>`;
  }
  let g = "";
  for (const sr of o.series) {
    if (sr.band) {
      let run = [];
      const flush = () => {
        if (run.length > 1) {
          const up = run.map(q => `${X(q.x).toFixed(1)},${Y(q.hi).toFixed(1)}`);
          const down = run.slice().reverse().map(q => `${X(q.x).toFixed(1)},${Y(q.lo).toFixed(1)}`);
          g += `<polygon class="band" points="${up.concat(down).join(" ")}"/>`;
        }
        run = [];
      };
      for (const q of sr.pts) (q.y != null && q.lo != null && q.hi != null) ? run.push(q) : flush();
      flush();
    }
  }
  // Where a line leaves the plot at the top, a marker says so: the curve
  // goes on above the axis.
  for (const sr of o.series) {
    const out = (sr.pts || []).find(q => q.y != null && q.y > o.ymax && q.x <= o.xmax);
    if (out) {
      s += `<text class="offaxis" x="${X(out.x).toFixed(1)}" y="${T + 10}" text-anchor="middle">&#9650;` +
        `<title>${esc(sr.name || "")}: above the axis from ${esc(fmtRate(out.x))}</title></text>`;
    }
  }
  for (const sr of o.series.slice().reverse()) {
    let d = "", pen = false;
    for (const q of sr.pts) {
      if (q.y == null) { pen = false; continue; }
      d += (pen ? "L" : "M") + X(q.x).toFixed(1) + "," + Y(Math.min(q.y, o.ymax * 2)).toFixed(1);
      pen = true;
    }
    if (d) g += `<path class="line ${sr.cls}${sr.thin ? " thin" : ""}${sr.pin ? " pin" : ""}${sr.extra || ""}" d="${d}"/>`;
  }
  s += `<g clip-path="url(#${o.clip})">${g}</g>`;
  if (o.floor != null && o.floor <= o.ymax) {
    s += `<line class="floorl" x1="${L}" x2="${L + pw}" y1="${Y(o.floor)}" y2="${Y(o.floor)}"/>` +
      `<text class="lbl" x="${L + pw - 4}" y="${Y(o.floor) - 5}" text-anchor="end">floor ${fmtSec(o.floor)}</text>`;
  }
  // A's target, where it differs from the current one: fainter, labelled at
  // the right so that it never sits on the current target's label.
  if (o.pinTarget != null && o.pinTarget <= o.ymax) {
    s += `<line class="guide pin" x1="${L}" x2="${L + pw}" y1="${Y(o.pinTarget)}" y2="${Y(o.pinTarget)}"/>` +
      `<text class="lbl" x="${L + pw - 4}" y="${Y(o.pinTarget) - 6}" text-anchor="end">A's target ${fmtSec(o.pinTarget)}</text>`;
  }
  s += `<line class="guide${o.belowFloor ? " miss" : ""}" x1="${L}" x2="${L + pw}" y1="${Y(o.target)}" y2="${Y(o.target)}"/>` +
    `<text class="lbl" x="${L + 4}" y="${Y(o.target) - 6}">target ${fmtSec(o.target)}${o.belowFloor ? ", under the floor" : ""}</text>`;
  if (o.rate <= o.xmax) {
    s += `<line class="guide" x1="${X(o.rate)}" x2="${X(o.rate)}" y1="${T}" y2="${T + ph}"/>` +
      `<text class="lbl" x="${X(o.rate) - 4}" y="${T + ph - 6}" text-anchor="end">${fmtRate(o.rate)}</text>`;
  }
  for (const dt of o.dots) {
    if (dt.x > o.xmax || dt.y > o.ymax) continue;
    s += `<circle class="${dt.cls} ${dt.filled ? "ptB" : "ptA"}" cx="${X(dt.x)}" cy="${Y(dt.y)}" r="${dt.small ? 4 : 5}"/>`;
    if (dt.label) {
      // Point A's label sits below it, point B's above, each on the side
      // away from the other point, so that the two never overlap.
      const right = dt.side === "right";
      s += `<text class="lblp" x="${X(dt.x) + (right ? 8 : -8)}" y="${Y(dt.y) + (dt.below ? 18 : -9)}" text-anchor="${right ? "start" : "end"}">${esc(dt.label)}</text>`;
    }
  }
  s += `<line class="xh" x1="0" x2="0" y1="${T}" y2="${T + ph}" visibility="hidden"/>`;
  svg.innerHTML = s;
  hover(svg, o, {L, pw, W});
}

// hover is the crosshair and the tooltip: each line's value at the nearest
// rate priced, or why it is refused there.
function hover(svg, o, g) {
  const xh = svg.querySelector(".xh"), tip = el("tip");
  svg.onmousemove = e => {
    const r = svg.getBoundingClientRect(), vx = (e.clientX - r.left) * g.W / r.width;
    if (vx < g.L || vx > g.L + g.pw) { svg.onmouseleave(); return; }
    const rate = (vx - g.L) / g.pw * o.xmax;
    xh.setAttribute("x1", vx); xh.setAttribute("x2", vx); xh.setAttribute("visibility", "visible");
    tip.innerHTML = `<div class="t">${fmtRate(rate)}</div>` + o.series.map(sr => {
      let best = null;
      for (const q of sr.pts) if (!best || Math.abs(q.x - rate) < Math.abs(best.x - rate)) best = q;
      if (!best) return "";
      const v = best.y != null ? fmtSec(best.y) : "refused";
      return `<div class="r"><span>${esc(sr.name)} at ${fmtRate(best.x)}</span><span>${v}</span></div>` +
        (best.y == null ? `<div class="r"><span>${esc(best.why)}</span></div>` : "");
    }).join("");
    tip.hidden = false;
    tip.style.left = Math.min(e.clientX + 14, window.innerWidth - 360) + "px";
    tip.style.top = (e.clientY + 14) + "px";
  };
  svg.onmouseleave = () => { xh.setAttribute("visibility", "hidden"); tip.hidden = true; };
}

// CURVE_POINT_NOTE says what a curve point is: a point, with no band. Only
// the figure at the rate set carries the calibrated band (Figure.estimate).
const CURVE_POINT_NOTE = "Each curve point is a point, no band: only the figure at your rate carries a ±band. " +
  "A range in brackets is the span over V_P and f, not a calibrated band.";

// renderTables is the table view: every curve point, and the per-bucket
// lines' points.
function renderTables() {
  const p = state.plan, ttft = pts(p.ttft.line.curve), tpot = p.tpot ? pts(p.tpot.curve) : [];
  const band = q => q.lo == null || q.hi == null || fmtSec(q.lo) === fmtSec(q.hi) ? "" : ` (${fmtSec(q.lo)} to ${fmtSec(q.hi)})`;
  const cell = q => q ? (q.y != null ? fmtSec(q.y) + band(q) : "refused: " + esc(q.why)) : "";
  el("curvetable").innerHTML = `<table><caption class="hint">${esc(CURVE_POINT_NOTE)}</caption>` +
    "<tr><th>rate</th><th>TTFT " + esc(p.ttft.statistic) + "</th>" + (p.tpot ? "<th>TPOT " + esc(p.tpot.statistic) + "</th>" : "") + "</tr>" +
    ttft.map((q, i) => `<tr><td>${fmtRate(q.x)}</td><td>${cell(q)}</td>${p.tpot ? `<td>${cell(tpot[i])}</td>` : ""}</tr>`).join("") + "</table>";
  exportsRow(el("planexports"), "plan", [["CSV", "text/csv", () => curvesCSV(p)], ["JSON", "application/json", () => JSON.stringify(p, null, 2) + "\n"]]);
  const b = p.ttft.perBucket || [];
  el("buckettable").innerHTML = !b.length ? "" :
    `<table><caption class="hint">${esc(BUCKET_NOTE)}</caption><tr><th>bucket</th><th>prompt</th><th>lower knee</th><th>TTFT at ${fmtRate(p.limits.chosen.rate)}</th><th>rate at its target</th></tr>` +
    b.map(l => {
      const kn = l.knees ? lowerKnee(l.knees) : null;
      const past = beyondContext(l) ? `<br><span class="warn">${esc(contextNote(contextWindow()))}</span>` : "";
      return `<tr><td>${esc(l.bucket)}${past}</td><td>${l.promptTokens != null ? fmtNum(l.promptTokens) : ""}</td><td>${kn != null ? fmtRate(kn) : "refused"}</td>` +
        `<td>${figText(l.atRate.figure, fmtSec)}</td><td>${figText(l.atTarget.rate, fmtRate)} at ${fmtSec(l.target)}</td></tr>`;
    }).join("") + "</table>";
}

// renderFlags is the flags drawer: every flag in the plan once, in words,
// where it is, and what clears it.
// With a size no fleet within the bound serves, there is no plan: the
// drawer lists the flags of the figure at the bound.
function renderFlags() {
  const z = state.mode === "size" ? state.size : null;
  let flags = (state.plan && state.plan.flags) || [], banner = state.plan && state.plan.banner;
  if (z && z.unmet) {
    const f = z.unmet.atBound.limit;
    const names = (f.flags || []).concat((f.refused && f.refused.flags) || []);
    flags = [...new Set(names)].map(n => ({flag: n, on: ["the fleet at the bound"]}));
    banner = z.banner;
  }
  el("flagcount").textContent = flags.length;
  el("flags").innerHTML = flags.map(f => {
    let w = FLAG_WORDS[f.flag];
    // UnvalidatedTTFT says what the banner says, in the banner's own words:
    // the API takes them from the constant the controller publishes.
    if (f.flag === "UnvalidatedTTFT" && banner) {
      w = [banner + " These figures come from the validation recordings, not from this fleet.", w[1]];
    }
    const places = [...new Set(f.on.map(o => o.replace(/\.(curve|floor|knees.*)$/, "").replace(/^ttft\.perBucket\./, "bucket ")))];
    return `<li><b>${esc(f.flag)}</b>: ${esc(w ? w[0] : "see the what-if proposal for this flag")}` +
      (w ? ` <span class="hint">Clears with: ${esc(w[1])}.</span>` : "") +
      `<br><span class="hint">On: ${esc(places.slice(0, 8).join(", "))}${places.length > 8 ? ", ..." : ""}</span></li>`;
  }).join("");
}

// ---- Saved scenarios ----

// The checks, the store's edits and the names are in scenario.js, which the
// page loads first; here is what touches the page and the browser.

// readStore is the store's raw entries, every one kept (parseStore).
function readStore() {
  try { return parseStore(localStorage.getItem(SCENARIO_STORE)); } catch (e) { return []; }
}

// writeStore writes the raw entries, or says why the browser refused.
function writeStore(raw) {
  try {
    localStorage.setItem(SCENARIO_STORE, JSON.stringify(raw));
    return true;
  } catch (e) {
    setStatus("This browser keeps no saved scenarios here: " + e.message, true);
    return false;
  }
}

// showScenarios lists the saved scenarios that check, the one named
// selected. The options are built as nodes, not markup, so a name is text
// and its value is the name as saved.
function showScenarios(selected) {
  const list = visibleScenarios(readStore());
  const opts = list.map(x => {
    const o = new Option(x.name + (x.saved ? " (" + x.saved + ")" : ""), x.name);
    o.selected = x.name === selected;
    return o;
  });
  el("scenlist").replaceChildren(...(opts.length ? opts : [new Option("none saved", "")]));
  el("scenlist").disabled = el("scenopen").disabled = el("scendelete").disabled = !list.length;
  el("scencount").textContent = list.length ? `${list.length} saved in this browser` : "";
  const ready = !!(state.inputs && state.k);
  el("scensave").disabled = el("scenexport").disabled = !ready;
}

// scenarioName is the name typed, or one made of the scenario: the model,
// the fleet or the question, the rate, the targets and the headroom, the
// last clauses dropped whole to fit (scenarioTitle).
function scenarioName() {
  const typed = cleanName(el("scenname").value);
  if (typed) return typed;
  const k = state.k, what = state.mode === "size" ? "sized" : fleetPlain(k);
  return scenarioTitle([state.inputs.model, what, fmtRate(k.rate || 0), `TTFT ${k.ttftStat} ${fmtSec(k.ttftTarget)}`,
    `TPOT ${k.tpotStat} ${fmtSec(k.tpotTarget)}`, `headroom ${k.headroom}`]);
}

// savedNow is the time a scenario is saved, as the list shows it.
function savedNow() {
  return localInput(new Date()).replace("T", " ");
}

// saveScenario saves the scenario on screen under its name, replacing one
// saved under the same name, and says which it did.
function saveScenario() {
  if (!state.inputs || !state.k) return;
  const name = scenarioName();
  let put;
  try {
    put = putScenario(readStore(), {name, link: linkParams().toString(), saved: savedNow()});
  } catch (e) {
    setStatus("Could not save the scenario: " + e.message, true);
    return;
  }
  if (!writeStore(put.raw)) return;
  showScenarios(name);
  setStatus(put.replaced ? `Replaced the scenario saved as "${name}" with this one.` : `Saved "${name}" in this browser.`);
}

// selectedScenario is the saved scenario the list selects, or null.
function selectedScenario() {
  const name = el("scenlist").value;
  return visibleScenarios(readStore()).find(x => x.name === name) || null;
}

// pageBefore is what opening a scenario changes, read before it does: the
// link's text, the address, the source form and the name box. restorePage
// puts it back when the scenario's load fails.
const SOURCE_BOXES = ["rec", "cycle", "ns", "model", "pvariant", "dvariant", "from", "to"];
function pageBefore() {
  const form = {prom: el("kprom").checked, lasthour: el("lasthour").checked};
  for (const id of SOURCE_BOXES) form[id] = el(id).value;
  return {linked: linked.toString(), hash: location.hash, form, name: el("scenname").value};
}

function restorePage(b) {
  linked = new URLSearchParams(b.linked);
  history.replaceState(null, "", b.hash || location.pathname + location.search);
  for (const id of SOURCE_BOXES) el(id).value = b.form[id];
  el("kprom").checked = b.form.prom;
  el("krec").checked = !b.form.prom;
  el("lasthour").checked = b.form.lasthour;
  el("scenname").value = b.name;
  showKind();
}

// openScenario loads a scenario's source and sets its knobs, as a link does
// when the page opens. A source this server does not read is refused before
// any request (sourceProblem). The knobs belong to the scenario's load
// (beginOpen, linkAtLoadEnd): a load that fails puts the page back as it
// was, and no later Load applies them. A pinned plan stays pinned, to
// compare against it.
function openScenario(sc) {
  const problem = sourceProblem(sc.link, state.sources);
  if (problem) {
    setStatus(`"${sc.name}" was not opened: ${problem}.`, true);
    return;
  }
  const open = beginOpen(pageBefore(), sc);
  linked = new URLSearchParams(open.next.linked);
  const kind = linkSource();
  (kind === "prometheus" ? el("kprom") : el("krec")).checked = true;
  // A link keeps no Prometheus window: it opens on the last hour.
  el("lasthour").checked = true;
  showKind();
  history.replaceState(null, "", open.next.hash);
  el("scenname").value = open.next.name;
  state.link = open.link;
  loadInputs();
}

// exportScenario downloads the scenario on screen as a JSON file.
function exportScenario() {
  if (!state.inputs || !state.k) return;
  const name = scenarioName();
  const doc = {kind: SCENARIO_KIND, version: SCENARIO_VERSION, name, link: linkParams().toString(), saved: new Date().toISOString()};
  const blob = new Blob([JSON.stringify(doc, null, 2) + "\n"], {type: "application/json"});
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = (name.replace(/[^A-Za-z0-9._-]+/g, "-").replace(/^-+|-+$/g, "") || "scenario") + ".json";
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  setStatus(`Exported "${name}" as ${a.download}.`);
}

// importScenario reads an exported file, saves it in this browser and opens
// it, as importPlan decides: a file the same as a saved scenario is opened
// without saving; one whose name another scenario has is saved under
// "name (2)" and so on. The store is written once, or not at all. A source
// this server does not read is saved and not opened, and said so.
async function importScenario(file) {
  if (!file) return;
  try {
    if (!state.sources) throw new Error("the page has not listed the server's sources yet: try again in a moment");
    if (file.size > MAX_FILE) throw new Error(`the file is larger than ${MAX_FILE / 1024} KiB`);
    const sc = readScenarioFile(await file.text());
    const imp = importPlan(readStore(), {name: sc.name, link: sc.link, saved: savedNow()});
    if (imp.save && !writeStore(imp.raw)) return;
    showScenarios(imp.name);
    const problem = sourceProblem(sc.link, state.sources);
    if (problem) {
      setStatus(`Saved "${imp.name}", but not opened: ${problem}.`, true);
      return;
    }
    openScenario({name: imp.name, link: sc.link});
  } catch (e) {
    setStatus("Could not import the scenario: " + e.message, true);
  } finally {
    el("scenimport").value = "";
  }
}

// deleteScenario deletes the saved scenario the list selects.
function deleteScenario() {
  const sc = selectedScenario();
  if (!sc) return;
  if (!writeStore(dropScenario(readStore(), sc.name))) return;
  showScenarios();
  setStatus(`Deleted "${sc.name}" from this browser.`);
}

// ---- Compare ----

// A pinned scenario, A, is the plan response on screen when it was pinned,
// kept as it is: it is not priced again as the knobs move. While it is
// pinned the graphs draw its curves dashed and a table sets its limits beside
// the current ones.

// shownPlan is the plan on screen: in size mode the answer's, and none when
// the last price or size failed (the plan left is an older scenario's),
// while a size is in flight, or when no fleet within the bound serves the
// rate.
function shownPlan() {
  if (!state.plan || state.priceFailed) return null;
  if (state.mode === "size" && (state.abort || !(state.size && state.size.answer))) return null;
  return state.plan;
}

// pinWhat is a plan in a few words: the fleet and the rate, and for a size
// the rate it was sized for.
function pinWhat(p) {
  const f = p.scenario.fleet;
  return `${fleetPlain(f)} at ${fmtRate(p.limits.chosen.rate)}` + (state.mode === "size" ? " (sized)" : "");
}

function pinA() {
  const p = shownPlan();
  if (!p) return;
  state.pin = {plan: JSON.parse(JSON.stringify(p)), what: pinWhat(p), source: el("srcsum").textContent,
    at: localInput(new Date()).slice(11)};
  render();
}

function unpin() {
  state.pin = null;
  if (shownPlan()) render();
  else renderCompare();
}

// pinXmax is how far right the graphs run to show all of A: past its lower
// knee and its rate, as the current plan's run.
function pinXmax() {
  if (!state.pin) return 0;
  const p = state.pin.plan, knee = lowerKnee(p.ttft.markers);
  return Math.max(knee != null ? knee * 1.2 : 0, p.limits.chosen.rate * 1.1);
}

// pinControls enables Pin while there is a plan on screen to pin, and Unpin
// while one is pinned.
function pinControls() {
  const cur = shownPlan();
  el("pina").disabled = !cur;
  el("pina").title = cur ? "" : state.mode === "size" ?
    (state.abort ? "Nothing to pin while the fleet is being sized" : "Nothing to pin until a fleet within the bound serves the rate") : "Nothing priced yet";
  el("unpin").disabled = !state.pin;
}

// sloText is a target in words: its statistic and its value.
function sloText(stat, target) {
  return `${stat} ${fmtSec(target)}`;
}

// bindText is what binds a plan's fleet limit: the role and the bound.
function bindText(p) {
  const f = p.limits.fleet, by = boundText(f);
  return (f.binding && f.binding.length ? rolesText(f.binding, "bind") : "no role binds") + (by ? ", " + by : "");
}

// renderCompare is the compare box: A beside the plan on screen, each limit
// with its change (compareRows), and the controls' state. With no plan on
// screen it says why: the current scenario did not price, no fleet within
// the bound serves the rate, or it is being priced.
function renderCompare() {
  const pin = state.pin, cur = shownPlan();
  pinControls();
  el("pinnote").textContent = pin ? `A: ${pin.what}, pinned at ${pin.at}. It is not priced again; change the knobs to compare.` :
    "Pin the scenario on screen as A, then change the knobs: A stays drawn dashed.";
  el("comparebox").hidden = !pin;
  if (!pin) return;
  if (!cur) {
    const z = state.mode === "size" ? state.size : null;
    el("comparewhat").textContent = state.mode === "size" && state.abort ? "The current scenario is being priced." :
      state.priceFailed ? "The current scenario did not price: nothing to compare A with." :
      z && z.unmet ? `No fleet within the bound serves ${fmtRate(z.rate)}: nothing to compare A with.` :
        "The current scenario is being priced.";
    el("comparetable").innerHTML = "";
    return;
  }
  el("comparewhat").textContent = pin.source !== el("srcsum").textContent ? `A was priced from another source: ${pin.source}.` : "";
  el("comparetable").innerHTML = compareRows(pin.plan, cur, {rate: fmtRate, fleet: fleetPlain, fig: f => figPlain(f, fmtRate),
    bind: bindText, slo: sloText, shape: shapeOf});
}

// ---- The controls ----

function wire() {
  const k = () => state.k;
  const ready = () => state.inputs && state.k;
  const intIn = (v, lo, hi) => Math.min(hi, Math.max(lo, Math.round(+v || lo)));
  const step = (role, d) => () => {
    if (!ready()) return;
    k()[role] = intIn(k()[role] + d, 1, 64);
    el(role).value = k()[role];
    schedule(0);
  };
  el("pdec").onclick = step("prefill", -1);
  el("pinc").onclick = step("prefill", 1);
  el("ddec").onclick = step("decode", -1);
  el("dinc").onclick = step("decode", 1);
  for (const role of ["prefill", "decode"]) {
    el(role).onchange = () => { if (ready()) { k()[role] = intIn(el(role).value, 1, 64); el(role).value = k()[role]; schedule(0); } };
  }
  // The rate prices on drag: its curves and limits are cached, so a move
  // prices the two points alone. A size searches fleets: it waits for the
  // release.
  el("rate").oninput = () => {
    if (!ready()) return;
    state.dragging = true;
    k().rate = +el("rate").value;
    k().concurrency = null;
    el("concbox").value = "";
    el("ratebox").value = Number(k().rate.toFixed(2));
    if (state.mode !== "size") schedule(100);
  };
  // The question: what a fleet serves, or what fleet the rate needs. A size
  // starts from the knobs as they stand, and a plan from the fleet a size
  // found.
  const mode = enter => () => {
    if (!ready()) return;
    enter();
    syncControls();
    renderSize();
    // The plan on screen is the other question's: say at once that the
    // current scenario is being priced, not after the debounce.
    renderCompare();
    schedule(0);
  };
  el("mplan").onchange = mode(enterPlan);
  el("msize").onchange = mode(enterSize);
  el("sizelow").onchange = () => {
    if (!ready()) return;
    k().sizeLow = el("sizelow").checked;
    schedule(0);
  };
  el("maxrep").onchange = () => {
    if (!ready()) return;
    k().maxRep = intIn(el("maxrep").value, 1, 64);
    el("maxrep").value = k().maxRep;
    schedule(0);
  };
  // The release lets the status line speak again, and prices the rate let go.
  el("rate").onchange = () => {
    state.dragging = false;
    if (ready()) schedule(0);
  };
  el("ratebox").onchange = () => {
    const v = +el("ratebox").value;
    if (ready() && v > 0) { k().rate = v; k().concurrency = null; el("concbox").value = ""; schedule(0); }
  };
  // A concurrency typed prices at the rate that holds it on the fleet shown;
  // cleared, the rate it gave stays.
  el("concbox").onchange = () => {
    if (!ready()) return;
    const v = +el("concbox").value;
    k().concurrency = el("concbox").value !== "" && v > 0 ? Math.min(v, MAX_CONCURRENCY) : null;
    schedule(0);
  };
  // A target prices on release: it reprices the limits, which takes up to
  // seconds on a TTFT fleet.
  // A target or statistic you set is yours, no longer the page's default.
  // The box is authoritative: a value typed outside the slider's range
  // re-derives the range around it (fitSlider), never clamps it.
  const target = (id, scale) => {
    el(id).oninput = () => {
      const v = sliderMs(id, scale);
      el(id + "box").value = Number(v.toFixed(scale < 1 ? 1 : 0));
      el(id).setAttribute("aria-valuetext", fmtSec(v / 1000));
    };
    el(id).onchange = () => {
      if (!ready()) return;
      const v = sliderTarget(id, scale);
      k()[id + "Target"] = v / 1000;
      k()[id + "Default"] = false;
      setSlider(id, v);
      schedule(0);
    };
    el(id + "box").onchange = () => {
      const v = +el(id + "box").value;
      if (ready() && v > 0) {
        k()[id + "Target"] = v / 1000;
        k()[id + "Default"] = false;
        fitSlider(id, v, scale, targetFloor(id));
        schedule(0);
      }
    };
  };
  target("ttft", 1);
  target("tpot", 0.1);
  el("ttftstat").onchange = () => { if (ready()) { k().ttftStat = el("ttftstat").value; k().ttftDefault = false; schedule(0); } };
  el("tpotstat").onchange = () => {
    if (!ready()) return;
    k().tpotStat = el("tpotstat").value;
    k().tpotDefault = false;
    el("ratiorow").hidden = k().tpotStat === "mean";
    showTyped();
    schedule(0);
  };
  el("ratio").onchange = () => {
    if (!ready()) return;
    const v = typedOrLearned("ratio");
    k().ratio = v == null || !(v > 0) ? null : v;
    refreshBoxes();
    showTyped();
    schedule(0);
  };
  el("headroom").onchange = () => {
    const v = +el("headroom").value;
    if (ready() && v > 0 && v <= 1) { k().headroom = v; schedule(0); }
  };
  el("priceas").onchange = () => { if (ready()) { k().priceAs = el("priceas").value; schedule(0); } };
  el("outtok").onchange = () => {
    if (!ready()) return;
    const v = typedOrLearned("outtok");
    if (v == null) k().outputTokens = val(state.inputs.observed.outputTokens);
    else if (v > 0) k().outputTokens = v;
    refreshBoxes();
    schedule(0);
  };
  // A box that shows a learned value sends nothing until it is edited: then
  // the value typed is an assumption, flagged and sent. Emptied, or set back
  // to the learned value (Use learned), the source's stands again.
  for (const a of ASSUMABLE) {
    const id = "a-" + a.box;
    el(id).onchange = () => {
      if (!ready()) return;
      const v = typedOrLearned(id);
      if (v == null || !(v >= 0)) delete k().assume[a.key];
      else k().assume[a.key] = v / a.scale;
      refreshBoxes();
      showTyped();
      schedule(0);
    };
    el("r-" + id).onclick = () => {
      if (!ready()) return;
      delete k().assume[a.key];
      refreshBoxes();
      showTyped();
      schedule(0);
      el(id).focus();
    };
  }
  el("r-outtok").onclick = () => {
    if (!ready()) return;
    k().outputTokens = val(state.inputs.observed.outputTokens);
    refreshBoxes();
    schedule(0);
    el("outtok").focus();
  };
  el("r-ratio").onclick = () => {
    if (!ready()) return;
    k().ratio = null;
    refreshBoxes();
    showTyped();
    schedule(0);
    el("ratio").focus();
  };
  // A box committed while focused (Enter, the spinner) is refilled once it
  // loses focus: emptied, it shows the learned value again.
  for (const id of [...ASSUMABLE.map(a => "a-" + a.box), "outtok", "ratio"]) el(id).onblur = () => setTimeout(refreshBoxes, 0);
  // The router's balancing is stated, not typed: assume.loadAwareRouter,
  // sent only when ticked, so the server's default (off) stands otherwise.
  el("a-lar").onchange = () => {
    if (!ready()) return;
    if (el("a-lar").checked) k().assume.loadAwareRouter = true;
    else delete k().assume.loadAwareRouter;
    showTyped();
    schedule(0);
  };
  el("perbucket").onchange =() => { if (ready()) { k().perBucket = el("perbucket").checked; syncControls(); schedule(0); } };
  el("bucketedges").onchange = () => {
    if (!ready()) return;
    let r = null;
    try { r = parseEdges(el("bucketedges").value); } catch (e) { r = null; }
    if (r) {
      k().edges = el("bucketedges").value = r.text;
      schedule(0);
    }
    showEdgesBox();
  };
  // Saved scenarios and compare.
  el("scensave").onclick = saveScenario;
  el("scenopen").onclick = () => { const sc = selectedScenario(); if (sc) openScenario(sc); };
  el("scendelete").onclick = deleteScenario;
  el("scenexport").onclick = exportScenario;
  el("scenimport").onchange = () => importScenario(el("scenimport").files[0]);
  el("pina").onclick = pinA;
  el("rshapeadd").onclick = () => { addShapeRow("", "", ""); const last = el("rshapes").lastElementChild; if (last) last.querySelector("input").focus(); reportStale(); };
  // Editing what the report asks hides an answer to something else.
  el("rshapes").addEventListener("input", reportStale);
  el("rloads").oninput = el("rgrowth").oninput = el("rloadstat").onchange = reportStale;
  el("rrun").onclick = runReport;
  addShapeRow("", "", "");
  el("unpin").onclick = unpin;
  wireTabs();
  wireLive();
  // The glossary: each symbol the method uses, and the words the page says.
  el("glossary").replaceChildren(...GLOSSARY.flatMap(([sym, words]) => [textNode("dt", sym), textNode("dd", words)]));
  el("usevp").onclick = useVP;
  el("busier").onclick = busierWindow;
  el("execcopy").onclick = copyExecImage;
  el("kprom").onchange = el("krec").onchange = el("lasthour").onchange = showKind;
  el("srcform").onsubmit = e => { e.preventDefault(); loadInputs(); };
  el("upload").onclick = uploadRecording;
  el("dayrun").onclick = runDay;
  el("daycancel").onclick = dayCancel;
  el("daystep").onchange = () => { state.dayStepPicked = el("daystep").value; dayStale(); };
  el("daysize").onchange = dayStale;
  el("btrun").onclick = runBacktest;
  el("btstart").onclick = checkAccuracy;
  el("bprun").onclick = runPredict;
  el("bcrun").onclick = runCompare;
  const btStale = () => { if (state.bt) el("btout").classList.add("stale"); };
  el("btsplit").oninput = () => { el("btsplitout").textContent = el("btsplit").value + "%"; btStale(); };
  el("btstep").onchange = el("bttest").onchange = el("btallow").onchange = btStale;
  el("btsplitmode").onchange = el("btothermode").onchange = () => {
    const other = el("btothermode").checked;
    document.querySelector('[data-btmode="split"]').hidden = other;
    document.querySelector('[data-btmode="other"]').hidden = !other;
    btStale();
  };
}

// ---- The answer: the executive panel and the refusal card ----

// startExecutive runs, once per inputs loaded and after the first plan, the
// questions the executive panel needs beyond the plan: the fleet judged at
// the traffic's own shape (POST v1/report) and the fleet +25% and +50% of
// its busiest load needs (POST v1/size, execAnswers), in the background,
// with the progress bar saying which is running. The report and the sizes
// are asked again when the SLO, shape or assumed terms change (execKnobs).
// The planner's check on the source (POST v1/backtest) is never run here:
// it runs only when asked (checkAccuracy, or Run under Check the planner).
// An answer for inputs since replaced, or for knobs since changed, is
// dropped.
async function startExecutive() {
  const x = state.exec;
  if (!x || x.started || !state.inputs || !state.plan) return;
  x.started = true;
  x.reportPending = true;
  x.growthPending = true;
  const sig = execSigs();
  x.rSig = sig.r;
  x.gSig = sig.g;
  await execAnswers(x);
}

// execSigs is what the panel's report (r) and growth sizes (g) ask beyond
// the inputs: the SLO, headroom and assumed terms, and for the sizes the
// shape and the bound too. Neither carries the rate or the fleet on screen.
function execSigs() {
  return {r: JSON.stringify(execReportRequest(state.inputs.inputsId, planRequest())), g: JSON.stringify(growthSizeRequest(0))};
}

// execKnobs re-asks, debounced, whichever of the report and the growth sizes
// the knobs just changed. The rows it re-asks read as updating from now on:
// an answer in flight for the old knobs is cancelled and dropped.
let execTimer = null;
function execKnobs() {
  const x = state.exec;
  if (!x || !x.started || !state.inputs || !state.plan) return;
  const sig = execSigs();
  const r = sig.r !== x.rSig, g = sig.g !== x.gSig;
  if (!r && !g) return;
  x.rSig = sig.r;
  x.gSig = sig.g;
  x.gen = (x.gen || 0) + 1;
  if (x.ansAbort) x.ansAbort.abort();
  if (r) x.reportPending = true;
  if (g) x.growthPending = true;
  // Growth that will not be sized says why at once, never "Sizing".
  if (x.growthPending) {
    x.growth = null;
    x.growthMissing = growthMissingFor(state.inputs, state.plan);
    if (x.growthMissing) x.growthPending = false;
  }
  clearTimeout(execTimer);
  execTimer = setTimeout(() => execAnswers(x), 400);
}

// execAnswers asks what the panel has pending: the report, then the growth
// sizes, one after the other. A later call (execKnobs) or a load supersedes
// it; its answers are then dropped.
async function execAnswers(x) {
  if (state.exec !== x || !state.inputs) return;
  const gen = x.gen = (x.gen || 0) + 1;
  if (x.ansAbort) x.ansAbort.abort();
  const ctl = x.ansAbort = new AbortController();
  const id = state.inputs.inputsId;
  const live = () => state.exec === x && x.gen === gen && state.inputs && state.inputs.inputsId === id;
  const plan = planRequest();
  const askReport = !!x.reportPending;
  // Growth is sized where prefill's limit is priced: by the default model,
  // or the experimental one where it is on; and for a P/D fleet, the one
  // POST /v1/size sizes. Else the row says what is missing, with no request.
  if (x.growthPending) {
    x.growth = null;
    x.growthMissing = growthMissingFor(state.inputs, state.plan);
    if (x.growthMissing) x.growthPending = false;
  }
  const askGrowth = !!x.growthPending;
  renderExec();
  if (askReport) {
    execProgress(x, "ans", "Judging the fleet at your busiest load");
    x.reportError = null;
    let report = null;
    try {
      report = await api("POST", "v1/report", execReportRequest(id, plan), ctl.signal);
    } catch (e) {
      if (!live()) return;
      x.reportError = e.name === "AbortError" ? "cancelled" : e.message;
    }
    if (!live()) return;
    // A report that failed keeps the busiest load the last one measured (no
    // SLO enters it) but not its verdict, which was for other targets.
    x.report = report || (x.report ? Object.assign({}, x.report, {shapes: []}) : null);
    x.reportPending = false;
    // Prefill's bound may rise to the load the report judged at: the bars and
    // the charts show it as the panel does.
    if (report) {
      renderLimits();
      renderTTFT();
      renderTPOT();
    }
    renderExec();
  }
  if (askGrowth) {
    // The fleet +25% and +50% of the busiest load needs, sized one after the
    // other at the panel's SLO and shape. A cancel stops both.
    const seen = x.report && x.report.load && x.report.load.rate ? x.report.load.rate.value : null;
    if (seen == null) {
      x.growthMissing = "Not sized: the busiest load was not judged.";
    } else {
      const growth = [];
      for (const g of [1.25, 1.5]) {
        execProgress(x, "ans", `Sizing the fleet for ${Math.round((g - 1) * 100)}% more traffic`);
        let size = null, err = null;
        try {
          size = await api("POST", "v1/size", growthSizeRequest(g * seen), ctl.signal);
        } catch (e) {
          if (!live()) return;
          if (e.name === "AbortError") {
            x.growthMissing = "Not sized: cancelled.";
            break;
          }
          err = e.message;
        }
        if (!live()) return;
        growth.push({x: g, rate: g * seen, need: growthNeed(size, err)});
      }
      if (!x.growthMissing) x.growth = growth;
    }
    x.growthPending = false;
  }
  x.ansAbort = null;
  execProgress(x, "ans", "");
  renderExec();
}

// growthMissingFor is why the panel sizes no growth for these inputs and
// plan, in words, or "" where it sizes it.
function growthMissingFor(inputs, plan) {
  if (!inputs.fleet.prefill) return GROWTH_NO_PD;
  const pr = plan.limits.prefill;
  const v2 = !!(plan.ttft && plan.ttft.model && plan.ttft.model.priced);
  return !v2 && !!pr && !!pr.refused && pr.refused.reason === "NoPrefillCapacity" ? GROWTH_NO_PREFILL : "";
}

// execProgress shows what the panel is asking: the report and the sizes
// (ans). Cancel stops them.
function execProgress(x, task, text) {
  x.prog = Object.assign({}, x.prog, {[task]: text});
  if (state.exec !== x) return;
  progress(x.prog.ans || "", null, () => {
    if (x.ansAbort) x.ansAbort.abort();
  });
}

// execAbort cancels everything the panel is asking, on a new load.
function execAbort(x) {
  if (!x) return;
  if (x.ansAbort) x.ansAbort.abort();
}

// checkAccuracy is "Check accuracy on this recording", on the panel and on
// Check the planner: it opens Check the planner and runs the check there on
// this recording, at the split set (half, unless changed), whichever test
// the tab had picked.
function checkAccuracy() {
  showView("check");
  if (el("btothermode").checked) {
    el("btsplitmode").checked = true;
    el("btsplitmode").onchange();
  }
  if (!el("btrun").disabled) runBacktest();
}

// renderExec draws the executive panel and the trust chip from execView, as
// text nodes.
function renderExec() {
  const x = state.exec;
  if (!x || !state.inputs || !state.plan || !state.k) return;
  // The check on the Check tab, where it ran, is the one score the panel,
  // the header chip and the check view quote.
  const v = execView({inputs: state.inputs, plan: state.plan, report: x.report, bt: state.bt, k: state.k,
    reportPending: x.reportPending, reportError: x.reportError, btPending: x.btPending,
    growth: x.growth, growthPending: x.growthPending, growthMissing: x.growthMissing});
  const dl = el("execlines");
  dl.replaceChildren();
  for (const l of v.lines) {
    const dt = textNode("dt", l.label);
    // A badge only where a row is not an estimate: the note below says so.
    if (l.badge) dt.appendChild(textNode("span", l.badge, "badge " + (l.badge === EXEC_BADGES.measured ? "b-measured" : "b-checked")));
    dl.appendChild(dt);
    // A row being asked again reads as updating, never as the answer.
    const dd = textNode("dd", l.text, l.updating ? "updating" : "");
    if (l.small) dd.appendChild(textNode("span", " " + l.small, "hint"));
    // A row's detail sits in its drawer, closed.
    if (l.more && l.more.length) {
      const d = document.createElement("details");
      d.className = "execmore";
      d.appendChild(textNode("summary", "Details"));
      for (const m of l.more) d.appendChild(textNode("div", m, "hint"));
      dd.appendChild(d);
    }
    // A line's actions are page actions, never a CLI flag.
    for (const a of l.actions || []) {
      const b = textNode("button", a.label, "execact");
      b.type = "button";
      b.onclick = a.act === "usevp" ? () => useVP(a.vp) : a.act === "check" ? checkAccuracy : busierWindow;
      // A check already running is not asked for twice.
      if (a.act === "check") b.disabled = el("btrun").disabled;
      dd.appendChild(b);
    }
    dl.appendChild(dd);
  }
  el("execslo").textContent = v.note + " SLO used: " + v.slo;
  el("execsrc").textContent = el("srcchip").textContent;
  el("exec").hidden = false;
  // The panel carries prefill's actions: the card is for size mode alone.
  renderRefusal();
  el("trustchip").textContent = v.trust;
  el("trustchip").hidden = !v.trust;
  state.execView = v;
}

// renderRefusal shows the refusal card where prefill's capacity could not
// be priced, with what to do as page actions: in size mode, where the
// answer panel does not carry them.
function renderRefusal() {
  const z = state.mode === "size" ? state.size : null;
  const r = state.mode === "size" ? refusalView(state.plan, z && z.unmet) : null;
  el("refusal").hidden = !r;
  if (!r) return;
  el("refusaltitle").textContent = r.title;
  el("refusaltext").textContent = r.text;
  el("usevp").hidden = r.vp == null;
  if (r.vp != null) {
    el("usevp").textContent = `Use ${Math.round(r.vp).toLocaleString("en-US")} tokens/s as the limit (conservative)`;
    el("usevp").dataset.vp = String(r.vp);
  }
  el("refusalcode").textContent = r.code;
}

// VIEWS are the page's tabs, by name: Answer, Day plan, Check the planner,
// Right-size.
const VIEWS = ["answer", "live", "day", "check", "right"];

// showView shows one view and selects its tab; focus moves to the tab when
// asked (a keyboard move). Opening Check the planner runs nothing: the
// check runs when asked.
function showView(name, focus) {
  for (const v of VIEWS) {
    const on = v === name;
    el("view-" + v).hidden = !on;
    el("tab-" + v).setAttribute("aria-selected", String(on));
    el("tab-" + v).tabIndex = on ? 0 : -1;
  }
  if (focus) el("tab-" + name).focus();
  // A day plan for knobs since changed is planned again when its view opens.
  if (name === "day" && !state.dayBusy && !el("dayrun").disabled && dayStale() && state.dayCancelled !== JSON.stringify(dayRequest())) runDay();
  // Any other view drops a pending re-plan of the day.
  if (name !== "day") clearTimeout(dayTimer);
}

// wireTabs makes the tab list work by click and by arrow keys, Home and End.
function wireTabs() {
  for (const v of VIEWS) {
    el("tab-" + v).onclick = () => showView(v);
    el("tab-" + v).onkeydown = e => {
      const i = VIEWS.indexOf(v);
      const to = {ArrowRight: (i + 1) % VIEWS.length, ArrowLeft: (i + VIEWS.length - 1) % VIEWS.length, Home: 0, End: VIEWS.length - 1}[e.key];
      if (to == null) return;
      e.preventDefault();
      showView(VIEWS[to], true);
    };
  }
  el("trustchip").onclick = e => { e.preventDefault(); showView("check", true); };
}

// renderNotice is the answer's one notice on how far to trust its figures
// (noticeText): never a tag in every cell.
function renderNotice(flags, banner) {
  const t = noticeText(flags, banner);
  el("notice").textContent = t;
  el("notice").hidden = !t;
}

// useVP prices prefill at the speed the pods were seen to compute: typed as
// the assumed prefill speed, flagged as every assumed term is.
function useVP(given) {
  const vp = Number(typeof given === "number" ? given : el("usevp").dataset.vp);
  if (!state.k || !(vp > 0)) return;
  state.k.assume.vp = vp;
  el("a-vp").value = String(Math.round(vp));
  // Its box is tagged assumed, no longer the lower bound it showed.
  refreshBoxes();
  showTyped();
  schedule(0);
}

// busierWindow opens the source to pick another window: a busier one may
// queue the prefill pods, which shows their limit.
function busierWindow() {
  el("source").open = true;
  (kindNow() === "recording" ? el("cycle") : el("lasthour")).focus();
  setStatus("Pick a window where the prefill pods were busy enough to queue, then Load.");
}

// copyExecImage draws the executive panel onto a canvas, as text, and puts
// the image on the clipboard, or offers it as a file where the clipboard
// takes no image. Nothing is loaded: the page's policy allows no image
// source, so the text is drawn, not a picture of the page.
async function copyExecImage() {
  const v = state.execView;
  if (!v) return;
  const W = 1440, pad = 32, labelW = 260, lineH = 26, font = "16px system-ui, sans-serif";
  const c = document.createElement("canvas"), g = c.getContext("2d");
  g.font = font;
  const wrap = (text, width) => {
    const out = [];
    let line = "";
    for (const w of text.split(" ")) {
      const t = line ? line + " " + w : w;
      if (g.measureText(t).width > width && line) { out.push(line); line = w; } else line = t;
    }
    if (line) out.push(line);
    return out;
  };
  const rows = v.lines.map(l => ({l, text: wrap(l.text, W - 2 * pad - labelW)}));
  // Every line is drawn: a panel taller than 400 px is scaled down to fit,
  // never cut, so the image stays at most 1440 x 400.
  const H = pad * 2 + 40 + rows.reduce((n, r) => n + r.text.length * lineH + 8, 0) + lineH;
  const s = Math.min(1, 400 / H);
  c.width = Math.round(W * s);
  c.height = Math.round(H * s);
  g.scale(s, s);
  const css = getComputedStyle(document.documentElement);
  g.fillStyle = css.getPropertyValue("--surface-1").trim() || "#fff";
  g.fillRect(0, 0, W, H);
  g.fillStyle = css.getPropertyValue("--text-primary").trim() || "#000";
  g.font = "600 20px system-ui, sans-serif";
  g.fillText("Capacity planner: " + el("execsrc").textContent, pad, pad + 8);
  let y = pad + 44;
  for (const r of rows) {
    g.font = "600 15px system-ui, sans-serif";
    g.fillStyle = css.getPropertyValue("--text-primary").trim() || "#000";
    g.fillText(r.l.label, pad, y);
    g.font = "12px system-ui, sans-serif";
    g.fillStyle = css.getPropertyValue("--text-secondary").trim() || "#444";
    g.fillText(r.l.badge, pad, y + 16);
    g.font = font;
    g.fillStyle = css.getPropertyValue("--text-primary").trim() || "#000";
    for (const t of r.text) {
      g.fillText(t, pad + labelW, y);
      y += lineH;
    }
    y += 8;
  }
  g.font = "13px system-ui, sans-serif";
  g.fillStyle = css.getPropertyValue("--text-secondary").trim() || "#444";
  g.fillText("SLO used: " + v.slo, pad, H - 14);
  const blob = await new Promise(res => c.toBlob(res, "image/png"));
  try {
    await navigator.clipboard.write([new ClipboardItem({"image/png": blob})]);
    el("execcopied").textContent = "Copied the panel as an image.";
  } catch (e) {
    const out = el("execcopied");
    out.textContent = "The clipboard takes no image here; save it instead:";
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = "capacity-answer.png";
    a.textContent = "capacity-answer.png";
    out.append(" ", a);
  }
}

// progress shows the sticky progress bar: what runs, how far (a share, or
// null for no share known), and a Cancel that calls cancel; "" hides it.
function progress(text, share, cancel) {
  el("progress").hidden = !text;
  el("progtext").textContent = text;
  el("progfill").style.width = share == null ? "100%" : Math.round(100 * share) + "%";
  el("progfill").classList.toggle("indeterminate", share == null);
  el("progcancel").hidden = !cancel;
  el("progcancel").onclick = cancel || null;
}

// ---- Check the planner (POST /v1/backtest) ----

// runBacktest fits the planner on the first part of the source (or on the
// source, testing another recording) and draws predicted against measured.
async function runBacktest() {
  if (!state.inputs) return;
  const inputsId = state.inputs.inputsId, t0 = performance.now(), x = state.exec;
  // A run for inputs since replaced can end while a newer run is on: it then
  // leaves the buttons and the stale mark to the newer one.
  const run = state.btRun = (state.btRun || 0) + 1;
  el("btrun").disabled = el("btstart").disabled = true;
  el("btout").classList.add("stale");
  // The panel's Accuracy row says the check is running, not that none ran.
  if (x) { x.btPending = true; renderExec(); }
  setStatus("Checking the planner: fitting, then pricing each step of the test (seconds to a minute)...");
  try {
    const req = {inputsId, step: el("btstep").value};
    if (el("btallow").checked) req.allowConfigMismatch = true;
    if (el("btothermode").checked) {
      const name = el("bttest").value;
      if (!name) throw new Error("pick a test recording");
      const test = await api("POST", "v1/inputs", {model: state.inputs.model, source: {kind: "recording", name},
        decodeVariant: state.inputs.fleet.decode.variant,
        prefillVariant: state.inputs.fleet.prefill ? state.inputs.fleet.prefill.variant : undefined});
      req.testInputsId = test.inputsId;
    } else {
      req.split = el("btsplit").value + "%";
    }
    const out = await api("POST", "v1/backtest", req);
    if (!state.inputs || inputsId !== state.inputs.inputsId) return;
    state.bt = out;
    renderBacktest();
    setStatus(`Checked ${out.steps.length} steps in ${((performance.now() - t0) / 1000).toFixed(1)} s.`);
  } catch (e) {
    setStatus("Could not check the planner: " + e.message, true);
  } finally {
    if (state.btRun === run) {
      el("btrun").disabled = el("btstart").disabled = !(state.inputs && state.inputs.fleet.prefill);
      el("btout").classList.remove("stale");
    }
    if (x) { x.btPending = false; if (state.exec === x) renderExec(); }
  }
}

// btInputsOf resolves a recording of the loaded model and variants.
async function btInputsOf(name) {
  return api("POST", "v1/inputs", {model: state.inputs.model, source: {kind: "recording", name},
    decodeVariant: state.inputs.fleet.decode.variant,
    prefillVariant: state.inputs.fleet.prefill ? state.inputs.fleet.prefill.variant : undefined});
}

// btDownload offers text as a file to save.
function btDownload(link, name, text, type) {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([text], {type}));
  state.btBlobs = (state.btBlobs || []).concat([a.href]);
  a.download = name;
  a.textContent = name;
  link.append(" ", a);
}

// runPredict predicts the chosen window on the loaded source and offers
// the prediction file, as JSON and as CSV.
async function runPredict() {
  if (!state.inputs) return;
  const name = el("bpwindow").value;
  if (!name) { setStatus("Pick the window to predict.", true); return; }
  el("bprun").disabled = true;
  el("bpout").textContent = "";
  for (const u of state.btBlobs || []) URL.revokeObjectURL(u);
  state.btBlobs = [];
  setStatus("Predicting the window from its load alone (seconds to a minute)...");
  try {
    const win = await btInputsOf(name);
    const req = {inputsId: state.inputs.inputsId, windowInputsId: win.inputsId, step: el("btstep").value};
    if (el("btallow").checked) req.allowConfigMismatch = true;
    const p = await api("POST", "v1/predict", req);
    const base = "prediction-" + p.predictionHash.slice(0, 12);
    const out = el("bpout");
    out.textContent = `Predicted ${p.steps.filter(s => !s.excluded).length} of ${p.steps.length} steps. Save:`;
    btDownload(out, base + ".json", JSON.stringify(p, null, 2) + "\n", "application/json");
    btDownload(out, base + ".csv", btPredictionCSV(p), "text/csv");
    setStatus("Prediction ready: keep the file, and compare it later with the same window measured.");
  } catch (e) {
    setStatus("Could not predict: " + e.message, true);
  } finally {
    el("bprun").disabled = !(state.inputs && state.inputs.fleet.prefill);
  }
}

// runCompare scores a saved prediction against the chosen window measured,
// and draws it as a check.
async function runCompare() {
  const file = el("bcfile").files[0];
  if (!file) { setStatus("Choose the prediction file.", true); return; }
  if (!state.inputs) { setStatus("Load a source first: its model names the window.", true); return; }
  el("bcrun").disabled = true;
  setStatus("Comparing the prediction with the window measured...");
  try {
    let prediction;
    try {
      prediction = JSON.parse(await file.text());
    } catch (e) {
      throw new Error("the file is not JSON: " + e.message);
    }
    const measured = await btInputsOf(el("bcmeasured").value);
    const out = await api("POST", "v1/compare", {prediction, inputsId: measured.inputsId});
    state.bt = out;
    renderBacktest();
    el("btout").classList.remove("stale");
    setStatus(`Compared ${out.steps.length} steps.`);
  } catch (e) {
    setStatus("Could not compare: " + e.message, true);
  } finally {
    el("bcrun").disabled = false;
  }
}

// renderBacktest draws the check, the answer first: the verdict card (three
// lines, each with a chip), the one notice, the charts, the bucket tip and
// the exports; the scores, every step (failing steps only on asking) and the
// method closed below.
function renderBacktest() {
  const bt = state.bt;
  el("btout").hidden = false;
  el("btnotrun").hidden = true;
  const k = state.k || {};
  const card = el("btverdict");
  card.replaceChildren();
  for (const l of btVerdictCard(bt, k.ttftStat, k.tpotStat)) {
    const p = document.createElement("p");
    p.appendChild(textNode("span", l.chip, "chip vchip v-" + l.cls));
    p.appendChild(textNode("span", " " + l.text));
    card.appendChild(p);
  }
  const notice = btNotice(bt);
  el("btnotice").textContent = notice;
  el("btnotice").hidden = !notice;
  const lines = btSummaryText(bt);
  el("btsum").innerHTML = lines.map(t => `<li>${esc(t)}</li>`).join("");
  const g = btSVG(bt), svg = el("btchart");
  svg.setAttribute("viewBox", g.viewBox);
  svg.innerHTML = g.markup;
  el("btlegend").innerHTML = btLegend();
  // The charts' description is the verdict card's three lines: the method is in its own section.
  el("btdesc").textContent = card.textContent;
  el("bttip").textContent = btBucketTip(bt);
  el("btscores").innerHTML = btScoreTable(bt);
  el("btunscored").innerHTML = btUnscoredList(bt).map(t => `<li>${esc(t)}</li>`).join("");
  const steps = () => { el("btsteps").innerHTML = btStepTable(bt, el("btfailing").checked); };
  el("btfailing").onchange = steps;
  steps();
  el("btnotes").innerHTML = bt.notes.map(n => `<li>${esc(n)}</li>`).join("") + `<li>${esc(bt.banner)}</li>` + esc(quickCheckNote()).replace(/^(.+)$/, "<li>$1</li>");
  exportsRow(el("btexports"), "check", [["CSV", "text/csv", () => btStepsCSV(bt)], ["JSON", "application/json", () => JSON.stringify(bt, null, 2) + "\n"]]);
  // The panel, the header chip and the TTFT caption quote this check from now on.
  renderExec();
  if (state.plan) renderTTFT();
  const xh = svg.querySelector(".xh"), tip = el("tip");
  svg.onmousemove = e => {
    const r = svg.getBoundingClientRect(), vx = (e.clientX - r.left) * g.W / r.width;
    const s = vx < g.L || vx > g.L + g.pw ? null : btStepAt(bt, g.x0 + (vx - g.L) / g.pw * (g.x1 - g.x0));
    if (!s) { svg.onmouseleave(); return; }
    xh.setAttribute("x1", vx); xh.setAttribute("x2", vx); xh.setAttribute("visibility", "visible");
    tip.innerHTML = btTipHTML(bt, s);
    tip.hidden = false;
    tip.style.left = Math.min(e.clientX + 14, window.innerWidth - 360) + "px";
    tip.style.top = (e.clientY + 14) + "px";
  };
  svg.onmouseleave = () => { xh.setAttribute("visibility", "hidden"); tip.hidden = true; };
}

// exportsRow is a result card's exports: Copy link, then a download of each
// format the card offers ([label, type, text()]), named after the view and
// the source.
function exportsRow(box, view, formats) {
  box.replaceChildren();
  const link = textNode("button", "Copy link");
  link.type = "button";
  link.onclick = async () => {
    try {
      await navigator.clipboard.writeText(location.href);
      link.textContent = "Link copied";
    } catch (e) {
      link.textContent = "Copy the address bar: the clipboard is closed here";
    }
  };
  box.appendChild(link);
  const base = `capacity-${view}-` + ((state.inputs && state.inputs.inputsId) || "").replace(/^sha256:/, "").slice(0, 12);
  for (const [label, type, text] of formats) {
    const b = textNode("button", "Download " + label);
    b.type = "button";
    b.onclick = () => {
      const a = document.createElement("a");
      a.href = URL.createObjectURL(new Blob([text()], {type}));
      a.download = `${base}.${label.toLowerCase()}`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(a.href), 1000);
    };
    box.appendChild(document.createTextNode(" · "));
    box.appendChild(b);
  }
}

// ---- The day plan ----

// dayRequest is the day plan the knobs ask: the plan's SLO, headroom,
// assumptions and stated lengths, and no fleet or rate, which are each
// bucket's own.
function dayRequest() {
  const req = planRequest();
  delete req.fleet;
  delete req.views;
  delete req.bucketEdges;
  if (req.traffic) {
    delete req.traffic.classes;
    if (!Object.keys(req.traffic).length) delete req.traffic;
  }
  req.step = el("daystep").value;
  if (el("daysize").value) req.sizeFor = el("daysize").value;
  // Inputs resolved with an experimental model are priced with it, as the
  // Answer view prices them: the day plan matches it.
  const m = state.inputs;
  if ((m.ttftModel && m.ttftModel.model) || (m.tpotModel && m.tpotModel.model)) req.experimentalModels = true;
  return req;
}

// runDay asks the day plan and draws it. The request it answers is kept
// (state.dayAsked), so a knob changed since marks it stale (dayStale).
async function runDay() {
  // One day plan runs at a time: a second ask while one runs, from the
  // button or from the view opening, shows the run already going.
  if (!state.inputs || !state.k || state.dayBusy) return;
  const inputsId = state.inputs.inputsId, t0 = performance.now();
  const req = dayRequest();
  el("dayrun").disabled = true;
  state.dayBusy = true;
  state.dayCancelled = null;
  const abort = state.dayAbort = new AbortController();
  el("dayout").classList.add("stale");
  setStatus("Planning the day: each bucket sized on its own (seconds to minutes)...");
  const stop = dayProgress(req, t0);
  try {
    const out = await api("POST", "v1/dayplan", req, abort.signal);
    // An answer that lands after Cancel, or after a new load, is not drawn.
    if (abort.signal.aborted) throw new DOMException("cancelled", "AbortError");
    if (!state.inputs || inputsId !== state.inputs.inputsId) return;
    state.day = out;
    state.dayAsked = JSON.stringify(req);
    state.dayReq = req;
    // A refusal is remembered only until a plan is answered: a knob moved
    // back to the refused request asks it again.
    state.dayFailed = null;
    renderDay();
    setStatus(`Planned ${out.buckets.length} buckets in ${((performance.now() - t0) / 1000).toFixed(1)} s; ${out.searched} fleets priced.`);
  } catch (e) {
    if (e.name === "AbortError") {
      // Cancelled: not asked again by itself until a knob changes. A run a
      // new load cancelled says nothing, even a load of the same inputs:
      // the load speaks, and its day plan is asked as any other.
      if (!abort.byLoad && state.inputs && inputsId === state.inputs.inputsId) {
        setStatus("Day plan cancelled.");
        state.dayCancelled = JSON.stringify(req);
      }
    } else {
      setStatus("Could not plan the day: " + e.message, true);
      // Only a request the server did not answer is remembered as refused: a
      // plan answered and then not drawn is no reason to stop asking.
      if (state.dayAsked !== JSON.stringify(req)) state.dayFailed = JSON.stringify(req);
    }
  } finally {
    // Cancel goes with the progress: a keyboard on it moves to Plan the day.
    const onCancel = document.activeElement === el("daycancel");
    stop();
    state.dayAbort = null;
    state.dayBusy = false;
    el("dayrun").disabled = !(state.inputs && state.inputs.fleet.prefill);
    if (onCancel) el(el("dayrun").disabled ? "tab-day" : "dayrun").focus();
    // A knob changed while it ran: the view on screen plans again.
    if (dayStale()) dayAgain();
  }
}

// dayBuckets is how many buckets a day plan of step cuts the source's
// window into, or null where the window is not known. The server aligns
// buckets to the step in UTC (bucketize), from the first cycle's bucket to
// the last's, and so does this.
function dayBuckets(step) {
  const s = state.inputs && state.inputs.source, d = dayStepSeconds(step) * 1000;
  if (!s || !s.firstAt || !s.lastAt || !d) return null;
  const a = Date.parse(s.firstAt), b = Date.parse(s.lastAt);
  if (!Number.isFinite(a) || !Number.isFinite(b) || b < a) return null;
  return Math.floor(b / d) - Math.floor(a / d) + 1;
}

// dayStepSeconds is a bucket's length ("5m", "1h") in seconds, or 0.
function dayStepSeconds(step) {
  const m = /^(\d+)(s|m|h)$/.exec(step || "");
  return m ? +m[1] * {s: 1, m: 60, h: 3600}[m[2]] : 0;
}

// DAY_STEPS are the bucket lengths the page offers a day plan, and
// DAY_BUCKETS_AIMED the most buckets the step it starts at cuts the window
// into: each bucket is sized on its own, so a day of 5-minute buckets (289)
// takes minutes. The server's default (5m) stands where it stays under; the
// server sizes up to maxDayPlanBuckets (3000) on any step asked.
const DAY_STEPS = ["5m", "15m", "1h"];
const DAY_BUCKETS_AIMED = 300;
// DAY_BUCKETS_MAX is the server's maxDayPlanBuckets: a step picked that
// cuts the window into more is refused (the server counts one bucket over,
// so the page keeps under it).
const DAY_BUCKETS_MAX = 3000;

// dayStepFor is the step a day plan starts at on the loaded window: the
// step picked, where there is one and the server sizes its buckets, or else
// the finest of DAY_STEPS that cuts the window into DAY_BUCKETS_AIMED
// buckets or fewer.
function dayStepFor(picked) {
  if (picked) {
    const n = dayBuckets(picked);
    if (n == null || n < DAY_BUCKETS_MAX) return picked;
  }
  for (const s of DAY_STEPS) {
    const n = dayBuckets(s);
    if (n == null || n <= DAY_BUCKETS_AIMED) return s;
  }
  return DAY_STEPS[DAY_STEPS.length - 1];
}

// dayProgress shows, in the Day plan view, that a plan runs: how many
// buckets, when it started and the seconds since, with Cancel. The server
// reports no share done, so the time is all it says. The first line is
// announced; the seconds are not. It returns the function that hides it.
function dayProgress(req, t0) {
  const n = dayBuckets(req.step);
  const started = new Date().toISOString().slice(11, 19);
  // Shown first, then written: a live region hidden when its text changes
  // is not announced.
  el("dayprogress").hidden = false;
  el("dayprogtext").textContent = `Planning the day: ${n != null ? n + " buckets of " + req.step + ", " : ""}each sized on its own, ` +
    `started ${started} UTC.`;
  const tick = () => { el("dayprogtime").textContent = `${Math.round((performance.now() - t0) / 1000)} s so far; a day of 5-minute buckets takes minutes.`; };
  tick();
  const timer = setInterval(tick, 1000);
  return () => {
    clearInterval(timer);
    el("dayprogress").hidden = true;
    el("dayprogtext").textContent = "";
  };
}

// dayCancel stops the day plan running: its request is aborted, and the
// button is free again. byLoad is a new load cancelling it, which the run
// does not remember as a plan cancelled.
function dayCancel(byLoad) {
  if (!state.dayAbort) return;
  state.dayAbort.byLoad = byLoad === true;
  state.dayAbort.abort();
}

// dayAgain plans a stale day plan again, after a pause for the knob still
// moving, when its view is the one shown: a plan the server just refused is
// not asked again until a knob changes.
let dayTimer = null;
function dayAgain() {
  clearTimeout(dayTimer);
  dayTimer = setTimeout(() => {
    if (el("view-day").hidden || state.dayBusy || el("dayrun").disabled || !dayStale()) return;
    const asked = JSON.stringify(dayRequest());
    if (state.dayFailed === asked || state.dayCancelled === asked) return;
    runDay();
  }, 400);
}

// dayStale marks the day plan on screen stale when the request the knobs ask
// now is not the one it answers: the targets, headroom, assumed terms,
// stated lengths, bucket or rate statistic changed. It says what the plan
// used and asks for a re-run; it is true when stale.
function dayStale() {
  const asked = state.inputs && state.k ? JSON.stringify(dayRequest()) : null;
  const stale = !!(state.day && asked && asked !== state.dayAsked);
  el("dayout").classList.toggle("stale", stale || !!state.dayBusy);
  el("daystale").hidden = !stale;
  // A plan cancelled is not asked again by itself: the note does not say it is.
  const again = state.dayCancelled === asked ? "you cancelled the plan for them: press Plan the day to plan it." :
    "this view plans the day again when it is shown, or press Plan the day.";
  el("daystale").textContent = stale ? `The knobs changed since this plan, which used ${dayUsedText(state.dayReq)}: ${again}` : "";
  return stale;
}

// dayUsedText is the SLO and headroom a day plan request asks for.
function dayUsedText(req) {
  if (!req) return "";
  return `TTFT ${sloText(req.slo.ttft.statistic, req.slo.ttft.target)}, TPOT ${sloText(req.slo.tpot.statistic, req.slo.tpot.target)}, ` +
    `safety margin ${req.headroom}`;
}

// renderDay draws the day plan: the summary, the three charts on one time
// axis, the legend, the table view and the notes.
function renderDay() {
  const d = state.day;
  el("dayout").hidden = false;
  el("daysum").innerHTML = daySummaryText(d).map(t => `<li>${esc(t)}</li>`).join("");
  const g = dayPlanSVG(d), svg = el("daychart");
  svg.setAttribute("viewBox", g.viewBox);
  svg.innerHTML = g.markup;
  el("daylegend").innerHTML = dayLegend();
  el("dayrefused").innerHTML = dayRefusedHTML(d);
  el("dayrefused").hidden = !(d.refused && d.refused.length);
  el("daydesc").textContent = daySummaryText(d).join(" ");
  el("daytable").innerHTML = dayHoursTable(d);
  el("daybuckets").innerHTML = dayBucketsTable(d);
  el("daynotes").innerHTML = d.notes.map(n => `<li>${esc(n)}</li>`).join("") + `<li>${esc(d.banner)}</li>`;
  el("dayhead").textContent = dayHeadline(d);
  el("daymodels").textContent = dayModelsText(d);
  el("daymodels").hidden = !el("daymodels").textContent;
  el("dayused").textContent = state.dayReq ? `Sized for ${dayUsedText(state.dayReq)}.` : "";
  exportsRow(el("dayexports"), "dayplan", [["CSV", "text/csv", () => dayHoursCSV(d)], ["JSON", "application/json", () => JSON.stringify(d, null, 2) + "\n"]]);
  dayHover(svg, g);
}

// dayHover is the crosshair across the three charts and the tooltip of the
// bucket under it.
function dayHover(svg, g) {
  const xh = svg.querySelector(".xh"), tip = el("tip");
  svg.onmousemove = e => {
    const r = svg.getBoundingClientRect(), vx = (e.clientX - r.left) * g.W / r.width;
    if (vx < g.L || vx > g.L + g.pw) { svg.onmouseleave(); return; }
    const b = dayBucketAt(state.day, g.x0 + (vx - g.L) / g.pw * (g.x1 - g.x0));
    if (!b) { svg.onmouseleave(); return; }
    xh.setAttribute("x1", vx); xh.setAttribute("x2", vx); xh.setAttribute("visibility", "visible");
    tip.innerHTML = dayTipHTML(state.day, b);
    tip.hidden = false;
    tip.style.left = Math.min(e.clientX + 14, window.innerWidth - 360) + "px";
    tip.style.top = (e.clientY + 14) + "px";
  };
  svg.onmouseleave = () => { xh.setAttribute("visibility", "hidden"); tip.hidden = true; };
}

// ---- The fleet report (POST /v1/report) ----
//
// Every string the card shows is built in scenario.js (reportView) and put
// here into text nodes, never into markup.

// renumberShapes labels each shape row by its place, for a screen reader.
function renumberShapes() {
  Array.from(el("rshapes").children).forEach((row, i) => {
    for (const box of row.querySelectorAll("input")) {
      const part = box.dataset.part;
      box.setAttribute("aria-label", `shape ${i + 1} ${part === "hit" ? "prefix hit rate" : part.toUpperCase() + " in tokens"}`);
    }
    row.querySelector("button").setAttribute("aria-label", `Remove shape ${i + 1}`);
  });
}

// addShapeRow adds a request-shape row: IL, OL and hit boxes and a remove
// button. A blank row is the shape of the traffic the load ran at.
function addShapeRow(il, ol, hit) {
  const rows = el("rshapes");
  if (rows.children.length >= MAX_REPORT_SHAPES) {
    el("rstatus").textContent = `At most ${MAX_REPORT_SHAPES} shapes.`;
    return;
  }
  const row = document.createElement("div");
  row.className = "rshape";
  for (const [name, value, hint] of [["il", il, "IL"], ["ol", ol, "OL"], ["hit", hit, "hit"]]) {
    const box = document.createElement("input");
    box.type = "text";
    box.value = value;
    box.placeholder = hint;
    box.dataset.part = name;
    row.appendChild(box);
  }
  const drop = document.createElement("button");
  drop.type = "button";
  drop.textContent = "Remove";
  drop.onclick = () => {
    // Focus moves to the next row's IL box, or to "Add a shape".
    const next = row.nextElementSibling || row.previousElementSibling;
    row.remove();
    renumberShapes();
    reportStale();
    (next ? next.querySelector("input") : el("rshapeadd")).focus();
  };
  row.appendChild(drop);
  rows.appendChild(row);
  renumberShapes();
}

// shapeRows is the shape rows as reportRequest reads them.
function shapeRows() {
  return Array.from(el("rshapes").children).map(row => {
    const part = name => row.querySelector(`[data-part="${name}"]`).value;
    return {il: part("il"), ol: part("ol"), hit: part("hit")};
  });
}

// reportStale says a drawn report no longer matches the knobs: it is hidden
// until the fleet is judged again.
function reportStale() {
  // Any answer still in flight is for the question before this change.
  state.reportGen = (state.reportGen || 0) + 1;
  if (el("rresult").hidden && !state.reportBusy) return;
  el("rresult").hidden = true;
  el("rstatus").textContent = reportChangedText();
}

// reportChangedText asks for the fleet to be judged again, naming the
// targets the hidden answer was judged at.
function reportChangedText() {
  return state.reportUsed ? `The knobs changed since the fleet was judged at ${state.reportUsed}: judge the fleet again.` :
    "The knobs changed: judge the fleet again.";
}

// reportToken names the question on screen: the inputs and every change
// since (reportStale). An answer to an older token is dropped.
function reportToken() {
  return (state.inputs ? state.inputs.inputsId : "") + "#" + (state.reportGen || 0);
}

// judgedText says what a report found, for the live region.
function judgedText(r) {
  const counts = {};
  for (const s of r.shapes || []) {
    const v = (s.verdict || {}).verdict || "NOT JUDGED";
    counts[v] = (counts[v] || 0) + 1;
  }
  const n = (r.shapes || []).length;
  return `Judged ${n} shape${n === 1 ? "" : "s"}: ` + Object.entries(counts).map(([v, c]) => `${c} ${v.toLowerCase()}`).join(", ") + ".";
}

// runReport asks the server to judge the fleet the knobs set, at the
// shapes and loads asked, with the plan's headroom, SLO and assumed terms.
// The button stays focusable while it runs (aria-disabled), so focus is not
// lost; on an answer it moves to the verdicts.
async function runReport() {
  if (state.reportBusy) return;
  if (!state.inputs || !state.k) {
    el("rstatus").textContent = "Load a source first.";
    return;
  }
  const plan = planRequest();
  const asked = reportRequest({inputsId: state.inputs.inputsId, fleet: plan.fleet, shapes: shapeRows(),
    loads: el("rloads").value, growth: el("rgrowth").value, loadStatistic: el("rloadstat").value, headroom: plan.headroom, slo: plan.slo, assume: plan.assume});
  if (asked.problem) {
    el("rstatus").textContent = asked.problem;
    return;
  }
  const token = reportToken();
  state.reportBusy = true;
  el("rrun").setAttribute("aria-disabled", "true");
  el("rstatus").textContent = "Judging the fleet... (many shapes and loads take up to half a minute)";
  try {
    const r = await api("POST", "v1/report", asked.body);
    // An answer to a question since changed is dropped.
    if (!reportCurrent(token, reportToken())) return;
    renderReport(r);
    state.reportUsed = dayUsedText({slo: plan.slo, headroom: plan.headroom});
    el("rused").textContent = `Judged at ${state.reportUsed}.`;
    el("rstatus").textContent = judgedText(r);
    el("rverdicts").focus();
  } catch (e) {
    if (!reportCurrent(token, reportToken())) return;
    const status = Number(String(e.message).split(":")[0]);
    el("rresult").hidden = true;
    el("rstatus").textContent = reportMissing(status, e.message)
      ? "This server has no fleet report (POST /v1/report): it runs a release from before capacity-planner at-replicas. The rest of the page works."
      : "The report failed: " + e.message;
  } finally {
    state.reportBusy = false;
    el("rrun").removeAttribute("aria-disabled");
    if (!reportCurrent(token, reportToken())) el("rstatus").textContent = reportChangedText();
  }
}

// textNode is an element holding text, with a class.
function textNode(tag, text, cls) {
  const c = document.createElement(tag);
  c.textContent = text;
  if (cls) c.className = cls;
  return c;
}

// shapeLabel is a shape's name, marked EXTRAPOLATED where it is.
function shapeLabel(row) {
  const span = textNode("span", row.label);
  if (row.extrapolated) {
    const x = textNode("span", " EXTRAPOLATED", "rextra");
    if (row.why) x.title = row.why;
    span.appendChild(x);
  }
  return span;
}

// flagsNode is a shape's flags: the common ones as phrases, the rest behind
// a toggle, and every code in the tooltip.
function flagsNode(f) {
  const p = textNode("p", f.phrases.length ? "Rests on: " + f.phrases.join("; ") + "." : "");
  p.title = f.codes;
  if (f.more) {
    const more = document.createElement("details");
    more.className = "rmore";
    more.appendChild(textNode("summary", `${f.more} more assumption${f.more === 1 ? "" : "s"}`));
    more.appendChild(textNode("p", f.rest.join(", ")));
    p.appendChild(more);
  }
  return p;
}

// renderReport draws a report: each shape's verdict in words first, the
// shape-by-load matrix, each shape's detail (closed), and the accuracy notes
// behind a toggle.
function renderReport(r) {
  const v = reportView(r);
  const verdicts = el("rverdicts");
  verdicts.replaceChildren();
  el("rload").textContent = v.load;
  for (const s of v.verdicts) {
    const li = document.createElement("li");
    li.appendChild(shapeLabel(s));
    if (s.whatIf) li.appendChild(textNode("span", " if all traffic were this shape", "rwhatif"));
    if (s.decodeOnly) li.appendChild(textNode("span", "decode only", "rmark unknown rscope"));
    // NOT JUDGED reads as plain words, with what to do as a page action.
    const notJudged = s.verdict === "NOT JUDGED";
    li.appendChild(textNode("b", " " + (notJudged ? "Not judged yet" : s.verdict) + ": "));
    if (s.needs) li.appendChild(textNode("span", s.needs, s.unmet ? "rneeds unmet" : "rneeds"));
    li.appendChild(textNode("span", " " + (notJudged ? plainVerdict(s.rest) + "." : s.rest), "rverdict"));
    const card = notJudged ? refusalView(state.plan) : null;
    if (card && card.vp != null) {
      const b = textNode("button", `Use ${Math.round(card.vp).toLocaleString("en-US")} tokens/s as prefill's limit, then judge again`, "execact");
      b.type = "button";
      b.onclick = () => useVP(card.vp);
      li.appendChild(b);
    }
    if (s.prompt) li.appendChild(textNode("div", "(" + s.prompt + ")", "rtrust"));
    if (s.trust) li.appendChild(textNode("div", "Self-check: " + s.trust + ".", "rtrust"));
    // Growth sits under the verdict it grows from, never in its place.
    for (const g of s.growth) {
      const p = textNode("div", "", "rgrowthline");
      p.appendChild(textNode("span", g.lead + ": "));
      p.appendChild(textNode("b", g.verdict + ": "));
      if (g.needs) p.appendChild(textNode("span", g.needs, g.unmet ? "rneeds unmet" : "rneeds"));
      p.appendChild(textNode("span", " " + g.rest));
      if (g.trust) p.appendChild(textNode("span", " Self-check: " + g.trust + ".", "rtrust"));
      li.appendChild(p);
    }
    verdicts.appendChild(li);
  }
  el("rlegendstats").textContent = v.legendStats;
  const table = el("rmatrix");
  table.replaceChildren();
  const head = document.createElement("tr");
  head.appendChild(textNode("th", "shape \\ load"));
  for (const h of v.header) head.appendChild(textNode("th", h));
  table.appendChild(head);
  for (const row of v.rows) {
    const tr = document.createElement("tr");
    const th = document.createElement("th");
    th.appendChild(shapeLabel(row));
    tr.appendChild(th);
    for (const c of row.cells) {
      // Each figure on its own unbroken line part, so a narrow page wraps between them.
      const td = document.createElement("td");
      td.className = c.cls;
      c.parts.forEach((p, i) => {
        if (i) td.appendChild(document.createTextNode(i === 2 ? " " : " · "));
        td.appendChild(textNode("span", p, "rpart"));
      });
      if (c.word) td.appendChild(textNode("span", c.word, "rmark " + c.cls));
      tr.appendChild(td);
    }
    table.appendChild(tr);
  }
  const detail = el("rdetail");
  detail.replaceChildren();
  for (const d of v.details) {
    const box = document.createElement("details");
    box.appendChild(textNode("summary", d.summary));
    for (const line of d.lines) box.appendChild(textNode("p", line));
    box.appendChild(flagsNode(d.flags));
    detail.appendChild(box);
  }
  const notes = el("rnotes");
  notes.replaceChildren();
  for (const n of v.notes) notes.appendChild(textNode("li", n));
  exportsRow(el("rexports"), "rightsize", [["CSV", "text/csv", () => reportCSV(v)], ["JSON", "application/json", () => JSON.stringify(r, null, 2) + "\n"]]);
  el("rresult").hidden = false;
}

document.addEventListener("DOMContentLoaded", start);
