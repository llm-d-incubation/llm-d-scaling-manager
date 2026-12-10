# The saturation analyzer

How `internal/engines/analyzers/saturation` decides, with every formula it
uses and where each one lives.

The package is laid out by what each file computes: `analyze.go` runs one
cycle, `replica_capacity.go` sizes a replica, `fleet_shape.go` averages the
fleet, `queue_demand.go` prices unstarted work, `keys.go` files readings,
`aggregate.go` sums them, `roles.go` holds the P/D predicates, and
`analyzer.go` is the analyzer itself.

This is the component page. Two neighbours cover parts of it in more depth and
are not repeated here:

- [The throughput floor](saturation-demand-floor.md) — why the floor exists and
  what it is not invariant to.
- [Analyzer evidence](analyzer-evidence.md) — the measured runs behind the hold
  rules, the windows and the arrival rate.
- [Which component owns which number](signal-dataflow.md) — the same formulas
  arranged by provenance: which component produces each parameter and which
  consumes it, with the component diagram.

`throughput-analyzer.md` is a **different** analyzer
(`internal/engines/analyzers/throughput`). It shares vocabulary and almost no
code.

## What the analyzer produces

One `*allocation.NamedAnalyzerResult` per model per cycle. The optimizer reads
four numbers from it, and everything below exists to compute them:

| field | meaning |
| --- | --- |
| `Result.TotalDemand` | tokens of work the model is being asked to hold |
| `TotalSupply` | tokens its **ready** replicas can hold |
| `TotalAnticipatedSupply` | tokens its ready **and starting** replicas can hold |
| `RoleCapacities[role]` | the same three, per P/D role |

`RequiredCapacity` and `SpareCapacity` are **not** the analyzer's. They are
recalibrated downstream — see [RC and SC](#rc-and-sc).

## One cycle, end to end

`SaturationAnalyzer.Analyze` (`analyze.go`):

1. Average the fleet's shape — `fleetOutputLength`, `servedPromptLength`,
   `fleetPrefixHitRate`.
2. Note the shape against the per-model tracker; decide whether a change is
   outstanding ([Shape change](#shape-change)).
3. Resolve the generation length the queue is priced at, and the shape `mu` is
   priced at ([The service rate](#the-service-rate-mu)).
4. Fit one ITL line per decode or aggregated variant ([The ITL line](#the-itl-line)).
5. Per replica: compute `k1`, `k2`, the effective capacity, and `mu`
   ([Per-replica capacity](#per-replica-capacity)).
6. Price the scheduler queue and attribute it to a role
   ([Demand](#demand)).
7. Aggregate to variant, role and model totals ([Aggregation](#aggregation)).
8. Apply the throughput floor ([The throughput floor](#the-throughput-floor)).

## The shape

`internal/signals/shape`. A workload's shape is the pair (input length, output
length) plus the prefix-cache hit rate, and two derived figures.

```
hitRate  = clamp(hitRate, 0, 1)        // NaN -> 0
ILeff    = IL x (1 - hitRate)
D        = E[O^2] / OL^2               // the spread of output lengths, >= 1
KVreq    = ILeff + D x OL/2
```

`ILeff` is the prompt the engine must actually compute — a prefix-cache hit
costs nothing. `KVreq` is the KV footprint of **one resident request**, averaged
over the time requests are resident: it holds the whole prompt throughout, and
its generation grows from nothing to its length.

When every request generates `OL` tokens, the generation contributes its mean,
`OL/2`, and `D` is 1. When lengths vary, a long request stays resident longer,
so a snapshot of the batch finds it in proportion to how long it stays, and the
average resident request holds `ILeff + E[O^2]/(2 OL)` (issue ev-shindin/llm-scaling-manager#276). With `D`
taken as 1, the resident requests were over-counted by 7% for uniform lengths,
20% for exponential ones and 44% for a lognormal with cv 1.5, at `IL = 2 OL`.

`D` is read from the engine's output-length histogram over the same `[5m]` as
`OL`: vLLM's `vllm:request_generation_tokens_bucket`, and SGLang's
`sglang:generation_tokens_histogram_bucket`, which SGLang publishes behind the
`--collect-tokens-histogram` its `OL` needs too. The buckets bound `E[O^2]`
rather than give it, so the collector takes the least `E[O^2]` the buckets and
the exact mean allow (`domain.SquaredMeanLowerBound`,
`ReplicaMetrics.AvgOutputTokensSquared`): every bucket's requests at one length,
a water level clamped into each bucket's bounds. The true `E[O^2]` is never
below it, so `D` moves `KVreq` towards the truth and never past it, and equal
lengths read `D = 1`. On vLLM's 1-2-5 buckets it recovers about half of the
spread of a smooth distribution, and all of it when lengths sit on the buckets'
upper bounds (a bucket's least length is taken as its lower bound, not one
above it). A mean up to 1% outside what the buckets allow (rate extrapolation)
is clamped onto them, and the bound is returned against the caller's own mean,
so the clamp does not inflate `D`.

`D` is 1, and `KVreq` is `ILeff + OL/2` as before, when:

- any generating replica lacks the histogram (an engine that does not publish
  it, a relabelling that drops it, or a histogram refused as not one reading:
  no `+Inf` bucket, a mean outside the buckets): its lengths would otherwise
  count as all one length beside the others' spread (`fleetOutputDispersion`).
  This sets the fleet's `D`, which the mu and the zero-replica estimate read;
  the derived k2 of each live replica reads that replica's own `D`, so on a
  mixed fleet the replicas that read the histogram keep theirs in k2;
- a shape change is outstanding (the window `shapeChangeHoldSeconds` opens),
  on every path: the `[5m]` histogram then holds both shapes, and their
  difference would read as a spread of one workload's lengths. At IL 2000 and
  1000 -> 100 out, half way through, it reads `D` 1.67 and prices k2 20% high;
- the replay switch `kv-per-request-output-dispersion`
  (`SwitchKVPerRequestOutputDispersion`) is off.

The fleet's `D` is request-weighted, as `OL` is. The derived k2 of a live
replica uses the replica's own `D`, from however many requests it completed in
the window: the ratio is biased low on few, so a quiet replica's k2 errs low
(more replicas) and moves from cycle to cycle. A zero-replica variant's
estimate multiplies the model's plain mean output length by
`modelOutputFactor = E[O^2] / (E[O] x plain mean)`, so its generated half is
the fleet's request-weighted `E[O^2] / (2 E[O])`; the request-weighted `D`
times the plain mean mixed two populations and priced up to 42% too much
capacity. The factor is under 1 when the request-weighted mean is well under
the plain one (99 requests a second of 100 tokens beside 1 of 1000 read 0.33),
and is then priced as 1: the estimate never moves below the `I + O/2` it had
before, which in that case is the old over-statement, not a new one. The log
carries the factor as computed. `derived-mu` logs `D` as `outputDispersion`, `k2-decision`
likewise, and `zero-replica-capacity-estimate` the factor as
`modelOutputFactor`. The slo analyzer prices `D` too, behind
`slo-kv-per-request-output-dispersion`, and the throughput analyzer, behind
`throughput-kv-per-request-output-dispersion` (ev-shindin/llm-scaling-manager#433). The slo analyzer has no
shape-change hold; the throughput analyzer holds `D` at 1 for the same window after its
variant's shape changes. All three read `D` through `fleet.OutputDispersion`, which
refuses a bound of +Inf or NaN.

### Prefix-cache hits stay resident

`ILeff` is right for compute and wrong for memory (issue ev-shindin/llm-scaling-manager#277). A hit saves KV
only when the block it hits is held by another running request too. A hit on a
block that a finished request left behind makes that block the new request's
own, so it stays resident as if it had been computed. With multi-turn reuse
most hits are of that kind, and `ILeff + D x OL/2` then over-counts the
requests a cache holds, by up to about 4x. The derived mu sizes its sequence
count by that figure, so it over-stated mu and ordered too few replicas.

The engine reports how many requests it is running
(`vllm:num_requests_running`, `sglang:num_running_reqs`,
`ReplicaMetrics.RunningRequests`). Where those are read, the derived mu and
the GPS check price a resident request at the KV the requests are measured to
hold, instead of the assumed discount (`prefix_cache_kv.go`):

```
measured = sum(KvUsageInstant x TotalKvCapacityTokens) / sum(RunningRequests)
KVreq    = clamp(measured, ILeff + D x OL/2, IL + D x OL/2)
```

The sums run over the Ready generating replicas that report both readings and
whose KV fill is at least the ITL band's lower edge,
`analyzerTuning.itlBand.minObservableK` (`fleetResidentKVPerRequest`).
Warm-pool bridges and replicas with no live capacity are left out.

A reading is taken only where there are enough requests in it to describe
the pricing point. A prefix that several running requests share is held once,
and the reading spreads it over the requests running now. Take 500 shared and
500 unique prompt tokens with 100 out, at hit 0.5. The shape says 550 a
request. A replica running 123 requests reads 554. A replica running 2 reads
800, and priced at that the KV-bound mu would be 31% low. Two gates, both at
the ITL band's lower edge, `minK`:

- **By fill:** only replicas whose KV fill is at least `minK` are read. The
  band is where the line mu is priced from is fitted.
- **By count:** the requests read must be at least `minK x C / KVreq`, where
  `C` is the summed capacity of the replicas read and `KVreq` is the shape's
  own, with the discount. That is the band's edge counted in requests. The
  fill gate alone does not stop long prompts against the cache. A
  500,000-token cache with 100,000-token prompts, 90% of them shared, holds 2
  requests at a fill of 0.22. Those read 55,500 a request where the shape says
  10,500: a KV-bound mu 5x low. The count gate asks for 8.

The count gate costs the issue's own case some of its reach. Where hits are on
blocks no running request shares, a request holds `IL + D x OL/2`, so the
count gate passes only from a fill of `minK x (IL + D x OL/2) / (ILeff + D x
OL/2)`:

| Discount on the KV per request | Fill at which the count gate passes |
|---|---|
| halves it | 0.30 |
| quarters it | 0.60 |
| cuts it more than about 4.5x | above the pricing point (0.68 on the defaults) |

Below that fill the price stays at the discount, as before. A line in the
running count that separates shared KV from each request's own would read
both cases; that is a follow-up.

The noise a reading keeps is one-sided. A reading below the shape's `KVreq` is
clamped to it and changes nothing, while a reading above it moves the price.
The spread of prompt lengths is not modelled, so long prompts read over few
requests err towards more replicas, at most up to the price with no discount.

The clamp keeps the reading to the hit term:

- Below the lower bound: requests part way through their prefill. Not taken as
  more sharing than the hit rate allows.
- Above the upper bound, with `kv-per-request-above-context` off (a replay, or
  SGLang): the prompt length lags the workload, or a P/D decode has allocated
  KV for requests still pulling it from prefill. The reading moves towards no
  discount. With the switch on (the default since v0.12.3), the bound is
  dropped, and on a P/D decode the requests holding KV without running are
  counted (`holdingNotRunning`); see the #188 paragraph below.

With no reading, the price stays `ILeff + D x OL/2`, as before. No reading
means no replica in the band, a missing running-requests or KV series, or
fewer requests than `minResidentSequences` or the count gate asks for. So the switch moves the
price only where there is evidence, and only towards more KV: the derived mu
is never above the one before.

The fewest requests depends on the shape. Each request is caught at its own
age, so its generated part varies by about `D x OL / sqrt(12)`, while the
prompt is the same at every age. The fewest is the count that brings the
mean's spread within 5% of `IL + D x OL/2`, and at least 2. At `IL = OL`
that is 15; at `IL = 10 OL`, 2. A fixed count large enough for the first
would never be reached by one or two whole-node pods serving long prompts.

During a shape change the reading is kept. Each shape priced bounds it by its
own `ILeff` and `IL`, and the short-window shape is the new one. So a mixed
population of old and new requests moves the price no further than between
the new shape's discount and none.

SGLang publishes both readings as the busiest rank's (`max by pod`), against
the pod's whole KV capacity. On a pod running data-parallel attention ranks,
the reading would over-read by about the rank count and land on the upper
bound, which means more replicas, at most the price with no discount. This has
not been checked on a cluster.

The prompt that prefill's throughput key is discounted by (`throughputKeyInput`)
keeps `ILeff`, because a hit does save prefill compute. The derived k2 and the
zero-replica estimate already price the full prompt. `derived-mu` logs the
reading as `residentKVPerSeq`, the requests it was taken over as
`residentRunning`, and `residentKVBound`: `none` (priced as read), `lower`,
`upper`, `no-hit` (a shape with no hit, whose bounds are one figure),
`no-reading` or `off`. `residentKVBoundFleet` is the same for `kvReqFleet`,
the fleet's own shape, which differs from the priced one during a shape
change. The replay switch is
`kv-per-request-hits-resident` (`SwitchKVPerRequestHitsResident`). The
throughput and slo analyzers still price their KV per request at `ILeff`.

The upper bound under-prices an engine that holds more KV per request than its
context in the same pool, such as a sparse-attention indexer's keys or a
speculative draft model's KV (issue llm-d-incubation/llm-d-scaling-manager#188).
Since v0.12.3 the analyzer drops the bound (switch
`kv-per-request-above-context`, `SwitchKVPerRequestAboveContext`; a replay can
turn it off) and prices the reading by
the capacity planner's rule, `shape.PriceResident`: held at the discount from
below, priced as read above the context, held at the context on SGLang. A
shape with no hit is read too. `residentKVBound` is then `above-context` for a
reading over twice the context, and `upper` for SGLang held at the context
or where the switch-off price wins (below). The count gate is taken at the reading where it is above the whole
context (`countGateKV`), and at `KVreq` below it. Few requests sharing a
prefix read at most the context each, so they stay no reading. A reading above
the context is KV the engine holds beyond prompt and output; at the discounted
`KVreq` it passes only from a fill of `minK x R`, and at the context only
from `minK x reading / context`, so neither gate would ever take it on a
recording that reads three times the context at a fill of 0.15-0.35. Not every
reading above the context is KV held beyond prompt and output, so with the
switch on three more rules apply. On the decode of a P/D model (a decode
variant beside a prefill one) the tokens are spread over the requests that
hold KV without running as well (`holdingNotRunning`: the waiting queue
less the requests waiting for capacity where `CapacityQueueKnown`, vLLM
0.20+, and at least `LandedQueueLength` where `LandedQueueKnown`, vLLM
0.32+). Those are the requests still pulling their KV from prefill and those
whose KV landed and wait for the next step. Both counts are one-minute peaks
against an instant KV reading; the `derived-mu` line logs them as
`residentHolding`. A decode pulling 30 prompts beside 4 running would otherwise read
8 times the context. An aggregated replica counts its running requests only:
its deferred requests are not pulled KV. A reading above the context needs
at least 8 running requests (`minAboveContextSequences`; the held count is a
one-minute peak and does not count toward it): a few long prompts in a mixed workload, or a
running count that lags the KV, read several times the context with nothing
held beyond it. Above 8 the scrape cannot tell a long tail from extra KV, so
k prompts L times the shape's among n still lift the reading by about
`k x (L - 1) / n`.

And the price is never under the switch-off one:
`withResidentKV` prices the reading both ways (`priceResidentReading`) and
takes the larger, with the off bound where it wins, so the held requests and
the guard can keep a reading from going higher but never take it under
v0.12.2's (`TestKVAboveContext_OnIsNeverUnderOff`). The switch is on from the constructor since v0.12.3; a
replay turns it off. A GPU check on a P/D decode with no KV beyond its context
cleared it of harm: on and off asked for decode replicas within one of each
other at every load. That run had no reading above the context, so the case
the switch is for rests on its unit tests and the replay.

`KVreq` is the single most load-bearing quantity in the analyzer. Everything
that asks "how many requests fit" divides by it.

Two shapes are the same shape when both axes are within tolerance:

```
Within(a, b, tol)  =  |a.IL - b.IL| / b.IL <= tol
                  and |a.OL - b.OL| / b.OL <= tol
```

`shape.DefaultChangeTolerance = 0.20`.

## Per-replica capacity

`computeReplicaCapacity` in `replica_capacity.go`. A replica's capacity is a number of
**tokens**, and it is the smaller of two bounds.

### k1 — memory bound

```
k1 = floor(rm.TotalKvCapacityTokens x kvCacheThreshold)
```

`memoryBound()`. The usable fraction of the KV cache; `kvCacheThreshold`
defaults to `0.80`. The remaining fifth is headroom — an engine driven to a
full cache preempts and thrashes.

### k2 — compute bound

`estimateCapacityAtCapSpread()` in `replica_capacity.go`, from the engine's own parameters
(`capacity.EngineParams`, parsed from the deployment):

```
B = EffectiveMaxBatchedTokens
S = MaxNumSeqs
I = avgInputTokens
O = avgOutputTokens

N_steady = min(B x O / (I + O), S)
k2       = floor(N_steady x (I + D x O/2))
```

`N_steady` is how many requests a continuous-batching engine holds in steady
state: each step spends `B` token-slots, a request needs `I` of prefill once
and `O` decode steps, so the fraction of a request's life that is decode is
`O/(I+O)` and the batch sustains `B·O/(I+O)` of them — capped by the engine's
own `--max-num-seqs`. Multiplying by `(I + D x O/2)` converts a count of
requests into the tokens they occupy, the same per-request footprint as
`KVreq`, with the same spread `D` (the replica's own; see the shape above).
`N_steady` is a throughput over the token budget and keeps the means.

A decode of a P/D model does not prefill its prompt: the KV arrives from
prefill, and the engine computes only what the transfer and its own prefix
cache did not cover. Charged the whole `I`, a decode with `B = 256` and
80,000-token prompts holds about 2 requests per rank against a cap of 64, and
its `k2` is a fortieth of its cache (issue
llm-d-incubation/llm-d-scaling-manager#201). The replay switch
`k2-decode-budget-at-computed-prompt` (`SwitchK2DecodeBudgetAtComputedPrompt`,
`decode_budget.go`) charges a decode replica the prompt tokens it computed per
request (`PrefillComputedTokenRate / RequestRate`, at most `I`), and with
speculative decoding `1 + num_speculative_tokens` of budget a step for
`1 + SpecAcceptedPerStep` tokens emitted:

```
steps    = O / (1 + accepted)
N_steady = min(B x steps / (prompt + (1 + k) x steps), S)
```

A replica that reports no computed prompt or no completions is priced as
before. The switch is on from the constructor since v0.12.2; a replay turns
it off. `N_steady` is the budget's throughput ceiling and has no latency
term: on a fleet with headroom it packs decode into fewer replicas at a
higher per-token latency, bounded only by the engine. A TPOT-aware cap is
issue llm-d-incubation/llm-d-scaling-manager#258.

Two edges. The zero-replica estimate (`estimateStoredCapacity`) has no
live rates, so it still charges the whole prompt: a parked decode with only a
deployment record is priced low until its first live cycle. With
`num_speculative_tokens` k stated, a step is charged `1 + k` of budget even
when the acceptance is not read; it is then read to emit `1 + k`, the
smallest batch the flags allow.

The spread moves the two figures it enters in opposite directions, both
towards the truth: `k2` rises (the sequences the batch cap admits hold more KV
each, so a replica holds more before its batch binds, and fewer replicas are
ordered), and the derived mu falls where the KV and not the batch cap binds
(fewer sequences fit at `kPrice`, so more replicas are ordered).

`S` is the batch cap `pricingBatchCap` (`batch_cap.go`) hands `computeK2`,
and the `k2-decision` line names its source (`batchCapSource`):

| source | `S` | when |
|---|---|---|
| `flags` | `EngineParams.ExplicitMaxNumSeqs()` | the flags state a cap |
| `declared` | `EngineParams.DeclaredBatchCap`, the scale target's `llm-d.ai/max-num-seqs` annotation | the flags state none (`SwitchBatchCapDeclared`) |
| `learned` | `batchCaps[namespace\|variant\|model\|].perRank` | the flags state none, none is declared, the policy sets `enableBatchCapLearning`, and it is lower than the default (`SwitchBatchCapLearned`) |
| `default` | `EngineParams.MaxNumSeqs`, the parser's 256 | otherwise |

The cap's other readers (issue ev-shindin/llm-scaling-manager#420) each sit behind their own replay
switch. The ones that price read the declared cap, and saturation's also
the learned one, except the zero-replica estimate. The ones that ask
whether a replica is AT its cap read the declared cap and never the learned
one (`atCapBatchCap`):

| reader | reads | switch |
|---|---|---|
| ITL admission at the cap (`itl.Admission.MaxNumSeqs`, `fitLines`) | `atCapBatchCap`: flags, else declared (only while `SwitchBatchCapDeclared` is on too), else 0; `itl-window` logs `batchCap` and `batchCapSource` (`none` for 0) | `SwitchBatchCapITLAdmission` |
| P/D decode view's at-cap exception (`decodeCapacityViews`, `atCapBatchCaps`) | `atCapBatchCap`, as above | `SwitchBatchCapDecodeView` |
| derived mu's sequence cap (`whatif.DeriveMuAtCap`) | `pricingBatchCap`: flags, declared, learned, default; then, with `SwitchMuAtStepBudget` on (off by default), held to `ceil(budget / (1 + k))` (`atStepBudget`, source `step-budget`); `derived-mu` logs `batchCap` and `batchCapSource` | `SwitchBatchCapDerivedMu`, `SwitchMuAtStepBudget` |
| zero-replica estimate (`estimateStoredCapacity`, issue ev-shindin/llm-scaling-manager#427) | `zeroReplicaBatchCap`, per engine rank: flags, else declared (only while `SwitchBatchCapDeclared` is on too), else default; never learned. A prefill variant keeps flags, else default: P3 never prices prefill. The estimate is one rank's figure, also for a data-parallel variant (ev-shindin/llm-scaling-manager#438). `zero-replica-capacity-estimate` logs `batchCap` and `batchCapSource` on its `deployment-derived` line | `SwitchBatchCapZeroReplica` |
| `slo` analyzer's admission (`slo.admission`) | `EngineParams.StatedBatchCap`: flags, else declared (not gated by `SwitchBatchCapDeclared`, a saturation switch); `slo-variant` logs `lineBatchCap` and `lineBatchCapSource` | `slo.SwitchBatchCapAdmission` |
| `slo` analyzer's per-rank cap (`priceVariant`) | `StatedBatchCap`, else `BatchCap`; with `slo.SwitchCapAtStepBudget` on (off by default), held to `ceil(budget / (1 + k))` on vLLM (`pricedBatchCap`); `slo-variant` logs `batchCap` and `batchCapSource` | `slo.SwitchBatchCapPerRank`, `slo.SwitchCapAtStepBudget` |
| capacity planner's cap per rank (`PricingBatchCap`, read by `learnreplay.VariantState.BatchCap`) | `pricingBatchCap`; then, with `SwitchPlannerCapAtStepBudget` on (on in the planner's replay, `learnreplay.PlannerSwitches`; off in the controller), held to `ceil(budget / (1 + k))` (`atStepBudget`, source `step-budget`). A cap stated with `--batch-cap` is taken as given | `SwitchPlannerCapAtStepBudget` |

A landed pull is a backlog only where the scheduler can stop before it. On a
decode below its stated cap on every rank (its busiest rank's estimated
running count, `busiestRankRunning`, under the per-rank cap) and with its
busiest rank's KV under `kvCacheThreshold`, a
landed request waits for the next step, and the one-minute peak of that wait
is a burst, not a backlog. Read as one, five landed requests on a rank at 24 %
KV met the queue threshold of 5 and recorded a `k2` at 24 % of the cache
(issue llm-d-incubation/llm-d-scaling-manager#201). The replay switch
`decode-landed-queue-needs-a-bound` (`SwitchDecodeLandedNeedsABound`,
`landedWithoutBound`) reads such a replica's queue as the capacity part
alone. The loop also stops when the step's token budget is spent, so where
the flags give a budget the replica's busiest rank must also run fewer
requests than `N_steady` above, priced at the prompt it computes. The engine
reports running summed over ranks, so the busiest rank's count is the mean a
rank scaled by its KV over the pod's mean, at most the sum, and the sum where
the busiest rank's KV is not reported. One step's sum is not the
test: with chunked prefill a landed request starts on any budget left, and
5 landed requests of 1,600 computed tokens are over a 256-token budget on
every step. On from the constructor since v0.12.2; a replay turns it off.

Why the at-cap readers do not read the learned cap: it is the highest
plateau seen, so it may sit below the true cap. Below the true cap vLLM
still promotes a P/D decode's landed pulls, so the decode view would charge
in-flight pulls as backlog. `observeBatchCap` reads the view, so the
charged queue would then confirm the very cap that caused it. And the ITL
fit would admit a memory-bound reading above the band as capped. In mu and
P3 a learned cap only lowers the price, so it only errs toward more
replicas.

The `slo` analyzer does not read the learned cap: it lives in the saturation
analyzer's memory. A capped mu is still priced at `ITL(kPrice)`,
although a replica held by its cap runs below `kPrice` and so faster: mu
reads low, toward more replicas (the `slo` analyzer's `whatif.ReachableFill`
accounts for this; saturation does not).

With no `EngineParams` at all (the scale target was never read), a learned cap
still prices P3, with `B` taken as not binding (`estimateCapacityAtCapSpread`);
`min(k1, k2)` keeps that at or under the k1 it replaces.

The learned cap (`observeBatchCap`, issue ev-shindin/llm-scaling-manager#399) is the max, per engine rank,
of the running counts a pod held for `BatchCapPlateauCycles` (3) cycles in a
row, every cycle passing `batchCapRules`: serving (`admission.serving`), not
joined under `JoinedReplicaWindow`, a queue on the busiest rank of at least 1,
a decode row's queue reason known (`CapacityQueueKnown`), a data-parallel row's
busiest rank's KV within `BatchCapRankSpread` (10%) of the mean (the running
count is summed over ranks, so the sample is the mean per rank), a running count
known, `BusiestRankTokens` under k1, preemption known and zero. A running
count can never exceed the cap, so every sample is at or below it and the max
only rises toward it; each rule guards against a sample below it. A refused
cycle ends the pod's plateau. The cap is reset when the variant's `windowArgs`
change, swept after `BucketRetention` with neither a plateau nor a use (`pricingBatchCap`
stamps `usedAt`: it ages on last use, so a fleet it provisions, which stops
queueing, keeps it), and not in the learned-state
snapshot. A flow-controlled fleet whose engine queues read 0 gives no sample:
the router judges the pool, not the pod, so its queue is not evidence that any
one pod is full. Nor does a P/D decode at its cap: the rows are
`decodeCapacityViews`, and vLLM v0.20.0+ reports a capped decode's waiting
requests deferred, so the view's queue is 0 (`pd_decode_queue.go`;
`TestBatchCap_PDDecodeAtCapLearnsNothing`). The declared cap covers it.
Prefill rows are skipped, since P3 never prices prefill. The property cases
are `*/batch-cap/*` (run them with
`-run 'TestLearnerProperties/.*/batch-cap/.*'`), and `TestBatchCapMutants`
drops each rule in turn.

`B` and `S` bound one engine. A replica running several data-parallel ranks
runs that many engines, so `computeK2` multiplies the derived k2 by the ranks
the row reports (`ReplicaMetrics.Ranks`), and `deriveMu` caps the sequences at
the ranks times `S`. k1 needs no scaling: the replica's KV is already all of
its ranks'. See
[Data-parallel pods](signal-dataflow.md#data-parallel-pods).

`computeK2` has a priority order (observed, historical, derived, fallback);
`k2Source` in the `replica-capacity-decision` log line says which answered.
k2's persistence is deliberate and load-bearing — see
[analyzer-evidence.md](analyzer-evidence.md).

Because a recorded k2 persists, the observed priority admits a reading only
when it is a replica at its limit (`k2Unsettled` in `k2_settle.go`, the strict
admission `docs/plans/analyzers/k2-capacity-model.md` calls for). A reading is
suspect when the busiest rank's queue, at the request's footprint, is larger
than everything the rank holds:

```
joined   = later of Pod Ready and its first sight (else first sight) under
           JoinedReplicaWindow (1m) ago, read from the settle tracker,
        || the first return of load after an idle run in its current
           settle, under JoinedReplicaWindow ago (joined_served.go)
suspect  = queue x (I [+ O unless prefill]) > tokens / ranks
admitted = !joined && (!suspect
        || (rate >= K2SettleRateFraction x rateOnRecord             // 0.7
            && tokens >= K2SettleRateFraction x k2OnRecord)         // k2OnRecord > 0
        || settledOverWindow: the newest earlier reading at least
             K2SettleLookback (1m) old, it and every reading since queued
             with no gap over 1m, and
             (1 - K2SettleMaxRise) x tokens then
                 <= tokens <= (1 + K2SettleMaxRise) x tokens then)   // 0.25
```

The joined test reads the engine's settle tracker (`internal/signals/settle`,
`k2Joined` in `settle_view.go`): the analyzer takes a read-only view at
construction (`WithSettleView`) and never writes it. A replica waits from the
later of its Pod's Ready time and the controller's first sight of that Ready
time, so a restart under the same name (an engine or LWS group restart: the
row is the group leader's, with the latest Ready time over the leader and its
Ready workers, so a worker restarted alone under `restartPolicy: None` counts
too) waits again, a
node clock behind the controller's does not shorten the wait, and after a
controller restart every replica waits once, unless the snapshot gave the
tracker its sighting (`settle.Tracker.Restore`, `SwitchFirstSightRestored`) and
its first row is Ready with the same Ready time. A replica unseen for longer than
the tracker's absence tolerance (1 min, or 2.5 optimize intervals) is a new
sighting. An analyzer given no view, as a unit test builds one, observes a
tracker of its own and takes its first cycle's replicas as already watched.
The two changes from the analyzer's own memo of Ready times are replay
switches (`SwitchK2ReadsSettle`, `SwitchK2WaitsAfterRestart`).

The joined clock also starts when a replica is first routed to
(`joined_served.go`, ev-shindin/llm-scaling-manager#392, `SwitchJoinedFromFirstServed`). A replica Ready for
longer than a minute but idle until a burst reaches it has a rate[1m] that
covers only the part of the minute it served, and that reading read as a low
mu. What the replica did is read from the settle tracker, by role
(`settle.Row.Activity`): a row is idle only with its KV known and empty and no
token generated (prefill: no request completed). A replica holding KV is never
idle, so a full, queued replica with no completion yet is unknown, not idle.
The first row of load after an idle run is a return (`settle.Replica.Returns`);
the tracker keeps the returns of the current settle, which begins at the Pod's
Ready time, a restart, a rejoin, a rollout or a lend. A saturated reading under
`JoinedReplicaWindow` of the settle's FIRST return is refused as a joined one,
with its own reason (`P1-obs-unsettled`). The analyzer keeps no per-pod state
of its own for it.

Only the first return of a settle holds, so a replica is protected once per
settle. It is the replica first routed to after it became Ready, or after the
controller first saw it idle: the case of the issue. A replica that idles every
night and takes a morning burst is held on its first morning only; on later
mornings its first partial rate[1m] is admitted, as before ev-shindin/llm-scaling-manager#392.

The narrower-sounding rule, hold any return whose idle run left idle seconds in
the reading's window, is the same as holding every return: a return is the
first load row after an idle row, so unless rows were missed between them the
minute after it holds idle seconds. Holding every return was measured on the
pd-restart golden, whose decode Pods idle and return as the load steps.
Decode's mu was unpriced from 12:27:02 to 12:28:32, then read 5.06 and 4.65
req/s until 12:46:50 against the 6.21 the first-return rule prices (-25 %); its
k2 was 48 005 against 55 212; e1-tuned and ttft-staircase-b-off moved too. The
first attempt (f32a32ed7, reverted), which held every return for mu alone, left
decode's mu 27 % low on the same golden. The first-return rule holds one of the
two decode Pods there (the other had returned at 12:13:44) and moves decode's
mu toward its steady figure a cycle sooner.

k2 is refused with mu, not mu alone, and that costs valid k2 readings. Mu is
written only beside a k2 write, and k2's settle rate test reads the mu on
record: refusing mu alone left that test with no mu (f32a32ed7), and the k2
readings it then admitted wrote ramp readings as mu. But a max_over_time[1m]
KV peak is not lowered by the idle part of the minute, so the k2 reading of a
full replica in that minute is right, and it is lost. On the e1 golden,
model-02's variant-01 saturates only in the minute after its first return,
holding 363 871 tokens, so it never records an observed k2 and prices from the
derived figure (its capacity does not move). The cost in time is one rate
window (4 cycles at 15 s) before a late-routed replica's first k2 and mu, and
one cycle more for k2's first reading (`k2_confirm.go`).

Each cycle k2 also fills a `learn.Report` per variant (`k2_learner.go`;
`LearnerReports`), and logs `learner-write` at `--v=3` for a key whose figure
was set for the first time, moved more than `K2WriteBand` (2 %) from the value
last logged, or has not logged for `LearnerHeartbeat` (10 min). The
forget-learned-state annotation reaches k2 through `learn.Learners`.

The engine takes the cycle's reports once, at the end of the cycle
(`publishLearnerReports`, `TakeLearnerReports`, on every built-in analyzer: the
slo and throughput lines report under `learn.SLO` and `learn.Throughput`), and
publishes each learner's
`llmsm_learned_state_last_admitted_timestamp_seconds`. `RecordLearnerReports`
remembers the key behind each series, which no label carries, and deletes the
series only when a report without a `PricingKey` names that key `Forgotten`,
or when the variant is really gone (`retainLearnerSeries`). The active set is
not the test: a variant at zero replicas is in no model group, and its series
must outlive the park. Nor is the registry alone
(`utils.KnownVariants`): a KEDA outage past `registry.DefaultTTL`
empties it, and a trigger `ParseMeta` refuses leaves it. Each series records its
scale target at publish time, and a variant missing from the registry goes only
when a read of that target says NotFound, or finds it being deleted. Any other
answer, Forbidden included, keeps the series. The read is one `Get` through the
controller's client with no backoff, at most once per variant per
`learnerTargetCheckInterval` (1 min), and `learnerSeriesMissingMax` (24 h) ends
the wait whatever the reads say.

A report with no `PricingKey` but a `RestoredKey` publishes from that key: an
ITL intercept a snapshot brought back, with a known stamp, prices no line until
readings arrive, and its age shows from the restart's first cycle. A baseline
put aside in `itlBaselineStash` keeps its stamp in `itlBaselineStashAt`, so a
rollback takes it back with its age; the snapshot does not carry that map, and
a stash it brings back is of unknown age.

`RollingAverage.Restored` is true from `RestoreRollingAverage` until the
window's first write, and `itl.Tracker.Restored` from `RestoreBaseline` or
`RestoreSlope` until the window keeps a reading. The mark lives with the
figure, not in a map of the analyzer's, so a stash, a forget and an eviction
carry or drop it with no rule of their own. It is not stored in the snapshot.

A replica that joined the fleet under a rate window ago is filling, whatever
its queue: its one-minute gauges still hold the minute before it was routed
to. On the E1 run (2026-10-23) one just joined read 84 waiting on 174,327
resident, the queue no deeper than its batch, and was recorded on sight; the
window settled at 264,265 while every replica then held 331-351k with no queue.
The age is read from when the Pod last became Ready, as the collector reports
it in `ReplicaMetrics.ReadySince` (`replicaReadySince`, read through
`SaturationAnalyzer.readySince` so tests stand in for the collector). A pod
back from an engine or LWS group restart under the same name has a new Ready
time: in review one absent for 75 s kept its old first-seen time and its
filling reading (174,327 tokens, 1.0 req/s) became k2 and mu
(`TestReadySince_ARejoiningPodIsAsFreshAsANewOne`).
Where the time is unknown, `readySince` in the settle memo is when the analyzer
first saw the replica Ready. A replica already Ready on the memo's first cycle
then has an age the analyzer cannot know and is taken as established, so a
restart does not hold every reading back; one unseen for over `K2SettleMaxGap`
has rejoined.

`I` and `O` are the replica's own lengths, or the fleet's where it has none. A
replica that has completed nothing reports no lengths (the per-pod mean is
0/0), and a footprint of zero made every queue on it the overflow of a batch
"at least as large", so the test admitted exactly the replica it is for.

The band is two-sided. A fall is not settling: a replica full and queued at
270,539 that next reads 31,713 under 160 queued has had its traffic moved off
and handed back, and admitted on the rise test alone it took the window to
222,774 (imbalance audit, 2026-10-23).

The band is measured a window back, not a cycle back. Readings are one-minute
peaks every 15 s, so consecutive ones share 45 s and a 25 % band per cycle
allows 2.4x a minute. A batch capped by `max_num_seqs` on long outputs fills
for minutes: replaying the statistics review's simulated traces
(`testdata/k2-fill`), the cycle-back test first recorded 0.624 of the steady
figure on 1000/4000 and 0.489 on 1000/6000 at +37 s; a window back records
1.042 at +82 s and 1.053 at +127 s. The cost is refusals at a true limit with
a noisy gauge: 0.8 / 18 / 52 / 67 % at CV 0.1 / 0.2 / 0.5 / 0.8, and the first
k2 still comes within 13 / 24 / 40 cycles at worst for CV 0.2 / 0.5 / 0.8
(`TestK2Settle_ANoisyLimitStillLearns`).

The rate path needs residency too. A rate shows a replica is busy, not that it
is at its limit: a sibling already serving 1.5 req/s against 2.0 on record,
handed the hot queue (25 waiting on 160,000 resident), passed on rate alone
and pulled the k2 mean 250,000 -> 232,000. With no k2 on record only the
window test admits.

`rate` is the replica's own `saturatedCompletionRate`; `rateOnRecord` is the
bucket's measured saturated throughput, read without touching the window, or
the derived mu; `k2OnRecord` is the bucket's k2 window mean, also read without
touching it. A refused reading logs `P1-obs-unsettled` and writes neither the
k2 window nor the throughput window. Each replica's readings over
`K2SettleMaxGap` (2m) live in `k2Settle`, one memo per `namespace|model`, swept
beside `hotRankHeld`. A refusal can only keep k2 where it was; nothing here
raises a recorded k2.

A reading that passes and would be the first in an empty window is held, not
written (`k2_confirm.go`, ev-shindin/llm-scaling-manager#392): it logs `P1-obs-unconfirmed` and waits in
`k2Pending` under its key with the engine arguments it was read under. The
next cycle's admitted reading (a later `Analyze`, counted by `analyzeSeq`; a
sibling in the same cycle does not count) writes the held readings, at the
time they were read, and its own. That is averaging, not an agreement test,
and with one-minute peaks read every 15 s the second reading shares most of
the first's minute. Held readings under other arguments, or past
`EpisodeGap`, are replaced; the sweep drops them past the gap, and a forget
drops them. While held:

- the cycle is priced by `unadmittedPrice` at the lower of the reading and the
  chain (P2/P3/P4 can be k1, or a window from before the gap), and records
  nothing;
- the settle test reads the held readings' mean as `k2OnRecord`
  (`heldOnRecordLocked`), ahead of a window past the episode gap that still
  holds its old figure, so the next reading is judged as against a window of
  them;
- the mu written beside a `P1-obs` reading is judged as usual.

Held readings dropped for other arguments or the gap log `k2-held-dropped` at
`--v=3`. They are not in the learned-state snapshot: a controller restart
during the held cycle drops them, and the next admitted reading is held again.
The replay switch `SwitchK2FirstReadingWaits` turns the hold off.

### Which bound applies

```
effectiveCapacity = k2  if k2 < k1
                    k1  otherwise
```

Logged as `boundBy: "k1-memory"` or `"k2-compute"`.

## The ITL line

`internal/signals/itl`. Inter-token latency rises with KV occupancy, and over
the observable range it rises linearly:

```
ITL(k) = A x k + B
```

where `k` is KV usage (0–1) averaged over the same minute as the ITL rate
(`rm.KvUsageForITL()`: `KvUsageMean`, from `avg_over_time[1m]`, or
`KvUsageInstant` when that was not read; issue ev-shindin/llm-scaling-manager#393). Fitted by ordinary least
squares over a rolling window of `(k, ITL)` observations:

```
A = (n x SUM(k x itl) - SUM(k) x SUM(itl)) / (n x SUM(k^2) - SUM(k)^2)
B = (SUM(itl) - A x SUM(k)) / n
```

A fit is refused unless it is usable (`ValidModel`): `A` and `B` finite,
`A > 1e-12` (a flat or falling line is not this physics), and
`A x 0.85 + B > 0`.

### Where an unlabelled variant's role comes from

Discovery reads a variant's role from its scale target's `llm-d.ai/role`
label (`variantmeta.RoleFromScaleTarget`); no label, or a value that is not
`prefill`, `decode` or `both`, reads `both`. With the engine switch
`SwitchRolesFromSignals` (`engine-roles-from-signals`, issue #502,
`internal/engines/steadystate/role_signals.go`) on, `assembleModelData` reads
such a variant's role from its pods' engine signals instead, with the
classifier the capacity planner reads a capture's roles with
(`domain.RoleTally`, `domain.ResolveRole`): decode computes no prompt tokens
or moves KV through NIXL, both computes prompts and generates, and prefill
makes about one token a request, read only beside a decode variant of the same
model or where the pod's own KV moves. The switch is **off by default**; off,
nothing changes.

On, a variant the signals read is priced as its role, not as `both`:

- read decode, it fits and is priced from its ITL line, where an aggregated
  line is only reported (`itlLineReportOnly`); read prefill, it fits none;
- its ITL line's learned-state key carries the role (`itlLineKeyForRole`,
  `|both` for an aggregated variant), so a variant whose role changes files its
  line under another key;
- a model with any variant not `both` takes the P/D path
  (`collectV2ModelRequest`'s `disaggregated`).

The engine keeps an unlabelled variant's last decided role for
`roleMemoryTTL` (30 minutes) through cycles whose signals decide nothing, so
an idle decode cycle does not read `both`. A label always wins; a
disagreement is logged at Info once when it starts, at debug after.
`replicas_not_arriving.go` reads the same role (`variantRole`). The
scale-from-zero engine reads labels only (`candidates.go`, `model_group.go`):
it runs at zero replicas, where there is no engine to read.

### A hold is not load

A shape change (`holdFleetFloorAs`, `shape_change.go`) and the prefill hold
on decode's backlog raise a role's demand to keep the running count, and
report the demand from before the hold in `AnalyzerResult.HeldRoleDemand`.
The optimizer copies it to `VariantDecision.DemandBeforeHold` and
`DemandHeld`; `VariantDecision.LoadDemand` is the lower of the two. The
sticky scale-down (`scalingpolicy.HoldPublishedScaleDown`) judges the
published count on `LoadDemand`, so a hold keeps a descent but does not
order the running count back. Where the load alone is short at the
published count, it orders `ceil(LoadDemand / (capacity x scaleUpThreshold))`,
not the held target. Replayed on a P/D hour at steady load, that took
prefill's suggestion from 11.3 to 6.6 reversals an hour and decode's from
21.7 to 18.9 (`TestControllerReplay_AShapeHoldDoesNotOrderTheRunningCount`).

Two switches, both off by default, damp what is left:

- `SwitchPublishedBand` (`engine-published-band`, `steadystate`, replay
  only; `scalingpolicy.HoldPublishedBand`): the published count holds while
  the load at it stays inside the no-change band, up and down, passive or
  not. Above the band it orders what the load needs; below it releases.
- `SwitchK2DerivedMedianAlone` (`k2-derived-median-alone`, `saturation`):
  the windowed derived k2 at the window's median alone, without the
  lower-of rule's one-minute fall window.

On the same hour, both on took decode to 7.6 reversals an hour and its
range from 5-19 to 5-15 replicas.

### Which roles fit a line

`itlLineRole` (`itl_aggregated.go`) decides which variants fit a line:
decode always, an aggregated variant (`RoleBoth`, or no role label) with
`SwitchITLFitsAggregated` (`itl-line-fits-aggregated`, issue ev-shindin/llm-scaling-manager#432) on, and
prefill never. Before ev-shindin/llm-scaling-manager#432 only decode fitted, so an ordinary unlabeled
deployment had no line at all. The same rule gates the derived mu
(`priceReplicas`), the service-rate signal (`attachServiceRates`, which reads
`itlModels`), the GPS check (`noteLineMismatch`) and the learner report's
role. The settle tracker, the ITL band and the cap admission were never
role-gated beyond prefill and need nothing. What stays decode-only is
P/D-specific: the decode view of the queue (`pd_decode_queue.go`), the
settled-idle count that relaxes prefill's hold (`idle_room.go`) and decode's
saturation flag.

An aggregated line is **reported** until it has earned sizing
(`itlLineReportOnly`; ev-shindin/llm-scaling-manager#432 reported it only). `priceReplicas` derives its mu
and logs it (`derived-mu` with `reportOnly=true`), then prices the replica
with no derived figure (`derivedWhyReportOnly`): no order, no settled shape
change and no borrow record rests on it. The figure reaches
`llmsm_service_rate_per_replica` as `source=derived-report-only` when the
variant has no other rate. Three things stood in the way of sizing, and
`itl_aggregated_shape.go` handles each (issue ev-shindin/llm-scaling-manager#275,
[the proposal](../proposals/aggregated-itl-shape.md)):

- Shape dependence. An aggregated pod's ITL carries the chunked prefill it
  runs between decode steps, about `n*IL/OL` prompt tokens a step, so the
  slope at shape `g = C*IL_eff/(KVreq*OL)` is `A + c*g`. Every line carries
  the `g` it was fitted at (`lineShape.g` on `learnedLine`, `aggState.lineG`
  for a held slope); `noteAggregatedShape` drops the window
  (`itl.Tracker.ClearWindow`) when `g` moves past `aggShapeTolerance` for
  `aggShapeMoveCycles` cycles, so no fit mixes two shapes; `g` reads the
  variant's prompt-weighted hit rate (`promptWeightedHitRate`), so a
  scale-up's cold replicas barely move it. `c` is fitted from the slopes of
  two or more shapes (`lineShape.points`, `fitShapeTerm`).
  `resolveAggregatedPrice` prices a shape at or below the line's own `g` at
  the line's slope (never lower: `c >= 0`), any heavier one through `c` when
  it is identified, one up to 20% heavier at the worst case `A_g*g*/gFit`
  when it is not (`shape-worst-case`: `c <= A_g/gFit` since the decode
  slope is not negative), and a heavier one not at all (`shape-unpriced`).
  A lifted figure is published as `source=derived-aggregated`.
- Prefill occupancy. A sequence being prefilled holds KV and emits no token.
  `noteOccupancy` reads the prefill steps per prompt token (`sigma`) by
  Little's law, `RunningRequests/(RequestRate*ITL) - D` over `IL_eff`, with
  `D = OL/(1+s)` the decode steps (`s` the draft tokens a speculating step
  accepts), refusing a residence under `D` (`aggState.refused`);
  `occupancyFactor` scales the derived rate by `D/(D + sigma*IL_eff)`. An
  SGLang variant and a speculating one with no accepted-token count are
  blocked (`aggState.blocked`) and stay reported only.
- The lift. `noteAggregatedLift` lifts a variant once its GPS check
  (`gpsErrorPct`, with the shape term and the correction) agrees within 15%
  on `aggLiftCycles` consecutive comparable cycles, and drops it on as many
  disagreeing ones, a shape move, a missing figure or `sigma`, or an
  outstanding shape change. A lifted figure carries `capAtMeasured`, so
  `pricedDerivedRate` never prices it above a measured rate of the variant's
  own. The thresholds are named constants and unmeasured.
- One shape per fleet. The line is fitted at the fleet's shape, so a variant
  serving a shape of its own gets an average. Not handled.

`SwitchITLAggregatedShapeTerm` gates the tags, the window drop, the points
and the corrected figure; `SwitchITLAggregatedSizes` the lift, which needs
the tags. A line's shape is persisted in `itlLineShapes`; a held slope
restored across a restart takes its shape from the line it published.

An aggregated line is shared under its own key: `itlLineKeyForRole` appends
`|both` to the physics key, so the same model on the same engine
configuration keeps one line for decode pods and another for aggregated pods,
and neither lends to the other. The window key is per variant already.

### The batch term past the roofline (issue #309)

A decode step reads the weights (a constant), every resident KV token
(linear in the fill) and, once the batch's tokens per engine rank pass the
roofline, spends GEMM time that grows with them. The line prices the first
two; at one KV per request the batch moves with the fill and the slope
absorbs the third, but a shape with less KV per request runs more sequences
at the same fill, and the line reads its ITL low.

`saturation.SwitchITLBatchTerm` (`itl-batch-term`) is planner-only, off,
replay-only (no CLI flag or API field sets it) and not in
`learnreplay.PlannerSwitches`. No analyzer reads it. On, the planner's replay
keeps each decode variant's rows in the band with their running sequences
per engine rank (`learnreplay` `batchSamples`) and fits
`a*max(0, n - n_roof)` on the residuals of the variant's own line
(`whatif.FitBatchTerm`: a hinge at each candidate roof from the rows' 10th to
90th percentile, least squares, the residuals' own offset dropped). The
gates refuse a term on fewer than 60 rows or 20 on a side of the roof, one
that removes under 10% of the residuals' error, spreads under 16 tokens past
the roof, adds under 2% of the ITL there, or would make the rate fall with
the batch. The planner then prices `whatif.Decode.Batch` on top of the line
(`Decode.itlAt`): the knee, the fill at a rate and at a TPOT target (bisected,
no closed form), and the TTFT decode terms; figures carry `ITLBatchTerm`. A
stated intercept, a line lifted to its floor (`SwitchITLLineAtFloor`) and a
speculating vLLM variant are not priced with it: the residuals were not read
against those lines. The rows' batch is per engine rank as each row read its
ranks, and the term is priced over the same ranks.

On the Qwen3-32B recordings the term is real but one shape cannot identify
it. The warm-up alone fits 0.003 ms per sequence and removes 0.4% of the
error; the 1k-prompt A-off phase alone 0.006 ms past 124 (3.2%). Together the
warm-up's fill line reads the A-off rows 7-9% low past 150 sequences, and a
joint fit gives `n_roof` 120 per rank and 0.034 ms per sequence, removing 59%
of the error. The engine's mean ITL rises smoothly from 14 to 31 ms over 46
to 256 running sequences there; the step from 15 to 29 ms the router's TPOT
shows is its histogram's 25 ms bucket edge, not the engine. Since a fleet's
recording rarely holds two shapes, the switch stays off.
`whatif.CheckLine` still prices its rows on the line alone, and a bootstrap
resample whose `B` is too low for the term fitted on the point line is read
on the line alone (`BatchTerm.UsableWith`). A refused fit's reason
(`BatchFit.Why`) is not shown in any output. The slope is read on the
batch with its fill-linear part removed, since the line's slope already
holds that part, and the gain gate is on the model as priced, the line
plus the term with no offset, against the line alone. On rows whose own
line already took part of the term into its slope, the slope comes back
right (a synthetic two-shape fit reads 0.034 ms at roof 120 where the raw
hinge read 0.015 ms at roof 48 and passed the old gate), but priced on that
line the term removes little of its error and the gate refuses it: pricing it
would need the line refitted with the term, which this does not do.

### ITL per accepted token (speculative decoding)

vLLM observes `inter_token_latency` once per request per engine step, however
many tokens the step emitted. With speculative decoding or MTP a step emits
`1 + E` tokens, `E` the accepted draft tokens, so `AvgITL` is the step time and
a line fitted from it prices the token rate `1 + E` times low (1.5-3x on
typical acceptance; issue ev-shindin/llm-scaling-manager#274). SGLang divides each step's interval by the
tokens it emitted, so its ITL is already per token.

The collector reads `E` over the ITL's own window, per pod
(`registration.QuerySpecAcceptedPerStep`):

```
E = rate(vllm:spec_decode_num_accepted_tokens_total[1m])
  / rate(vllm:inter_token_latency_seconds_count[1m])
```

into `ReplicaMetrics.SpecAcceptedPerStep`, with `SpecAcceptedPerStepKnown`
set only for a present, finite, non-negative value. The denominator is the ITL
count, not `vllm:spec_decode_num_drafts_total`: a step that proposed no draft
(an n-gram drafter with no match) is an ITL observation and no draft.

Before the window takes a row, `fitLines` reads the variant's rows through
`domain.ReplicaMetrics.ITLPerToken` (`itl_per_token.go`), with
`capacity.EngineParams.SpeculatesPerStep()` (vLLM with `--speculative-config`):

| counter | flags speculate | the row the window reads |
| --- | --- | --- |
| known, at most `num_speculative_tokens` | either | `AvgITL / (1 + E)` |
| known, above `num_speculative_tokens` | yes | withheld (`ITLOverMax`): no step accepts more drafts than it proposed |
| missing | yes | withheld (`ITLNoCounter`): a missing counter is not "no speculation" |
| missing | no | as read: one token a step |

`num_speculative_tokens` is read from `--speculative-config` as one JSON
object or in the dotted `--speculative-config.num_speculative_tokens`
spelling (`EngineParams.SpeculativeTokens`); unstated, no bound applies. An
over-read `E` over-states the token rate, the direction that under-orders,
which is why a count above it is withheld rather than clamped. On an SGLang
engine (`domain.ITLStep.PerToken`) every row is read as it is.

The bound and its rounding allowance are one rule, `domain.AcceptedOverMax`
(`domain.AcceptedRoundingAllowance`). A count within the allowance is read as
read, not held at `num_speculative_tokens`.

The v2 TPOT model's decode cycle (`whatif.DecodeCycleAcceptedAtMost`) and the
planner's line rows (`itl.RowSequences`) read `E` by the same rule
under `spec-accepted-at-most-k`. They read `E` as read
(`domain.ReplicaMetrics.AcceptedPerStep` at 0), not held at k as the step
budget holds it. Over `num_speculative_tokens` by more than the allowance,
the row gives no token time, and its sequence count falls back to the running
gauge. The switch is on in the planner (`learnreplay.PlannerSwitches`) and off
from the slo analyzer's constructor, where such a row is still read as it is.
These two and the ITL line are the readers of the rule. The planner's TTFT
decode term reads a speculating row's count on its own
(`prefill/decode_term.go`), outside it.

A withheld reading counts as `noITL` in `itl-window`, which an idle replica
reads too, so `noteITLWithheld` logs `itl-withheld` with the reason once when
a variant's readings start being withheld or the reasons change (the
over-bound line carries the count read and `num_speculative_tokens`), and
`itl-withheld-ended` once a cycle keeps a positive reading and withholds none
(`itlWithheldLogged`, per window key, aged with the variant). A cycle with no
evidence either way -- idle, scaled to zero, or its rows not read during a
rollout -- changes nothing, so a load that comes and goes logs nothing new.
Once per change, within the default-verbosity budget (ev-shindin/llm-scaling-manager#303).

A bound a rounding error under the count read (1e-6 relative) is not a count
over it. An idle data-parallel rank (empty ITL, 0/0 count) does not make its
pod's count unknown.

A pod of several engine instances (external data-parallel load balancing)
merges `E` weighted by each instance's steps, `GenerationTokenRate / (1 + E)`;
ranks behind one API server are summed exactly in PromQL.

`E` counts drafts accepted, not tokens emitted: a draft accepted and then cut
by a stop string or `max_tokens` counts and is never sent. On very short
outputs (a P/D handoff) that over-states `E` slightly. It is a known limit,
small next to the step-time error it replaces.

SGLang's flags never speculate per step. The window, the baseline, the held
slope and the shared line are then per token. Their unit differs from a step
time only on a vLLM engine that speculates, so only there is it recorded: the
learned-state snapshot names such a variant in `itlPerToken` and such a line in
`itlLinesPerToken`. A speculating variant's entries in the other unit are not
installed (`RestoredVariant.ITLOtherUnit`, logged `itlOtherUnit`), and a line
in the other unit is not lent to a speculating borrower (`borrowLine`). A
snapshot from before the field marks nothing, so it reads as step time: on
the first restart after the upgrade a speculating variant fits its ITL line
again. Other engines and other fields restore as before; the export keeps a
non-speculating variant's pending entries for the same reason the install
does (`itlUnitsDiffer`). The mark is per variant and taken from the flags it
runs now, while a put-aside baseline belongs to the arguments it was learned
under: a step-time stash of speculating arguments, restored for a variant
that no longer speculates, comes back unmarked if it returns to them. That
errs safe (a baseline too high over-provisions) and ages out.

The switch is `SwitchITLPerToken` (`itl-per-accepted-token`), on in
production. Off, the line is fitted from the step time, as before. No
committed golden speculates, so it moves none; `heldBy` in
`learnreplay/switch_runs_test.go` names the unit tests that fail with it off,
and the property case `known-truth/itl/speculative-accepted-tokens` fails on
its stub mutant on 20 of 20 seeds.

The throughput and slo analyzers keep the step time: each fits its own line
from `AvgITL`, so on a speculating fleet their figures are still low by
`1 + E`.

The window and the fit's rules live in `itl.Tracker`, which the slo analyzer
uses too ([the slo analyzer](slo-analyzer.md#itltracker)). A full fit needs
evidence:

| constant | value | why |
| --- | --- | --- |
| `DefaultMinSamples` | 10 | a line through noise is not a line |
| `DefaultMinKSpread` | 0.30 | samples clustered at one `k` fix an intercept, not a slope |
| `DefaultWindowMaxSize` | 20 | |
| `DefaultObservationMaxAge` | 30m | |
| `DefaultMinObservableK` | 0.15 | below this the engine is not batching |
| `DefaultMaxObservableK` | 0.80 | above it, preemption makes ITL non-linear; a replica at its sequence cap is still read (below) |
| `DefaultSteadyFor` | 2m | a replica's `k` must have held still this long |
| `DefaultMaxKDrift` | 0.10 | how far it may have moved and still count as still |
| `DefaultSteadyCarry` | 5m | how long a steady reading may outlive the main window's oldest |
| `DefaultSteadyWindowMaxSize` | 40 | steady readings kept per key |

The full fit, and so the remembered `B`, uses **steady** readings only: a
replica whose `k` stayed within `DefaultMaxKDrift` over the last
`DefaultSteadyFor`, and that has served at least that long if it joined after
the key was first observed. `k` is instantaneous and ITL is a `rate[1m]` mean,
so across a step in load the two describe different moments; in a balanced
fleet that step is the only spread a window ever holds. Before this gate, two
identical models in two namespaces remembered `B` = 4.5 ms and 14.8 ms from
whichever transient each window caught, and priced the same replica at 5.3 and
7.7 requests/s (issue ev-shindin/llm-scaling-manager#270). `itl-window` reports `unsteady` and `steadyHeld`.

The pinned fit, which prices a balanced fleet, takes the steady readings too
whenever there are at least `DefaultMinSamples` of them, and every reading only
below that, so a fleet that has not settled still gets a line. Taking every
reading, it took each load step whole: on the issue ev-shindin/llm-scaling-manager#270 rerun `A` went from
0.077 to 0.207 on the cycle the load stepped, and the derived mu fell from 6.4
to 2.65 requests/s for two and a half minutes.

`itl.Admission.HoldsSteadySlope` (`saturation.SwitchITLHoldSteadySlope`) is
a planner-only switch, off in the controller and, for now, in the capacity
planner's replay too: with it on, the planner predicts less decode KV fill
than the pods held, and reads TTFT and TPOT low (see the floor lift below).
With it, a key whose last `A` was fitted on steady readings then holds it
instead of refitting on every reading. After a load stops, the window's last readings are the
ramp-down's: each minute's ITL still covers the load that stopped while its
mean fill falls, so they read a steep slope. On the public staircase they
raised `A` from 31 to 42 ms per unit of fill once the plateau's steady
readings had aged out, and the decode knee read about 25% low (issue #266).
The hold ends at `SlopeHoldFor` or a change of engine arguments, like any
held slope, and a fleet whose load keeps moving keeps its last steady `A`
until then.

The line the hold keeps has the `B` of the key's last full fit, and a full
fit over a narrow spread of fill pivots about its readings' mean: `B` moves
with the fit's slope. On the public staircase's warm-up, as the readings of
the climb to the 8k-prompt plateau aged out of the window and the rest sat
at fills of 0.66 to 0.70, the full fit's `B` fell from 2.39 ms to 1.13 ms in
six cycles (90 s) while `A` rose from 28.8 to 30.7 ms per unit of fill; the
next fit's `B` was negative and was not kept, so 1.13 ms stayed the key's.
The engines read 1.75 ms at a fill of 0.0006 to 0.0011. The planner's
decode fill at a rate is `lambda*OL*B / (C/KVreq - lambda*OL*A)`
(`whatif.Decode.fillAtReplicaRate`), proportional to `B`, so at 33.5 r/s,
the B-off phase's top rate (`at-replicas --load 33.5r/s`) it predicted a fill
of 0.13 and a mean TPOT of 5.3 ms where the pods held 0.18 (`KvUsageMean`,
the fill the line is fitted on; the 0.26 quoted in issue
llm-d-incubation/llm-d-scaling-manager#274 was `KvCacheUsage`) at a mean ITL
of 7.6 ms.

`saturation.SwitchITLLineAtFloor`, also planner-only and off, lifts the
line the planner's replay learned to the floor it read below the band
(`whatif.LiftToFloor`, applied in `learnreplay.StatesFrom` after the refit):
where the line reads under the floor at the floor's fill, `B` rises until it
passes through it, and `A` is kept, on a P/D decode role only. This is not
[B from the floor below the band](#b-from-the-floor-below-the-band-issue-169-item-1):
that sets `B` only on a pinned fit and ends at a learned `B`, and here the
`B` was learned, by the full fit that pivoted. The analyzer accepts the
switch and does not read it. With the hold and the lift on, the planner's
mean TPOT on the staircase's B phases (8000/200, Poisson arrivals) comes
within 13% of measured (0.87 to 0.93), where the hold alone read 0.57 to 0.61
on the first run and neither read 1.22 to 1.49, with up to 9 steps refused
as saturated. On the bursty C phases and the second warm-up's B-onset phase
it reads 0.79 to 0.84, and on the 1k-prompt, 1000-output A phases 1.23 to
1.45, the safe side. Both stay out of `learnreplay.PlannerSwitches` while the
p90 TTFT on the B-off and B-on phases reads 15% to 23% under; the lift alone,
on the steeper line the hold replaces, reads TPOT higher still (1.84 to
2.06).

**Why the fill reads low under the hold, and what is left on the A phases
(#274).** The pods' fill is Little's law to within 5% on every step of the staircase:
running requests equal rate x OL x mean ITL, and each holds about 8450 tokens
(8000/200) or 1570 (1000/1000) of the 1.16M a decode pod has. So the KV per
request and the requests in flight are right, and the gap is the line. The
fill is the fixed point `k = x·B / (1 - x·A)`, `x = lambda·OL·KVreq/C`, and
at the B-off phase's top rate `x·A` is about 0.75: an error in `B` reaches
the fill four times over. The held `B`, 1.13 ms where the warm-up's own
readings put it at 1.7 to 1.8 ms, reads ITL 10% under at the fill the pods
held and the fill 32% under. Backtested against the decode pods'
`KvUsageMean` over each step's window, the predicted fill reads 0.55 to
0.62 of it on the first run's B and C phases with the hold alone, and 0.84
to 0.95 with the lift (Qwen3-32B: 0.95 to 0.96).

On the 1000/1000 A phases the lift reads the fill 1.57 times over. Two
inputs of the backtest, not the line, do most of that. The warm-up ends on a
few minutes of 8 to 26-token outputs whose histograms read an output spread
`D` of 1.26 (`SwitchKVPerRequestOutputDispersion`), and the backtest priced
every step at it, though it prices each step's own lengths: on 1000-token
outputs that is 11% more KV per request than the A phases' pods held.
`saturation.SwitchBacktestStepOutputDispersion`, planner-only (off from the
constructor, on in `learnreplay.PlannerSwitches`), prices each step at the
`D` its own decode rows read
(`whatifapi.Knobs.OutputDispersion`, read from the series'
`OutputTokensSquared`); with it the A phases read 1.26 (1.21 on the second
warm-up), and no figure reads newly under what was measured with it alone.
The rest is the backtest's 5% grid on the step's lengths (1000 is priced as
1021, `shapeKnob`), worth another 10% of fill there, and a lifted line 4%
over the A phases' ITL at their fill.

The planner prices a decode request it is asked about at another shape (a
backtest step's lengths, or `--assume-input-tokens`) at the resident KV
reading (`learnreplay.ResidentKV`) times the asked context over the measured
one, so the engine's KV beyond the context is kept as a factor. The reading is
taken on rows in the ITL band only. `saturation.SwitchKVResidentOwnContext`,
planner-only (off from the constructor, on in `learnreplay.PlannerSwitches`),
reads that factor against the context of the same rows
(`ResidentKV.Overhead`, each row at its short-window lengths where it read
them, `fleet.ResidentLengths`), not the window's shape over every row. On a
fleet whose shapes alternate, only one shape may reach the band. On an MTP
recording, the parent priced a factor of 2.97 that no engine holds into every
step. The switch acts on a variant whose engine flags state
`num_speculative_tokens` only (issue
llm-d-incubation/llm-d-scaling-manager#555), the class it was found and scored
on; every other variant keeps the window's factor.

Three more planner-only switches, all off, price the decode side; the analyzer
accepts them and does not read them. `saturation.SwitchDecodeBurstFill`
(issue llm-d-incubation/llm-d-scaling-manager#291) reads a decode's TPOT at
the fill a request sees beside clustered arrivals: with a stated
`--arrival-cv2` above 1, `whatif.Decode.ArrivalCV2` adds
`(Ca² - 1)/N_d` sequences to the fill each step runs at (`burstFill`,
`seenFill`), and Little's law reads the replica's own fill at those longer
steps; at Poisson it moves nothing. TTFT's first decode step and the
below-band and extrapolated-fill flags are read at that fill too
(`whatif.Decode.SeenFill`). It stays off because, with all four decode
switches on, other figures still read under what was measured.
`saturation.SwitchDecodeResidencePull` (issue
llm-d-incubation/llm-d-scaling-manager#301) holds a request's KV on the
decode pod from the KV pull, not from its first token:
`whatif.Decode.HeldBefore` is the decode engine's TTFT at the prompt priced
(`learnreplay.VariantState.DecodeTTFT.EngineTTFT`), and the residence is
`HeldBefore + (OL - 1) * ITL(k)`, since that TTFT ends at the first output
token. A TTFT read with requests waiting on decode capacity is not used
(a waiting request holds no KV), nor is an unread one, nor one from a window
whose decode backlog is unread (`DecodeTTFT.BacklogUnread`, always set on an
engine without `num_requests_waiting_by_reason`, so there the switch prices no
residence); the figures are then flagged `ResidenceUnread`. It should go on
only together with the hold and the lift (nothing enforces it).
`saturation.SwitchTPOTRatioCensored` (issue
llm-d-incubation/llm-d-scaling-manager#279) reads `R_q` by a pooled
interval-censored lognormal fit of the bucket counts
(`whatif.TPOTRatioCensored`), never above the upper-edge reading; it stays
off because on the Qwen3-32B recordings it reads the p90 TPOT under the
measured p90 interpolated in its bucket.

`saturation.SwitchMoEBusiestRank` (`moe-dp-busiest-rank`, issue
llm-d-incubation/llm-d-scaling-manager#312) is planner-only, off, and
replay-only: no CLI flag or API field sets it, and it is not in
`learnreplay.PlannerSwitches`. vLLM runs the data-parallel ranks of a MoE
engine in lockstep, with or without expert parallelism, so a pod steps at its
busiest rank, while its balancer evens out request counts, not KV. On, for a
vLLM variant whose MoE class (`capacity.EngineParams.MoEClass`, issue
llm-d-incubation/llm-d-scaling-manager#503) is `moe-tensor-parallel` or
`moe-expert-parallel`, over more than one local data-parallel rank
(`SaturationAnalyzer.BusiestRankFillFor`), `fitLines` hands the ITL tracker
its rows with each fill carried to the busiest rank (`busiestRankRows`, the
fill times `domain.ReplicaMetrics.BusiestRankFillRatio`, at most 1), so the
line and the band are that rank's. The tracker itself is unchanged. The replay does the same for its rows and its TPOT fill
(`learnreplay.fillForITL`), and keeps the median busiest/mean ratio of the
rows whose busiest rank fills the band's bottom or more
(`VariantState.BusiestRankRatio`): the ratio is read on a loaded pod's peak
on purpose, since an idle pod's spread is not the one it runs at the band's
top. The planner prices the variant's capacity over that ratio
(`busiestRankCapacity` in `cmd/capacity-planner`), and names the flag
`BusiestRankFill` with the ratio in its text, its assumed inputs and the
capacity's source. Limits: the ratio is of one-minute peaks per rank, a lower
bound on the instantaneous busiest/mean ratio where the hottest rank changes
inside the minute, so the price stays optimistic by the difference;
`whatif.CheckLine` prices every row at the median ratio, not the row's own;
and the analyzer's derived mu (`whatif.DeriveMuAtCap`) still takes the whole
capacity with the busiest-rank line. The evidence is synthetic: no
committed recording runs data parallelism.

A saturated fleet has few steady readings: `k` swings between above the band
and its dips into it by more than `DefaultMaxKDrift`, and on a two-namespace
run the steady readings numbered 0 on almost every cycle. So the pinned fit
takes every reading, and a replica's first readings after it starts serving (a
pod that joined, or one the load came back to) sit many times above the line.
Three such readings of sixteen, at about 0.46 of `k` and 435 to 496 ms, moved
least squares' `A` from 0.101 to 0.170, and the derived mu read 3.1 to 4.2
requests/s against the 6.1 to 6.2 each replica served, for a whole
twenty-minute phase.

Those readings are left out by the replica's state, not by their value: a
reading taken while its replica is inside its settle (it joined, or the load
came back to it, less than `DefaultSteadyFor` ago) is marked when it is taken,
and the pinned fit skips it. When fewer than `DefaultMinSettledSamples` (3)
readings are left, the key's last `A` holds (`itl-fit` logs `slopeHeld`), and a
key with no `A` yet gets no line. `itl-window` reports the marked readings as
`settling`.

#### Set, clear and dwell

Every threshold that switches a source states three values, the safe side and
what a restart does ([3.5](../proposals/analyzer-learner.md#35-hysteresis)).
Add a row when you add such a threshold.

| threshold | set | clear | dwell | safe side | after a restart |
| --- | --- | --- | --- | --- | --- |
| ITL tier: full fit or pinned fit (`itl/tier_latch.go`, on the saturation, slo and throughput lines) | 10 steady readings, spread 0.30 of `k` | under 8 steady readings or spread 0.18, or a pinned fit pricing 3 % more | 10 min after the last change, unless the new line prices 3 % more replicas | the line that prices more replicas, from either tier, judged by what the line sustains where the analyzer prices it | the latch is not kept: a key with a restored slope stands at the pinned fit |
| Mu's weighing: a sample of the readers alone, or counting the replicas they did not read (`saturation/mu_slow_pod.go`, `muChoice.weighs`) | the readers' rate over the unread replicas', averaged over 5 min, under `siblingMuTolerance` (0.80); once the key has cleared, the 10 min average under 0.80 as well | that average over 10 min at 0.90 or over (the tolerance plus 0.10, never past 1), or no unread replica (at once) | 10 min after a set, on the clear only; none for a set made on under 5 min of readings, which clears on its own 5 min mean at 0.90; a set is never held | neither source is the safe side alone: the readers alone are the lower mu, but a slow replica read alone seals the fleet over need (3.4), so the set is kept fast and the clear slow | the latch is not kept: a key starts not weighing, and its first reading under 0.80 sets it |
| Mu's stale latch: measured or derived mu (`measuredYield`, `muChoice`) | the ratio of measured to derived mu, smoothed over `MuLatchRatioSmoothing` (3 min), past `muChoice.maxRatio` (2.0), or one cycle's own ratio at or past `MuLatchRawSetFactor` times it (2.8x); under 1/2.0, smoothed only, once stale for `lowHoldFor` | the smoothed ratio back within `muChoice.returnRatio` (1.6) | none: the smoothing is the delay. A stale ratio stepping from 1x to 2.8x or more sets on the step, to 2.5x on the 14th cycle at 15 s, to 2.2x on the 22nd | the lower figure: latched over the derived one, unlatched under it | the latch is not kept, and restores to the safe side (`SwitchMuLatchRestoresSafe`); the smoothed ratio starts over with a restored, brought-back or new window |

**Price.** A line's price is sequences over ITL at the fill the analyzer reads
(`Admission.PricedRate`). At a fixed fill that is the ITL there. With a TPOT
target the fill is the line's own, lowered by the batch cap, and it often clamps
to the band's top for both lines: the ITL there is what tells them apart.

**Resting.** Between the clear and set values the full fit prices its own key's
line and teaches nothing: it writes neither `B` nor the held slope, and it is not
published, so the prior on `B`, a sibling's borrow, the shape points and the
snapshot all stay on the last fit at the set values. It stays only while
the pinned fit, through a `B` learned at the set values, does not price 3 % more.
So a resting line prices at most 3 % under the pinned fit.

**Evidence.** The latch goes back to the pinned tier when the steady window
empties, when the key goes past `DefaultSteadyCarry` without a steady reading,
and on `ClearWindow`, `ForgetSlope`, `ForgetSlopes` and `ForgetBaselines`.

**Noise.** "At most one reversal per excursion" (analyzer-learner.md 2.6) does not
hold near the set value, by choice: pricing safety over flip count. On synthetic
rate[1m] noise the tier changes a median of 7 to 9 times in 4 h at spread 0.26,
against 38 to 44 with the bare gate. The test bound is 16 on flat paths at spreads
0.26 to 0.30, 4 at 0.32 and 6 on a two-crossing ramp. Those changes are the resting
rule leaving for the safe side and the spread setting again. Dropping the rule
would give one change, and more cycles under the truth
([3.5](../proposals/analyzer-learner.md#the-itl-tier-as-built-ev-shindinllm-scaling-manager495)). A load step
collapses the spread past any clear value, so the dwell does that work. The 3 % and
the 10 min have not been checked on a large fleet.

**While the dwell refuses a change** the log says `tierHeld`: `itl-fit` on the
saturation line, `slo-variant` (at `-v=3`) on the slo line, and the
`throughput analyzer: ITL line` summary on the throughput line, which logs only
when the line goes silent or comes back. Leaving the full fit holds the key's last
slope (`slopeHeld`), and entering it stays on the pinned fit; the capacity planner
reads both as `held` and flags `HeldLine`. A key's first full fit does not wait:
until then, only it can replace the default `B`. A key that has had one waits even
if its `B` came out at or under zero and was not kept. Once the dwell ends a new
line may price less than the one it replaces by more than 3 %, as it could before.

`SwitchITLTierHysteresis`, one per analyzer, turns the latch off for a replay.

**The weighing's band.** One crossing of `siblingMuTolerance` switched the
sample's source 3 to 11 times at 4 % noise, each switch moving the sample
about 11 %. Per-replica rates read 9 % to 19 % apart from one scrape to the
next on E1, so the band judges a 5 min average to set and a 10 min average to
clear, not one reading. A key's first readings are all its window holds, so
its first set is on its first reading. Such a set is provisional: no dwell
holds it, and it clears as soon as its own 5 min mean reaches 0.90, so a
first reading in a noise trough weighs for minutes, not 10. A NaN reading
makes the mean NaN: the key does not set, and a weighing key lets go at its
next clear test, both on the side that orders more. The cost is reaction time: a slow
replica in a settled fleet is weighed once the 5 min average crosses 0.80,
1.4 min after a step to 0.3 and 2.2 min after one to 0.55, where the bare
tolerance took the next sample. Longer set windows seal the closed-loop probe:
at 10 min a slow replica at 0.3 appearing at 20 min took the fleet to 56
against a need of 18. A recovered replica stops being weighed after at least
10 min. A key that has cleared sets again only once the 10 min average, the
one it cleared on, is under 0.80 as well as the 5 min one (issue #60): at 15 %
noise and a per-cycle lag-one of 0.75 the 5 min average of a recovered
replica at 0.95 dipped under 0.80 and set it again mid-recovery on 3 of 20
seeds. That re-set is the slower one: 2.9 min after a step from 1 to 0.3, 4.4
to 0.55, 8 to 0.75, on the cost side; a key's first set is not delayed. On 20
seeds of one crossing (`TestWeighingBand_OneChangePerExcursion`) the source
changes once at 4 % (phi 0.9), 10 % and 15 % (phi 0.3 and 0.75);
at 10 % to 15 % a key whose first reading falls in a noise trough sets and
clears once at its start. `SwitchMuWeighingBand` turns the band off for a
replay.

#### One-sided at the cap (issue ev-shindin/llm-scaling-manager#467)

A replica at its stated cap reads above `itl.DefaultKSat`. While the key has
no learned B the pinned fit pins `DefaultBaselineSec`, and through such
readings it prices under the true line by `(B0 - B)(1 - k/k_cap)` at a fill
`k`. Under `SwitchITLOneSidedAtCap` (`saturation-itl-one-sided-at-cap`,
`itl_one_sided.go`) the admission sets `itl.Admission.OneSidedAboveKSat`, as
the throughput line does, with `OneSidedAt` the line's pricing k
(`pricingK`) and `BPrior` the prior on B (`itlBPrior`).

- **Scope.** `itlBPrior` reads only the variant's physics: the tracker's
  keys in `itl.PriorScope` (the same model, accelerator and GPU count, the
  same engine arguments in `itlArgs`, the same role this cycle; another
  namespace is out of scope, since its role is unknown here), and the line
  published for the variant's own physics key (`itlPhysicsKey`, shared only
  with `enableLearnedStateReuse`).
- **Floor.** `itl.BPrior` is `max(itl.DefaultBPrior, largest learned B in
  scope)`: a learned B only raises the prior, never lowers it under 30 ms.
- **Cap.** `itl.priorCap` caps the prior at the least ITL of any reading in
  the variant's own window, at any k: every reading is at least B.
- **Anchor.** `itl.priorLine` passes the prior's line through the mean
  `(kbar, ITLbar)` of the window's readings at k >= kSat that sit at or past
  the fill the line is priced at (`Admission.priceAnchor`: `OneSidedAt`, or
  the fill where the default-B fit meets `OneSidedTarget`), when there are
  three; else the three of highest k. `A = (ITLbar - b)/kbar`, never negative
  since the cap puts `b` under every ITL. On readings without noise the
  error at a fill k is `(b - B)(1 - k/kbar)`: over the truth for `k <= kbar`
  while `B <= b`, under it past `kbar`, which is why the anchor sits at or
  past the priced fill. When even the anchor's `kbar` is under it,
  `Reading.PriorBeyondReadings` is set (logged `priorBeyondReadings`) and
  the bound does not hold. A mean rather than the least reading: its noise
  falls by sqrt(n), and the least reading's selection bias is gone.
- **Line returned.** With a prior set, `oneSidedLine` always returns the
  line through the default B at the held A, whether or not the admission
  names its price: the prior's line can be flat (one reading, or the cap's
  ITL at every reading), which `PriceTPOT` and `ValidModel` refuse.
- **Not lent.** A line with `PinnedAtBPrior` is not published to
  `itlLines` (`analyze.go`): it carries this variant's at-cap readings and
  pricing k, so siblings borrow nothing from it while it is.

The tracker compares that line with the fit through the default B at the
pricing k, and when it is higher returns the line through the default B that
prices the same there (`oneSidedLine`): A above zero, B the pin, so
`DeriveMuAtCap`, `ValidModel` and line sharing read it as any pinned fit. The
held A is that line's A, so a hold prices the same. `itl-fit` logs
`pinnedAtBPrior`. The throughput line sets no prior and keeps 4b-3's line
through the least ITL (`atLeastITLLine`).

The slo line sets the same flag and prior under its own switch
(`slo-itl-one-sided-at-cap`, `slo/one_sided.go`), scoped the same way on its
own tracker and `args`, with `itl.Admission.OneSidedTarget`, the TPOT target:
each line is judged at the fill where it meets the target (`pricedFill`,
`PriceTPOT`'s clamp), and the lower fill wins.

The what-if bands rerun the same choice: `itl.Refit` takes the admission's
one-sided fields, `whatif.Refit.OneSided` carries them, and
`learnreplay.VariantState.refit` passes the admission the analyzer last
priced the key with (`SaturationAnalyzer.ITLOneSided`, kept per key in
`itlOneSidedLast` with whether the line was raised, and evicted with its
variant in `EvictStaleHistory`) for a line recorded as raised
(`PinnedAtBPrior`). The scope is built by `itl.NewPriorScope`, which reads
each analyzer's arguments map lazily, under its own lock.

#### B from the floor below the band (issue #169, item 1)

A key learns B only from a full fit. Many never make one: on the e1 and
staircase recordings nearly every published line is pinned at the 6 ms
default. Under `SwitchITLBaselineFromFloor`
(`saturation-itl-baseline-from-floor`, on from the constructor, a replay
turns it off; `itl_baseline_floor.go`) the admission sets
`itl.Admission.BaselineFromFloor`:

- **Readings.** The tracker keeps each key's steady readings below the band
  (`k < MinK`, the replica past its settle and its fill still), the latest
  `itl.BelowBandWindow` of them, for `itl.DefaultObservationMaxAge` (30 min):
  the horizon of the readings the floor is paired with. A rollout or a shape
  move clears them with the window, a sweep or a forget with the key, and a
  reading at or above the band's bottom now is not read. A decode variant's
  window is kept through a change of the model's request shape; its floor is
  not: it is dropped on every cycle of the change (`floorOnShapeChange`,
  the model's shape tracker, `shapeChangedWithin`), and read again from the
  new shape's readings after it.
- **Floor.** `itl.BelowBandFloor`, the 10th percentile by ITL once there are
  `itl.BelowBandMinReadings`. The capacity planner reads the same floor
  (`whatif.BelowBand.LeastITL`). Every floor is per generated token, as the
  line is: the tracker reads rows already divided by `ITLPerToken`, and the
  planner's and the slo analyzer's keeper (`itl.BelowBandKeeper.Note`)
  divides a speculating engine's row by 1 + the drafts it accepted, and
  withholds one with no counter, and, where `SwitchSpecAcceptedAtMostK` reads
  k (the planner; off in the controller), one with a counter over k.
- **Cap on a learned B.** Under `SwitchITLFloorCapsLearnedB`
  (`saturation-itl-floor-caps-learned-b`, off from the constructor and in the
  planner) a learned B above this cycle's floor is dropped and a full fit
  through it is not taken: the floor bounds B from above. Scored once on
  recorded folds under a pre-registration, it failed its rule and stays off.
  Before it is turned on: the tier latch is not re-set when the cap replaces
  a full fit, and `itl-fit` does not log `FloorCappedB`.
- **B.** The floor is read at its own fill: B is the intercept of the line
  through it and the mean of the pinned fit's readings (`floorIntercept`),
  which on a true line is its B. Pinned at the floor's ITL as if read at no
  fill, B would be high by `A x k_floor` and the line under the truth past
  its readings. The readings' mean must sit at twice the floor's fill or
  more (`floorMinGap`): there B errs by no more than the readings do; closer,
  a 0.4 ms error in their mean moved B by 2.8 ms.
- **Holds.** A held slope keeps the B it was fitted through (`heldSlope.pin`):
  a slope fitted through the default holds through the default though a
  floor is read since. The learned-state snapshot carries a floor slope's B
  (`SlopeSnapshot.FloorB`, absent otherwise, so a snapshot written with the
  switch off is as it was), and a restored slope holds with it.
- **Ends.** A learned B ends it; the one-sided rule is set against the pinned
  fit as against the default. With the switch on, `itl-fit` logs
  `pinnedAtFloor`, `floor` and `floorK`; off, the line is as it was.
- **The planner.** The capacity planner's replay turns it off
  (`learnreplay.PlannerSwitches`, the regression of #318): on, it priced 14
  backtest TPOT steps on seven recordings that it had refused as
  `PinnedDefaultB`, more than 20 % under what was measured (ttft-three-pods
  at 0.33-0.46 of measured), with no flag saying B was not measured.
  `--assume-itl-b floor` still prices such a line through the floor's B,
  flagged `AssumedITLB`. `TestPlannerSwitches_TheFloorBIsOffInThePlanner`
  holds it off.

`TestGoldens_ITLBaselineFromFloorReplicas` holds what it moves. On e1 the
floor pins 9.3-12.3 ms, and decode asks for one replica fewer on 18 of 762
cycles. On the staircases and three-pods it pins 0.4-3.8 ms, under the
default (b-on's own full fits learned 1.4-2.4 ms): mu falls 12-31 %,
and three-pods asks for one replica more on 31 of 203 cycles.

It is on from the constructor after a GPU check on a Qwen3-32B P/D fleet on
H200 (TP 2, prefill pinned at 2, decode between 1 and 3). Replayed with the
switch on, the decode line at 8 requests a second, with no full fit, was
pinned at B 10.55-10.96 ms (medians 10.67-10.92 ms); the clients' TPOT
10th percentile at 1 request a second was 11.4 ms, 4-6 % above the median
B, on two separate runs. The off arm's recording replayed with the switch
on gave the same B within 0.3 ms. Live,
decode asked for 2 replicas with the switch on and off at 8 requests a
second, at TPOT p90 16 ms both. A full fit, here only in overload, ends the
floor's B as before. The run had no `tpot` target, so it did not exercise the
TPOT bound on a floor-pinned line; its unit tests hold that.

The floor is read again each cycle from readings at most
`itl.DefaultObservationMaxAge` (30 min) old. A fleet held inside the band for
longer than that, with no replica below it, reads no floor. Without the next
switch its line went back to the default B until it next ran at low load (a
2026-11-21 probe: pinned at the floor to 29.0 min in the band, the default
from 29.2 min, the slope 40 % steeper), a step in decode capacity with no
change in load.

#### The floor's B held (issue #333)

Under `SwitchITLFloorBaselineHeld` (`saturation-itl-floor-baseline-held`, on
from the constructor, a replay turns it off; `itl_baseline_floor.go`) the
admission sets `itl.Admission.HoldsFloorBaseline`. A key with no learned B
that reads no floor B this cycle (no floor, or `floorIntercept` refused it)
is pinned through the B it last read from a floor (`Tracker.heldFloorB`):

- **Where it is kept.** On the key's held slope (`heldSlope.floorB`, with
  `floorBAt`, when it was read from a floor), which every pinned fit writes
  again with the B it pinned through. The learned-state snapshot carries it
  (`SlopeSnapshot.FloorB`, and `FloorBAt`, absent when unknown), and a
  restored slope brings it back with its stamp; a stamp past the clock skew
  comes back as unknown.
- **How it ages.** As learned figures do: it is swept and forgotten with
  the key, a slope is restored only within `BucketRetention` of its last
  fit, and the B is held for at most `Admission.SlopeHoldFor`
  (`BucketRetention`, 7 days by default) after it was read from a floor,
  so a request shape that drifts too slowly to count as a move is not
  held against for ever. A B of unknown age, from a snapshot written
  without the stamp, is held.
- **What ends it.** A newer floor's B replaces it, and a full fit's learned
  B replaces it. Evidence against it ends it:
  - a rollout or a shape move that drops the floor's readings
    (`clearWindowLocked`, `floorOnShapeChange`). The B was read under an
    engine or a shape the key no longer runs (`heldSlope.floorBGone`,
    exported as `SlopeSnapshot.FloorBGone`). An old shape's floor sets a B
    under the truth, which is why the floor itself is dropped there.
  - a floor read this cycle that sits under the held B, even one
    `floorIntercept` refused. A floor's ITL is an upper bound on B.
  - the pinned readings' 10th percentile by ITL under it, since no line
    through B passes readings below it. One noisy reading does not end it.
  - a slope fitted under other engine arguments (`Admission.mayHold`'s
    rule).

  The pinned line is then on the default B, as before. A slope already held
  (too few settled readings) still pairs its A with the B it was fitted
  through (`heldSlope.pin`), as before this switch.
- **The planner.** The capacity planner's replay turns it off
  (`learnreplay.PlannerSwitches`): held, it priced decode on hours of the
  staircase-b-off and three-pods recordings that the planner refuses as `PinnedDefaultB`,
  and no check yet says those figures do not read under what was measured.
- **Log.** With the switch on, a floor-pinned `itl-fit` also logs
  `floorBHeld` (this cycle read no floor) and `floorBAge` (how long ago the
  B was read from a floor, `-1s` when unknown); off, the line is as it was.

`TestITLFloorBaselineHeld_AnalyzeHoldsTheFloorThroughAnHourInTheBand` runs a
decode fleet through `Analyze` for an hour in the band after a stretch below
it: B, the slope and the service rate are flat on all 240 cycles; with the
switch off B steps from 1.6 ms to the 6 ms default at 30 min, the slope
falls 43 % and the service rate rises 26 % (on this line, under the default,
the step asks for fewer replicas; on a line over it, as on the GPU check's
fleet, it asks for more).

`TestGoldens_ITLFloorBaselineHeldReplicas` holds what it moves against the
floor alone. e1, e1-tuned and pd-restart do not move. The staircases hold the
floor's B on 64, 23 and 49 cycles where it went back to the default, and ask
for no replica more or fewer. Three-pods does not move: every cycle it would
hold is in a shape change, which ends the hold (before that rule, it held
43 cycles and asked one replica more on 5). No cycle of any fixture asks for
fewer. Replayed on the live recordings of two GPU runs (fourteen
recordings, every arm), it moves no decode ask on any cycle. On two arms the
line went back to the default B mid-run for about 12 minutes (9.8 ms to
6.0 ms, then 11.7 ms), where the readings' mean fill came under twice the
floor's and `floorIntercept` refused it; held, it keeps 9.8 ms there.

#### When a replica's settle starts (learner PR 4a)

The settle is read from the engine's settle tracker (`internal/signals/settle`,
the view k2 reads), through `itl.Admission.Settle` (`itl_settle.go`;
`internal/signals/itl/settle.go`). A replica's settle starts at the latest of:
the tracker's settle (`settle.Replica.Since`: it joined, came back past the
absence tolerance, its Ready time changed under the same Pod name, it was lent
or rolled out), the last return of load after at least `idleRows` idle rows
(`ReturnedAfter`; idle on positive evidence, `settle.Row.Activity`), and its
first Ready row after one that was not (`settlerow.ReadyAgain`). The key
stamps the cycle it first read a start (`replicaTrace.settleSeen`) and the
settle runs `steadyFor` from there, on the analyzer's clock. It takes a start
only when it is later than the one it holds: the tracker keeps rows for 5 min
and its last eight returns, and a start that falls back when one of them ages
out is no event.

A start the key first read on its own first `Observe` is a controller restart
or a key made anew (a forget, new engine arguments). With
`Admission.WaitsAfterRestart` it is a settle that runs from the tracker's
start, so after a controller restart every replica waits `steadyFor` (a
restored sighting's start is the old one, so it does not) and a key
made anew does not make long-settled replicas wait. Without it, as before 4a,
such a replica is settled. With the key's own trace (the move off) it reads as
"every replica on the key's first cycle waits", a key made anew included; only
a replay runs that. An analyzer with no engine tracker (a unit test)
never waits: it stands for a controller that has watched the fleet.

`Admission.KeepsThroughMissingRow` keeps a replica's trace through a cycle it
is missing from; the tracker's absence tolerance decides when it is back as a
new sighting. `Admission.FiniteOnly` reads a reading's ITL from the presence
bits (`ITLState() == ITLFinite`), so a Pod with an Absent rank is refused.
`Admission.RestartUnderName` reads a new Ready time under the same name as a
restart, and `Admission.IdleOnEvidence` reads load returning from the
tracker's idle runs (idle on evidence); off, each falls back to the key's
own rule.

Each of the six is a replay switch, in both analyzers:
`itl-reads-the-settle-tracker`, `itl-restart-under-its-name-settles`,
`itl-idle-needs-evidence`, `itl-waits-after-controller-restart`,
`itl-keeps-the-settle-through-a-missing-row` and
`itl-reads-the-finite-pod-mean`, with an `slo-` prefix in the slo analyzer.
Off, each does what the line did before 4a. The line is a
learner on the shared rules too: a `learn.Report` per variant that fits a line
(`itl_learner.go`), `learner-write` at `--v=3` when A or B moves more than
`ITLWriteBand` (5 %) or the tier changes, and `learn.ITL` on `learn.Learners`,
so the forget-learned-state annotation reaches it by name. The line's `pods`
and its admission margins come from the reading: `itl.Observation` carries the
pod its row came from, `Observe` sets `itl.Reading.FitRows` and `FitPods` from
the readings the line was fitted from (none for a held slope), and
`Reading.WritePods(LearnerWriteMaxPods)` and `Reading.AdmissionMargins` give
the fields, so the saturation, throughput and slo lines log them alike. Nothing
fits from the pod.

The report's `LastAdmitted` is the newest reading the window holds, the fit
time of a held slope, or, for a key with neither, when its intercept B was
last admitted (`itl.Tracker.Report`). That stamp is the newest reading of the
full fit that set B (`Tracker.baselineAt`), not the cycle it ran, so a refit
from the readings the steady window carries does not make B younger. The
snapshot carries it beside B as `itlBaselineAdmittedAt`
(`LearnedState.ITLBaselineAdmittedAt`), and a restore installs it with B
(`RestoreBaselineAt`): a B restored alone reports when it was fitted, not 0.
`RecordLearnerReports` publishes a report only when it names a `PricingKey`, and
no line `Observe` prices reaches the stamp (both windows age out on
`DefaultObservationMaxAge`, so a priced line with an empty window rests on a
held slope), so the series does not show it today. `Report` reads the
intercept the key holds when it reports, not the reading's `BaselineStored`
from before the fit.
It goes wherever B goes: the sweep, a forget, `dropVariant`, the size trim (with
the variant's `seen` entry; a stamp left with no B is spare). A B with no
stamp is of unknown age and reports 0: one from a document written before the
field, one put back from `itlBaselineStash` (`SetBaseline`), or one whose stamp
was ahead of now past `maxClockSkew`. The learned-state store's digest leaves
the stamp out, as it does a slope's fit time. Replay switch
`itl-baseline-stamped` (`SwitchITLBaselineStamped`): off, nothing is exported
or installed.

The last `A` also holds when the window itself runs short: fewer than
`DefaultMinSamples` readings left after `DefaultObservationMaxAge`. A replica
below `analyzerTuning.itlBand.minObservableK` offers no reading, so a fleet that learned its line at
load and then served light load for half an hour used to lose the line, the
derived mu and the throughput floor with it, and was sized by KV occupancy
alone. At light load that reads far below the throughput share served: one H200
replica read 0.064 while serving 25% of its saturated rate (issue ev-shindin/llm-scaling-manager#284). The same
applies above the band, for a replica not at its sequence cap.

The hold is bounded. `itl.Admission.SlopeHoldFor` is the analyzer's
`BucketRetention` (the horizon `itlLines` ages a finished fit on), and
`Admission.Args` the variant's `windowArgs`: a slope older than the one or
fitted under other arguments is not held. `itlUnderArgs` also sweeps the key,
slope included, on an arguments change. `slopes` is not in the snapshot, so a
restart ends the hold too. A held line is the variant's own: it may order, and
a variant woken from zero inside the hold is priced from it on sight and can
settle a shape-change hold, as its fresh fit would have. It is **not**
republished to `itlLines`: `publishLine` stamps `learnedAt` with now, so a
held line republished every cycle would never age out and would overwrite a
sibling's fresh line on the same configuration. `itl-fit` logs `slopeHeld`
and `slopeAge`, `derived-mu` logs `lineHeld`.

A key
that never fitted, and has no sibling's line to borrow, still has no line;
`itl-line-none` says so each cycle (`derivedMu=false`), so `itl-window`'s
`offered: 0` beside `belowBand` reads as light load, not a broken window.

`FitPinnedB` then takes `A` as the `k`-weighted mean of the readings' own
slopes, `sum(ITL_i - B) / sum(k_i)`, with nothing trimmed. A trim by value
cannot tell a warm-up from a replica that is really slower, since both sit
above the line:

- The interquartile mean set aside one replica at slope 0.12 among four at
  0.08 entirely, pricing the fleet's capacity 8.5% high. It also let the
  warm-ups through once they carried more than a quarter of the weight: a
  fleet of three growing to six read `A` = 0.127, with mu about 20% low.
- The weighted median jumped from one group of slopes to the other as their
  weight crossed one half. A fleet serving two shapes side by side (0.08 and
  0.12, half each) had `A` swing 36% of its mean.

The mean blends a slow replica in at its weight, holds that two-shape fleet to
2%, and on the same fixture with three extra joiners reads 0.097. Replayed over
the two-namespace runs, the pinned `A` has a median of 0.097 and 0.101 for the
first run's two namespaces (worst 0.102) and 0.079 for the second.

`itl-window` counts every row under one reason (`offered`, `notReady`,
`noITL`, `noK`, `belowBand`, `aboveBand`), so they add up to `replicas`, and
reports `steadySpread` beside `minKSpread`, the other half of `ready`.

A reading above `DefaultMaxObservableK` is kept when its replica is at its
sequence cap (`itl.Admission.atSequenceCap`): `RunningRequests`
(`vllm:num_requests_running`) is exactly `max_num_seqs` times the replica's
ranks, `max_num_seqs` was read from the engine's flag
(`EngineParams.ExplicitMaxNumSeqs`; the parser's default of 256 is not vLLM
V1's 1024 on large cards), requests are waiting, and `PreemptionRate`
(`rate(vllm:num_preemptions_total[ITLWindow])`, the ITL mean's own window)
was read and is at most `analyzerTuning.itlBand.capMaxPreemptionRate` (default 0). The band
edges are the policy's `analyzerTuning.itlBand.minObservableK` and `analyzerTuning.itlBand.maxObservableK`
(`ScalingPolicy.ITLBand`); `Observe` takes them, the cap and the allowance as
one `itl.Admission`, built alike by both analyzers. `pricingK`, and the slo
analyzer's fill, clamp to the same band. Such a replica is not short of memory, so the reason for the band does
not apply to it. On one run a decode replica held 256 running and 768 waiting
at `k` 0.85-0.89 for 20 minutes while three siblings sat below 0.15, and no line
was ever fitted (issue ev-shindin/llm-scaling-manager#287). `itl-window` counts these readings as `capped`,
a part of `offered`, and logs the `batchCap` it judged them by (`--max-num-seqs`,
lowered by `--max-num-active-seqs`). An unknown
cap or preemption rate (SGLang publishes no preemption counter) keeps the band
closed.

The steady readings are kept apart from the main window, and outlive its oldest
reading by up to `DefaultSteadyCarry`. A load step is what gives a balanced
fleet its spread, and it fills the 20-reading main window with unsteady
readings: every replica is held out for `DefaultSteadyFor`, so N replicas add
8N of them at 15 s cycles. When the steady readings were trimmed to the main
window, the old level's were gone before the new level's were steady, and no
fleet of two or more replicas ever had the spread for a full fit: on the issue
ev-shindin/llm-scaling-manager#270 rerun, `itl-window` was `ready` on 0 of 294 multi-replica cycles, and `B`
stayed at the 6 ms default. Carried, the old level is still there when the new
one settles: on a step from `k` 0.35 to 0.70 (`steady_test.go`), every fleet of
1 to 16 replicas learns the true `B`. The carry is the full fit's only: the
pinned fit reads the steady readings the main window spans, reaching into the
carry only for the `DefaultMinSamples` it needs through a step. `A` moves with
the workload, and fitted on the carried window it followed a heavier shape at
the same fill twice as slowly (two replicas: 17 cycles to the new `A`, against
8). A level the fleet only passed through
never settles, so it never reaches the steady readings and teaches nothing.
A reading with no `k` (the collector's zero value) is not traced, so one
missed scrape does not make its replica unsteady. A replica the load comes back
to after two or more rows with neither an ITL nor a `k` starts over as a joiner
and waits out `DefaultSteadyFor`. A row with a `k` and no ITL is a busy replica
whose ITL was not read (the collector drops a failed query's values whole), and
does not count toward idling: counted, an `avg_itl` query that failed on two
cycles running restarted every replica of a busy fleet. An idle replica leaves nothing in its trace, so its first
reading, which carries the warm-up ITL, was otherwise steady: on a load step
that brought an idle replica back, the full fit stored `B` = 77 ms against a
true 12 ms. One such row between two readings is a missed scrape.

From the line, two closed forms:

```
Sequences(k, C, KVreq) = k x C / KVreq          // resident requests at occupancy k
TokenRate(m, k, C, KVreq) = Sequences / ITL(k)  // generated tokens/second
```

`GPSErrorPct` compares `TokenRate` against the observed
`rm.GenerationTokenRate`. It **reports and does not act** — `noteLineMismatch`
logs `itl-gps-mismatch` with `gates: false`.

## The service rate (mu)

`mu` is requests completed per second by one saturated replica. There are two
ways to get it. The derived one can be priced for a shape the fleet has never
run; the measured one wins where the fleet has measured this shape itself
(`useDerived`: an own window with at least `MinThroughputSamplesToOrder`
samples), until it is stale and sits more than `MeasuredDerivedMaxRatio` (2x)
above the derived figure (`measuredYieldsToDerived`, `muChoice`):

- **Fresh** is the bucket reading saturated, within `MeasuredMuFreshFor` (5m),
  at a rate within 2x of the window's median, whether that reading was
  recorded or refused (`noteSaturatedReading`; the newest sample stands in
  only where no such reading is on record). A fresh measurement wins either
  way. A replica queued every minute at 1.2 req/s used to have every reading
  refused under a derived 3.6, went stale by construction, and was priced at
  3.6 (`TestMuChoice_ContinuousSaturationKeepsItsMeasurement`).
- **Stale and disagreeing** prices the **lower** figure, which over-orders: a
  measurement far under derived keeps pricing, one far over it yields.
- **For at most `MeasuredLowHoldFor` (30m).** A measurement more than 2x
  under derived yields once its bucket has not read saturated in agreement
  for that long. A too-high derived figure corrects itself (the fleet
  saturates and re-freshens the measurement); a too-low measurement does not,
  because an over-ordered fleet never saturates. In review 1.2 req/s held for
  20 unsaturated minutes against a derived 3.585, three times the replicas
  the line priced, with no end date
  (`TestMuChoice_AStaleLowMeasurementHoldsForAtMostMeasuredLowHoldFor`). If
  the measurement was right, the fleet saturates and takes it back: at worst
  one saturated episode per 30 minutes.
- **A served rate contradicts it.** A measurement under derived yields at
  once, fresh or not, while a Ready replica of the variant serves more than
  2x it this cycle (latched down to 1.6x): that replica sustains what it
  serves (`servedBounds`,
  `TestMuChoice_ALowMeasurementAServedRateContradictsYields`). With no line
  there is nothing to yield to, and the measurement stands, except on
  prefill, which never has a line: there the measurement yields to the
  highest rate a Ready replica served, by the same 2x and 1.6x latch
  (`servedOverMeasured`, bucket `served-max`, reason
  `yield-served-no-derived`, `TestServedOverMeasured_LatchesAtTheReturnRatio`).
- **Its full siblings serve more.** A measurement under
  `SiblingMuTolerance` (0.8) of the lower median rate served by the
  variant's Ready replicas with a full cache, queued ones included, yields
  to that median when at least one of them is unqueued, line or no line, logged as `saturated-throughput-yields-to-siblings` with the
  bucket `served-siblings` (`siblingYield`). A replica at 0.55x its siblings
  passes the 2x served bound and, as the only queued replica, is the window.
  In review it priced the fleet at 1.8x the replicas for as long as it
  stayed slow. Neither the bound nor the 30-minute hold released it
  (`TestMuChoice_AModeratelySlowReplicaYieldsToItsFullSiblings`). The
  yield is remembered after the larger fleet stops filling the siblings,
  until newer sibling evidence moves it or the window starts over. A median
  read from queued replicas alone never opens a yield, so a slow replica
  queued alone is never its own sibling; it moves one already open, and
  ends it once the measurement is no longer under it. The queued replicas
  count because the router steers away from them: read from the unqueued
  alone, three replicas at 2.0 beside one at 3.6 priced every replica at
  3.6 and ordered 5.71 replicas for a load needing 7.84
  (`TestMuChoice_AMostlySlowFleetIsNotPricedAtItsFastReplica`,
  `TestMuChoice_ASiblingYieldEndsWhenItsSiblingsReadTheMeasurement`). 0.8 because equally saturated replicas at one shape read within
  about 10 % of each other (0.90-1.07 on E1). It bounds what one slow
  replica can over-order to 1.25x
  (`TestMuChoice_AMeasurementNearItsFullSiblingsStands`).
- **Latched.** Once a measurement has yielded it stays yielded until it comes
  back within `MeasuredDerivedReturnRatio` (1.6x) of derived, or the bucket
  reads saturated in agreement again. Derived mu is recomputed every cycle
  from the fleet's output length; with a hard edge at 2x a measurement near it
  flipped the priced mu 8-11 times in 20 cycles under 4 % noise on the length
  (`TestMuChoice_TheYieldDoesNotFlipNearTheRatio`).

Under EPP flow control the queue that writes a sample rarely builds again,
and a stale high reading must not under-order the fleet. Within 2x the
measurement keeps winning however old it is: run R's 1.27 req/s against a
derived 0.67 is the case it is there for.

Three rules keep the choice on the safe side where it has no evidence, each a
replay switch (`mu_switches.go`):

- **An exact repeat is use** (`SwitchMuRepeatIsUse`). A rate read past the
  sample spacing at exactly the value last read is the same scrape pair, or
  a frozen series. It touches the window's use clock only, and does not keep
  the window's episode (its write clock, which `EpisodeGap` ages) alive. Over
  the derived figure it does not keep the measurement fresh either; under
  it, or with no derived figure, it still counts as agreement, so a real low
  rate that repeats is not handed to the higher derived figure after the
  30-minute hold (`TestMuRepeat_*`). The prefill bound writes through the
  same fold and keeps taking a repeat as a write.
- **An unknown age resolves to the safe side** (`SwitchMuUnknownAgeSafe`). A
  window with no sample time and no agreeing reading on record is stale over
  the derived figure, and under it holds for `MeasuredLowHoldFor` from its
  own last write (`lowHeldOut`, `TestMuUnknownAge_*`).
- **The latch reads a smoothed ratio** (`SwitchMuLatchReadsSmoothedRatio`,
  ev-shindin/llm-scaling-manager#526). The stale rule sets and releases on the ratio of measured to derived
  mu smoothed exponentially over `MuLatchRatioSmoothing` (3 min), not on the
  cycle's own ratio (`muChoice.smoothRatio`). The per-pod rate noise measured
  on E1 is 7.5-18.9 % at lag-one 0.1-0.4, as wide as the 1.6-2.0 band, so on
  one cycle's ratio a stale measurement coming back across 1.6 let go and was
  set again several times in one excursion. Smoothed, it changes once on every
  seed at 10 % and 15 % (`TestMuLatchBand_*`). The cost is reaction time when
  the ratio moves while the measurement is already stale, and while the latch
  waits to set it prices the higher, measured figure, the SLO side. So one
  cycle's ratio at or past `MuLatchRawSetFactor` (1.4) times `maxRatio`, 2.8x,
  sets it at once; a step to 2.5x waits 14 cycles at 15 s, to 2.2x 22. The
  release always reads the smoothed ratio. At 1.25 (2.5x) the raw set re-set
  a released latch on 6 of 1000 seeds at 15 % noise, at 1.4 on none. A ratio
  already past 2x while the measurement was fresh latches on the cycle it goes
  stale. The smoothed ratio starts over when the key's window does, and with a
  restored or brought-back window. The served yield is new evidence and reads
  the cycle's own ratio; its cycle still counts in the smoothed one.
- **The latch restores to the safe side** (`SwitchMuLatchRestoresSafe`). The
  latch is not persisted. A window restored, or brought back, with no choice
  on record comes back latched over the derived figure and unlatched under
  it; its first choice is evidence, and the hysteresis runs as it does live
  from then on (`muChoice.latchKnown`, `TestMuLatch_*`). A restore that
  installs a window, and a bring-back from the stash, mark a memo made
  before them unknown (`unknownLatchLocked`).
- **A replica's re-reads fold to the latest saturated one**
  (`SwitchMuRereadTakesLatest`, issue #55). Inside the one-minute spacing a
  sample keeps each replica's latest reading taken while its row says it is
  still saturated (`podReads.reread`), not their max. The rate[1m] is read
  afresh every 15 s cycle, so a replica saturated for the minute reads about
  four windows, and a max over noisy reads picks the noise: simulated (AR(1),
  phi 0.3 per cycle, four reads a minute), mu read 8-9 % high at 10 % noise
  and 11-13 % at 15 %, the prefill bound 9 % and 13-14 %, at one replica and
  at four; on, mu is within 2.5 % (the window's lower median, under the
  truth) and the bound within 0.5 % (`TestRereadFold_TheBiasAtTheMeasuredNoise`).
  On the recordings' queued rows latest over max has a median of 0.99-1.00
  on the steady fixtures (pd-restart, throughput-sweep-restart,
  ttft-saturated, mu-paths), so there the max cost little, and 0.92-0.97 on
  the staircases and start-restored; the low-rate start fixtures, at a few
  completions a minute, differ by up to 38 % with work queued all minute. The latest reading alone would take the partial window on the way
  out of saturation, which a max never did: the 1m-max queue gate still
  admits the replica while its rate[1m] covers time served under capacity
  (pd-restart 12:28:02, [6.23, 6.235, 5.99, 4.91], held mu at 5.06 against a
  settled 6.2 for 17 min). So a re-read counts only while the replica is
  saturated at that read: its queue held work the whole minute
  (`QueueMin` > 0) where the row carries it, else its running batch holds at
  least 1 - `RereadBatchDrop` (0.8) of the most it held at a reading of the
  sample; with neither on the row it counts. With no re-read counted the
  sample is the max, as before. On a fill the latest reading is the one whose
  window holds the most saturated time, which is what the max kept
  (`TestRereadFold_AFillKeepsTheFullestWindow`, `TestRereadFold_AnExit*`). A
  drain burst read with a full batch and no `QueueMin` is still taken
  (`TestRereadFold_ADrainAtTheEndIsStillTaken`). The prefill bound writes
  through the same fold and follows the switch.

Mu has no joined test of its own: a sample is written only beside a k2
`P1-obs` write, so it waits out k2's settle, the wait after a controller
restart included. Each admitted reading carries k2's stamp (how long the
replica had been settled, and which settle test passed it). Each cycle mu
fills a `learn.Report` per variant (`mu_learner.go`; `LearnerReports`, beside
k2's), and logs `learner-write` at `--v=3` for a key whose priced figure was
set for the first time, moved more than `MuWriteBand` (5 %) from the value
last logged, changed source, or has not logged for `LearnerHeartbeat`. It is
on `learn.Learners`: the annotation reaches `forgetMuLocked`, which clears what
`learner-write` last logged, and a key forgotten or evicted is reported
(`muForgotten`, `SwitchMuForgetReported`). The prefill bound shares mu's maps
and is not reported. The throughput floor's line names the key and source it priced from (`muKey`,
`muSource`, `muPricedFor`) and the start time it projected over.

### The pricing point

```
kPrice = clamp(kvCacheThreshold x scaleUpThreshold,
               itlBand.minObservableK, itlBand.maxObservableK)
```

The band is the policy's `analyzerTuning.itlBand` (0.15 and 0.80 unless the
policy sets it), the one the line is fitted over; with both thresholds unset
the product is `itl.DefaultKSat` before the clamp.
`pricingK()` reads the policy and calls `whatif.PricingK` in
`internal/signals/whatif`. With the shipped defaults that is
`0.80 x 0.85 = 0.68`, **not** `0.85`. This composition is easy to get wrong:
`k_sat` (0.85) is where the ITL line is validated, while 0.68 is the occupancy
the autoscaler actually targets.

### The derived mu

`whatif.DeriveMuAtCap` in `internal/signals/whatif/mu.go`, the arithmetic the
`slo` analyzer's pricing shares:

```
C        = whatif.CapacityTokens(params, ranks, rm.TotalKvCapacityTokens)
seqs     = whatif.CappedSequences(kPrice, C, KVreq, batchCap x ranks)
tokenSec = seqs / ITL(kPrice)
mu       = tokenSec / avgOutput
```

It declines (`OK: false`, and the floor then emits nothing for that role) when
the model is unfitted, `avgOutput <= 0`, `KVreq <= 0`, `seqs <= 0`,
`ITL(kPrice) <= 0`, or `kPrice` is outside `(0, 1]`.

Note `avgOutput` is a **separate parameter** from `fleet.AvgOutputTokens`. That
separation is deliberate and is the subject of the next section.

### Both halves of the shape, one window

`avgOutput` divides, and `KVreq` — inside the shape — decides how many requests
fit. During a shape change the divisor follows a short `[1m]` window so the old
shape's long stragglers cannot dominate it. **The shape must follow with it.**

`analyze.go` resolves the pair together:

```
muDivisor = ExpectedOutputTokens(fleetOutput, stableOutput, 512)
muInput   = fleetInput
if shapeChangedWithin(window):
    if recentOut := fleetOutputLengthRecent(...); recentOut > 0:
        muDivisor = recentOut
        if recentIn := servedPromptLengthRecent(...); recentIn > 0:
            muInput, muShortWindow = recentIn, true

muShape = shape.New(muInput, muDivisor, hitRate)  if muShortWindow
          fleetShape                               otherwise
```

Measured on a 6000/1000 → 1000/4000 swap: with only the divisor on the short
window, a request priced at **7017 tokens** — larger than either real shape
(6500 then 3000) — halved `mu` to 1.57 req/s against a settled 2.76, and the
floor ordered 7 decode replicas where 3 was right, on a router queue that was
zero throughout. Priced as a pair the same cycle reads `KVreq` 3000 and `mu`
3.20. Both halves or neither: if the engine publishes the short-window output
but not the short-window prompt, the divisor still moves alone, because the
alternative is the straggler bug the short window exists for and that error is
an order of magnitude larger.

`ExpectedOutputTokens` (in `internal/config`) is first-positive-of:
the fleet's own reading, the last stable shape, the ScaledObject's
`defaultOutputTokens` trigger metadata, then `DefaultExpectedOutputTokens`
(512).

### The measured mu

`saturatedCompletionRate` in `shape_change.go`, used when a replica is
saturated. For a generating role it is priced from tokens, not completions —
completions are bursty and a max window keeps the burst. For prefill:

```
mu_prefill = rm.PrefillComputedTokenRate / ILeff
```

`PrefillComputedTokenRate` is **summed** across a pod's engines, not averaged:
each computes part of the prefill and their rates add.

The window (`recordSaturatedThroughputFrom`) takes one sample per
`ThroughputSampleSpacing`. Readings inside the spacing fold into the last
sample: to the **latest saturated** of one replica's re-reads (`SwitchMuRereadTakesLatest`;
their max before issue #55, which picked the noise) and by their **mean** across replicas (independent readings,
`throughputPodReads`). The mean because a fleet serves the sum of its
replicas' rates: a lower median ignored a slow replica once three read, and
four at 1, 1, 1 and 0.5 priced 1.0 against the 0.875 they serve
(`TestMeasuredMu_ASlowReplicaCountsInTheSample`). The readings that reach the
fold have passed the settle, joined, filling and served-bound tests. Only replicas that are themselves admitted saturated
readings (`P1-obs`, after the settle test) read into a sample at all, so on a
fleet the router loads unevenly the idle replicas neither enter nor dilute it
(`TestMeasuredMuAndK2_IgnoreTheIdleReplicasOfAnImbalancedFleet`: 1 of 4
saturated learns the balanced fleet's mu and k2). With a max across replicas the sample was the hottest of
N readings, and the window's median rose with the number of saturated replicas:
with 6 % reading noise on a true 6.0 req/s, +5.4 % at one replica and +13.6 %
at sixteen. Per replica it stays at the one-replica figure at any size, +5.4-5.5 %
with re-reads folded by their max and -1.0 % and -0.3 % since issue #55
(`TestMeasuredMu_DoesNotGrowWithTheSaturatedFleet`).

An admitted k2 reading is not always a service rate. `throughputRefusal`
(`throughput_admission.go`) also refuses, logging
`saturated-throughput-refused`, a reading from a replica that completed no
request over the window (`RequestRate` 0: every sequence is still growing),
one whose generated tokens run more than `MaxTokensOverCompletions` (1.15x)
ahead of what its completions account for (`tokensOutrunCompletions`, the
same fill a minute on; not judged for prefill),
one under half of what a Ready replica of the variant served this cycle
(`servedBounds`, logged as `servedBound`: a served rate is a lower bound on
`mu`, so this is one slow replica), and one under `MinMeasuredOfDerived`
(0.5) of the derived mu for the same line. Only queued replicas are read, so
one slow replica -- a degraded GPU, a CPU-starved pod -- is often the only
reading: in review one queued at 0.3 req/s beside three serving 3.6 unqueued
was confirmed (below) and priced the fleet at 45 replicas for a load four
serve, and 55.5 for 30 minutes after it recovered; it now reads 3.8 and 4.0
(`TestMuChoice_OneSlowReplicaIsNotTheFleetsMu`). The bound is 2x, not 1x:
equally saturated replicas read a few percent apart. On
E1 a replica just joined, 84 waiting and no completion, generated 49 tokens/s:
0.0995 req/s became the bucket's mu against a derived 3.1-5.7 and ~6.2 served,
and priced 2 req/s as 12-20 replicas for the rest of the run
(`TestE1Replay_AJoiningReplicaIsNotAThroughputSample` replays it). A filling
replica reads low for a minute or so; one replica that reads under half the
derived mu on every saturated cycle for `MeasuredLowConfirmFor` (2m, no gap over
a minute) is a real low rate, the line the wrong figure, and its readings are
recorded from then on (`saturated-throughput-low-confirmed`,
`TestMuChoice_ALowRateThatRepeatsIsRecorded`). The runs live in
`muChoice.low`. A reading the served rate contradicts is never confirmed.

A filling replica can read high as well. On the E1 rerun two replicas that
had joined a minute before, still queued, read 6.70 and 6.99 req/s from
their token rate while they completed 5.08 and 4.86. Their batches were
still growing, so tokens went to sequences that had not completed yet. The
two readings became the window's median, and sg1 was priced at 6.70 against
the 6.0-6.1 its saturated replicas completed. That is 11 % high, which
under-orders. Full replicas past their fill read 0.90-1.07x tokens over
completions across 24 scrape intervals of the same run. The filling
readings read 1.32x and 1.44x, so a reading over 1.15x is refused. Such a
replica is also left out of `servedBounds`
(`TestE1_AFillingReplicaDoesNotRaiseMu`, which read 6.70 before).

## Demand

Two sources, added.

### A replica's own demand

```
replicaDemand = residentCharge(rm, rm.TokensInUse, capacity, routing) + waitingQueueDemand(rm, role)
```

`residentCharge` is `rm.TokensInUse`, the collector's one-minute peak, except
for a Ready replica with nothing waiting that is idle NOW (`KvUsageInstant`
under `idleKvUsage`, with `KvUsageInstantKnown` set) while a replica of its
role is busy now (`cycle.busyNowRoles`, from `rolesBusyNow`): that one is
charged `KvUsageInstant x capacity`, never above the peak
(`replicaRouting.kvFromInstant`). Summed per pod, peaks count a load the router
moved within the minute once on every pod it visited: four pods each full for
15 s, one full now, read 4,416,512 tokens for a load of 1,173,863. A replica
with requests waiting keeps its peak: its instant KV dips between prefill
batches and on preemption, and charged at the dip a fleet queued everywhere
ordered nothing (instants 0.9/0.2/0.2/0.2 priced 3,161,293 against 4,616,512).
A missing instant series is not a reading of zero: the collector sets
`KvUsageInstantKnown` only when the series was read (per pod, only when every
rank reported one), and without it the peak stands. With no replica busy now
every peak stands. Only demand reads this; `kvFull`, k2 and its admission keep
the peak.

This rule counts one load once in time; it is not a routing compensation and
moves no demand between replicas. The role's charge never falls under the sum
of what its replicas hold now: a replica busy now keeps its peak, one idle now
is charged its instant reading, and no queue is discounted.

The waiting queue is charged in full, on whichever replica it stands. Demand
and supply are both sums over the role's replicas, so a queue on the wrong
replica is in the sum either way, and taking it out can only hide demand. An
earlier revision moved the share a settled-idle sibling had room for out of
`LocalQueueDemand` and out of the floor's backlog, and charged it nowhere: in
review a two-replica variant at 0.93 of its supply read 0.50, three replicas
queued 60 each beside a fourth never routed to implied 5.88 replicas against
the 9.41 the fleet needed, and 439 prompts on one of four prefill pods priced
2,169,104 tokens against the 2,866,448 resident plus queued
(`idle_room_test.go`, `imbalance_test.go` pin the full charge). Uneven routing
is reported by the load-balance diagnostic, not compensated here; where it
moves demand it raises it.

`settledIdleDecode` (`idle_room.go`) still reads settled idleness, for one
purpose: a decode replica idle for `IdleSettledFor` (2m) relaxes the hold on
prefill's demand while decode is saturated (`applyFloorAndHolds`), which can
only raise prefill's order. Idle is `pricedIdle`: `replicaIdle` (Ready,
busiest-rank KV under `idleKvUsage` = 0.30 of the cache, nothing waiting) AND
busiest-rank tokens under 0.30 x `EffectiveCapacity` (min(k1, k2)), on every
cycle for `IdleSettledFor`, no two readings over `IdleMaxGap` (1m) apart, own
replicas only. The line is a band (ev-shindin/llm-scaling-manager#396): a run starts under `idleKvUsage` and,
once started, goes on under `idleBandLevel`, `IdleLeaveRatio` (1.4) times it
and never more than halfway to a full replica, on both figures. With one line,
a replica whose peak sat on 0.30 settled idle and cleared again on noise
(property case `edges/idle/idle-line-030`: 6 reversals in 116 cycles on 98 of
100 seeds). The runs live in `settleMemo.idle`. The band is the replay switch
`SwitchIdleBand`.

### The scheduler queue

`estimateSchedulerQueueDemand`. The router's queue holds requests no pod has
started, so it is charged separately:

```
tokensFromBytes = QueueBytes / BytesPerToken        // BytesPerToken = 4
tokensFromCount = QueueSize x avgInput
inputTokensRaw  = max(tokensFromBytes, tokensFromCount)

inputTokens        = inputTokensRaw x (1 - avgHitRate)
prefillInputTokens = inputTokensRaw x (1 - prefillHitRate)
outputTokens       = QueueSize x avgOutput
```

Attribution depends on the fleet's shape, because on a P/D split the two roles
owe different halves of the same request:

| fleet | prefill is charged | decode is charged |
| --- | --- | --- |
| P/D split | `prefillInputTokens` | `outputTokens` |
| single role | — | `inputTokens + outputTokens` |

The two hit rates are not the same figure: prefill is discounted at **its own**
role's hit rate, because prefill is where the prefix cache lives. That rate is
the role's computed hit (`fleetComputedHitRate`: one less the computed prompt
tokens over the whole prompt tokens, the capacity planner's
`whatif.PromptWindow.ComputedHit`), which counts an offload tier's and a KV
connector's hits as well as the GPU's; the GPU prefix-cache hit rate only where
no prefill row reads the computed tokens. The throughput key, mu's conversion,
the served bound and this charge all take it, so the floor's quotient is a
replica count.

`withExpectedOutputTokens` fills `avgOutput` for output-generating replicas
reporting none, so a cold fleet does not price its queue at zero — `mu` divides
by `avgOutput`, and a fleet that has completed nothing would otherwise divide by
zero and emit no floor at all, in the one window the projection exists for.

With no replica reporting a shape at all (parked at zero, or Ready without
engine series), `estimateSchedulerQueueDemandAt` falls back for each half on
its own: `avgInput` to the fleet's tracked prompt length (`stableInput`; the
bytes still win when larger) and `avgOutput` to the same expected output
length, unless prefill is the only active role. Before, 100 queued requests
were worth 0, 100 000 or 51 200 tokens depending on whether there were zero
replicas or one without series and whether the queue reported bytes.

## Aggregation

`internal/engines/aggregation`, over `[]domain.VariantCapacity`:

```
perReplica(vc)         = vc.PerReplicaCapacity   (0 if non-positive or +Inf)
TotalSupply            = SUM vc.ReplicaCount x perReplica(vc)
TotalAnticipatedSupply = SUM (vc.ReplicaCount + starting(vc)) x perReplica(vc)
TotalDemand            = SUM vc.TotalDemand
```

`AggregateByRole` computes all three per role. The asymmetry is the point:
starting replicas count toward supply (so the engine does not double-order
while pods launch) but not toward removable capacity.

## RC and SC

Not the analyzer's own. `applyUniversalThreshold` in
`internal/engines/steadystate/engine_v2.go` recalibrates them at every scope
from one formula:

```
RC = max(0, TotalDemand / scaleUp   - TotalAnticipatedSupply)
SC = max(0, TotalSupply  - TotalDemand / scaleDown)
```

`scaleUp` defaults to `0.85`, `scaleDown` to `0.70`. Between
`scaleDown x supply` and `scaleUp x anticipated` the engine neither orders nor
releases.

`atLeastZero` floors these, and rejects NaN and `+Inf` explicitly: demand is
deliberately not sanitised on the way in, so this is where a non-finite figure
has to fail closed. `v < 0` would not do it — every comparison against NaN is
false.

## The throughput floor

`internal/signals/floor`. Occupancy alone under-sizes a fleet that is keeping
up, because a fleet exactly keeping pace looks half-empty. The floor sizes the
role from arrival rate and backlog instead. Per role:

```
cost   = median over the role's own replicas of (P / mu)   // tokens per unit arrival rate
         x scaleUp for a derived mu                        // replicaCost
mu     = median over the role's own mus
horizon = max(drainSeconds, startSeconds[role])            // BacklogDrainSeconds = 60
b      = backlogAtLanding(observed, lambda, mu, startSeconds, ready, starting)
rate   = lambda + b / horizon
floor  = rate x cost
replicasImplied = rate / mu
```

Medians, not maxima: one replica draining a batch must not set the role's price.

The `x scaleUp` on a derived mu is not extra headroom; it removes a second
copy. The engine scales out at `scaleUp` of what a replica is worth
(`RC = D / scaleUp - anticipated`). A measured mu is the rate at saturation, so
one `scaleUp` is right for it. A derived mu is already the rate at `kPrice`,
the target fill, so the engine's division applied the headroom twice: on the
defaults the floor scaled out at 85 % of the rate at 0.68 fill, which with
throughput concave in fill is about 0.32 fill (97 sequences on the run that
found it, against 205 at 0.68). With the factor, a replica at `kPrice` serving
`mu` arrivals reads `RC = 0` from occupancy and from the floor alike
(`TestThroughputFloor_AgreesWithOccupancyAtTheTarget`).

The projection is what makes a backlog an *order* rather than a residency:

```
arrived   = lambda x T                                     // T = startSeconds
credit    = SUM startingCredit(T, pending, ages)
served    = mu x (ready x T + credit)
projected = max(0, backlog + arrived - served)
```

A replica ordered now lands in `T` seconds; by then the queue has grown by
`lambda x T` and the ready fleet has served `mu x ready x T`. A replica already
starting is credited for the part of `T` it has left — with no age information,
`pending x T / 2`.

Two hold rules gate ordering, both measured rather than reasoned:

- `MinThroughputSamplesToOrder = 2` — two readings a
  `ThroughputSampleSpacing` (1m) apart, so the second cannot come from the same
  drain as the first.
- A **derived** mu may order immediately: it is priced for the shape that
  changed to, which is the whole reason it exists.

Both are covered in [analyzer-evidence.md](analyzer-evidence.md).

On P/D the router's queue is charged to prefill alone. Where decode binds,
as under flow control with decode full, decode is then sized for the arrivals
only and drains the backlog by its target-fill headroom: the property case
`known-truth/floor/flow-control-unlearned-mu-pd-decode` orders 0.45-0.85 of
what the fleet needs (issue llm-d-incubation/llm-d-scaling-manager#51). The
replay switch `saturation-decode-owes-router-backlog`
(`SwitchDecodeOwesRouterBacklog`, `decode_router_backlog.go`) also charges
decode `min(Q/H, rate)`, H its drain horizon. With a prefill floor term, rate
is the prefill the analyzer orders times prefill's mu, less lambda, so it is
about 0 where prefill binds. With none, decode is charged the whole queue
times a weight read from two things, each the median of the last 4 cycles:

- its KV fill (busiest-rank usage, mean over its ready replicas): none at 0.9
  of `kvCacheThreshold`, full at the threshold. Flow control holds requests
  once the engines read saturated, so a decode that holds them back is at the
  threshold. In the property cases a decode-bound decode reads 0.85-0.95 and
  one behind a prefill bottleneck 0.09-0.43.
- its served share, completions over ready replicas times its mu: none at
  0.80, full at 1.0. A full decode that completes well under its mu is full of
  long requests, not binding. The band is wide because the share alone cannot
  separate the cases: they read 0.54-0.92 and 1.04-1.15, and completions read
  20% high lift the first to 1.10.

A share above 1.25 is a mu error, not a binding decode: nothing is owed, and
the log says `mu-suspect`. The weight falls by at most a quarter a cycle, so
the charge does not appear and vanish with each reading. Decode's own queue
is not evidence: flow control keeps it empty where decode binds. With the
switch on, the floor log line carries `routerBacklogOwed`,
`routerBacklogOwedBy` (`prefill-spare`, `decode-at-mu`, `mu-suspect`),
`decodeServedShare` and `decodeKvFill` on decode. On, the case passes as
`-owes-backlog` (seeds 1-100), and prefill-bound P/D is unchanged, also with
decode's KV raised to 0.70-0.80, with completions read 10% and 20% high, and
with each request reading twice the context under
`kv-per-request-above-context` (on from the constructor).
`saturation-decode-owes-router-backlog` is off from the constructor: the
controller keeps the old charge until
a P/D run checks it. No controller golden moves; replayed on,
`ttft-staircase-c-on` asks one more decode replica on 16 of its 584
role-cycles, in the runaway step.

### The prefill bound

With `enablePrefillThroughputBound` on, a prefill replica queued behind a full
decode writes its computed-token rate to a window of its own
(`prefill_bound.go`, the key's role field `prefill-bound`), and the floor
prices prefill on it when prefill has no window of its own. Each such reading
is at most what the replica sustains, so the bound is a lower bound. Within a
minute the pods' readings fold at their mean, as mu's do (ev-shindin/llm-scaling-manager#395).

Across minutes the bound was the running max: each sample raised to the
window's max when it started (`RaiseLastAt`), carried past a new window after
`EpisodeGap`. That holds for a noise-free reading. Under the rate gauge's
noise (7.5-18.9 % per pod on E1) the max picks the noise: at one pod it read
the true rate 15 % high after ten minutes at 10 % noise and 50 % high after a
day at 15 % (ev-shindin/llm-scaling-manager#397). High is the side that breaks the SLO: the floor orders
fewer prefill replicas than the load needs.

With `SwitchPrefillBoundHeldConfidence` on, the constructor's default
(`prefill_bound_held.go`), the window keeps its samples as read, and the bound
is the larger of:

- the window's mean, unbiased under stationary noise; and
- the held figure (`prefillBoundHeld`): the max of lower confidence bounds
  on a window's mean, `mean - t * sd / sqrt(n)` with `t` Student's quantile on
  `n - 1` degrees of freedom. One is taken at three and at six complete samples
  while a window fills, then once per full window of samples all new since the
  last. The k-th is taken at confidence `1 - alpha/(k(k+1))`, `alpha = 0.05`, so
  over the bound's whole life the chance that any of them stands above the
  true rate stays under 5 %.

The held figure does what the max did for a fleet the bound grew: decode's
admission shared over more prefill replicas reads lower, and priced on that,
prefill grew again on every decode episode. The held figure never falls, and
carries past a new window after `EpisodeGap`. Noise-free it holds the level
exactly; under noise it holds it less `t * sd / sqrt(n)`, so the fleet grows
once by that much and then stays
(`TestPrefillBoundHeld_AFleetTheBoundGrewGrowsOnceUnderNoise`; on the window's
mean alone the fleet grows every episode, 5 to 15 replicas over six).

Its error is on the safe side, under a condition: the 95 % holds only if each
minute's sample is an unbiased, roughly independent reading of the rate.
Measured at one pod (the worst case), under stationary noise with one read a
pod a minute, the bound is within 0.2 % of the true rate after ten minutes and
after an hour at 10, 15 and 19 % noise, and 0.6-1.2 % high after a day, where the held figure, under
the true rate, catches the mean's low dips
(`TestPrefillBoundHeld_TheBiasAtTheMeasuredNoise`). A rise reaches the bound
through the mean, by its weight: it reads low while the window turns over,
which orders more prefill. The held figure is working state, not in the
snapshot: after a restart, or a window put aside and brought back, the bound
is the window's mean until it takes a lower confidence bound again. Like the
old max, the held figure falls only when the window is evicted, put aside by
an engine-argument change, forgotten with the variant (or a flush), or lost to
a restart. A window restored from a build that raised its samples is not
tested as it stands: only samples taken since the held figure started are
(`prefillHeldBound.fresh`), or the old build's max, equal values with no
spread, would be held for good
(`TestPrefillBoundHeld_ARestoredRaisedWindowDoesNotPinTheHeldFigure`).

The four `n-dependence/prefill-bound/*` property cases (iid and AR(1) noise at
10 and 15 %) pass with the switch on and fail on every seed with it off
(`TestPrefillBoundHeld_TheClearedLedgerCasesFailWithTheSwitchOff`).

The within-minute fold took a max over one pod's re-reads before the mean
across pods (`recordSaturatedThroughputFrom`), shared with mu, until issue #55
([#531](https://github.com/ev-shindin/llm-scaling-manager/issues/531) before
the move). At the 15 s cycle a pod is re-read about four times a minute, and
with simulated AR(1) noise at phi 0.3 per cycle the bound read 8.9 % high at 10 % noise
and 13.4 % at 15 %, at one pod and at four, which broke the condition above:
the held figure stood above the true rate on 47 of 50 seeds after an hour. With
`SwitchMuRereadTakesLatest` on a sample keeps each pod's latest saturated reading, and
the bound is within 0.5 % of the truth there; the `n-dependence/*/ar-reread`
property cases read each pod four times a minute
(`TestRereadFold_TheCasesFailWithTheSwitchOff`).

### The busy-share bound

Below the knee a P/D prefill learns no mu and no back-pressure bound: both
need its engine queue at the threshold, and prefill admits every prompt it
holds (issue llm-d-incubation/llm-d-scaling-manager#97). With
`SwitchPrefillBusyShareBound` on, the constructor's default
(`prefill_busy_share.go`), each serving prefill row reads
`max(RequestRate, Ranks() / AvgServiceTime)`: what it served, and one prompt
at a time per rank. Both are at most what the replica sustains, since a step
shared by several prompts computes at least as many a second as one prompt
alone, so the reading is a lower bound. It is written, in computed tokens/s
at the key's prompt length, to a window under the throughput key with role
field `prefill-busy`, through the same fold and held figure as the
back-pressure bound (`notePrefillBoundSample`, `prefillBoundHeld`), and read
as the larger of the window's mean and the held figure. The held figure
keeps the quiet readings: under load prompts share steps, `AvgServiceTime`
grows and one reading falls toward what the replica serves (the three-pod
recording: 2.6-4.0 req/s served where one 30,000-token prompt takes about
0.21 s). `computeReplicaCapacity` prices prefill on the larger of the two
bounds when it has no window of its own; `floor.Estimate` then treats it as
any lower bound (two samples to order, `LowerBoundMaxGrowth`, no order under a
shape change). `isPrefillBoundKey` covers both role fields, so neither window
is read as mu's. The prefill capacity observation (`prefill_observe.go`) reads
the back-pressure bound only.

- **The prompt length.** The held figure is a bound at the prompt length it
  was last raised at (`prefillHeldBound.prompt`). A prompt's cost per token rises
  with its length, and the key's input bucket spans a factor of two (the top
  one has no upper end), so read back at a longer prompt it over-states the
  rate. It is dropped when the key's effective prompt length moves past
  `shape.DefaultChangeTolerance` (20 %) of it. On ttft-saturated, whose
  prompts grow to 30,000 tokens, the old figure read 8.6-10.4 req/s where
  the replicas served 3.1; dropped, the bound reads 3.9-6.
- **The service time.** `serviceTimePlausible`: a service time under
  `busyShareMinServiceShare` (0.25) of `AvgTTFT` less `AvgQueueTime`
  (where read) is not the prompt's own, and the row gives no reading, as one
  with no service time read. RequestRate alone would be a lower bound too,
  but one the floor ratchets on: priced on what each replica serves it asks
  for the fleet over the scale-up threshold every cycle. SGLang's
  `clamp_min(e2e - queue, 0)` service time falls here when it reads zero or
  near it.
- **The restart.** The held figure goes into the snapshot with its window
  (`ThroughputSnapshot.Held`, busy-share keys only, `omitempty` and
  `learnrec:"omitzero"`), and is installed with it
  (`restoreBusyHeldLocked`) with no fresh samples counted; one with no prompt
  length is dropped. A document
  without it restores the window alone. A build before the field ignores it;
  it also reads the `prefill-busy` windows as mu windows in its restore and
  forget counts (its `isPrefillBoundKey` knows only `prefill-bound`),
  though nothing prices from them, and they age out at `BucketRetention`.

`SwitchLowerBoundCapsRouterShare`, also on from the constructor: with
`SwitchPrefillKeepsRouterPrompts` on, a prefill the floor prices on a lower
bound, either one, is treated as having no mu for its share of the router
queue (`applyThroughputFloor`): the share is capped at
`floor.LowerBoundGrowthCap`. Kept whole beside the floor's term it priced a
runaway's queue as KV held at once, up to 20 prefill replicas from 2 on the
flow-control-on staircase. With `SwitchPrefillKeepsRouterPrompts` off it
does nothing: the share is kept whole, as for any prefill the floor prices.

Property cases: `liveness/floor/prefill-below-the-knee` (engine and router
queues empty, priced at `lambda / (mu x target)` within 5 %; off, on its
resident KV alone, `TestPrefillBelowTheKneeGetsAFloor`),
`-shared-steps` (the service time grows with load and a batch computes up to
three times one prompt's rate: never under the truth, never over the growth
cap) and `-dp2` (two engine ranks a pod, through the whole analyzer).

## Shape change

`shape_change.go`. One `shapeMemo` per `namespace|modelID`, guarded by
`SaturationAnalyzer.mu`.

- `noteFleetShape` records this cycle's shape and declares a change when it
  falls outside `Within(tolerance)` of the stable one. It stamps `changedAt`
  (the outstanding hold) and `lastChangedAt` (the fact of the change).
- `settleFleetShape` clears the hold once the fleet has measured itself.
- `shapeChangedWithin(window)` answers `now - lastChangedAt < window`.

The two timestamps are deliberately separate. `DisableShapeChangeHold` leaves
`changedAt` unset for ever, so anything keyed on the hold would see one cycle
of shape change and then none — putting the mu divisor back on the `[5m]` mean
for the rest of the straggler window, silently, through a flag documented as
only turning off the fleet hold.

`ShapeChangeHoldMax = 5m`, overridable per policy via `ShapeChangeWindow`.

### Output buckets

Throughput readings are keyed by output length so a reading taken under one
shape cannot price another:

| bucket | upper bound (tokens) |
| --- | --- |
| short | 100 |
| medium | 500 |
| long | 1500 |
| extra long | 3000 |
| very long | 6000 |

Prefill is keyed `prefillOutputBucket = "noout"` instead: it emits about one
token per request, so its output length is not a property of its work.

The k2 history is keyed by output length too (`k2KeyOutput` in `keys.go`),
but by the fleet's length, not the replica's own average: a workload at
`max_tokens=500` reads per-replica averages of 482-582 and, keyed on those,
alternated between the `medium` and `long` windows cycle by cycle, each holding
a different k2 (260 622 and 187 458 on the run that showed it). Prefill keeps
its own average, which is always `short`. The key strings are unchanged, so
stored windows are still found.

The fleet's length is not enough on its own either. The key used to read the
tracked length, which the shape tracker moves on one reading 20 % off its
anchor; with the length 6 % above 500 and 6 % noise it moved either side of
500, so the key went to `medium` and back (ev-shindin/llm-scaling-manager#396; property case
`edges/k2/key-near-output-boundary`, 13 of 50 seeds). The key now holds its
bucket by a band of its own (`keyLengths`, `k2_key_bucket.go`):

- It is judged on the fleet's length smoothed over `K2KeyBucketSmoothing`
  (10 min; the mean of every reading until then, so one early reading does not
  choose the starting bucket). It leaves its bucket when that is
  `K2KeyBucketMargin` (3 %) past the bucket's boundary.
- A swap: a length that stays `K2KeyBucketSwap` (20 %, the tracker's
  tolerance) past the boundary on every cycle for `K2KeyBucketDwell` (2m) moves
  the key to its own bucket and restarts the smoothing there. While a swap is
  pending the key holds its bucket, so a swap does not stop in the buckets
  between.
- Both rules are the same in both directions, no single reading moves the key,
  and a cycle with no length keeps the bucket.

The cost is staleness, for a fleet that is not saturated. A saturated fleet is
priced from its observation (`P1-obs`), whatever the key, and refills the
window it writes within a few cycles. One that keeps up is priced from the old
bucket's window (`P2-hist`) until the key moves: 2 minutes for a swap of 20 %
or more past the boundary, about 7 minutes for 530 -> 440 tokens, about 14 for
530 -> 470.

When the key moves, the bucket it lands in usually has no window, and k2 would
fall to k1 (`P4-k1`): about 60 % more capacity per replica on the test rig,
which a fleet that keeps up never corrects, as it never saturates there. The
old key made that move only on a tracker change of 20 %; this one also makes
it on the 10-20 % shifts the old key ignored. So a move seeds the new bucket's
lower bound with the variant's window from the bucket it left
(`seedMovedK2Key`), as the variant's own previous figure: `P2-prior`, lower
only, held 30 minutes, then relaxed to the variant's own capacity over 6
hours, and out of use once the new bucket has a window of its own
(`TestK2KeyBucket_AMovedKeyIsPricedFromTheBucketItLeft`: 8 000, not 12 800).
A move is logged at `--v=3` as `k2-key-bucket-moved`.

The memo is not persisted: after a controller restart the key chooses its
bucket again from its first readings, as the shape tracker does. The band is
the replay switch `SwitchK2KeyBucketHeld`; off, the k2 key reads the tracked
length as before.

The throughput (mu) key reads the same band (ev-shindin/llm-scaling-manager#415). It used to read the tracked
length, and on the same boundary case (`edges/mu/key-near-output-boundary`)
it left `long` for `medium` on 13 of 50 seeds: measured mu was read from,
and written to, another bucket's window at constant load, and k2's settle test
(`k2Unsettled`) compared a throughput reference from one bucket with a k2
reference from another. With one band the two keys sit in one bucket on every
cycle (`TestMuKeyBucket_TheKeysShareABucket`). The switch is
`SwitchMuKeyBucketHeld`; off, the throughput key reads the tracked length.

- **A pending swap freezes the throughput window** (`muSwapFrozen`). While a
  swap is pending the key still names the bucket it is leaving, and for a swap
  to longer outputs that bucket's measured mu is the higher one: on the
  1000 -> 5500-token shape-swap spec the first swapped cycle priced the old
  bucket's 3.08 against the new shape's 1.40, at full authority, and wrote the
  new shape's readings into the old window. So while a swap is pending the
  window takes no writes (counted as `swap-pending` in the mu learner's
  report) and its figure counts as borrowed: the derived mu prices where there
  is one, and the floor may hold the fleet on the window but not grow it
  (`TestMuKeyBucket_APendingSwapFreezesTheWindow`). Prefill is never frozen:
  its key has no output bucket
  (`TestMuKeyBucket_APendingSwapLeavesPrefillWriting`). The switch is
  `SwitchMuSwapFreeze`.
- **The freeze's cost.** Up to `K2KeyBucketDwell` (2 minutes) on the derived
  figure at a real swap. Under noise the same: the noise is correlated over
  minutes, so an excursion past the swap line can last the whole dwell, and
  one that lasts it lands a swap on noise, which now moves the throughput key
  too. Measured on `k2KeyMemo.note`, 50 seeds of 480 cycles at 15 s, noise
  with a 0.9 one-cycle correlation:

  | Fleet | Noise | Cycles frozen | Longest freeze | Swaps landed on noise |
  | --- | --- | --- | --- | --- |
  | long, 530 tokens | 6 % | 0 % | none | 0 |
  | long, 530 tokens | 10 % | 0.95 % | 8 cycles | 2 |
  | long, 530 tokens | 15 % | 5.4 % | 8 cycles | 36 |
  | 490 tokens | 10 % | 1.5 % | 8 cycles | 5 |
  | 490 tokens | 15 % | 6.4 % | 8 cycles | 41 |
  | medium, 110 tokens | 15 % | 3.9 % | 8 cycles | 24 |
  | long, 1400 tokens | 15 % | 2.9 % | 8 cycles | 14 |

  After a swap more than 20 % past a boundary, the shape-change hold settles
  two spaced samples after the swap lands, so it lasts the dwell longer than
  it did. A move by the margin is not affected.
- **A move by the margin clamps writes** (`marginClamp`). A length past the
  margin but short of the swap line (400-485 tokens out of `long`) moves the
  key only once the smoothed length crosses the margin: 5 min 15 s for
  530 -> 420, 13 min 45 s for 530 -> 470. Until then the key names `long`,
  and the shorter shape's readings, about 1.26x the requests/s at 420, would
  raise its median for when the fleet returns. So while this cycle's length
  is past the margin toward shorter outputs, a reading is written as the
  lower of itself and the window's median (nothing, when the window is
  empty), counted as `margin-clamped`: it can lower the window and never
  raise it. Readings toward longer outputs are lower, the safe side, and are
  written as read. On 530 -> 420 with a thin `long` window
  (`TestMuKeyBucket_AMarginMoveNeverRaisesTheWindow`), over the 21 cycles
  before the key moves: main, whose tracker moves the throughput key at once
  on this 21 % shift, leaves `long` at 3.10; the band without the clamp
  raises it to 3.86; with the clamp it stays at 3.10. The switch is
  `SwitchMuMarginClamp`. A freeze on every cycle past the margin, in either
  direction and pending swaps included, would have frozen 8.6 % of cycles at
  6 % noise around 530 (runs up to 26 cycles) and 22-33 % at 10-15 %. The
  clamp applies on fewer cycles, those toward shorter outputs with no swap
  pending, and on those it still writes, and only lowers:

  | Fleet | Noise | Cycles clamped | Longest run |
  | --- | --- | --- | --- |
  | long, 530 tokens | 6 % | 8.5 % | 26 cycles |
  | long, 530 tokens | 10 % | 18.1 % | 24 cycles |
  | long, 530 tokens | 15 % | 18.9 % | 25 cycles |
  | 490 tokens | 6 % | 3.9 % | 33 cycles |
  | 490 tokens | 10 % | 7.5 % | 23 cycles |
  | 490 tokens | 15 % | 10.0 % | 21 cycles |

  (`k2KeyMemo.note`, 50 seeds of 480 cycles at 15 s, cycles with a swap
  pending, which are frozen instead, left out.) The cost is a window biased
  low near a boundary with large swings: the lower readings of the noise are
  written as read, the higher ones of the shorter side capped at the median.
  A clamped reading never raises the window by being appended; a sample still
  being folded across pods can move by the pods already in it (a review probe
  saw a rise over the previous step on 0.17 % of clamped writes, and none over
  the median the clamping started from).
- **k2's settle test** still reads the frozen window as its throughput
  reference (`k2Unsettled`, `serviceRateOnRecordLocked`), at full weight, as
  before: that is the k2 window's own hold.
- **The bucket left does not expire.** `k2KeyMemo.left` stands until the
  next move, so a key whose new window is later swept can be carried from a
  bucket left hours earlier. The carry is lower only and borrowed, so that is
  never the risky side; the memo is swept with the model and not persisted.
- **A moved key is carried lower only** (`carriedThroughput`). When the band
  moves the throughput key to a bucket with no window, it borrows the nearest
  neighbour as before (`nearestSaturatedThroughput`, the shorter bucket on a
  tie), or the bucket it left where that is lower. A key that moves to a longer
  bucket with no derived mu is still priced from the shorter bucket's higher
  mu, as a borrow: that is the neighbour borrow's behaviour, not changed here.

## Prefill capacity, observed

The what-if PR P1 ([what-if capacity](../proposals/slo-capacity-planner.md),
the PR plan) learns what the end-to-end TTFT model
([end-to-end TTFT](../proposals/slo-capacity-planner-ttft.md)) needs of a
prefill pod, and only logs it. `internal/signals/prefill` holds the
estimators; `prefill_observe.go` feeds it each prefill variant's rows after
the replicas are priced, with this analyzer's decode back-pressure
(`decodeSaturated`) and the prefill lower-bound window (`prefill_bound.go`,
passed through `prefillBounds`). Nothing sizes from it.

| Figure | From | Refused |
| --- | --- | --- |
| `V_P`, computed tokens/s | busy minutes (median of at least 5 over the last 30 minutes, `prefill.BusyWindow`; a minute is busy when the row's `QueueMin` was read and is above zero, the pod's KV is not full and decode is not back-pressuring; a lower bound, `DataParallelRanks`, when any came from a multi-rank pod; switch `prefill-busy-minutes`), else the peak under a queue sustained over 3 minutes, else the back-pressure bound (at least 2 readings). The last two are lower bounds; with the planner-only switch `prefill-vp-floor-served` (`prefill.Cycle.VPFloorServed`) a lower bound is raised to the highest rate a pod sustained over 3 minutes, queued or not (`Estimate.VPServedPeak`, `VPFlooredAtServed`); with the planner-only switch `prefill-vp-served-unqueued` (`prefill.Cycle.VPServedUnqueued`), where no source has a reading, that served peak is `V_P` itself (`prefill.SourceServedPeak`, a lower bound with `VPLowerBoundReason` `NeverQueued`), from which the planner prices the knee only (`whatif.Prefill.VPServedOnly` refuses every TTFT). With the planner-only switch `prefill-vp-occupancy-plateau` (`prefill.Cycle.VPOccupancyPlateau`, `prefill/plateau.go`), a `V_P` refused for want of a queue, or a lower bound under it, is read from the plateau of a row's served computed tokens against its requests in prefill per engine (completions a second times `AvgPrefillTime`, over the ranks): source `occupancy-plateau`, `V_P` where the curve flattened (within 10% over 1.5x of occupancy, 15 minutes, every minute at 1 or more), a lower bound where it was still rising (`Estimate.VPPlateau`, `VPPlateauFlat`, `VPPlateauSpan`, `VPPlateauMinutes`). With the planner-only switch `prefill-vp-lone-rate` (`prefill.Cycle.VPLoneRate`, `prefill/lonerate.go`), a `V_P` refused for want of a queue, or a lower bound, is read from light load: the median of a row's computed tokens a request over `AvgPrefillTime`, times its ranks, over at least 10 minutes at under 0.3 requests in prefill per engine and within 30% of the prompt the cycle carries; source `lone-rate`, taken only where the served peak is at most 10% over it, recorded otherwise as a lower bound (`Estimate.VPLone`, `VPLoneMinutes`, `VPLoneIsVP`). With the planner-only switch `prefill-vp-service-line` (`prefill.Cycle.VPServiceLine`, `prefill/serviceline.go`), a `V_P` refused for want of a queue, or a served peak (`NeverQueued`) at or under it, is read from the prefill service line (a `V_P` read under a queue, a lower bound or not, stands): each timed minute's `AvgPrefillTime` inverted for processor sharing, `S = T/(1 + x)` with `x` the requests in prefill per engine, fitted by least squares against the computed tokens a request, `S(x) = s0 + x/V`, over at least 30 minutes whose prompts spread 1.5x between the 10th and 90th percentiles, with a slope above zero whose standard error is at most 10% of it and `s0` at 0 or above; `V_P = ranks * E[x] / (s0 + E[x]/V)` at the minutes' mean computed prompt, source `service-line`, not a bound (`Estimate.VPLine`, `VPLineS0`, `VPLineSlope`, `VPLineMinutes`, `VPLineRefused`). With the planner-only switch `prefill-vp-prompt-coverage` (`prefill.Cycle.VPPromptCoverage`), `V_P` carries the 10th and 90th percentiles of the effective prompts of the minutes it rests on (`Estimate.VPPromptLow`, `VPPromptHigh`); the what-if model flags a price at a mean prompt more than 1.2x outside them `VPPromptNotCovered` (out of region) and prices no TTFT from it. `QueueMin` is collected in a namespace with a TTFT target and while a learner recording is on, so elsewhere in a default production install only the peak under a queue is live; the bound needs `enablePrefillThroughputBound` | `NoPrefillCapacity`, logged with `queuedMinutes` (over the 6 h kept), `longestQueuedRun` and `busyMinutes` (over the 30-minute window; not comparable with `queuedMinutes`) to say which source fell short, with `busyMinutesOn`, `queueMinPods` and `kvFullPods`; `SGLangNoComputedTokens` on SGLang |
| `a`, seconds | an untrimmed fit of `AvgServiceTime` against the effective prompt (`PrefillComputedTokenRate / RequestRate`) over low-load minutes (no queue, occupancy at most 0.1, prompt steady within 10% of every reading in the last 2 minutes, with at least one there), plus the least `AvgTTFT - AvgServiceTime`. `1/slope` is logged as `slopeBound`, an upper bound on `V_P` for validation only. On `ols-sweep`: intercept 8.36 ms, overhead 2.68 ms, `a` 11.04 ms, `slopeBound` about 520k tok/s | aggregated, fewer than 5 minutes, prompts spanning less than 1.5x between the second shortest and the second longest (so each end holds two minutes), one prompt length throughout (`NoPromptVariance`), a non-positive slope or intercept |
| `f` | the busiest pod's share of computed tokens over the mean, less the expected max of `N_p` Poisson counts, over minutes with at least 100 requests a pod on average; median of at least 5. It reads low on a real imbalance at few requests (2:1:1:1 reads about 1.50 for 1.6 at 100 a pod) and high on equal pods with variable prompts (about 1.03 at `Cs²` = 1); `imbalance.go` says why. Above 10,000 requests a pod the Poisson excess is its normal approximation (within 0.33% of the exact sum there, up to 64 pods), so its cost does not grow with the rate | `OnePod`, `NoComputedTokens`, `TooFewImbalanceMinutes` |

"Cannot over-state" holds up to the noise of `rate()`: the peak under a queue
is the max, over up to 6 hours, of each 3-minute window's least one-minute
rate, up to 358 overlapping windows a replica, so it keeps the luckiest one.
`vpLowerBound` keeps its name with that limit stated at the field
(`prefill.Estimate`).

A row is read only from a Ready, non-bridge replica settled for 2 minutes on
the settle tracker. Samples are spaced a minute apart and kept 6 hours, at most
360 a replica; the state is not persisted. It is keyed by the variant key's fields (namespace,
model, variant, the accelerator read through `stableAcceleratorFor`, which
touches nothing, and GPUs) and the engine arguments (`ArgsTag`, behind `#`),
so a redeploy under other arguments starts its own `V_P`, `a` and `f` and the
old key ages out; an image change alone does not.
`llm-d.ai/forget-learned-state` forgets it: `forgetVariant` drops the
variant's keys (not counted in its return), and `forgetLearnedState` drops
every key. The analyzer's eviction sweep (`EvictStaleHistory`) forgets a key
with no cycle for 6 hours, so a key does not outlive its variant or its
model, and counts it as `prefillObservations`. The back-pressure bound is
stashed for the cycle that read it only, at the highest a replica of the
variant read: the cycle takes its model's stashed bounds, those of variants
it does not have included; a cycle whose pricing fails clears them too;
`forgetVariant` drops the variant's; and the eviction sweep drops any left
over a minute, counted as `prefillBounds`.
The line is `prefill-capacity-observed`, at `--v=3`, one per prefill variant
per cycle. The replay switch is `prefill-capacity-observe`; it moves no
golden output.

## Constants

| constant | value | package |
| --- | --- | --- |
| `DefaultKvCacheThreshold` | 0.80 | `internal/config` |
| `DefaultScaleUpThreshold` | 0.85 | `internal/config` |
| `DefaultScaleDownBoundary` | 0.70 | `internal/config` |
| `DefaultQueueLengthThreshold` | 5 | `internal/config` |
| `DefaultChangeTolerance` | 0.20 | `internal/signals/shape` |
| `DefaultKSat` | 0.85 | `internal/signals/itl` |
| `DefaultMinObservableK` | 0.15 | `internal/signals/itl` |
| `DefaultMaxObservableK` | 0.80 | `internal/signals/itl` |
| `DefaultMinSamples` | 10 | `internal/signals/itl` |
| `DefaultMinKSpread` | 0.30 | `internal/signals/itl` |
| `DefaultClearMinSamples` | 8 | `internal/signals/itl` |
| `DefaultClearKSpread` | 0.18 | `internal/signals/itl` |
| `DefaultTierDwell` | 10m | `internal/signals/itl` |
| `DefaultTierSafeMargin` | 0.03 | `internal/signals/itl` |
| `DefaultSteadyFor` | 2m | `internal/signals/itl` |
| `DefaultMaxKDrift` | 0.10 | `internal/signals/itl` |
| `BacklogDrainSeconds` | 60 | `internal/signals/floor` |
| `MinThroughputSamplesToOrder` | 2 | `internal/signals/floor` |
| `ShapeChangeHoldMax` | 5m | `saturation` |
| `DecodeSaturationMemory` | 1m | `saturation` |
| `K2SettleRateFraction` | 0.7 | `saturation` |
| `K2SettleMaxRise` | 0.25 | `saturation` |
| `K2SettleLookback` | 1m | `saturation` |
| `K2SettleMaxGap` | 2m | `saturation` |
| `balance.IdleKvUsage` (as `tuning.idleKvUsage`) | 0.30 | `internal/signals/balance` |
| `IdleSettledFor` | 2m | `saturation` |
| `IdleMaxGap` | 1m | `saturation` |
| `IdleLeaveRatio` | 1.4 | `saturation` |
| `K2KeyBucketSmoothing` | 10m | `saturation` |
| `K2KeyBucketMargin` | 0.03 | `saturation` |
| `K2KeyBucketSwap` | 0.20 | `saturation` |
| `K2KeyBucketDwell` | 2m | `saturation` |
| `JoinedReplicaWindow` | 1m | `saturation` |
| `MinMeasuredOfDerived` | 0.5 | `saturation` |
| `MaxTokensOverCompletions` | 1.15 | `saturation` |
| `MeasuredLowConfirmFor` | 2m | `saturation` |
| `MeasuredDerivedMaxRatio` | 2.0 | `saturation` |
| `MeasuredDerivedReturnRatio` | 1.6 | `saturation` |
| `MeasuredMuFreshFor` | 5m | `saturation` |
| `MeasuredLowHoldFor` | 30m | `saturation` |
| `SiblingMuTolerance` | 0.8 | `saturation` |
| `FloorLagFraction` | 0.5 | `saturation` |
| `FloorTrustFraction` | 0.8 | `saturation` |
| `BacklogGrowthLookback` | 1m | `saturation` |
| `BacklogGrowthMinRequests` | 2 | `saturation` |
| `BacklogGrowthFraction` | 0.10 | `saturation` |
| `ThroughputSampleSpacing` | 1m | `saturation` |
| `DefaultExpectedOutputTokens` | 512 | `saturation` |
| `BytesPerToken` | 4 | `saturation` |
| `EpisodeGap` | 24h | `internal/signals/capacity` |
| `HistoryEvictionTimeout` | 24h | `internal/signals/capacity` |
| `HistoryRetention` | 7d | `internal/signals/capacity` |
| `EvictionTimeout` | 7d | `internal/signals/capacity` |

Most of the `saturation`, `itl` steady-gate and `balance` constants above are
**defaults of policy keys**, `analyzerTuning` and `loadImbalance`
(`internal/config/analyzer_tuning.go`; operator docs in
[Advanced tuning](../reference/scaling-policy.md#advanced-tuning-analyzertuning-and-loadimbalance)).
The `saturation` ones alias the `config.Default*` values, so they cannot drift.
The values in force are read once per cycle: `tuningOf(cfg)` (`saturation/tuning.go`)
fills the resolved policy's unset fields and is kept on `cycle.tune`, which
`computeReplicaCapacity` is handed; `applyThroughputFloor`, called once per
cycle, builds it from the `cfg` it is handed. The judgements take it as a
receiver or an argument, never from a package variable. The ITL gate reaches
`itl.Tracker.Observe` as `itl.Admission.Steady`, an `itl.Steadiness` mapped from
the keys by one constructor, `config.SteadyGateTuning.Steadiness`, in both the
saturation and the slo analyzer (`ScalingPolicy.ITLSteadiness`). The
diagnostic gets `balance.Thresholds` from `steadystate.loadBalanceThresholds`;
`Tracker.Measure` keeps them per model for `Observe` and `Failed`. Window-tied
values (`K2SettleLookback`, `K2SettleMaxGap`, `IdleSettledFor`, `IdleMaxGap`)
are multiples of `ThroughputSampleSpacing`, and `balance.StaleAfter` is the
model's `sustainFor`; none has a key of its own.
`TestTuningDefaultsAreTheCalibratedConstants` pins every default to the value
it had before it was configurable.

The first three are **defaults, not the values in force**. They are assembled into a
`capacity.Horizons` and handed to the analyzer by `WithHorizons`, which the engine
fills from `Config.LearnedStateHorizons()` — `LEARNED_STATE_EPISODE_GAP`,
`LEARNED_STATE_VARIANT_TIMEOUT`, `LEARNED_STATE_BUCKET_RETENTION`. `Horizons.Sanitized` floors each
field at `MinHorizon` (1m) independently and names the ones it replaced, so a single
unusable value does not discard the other two. A zero field takes its default without
being named, so an unconfigured controller logs no error. Zero is also what viper
returns for a value that was set and does not parse (`7d`) or was set to `0`; the
loader reports those itself (`learnedHorizon` in `internal/config/loader.go`), where
the value as written is still known. Read the pair in force off
`a.horizons`; `EvictStaleHistory()` takes no arguments, because a horizon passed per
sweep is a horizon no operator can reach.

### How long learned state lives

A sweep runs once per cycle from the engine, at the top, before any capacity is
computed. Three horizons govern it, and the differences are load-bearing —
getting any of them wrong silently changes replica counts.

**Per-variant state** — the fitted ITL window and its baseline, the replica
start estimate, its outlier counter and the set of pods it refused
(`startOutlierPods`) — ages on `HistoryEvictionTimeout`
measured from when the variant was last *reported*, or last found to exist:
the engine stamps every active and every parked variant just before the sweep
(`notePresentVariants` → `NoteVariantsPresent`). It is a liveness stamp,
because an empty ITL window is not evidence that a variant is gone: a healthy
fleet below k=0.15 offers readings every cycle and holds none, so sweeping on
emptiness deleted the state of exactly the fleets that were doing fine.

**Bucket-keyed windows** — the k2 history and the mu windows the demand floor
prices from — are keyed by workload bucket as well as by variant, and a bucket
the variant has stopped serving must expire while the variant lives, so they
do not use that stamp. They are kept for `HistoryRetention` (7d) from
when they were last **read**: `Touch()` on the read path is what makes "last
read" the measure. Their only writer needs a saturated queue, so aged on last
*write* they would expire on exactly the fleets that are coping, and the figure
a decision depends on every cycle would vanish because the fleet was healthy.

**There is deliberately no trust horizon on a retained measurement.** However
old the figure is, while the window exists it answers. This follows from
`effectiveCapacity = min(k1, k2)`: a measured k2 can only ever pull capacity
*below* k1, so it is the most conservative figure available for its bucket, and
everything it could fall through to — the derived figure, or k1 itself — is
greater than or equal to it. Refusing a measurement can therefore only raise
capacity and order fewer replicas. An intermediate revision of this code added
a 24h trust horizon and fell through to k1; measured across k1 regimes, that
cost between 1.8× and 48× the replicas. Priority 1 replaces the figure on the
first saturated cycle regardless.

**Two timestamps, not one.** `RollingAverage` tracks `lastUsed` and
`lastWritten` separately, because three different questions were being asked of
one field:

| question | field | asked by |
| --- | --- | --- |
| keep this entry? | `lastUsed` | the sweep, via `StaleAt` |
| is a new observation part of this window, or a new episode? | `lastWritten` | the write paths, via `WriteGapExceedsAt` |

Neither is ever read against the wall clock. Every method takes `now` from its
caller, and the analyzer passes its own clock, which the engine pins once per
cycle (`internal/signals/cycleclock`): every stamp in one cycle is the same
instant, and a test that moves the analyzer's fake clock past `EpisodeGap`
sees the window reset. `TestNoWallClockInLearnedState` fails on a `time.Now`,
`time.Since` or `time.Until` in the capacity package or the saturation,
throughput and slo analyzers.

Collapsing them is a live defect: reads happen every cycle, so one field made
every read look like a write, and the write path's "a long gap means a new
episode, so reset rather than blend" check could never fire for any bucket
still being served. Two saturation episodes weeks apart then blended into one
rolling average — measured at 3.85× for k2 and 7.9× for mu, both in the
fewer-replicas direction.

**Two memos age on the *bucket* horizon despite being per variant**, because
each one's value resolves into a bucket key: `lastAccelerator` (into the k2
history key, the throughput key and the ITL window key) and `fleetShape` (into
the throughput key). Expiring either ahead of the window it keys moves the key
to `unresolved` or to a different bucket and makes a retained measurement
unreachable — the measurement is still in the map, and nothing will ever ask for
it again. Both are also stamped when they are **read**, not only when written,
for the same reason the windows are: the read path is the one that runs every
cycle. Those two are the whole set; a new memo whose value reaches a bucket key
has to join them.

**Capacity records** age on `EvictionTimeout` (7d), so a variant parked at zero
over a weekend keeps its engine params and capacity record. The store has no
trust horizon on reads either; `Store.IsStale` and `StalenessTimeout` (30 min)
exist but have no caller on the reconcile path.

Net: at the defaults, a variant that is *deleted* loses its fitted per-variant
figures 24h later. One that is merely parked keeps them, because
`notePresentVariants` stamps every variant that exists just before the sweep,
including on the cycle a long-parked fleet wakes. Seven days without a read costs the bucket's measurement, parked or
not, and seven days costs the capacity record.

**The horizons tick on cycles, not on wall clock.** The sweep is called from
`optimizeV2`, and `optimize` returns early on "No active Variants
found" — so a fleet with *every* variant parked stops sweeping until something
wakes. A variant's state therefore ages out only while some variant is still
live, which is the normal case. This is not a second leak: a parked fleet
learns nothing new, so what it holds is bounded by what it had when it parked.
It does mean that a test which parks the whole fleet and waits measures
nothing — park one variant and leave another serving.

## Reading a decision from the logs

Three lines carry the whole chain. `derived-mu` and `replica-capacity-decision`
are written once per replica, so they sit at `perReplicaLogLevel`
(`logging.VERBOSE`, `--v=3`; `replica_log.go`); at the shipped `logging.DEFAULT`
the per-variant `replica-capacity-summary` stands in for them.
`throughput-demand-floor` is at Info:

- `derived-mu` — every term of the mu derivation, because a mu wrong by 8x
  looks identical in the log whether the fault is the output length, the
  sequence count, the ITL line or the pricing point. `kvReqPerSeq` is the
  priced shape and `kvReqFleet` the fleet's own; `outputDispersion` is the
  spread of output lengths priced into `kvReqPerSeq` (1 is none, or none
  read); `residentKVPerSeq` is the KV the running requests were measured to
  hold, over `residentRunning` requests, and `residentKVBound` which bound
  `kvReqPerSeq` held it to (`none`, `lower`, `upper`, `above-context`,
  `no-hit`, `no-reading`, `off`; issue ev-shindin/llm-scaling-manager#277), and `residentKVBoundFleet` the same for
  `kvReqFleet`;
  `muShortWindow` says whether the pair moved to the short window.
  It, and every ITL line (`itl-window`, `itl-fit`, `itl-fit-declined`,
  `itl-line-borrowed`, `itl-line-none`, `itl-gps-mismatch`), carries `namespace` beside
  `variant`: one Deployment applied to two namespaces logs the same variant
  name in both, and only the namespace tells their lines apart.
- `replica-capacity-decision` — `k1MemoryBound`, `k2ComputeBound`, `k2Source`,
  `boundBy`, `saturatedThroughput`, `saturatedThroughputBucket`. `boundBy` is
  the lower of k1 and k2 by `whatif.LeastOf` (`capacityBound`), the function
  the planner takes its slots, operating-point cap and flow-control caps by;
  k1 names a tie.
- `replica-capacity-summary` — an entry ends in `/sat:<resource>` where the
  replica read a saturated k2 this cycle (P1-obs, admitted, held or refused):
  the resource the event names (`whatif.NameSaturation`, the table in the
  shared-knee proposal): `batch and step budget`,
  `GPU KV`, `flow-control onset` or `compute and latency`. Reported only.
- `throughput-demand-floor` — `arrivalRate`, `backlogRequests`,
  `saturatedThroughput`, `perReplicaCapacity`, `replicasImplied`,
  `heldAtFleet`, `heldWhy`.
