# What-if capacity: from an SLO to a rate, and from replicas to an SLO

**Status:** proposal, 2026-11-02. `cmd/capacity-planner` is built, both questions from a
recording or from Prometheus: see [the CLI reference](#cli-reference) and
[what is measured](#measured-on-the-goldens). Per-bucket answers, aggregated TTFT
(M1) and the controller's handler are not. The decode half reuses
arithmetic the controller runs today. The TTFT model is on its own page,
[end-to-end TTFT](slo-capacity-planner-ttft.md). The recorder fields this work
needs are in [the learner rules](analyzer-learner.md#29-recorder-fields-for-ttft-and-capture),
and TTFT pricing in the SLO analyzer is [SLO tiers](slo-tiers.md) phase 2. This
page supersedes [prefill TTFT model](prefill-ttft-model.md) for how prefill
capacity is modelled.

**Audience:** contributors. Operators read [the scaling policy reference](../reference/scaling-policy.md)
for what runs today.

## The two questions

1. **"My SLO is a mean TPOT of 4 ms and an end-to-end TTFT of 200 ms at p95.
   What request rate can this fleet carry?"** Optionally per token bucket.
2. **"I run 1 prefill and 1 decode replica. At what rate do they saturate, and
   what SLO do they hold below that?"** The answer is one pair, TPOT and
   TTFT at percentile `q`, at one operating rate.

TPOT is the mean by default. A TPOT target may instead be a **percentile over
requests of each request's own TPOT**, `(e2e − TTFT)/(output tokens − 1)`, as
MLPerf Inference's LLM server scenario, vLLM's `benchmark_serving`, guidellm,
SLO-attainment work such as DistServe, and the QoS proposal state it:
`--tpot 4ms@p90`. A percentile over individual token gaps (ITL) is not
supported.

TTFT is end to end, as the client sees it: router queue, engine queue, prefill,
KV transfer, decode's admission and first step. Both questions are answered
from a recording, from a live Prometheus with no controller installed, or
(only if asked) inside the controller.

## At a glance

| | |
| --- | --- |
| **Decode** | Reuses the ITL line and the SLO analyzer's TPOT pricing unchanged, moved to a `signals` package so a CLI can call them. A per-request TPOT percentile is the mean times a ratio `R_q` learned from the router's per-request TPOT histogram. Decode admission is a birth-death chain over the batch cap's slots. |
| **TTFT** | Per-pod queue with the measured imbalance; the router's flow-control queue only above the rate where it starts holding requests; prefill capacity as a token throughput from sources that cannot over-state it; parts combined by convolution and an optimised union bound. See [end-to-end TTFT](slo-capacity-planner-ttft.md). |
| **Packaging** | `internal/signals/whatif` and `internal/signals/prefill`, an adapter `internal/whatifsource`, a CLI `cmd/capacity-planner`. |
| **Validated** | TPOT is measured against the goldens: [the table](#measured-on-the-goldens), 14 of 16 lines the planner answers on in bound. The decode knee is in bound on 5 of its 11 figures there and is validated only where the envelope measured it; prefill's own latency is not validated: no golden has the data. TTFT on a fixed-replica staircase, flow control off and on, prints UNVALIDATED until a run passes. |
| **Refuses** | With no evidence for a term, rather than guessing. |

## A session

Proposed commands. The central values are the [worked example](#worked-example-ols-sweep):
the decode side from the `ols-sweep` golden's last ITL line, `V_P` assumed
because that golden holds no evidence of it. The bands are illustrative.

```
$ capacity-planner replicas-to-slo --recording ols-sweep.jsonl.gz --cycle last \
    --model m --prefill 1 --decode 1 --ttft-percentile 90 --assume-vp 30000 \
    --tpot-percentile 90 --assume-tpot-ratio 1.3
knee            13.31 r/s   decode, batch cap binds at fill 0.732
operating rate  11.32 r/s   0.85 x knee (scaleUpThreshold)
mean TPOT       3.66 ms     [3.58 .. 3.79]   line ols, observed fill up to 0.62
TPOT p90        4.76 ms                      per request; R_q 1.3 ASSUMED (no TPOT histogram)
TTFT p90        160 ms      [146 .. 207]     end to end; UNVALIDATED; V_P ASSUMED
                (154 ms if prefill and decode waits were independent)
flags: flow control inferred off (no queue series); T_xfer omitted (not collected);
       prompt spread assumed (cv 1)
estimate from cycles 1-226, not a guarantee; see basis (-o json)

$ capacity-planner slo-to-rate --recording ols-sweep.jsonl.gz --cycle last \
    --model m --prefill 1 --decode 1 --tpot 4ms --ttft 200ms@p95 --assume-vp 30000
role     est. rate at SLO   bound by                                basis
decode   11.32 r/s          operating-point cap (TPOT alone: 12.03)  ols [11.0 .. 11.5]
prefill  11.10 r/s          TTFT p95                                 UNVALIDATED; V_P ASSUMED
fleet    11.10 r/s          prefill TTFT p95
estimate from cycles 1-226, not a guarantee; see basis (-o json)
```

- **Knee**: the rate at which a role saturates; the fleet's is the lower.
- **Operating rate**: 0.85 of the knee, the autoscaler's headroom.
- **Fill**: how full a decode replica's KV cache is, 0 to 1.
- **Bound by**: the constraint that set the rate; on a tie all are named, the
  operating-point cap first.
- **Bands**: 10th to 90th percentile of a block bootstrap, so not symmetric.

These are the proposal's figures, at `cv` 1. [As built](#ttft-as-built) the CLI
assumes S1's `cv` 2, prints no TTFT band and adds a `prefill knee` row: the same
commands read 373 ms and 0.25 r/s, the 20 ms a hop the recording has no fit of
([the decode term](slo-capacity-planner-ttft.md#as-built-the-decode-term)). The prefill
pod is priced as processor sharing
([as built](slo-capacity-planner-ttft.md#as-built-processor-sharing)), but past a prompt
cv of 0.25 as the larger of that and the first-come queue, which at `cv` 2 is first
come's.

Refusals, flags, the standalone mode and exit codes are in the
[CLI reference](#cli-reference).

## Terms

| Term | Meaning |
| --- | --- |
| ITL line | `ITL(k) = A·k + B`, inter-token latency against fill `k`, fitted per variant (`internal/signals/itl`) |
| Tier | Where a line came from: `ols` (full fit), `pinned-B` (slope fitted, intercept held from the last full fit, or 6 ms if none), `held` (last slope kept), `borrowed` (another variant's line) |
| Line check | The token rate the line predicts at a replica's fill against its reported `generation_tokens` rate (`itl.GPSErrorPct`, 15%; the analyzers call it the GPS check) |
| `KVreq` | KV tokens one in-flight request holds on average. On the decode side the planner prices the measured KV per running request (tokens in use over running requests), held at least at `ILeff + D·OL/2`; with no reading, the whole context `IL + D·OL/2`. `ILeff = IL·(1 − hit)` is the prefill side's prompt, `D` the spread of output lengths, 1 with no reading |
| `V_P` | A prefill pod's prompt-token throughput while it has work |
| `a` | The fixed latency one request pays on a prefill pod |
| Batch cap | Most sequences an engine runs: flags, else the `llm-d.ai/max-num-seqs` annotation, else learned (ev-shindin/llm-scaling-manager#422, ev-shindin/llm-scaling-manager#429) |
| Presence bit | A `...Known` flag beside a metric, so a missing reading is never read as zero |

## Decode: TPOT from the ITL line

**TPOT is a mean by default** (`whatif.PriceTPOT` in `internal/signals/whatif/decode.go`: "TPOT is a MEAN ... no tail
model"); a per-request percentile is supported [below](#tpot-as-a-percentile-over-requests).

A decode replica at fill `k` holds `n(k) = min(k·C/KVreq, batchCap·ranks)`
sequences, each emitting a token every `ITL(k)`. So TPOT is `ITL(k)` and the
replica's request rate is `λ_rep(k) = n(k)/(ITL(k)·OL)`: `whatif.ReplicaTokenRate/OL`
in the SLO analyzer, `whatif.DeriveMuAtCap` in saturation. For a given rate the fill is
closed form (Little's law, residence `OL·ITL(k)`):

    k(λ_rep) = λ_rep·OL·B / ( C/KVreq − λ_rep·OL·A )

valid while the denominator is positive and `n` is under the cap.

**Residence from the KV pull, behind a switch (#301).** A P/D decode replica
holds a request's KV from the start of its pull, not from its first token, so
its residence is `H + (OL − 1)·ITL(k)`, `H` the decode engine's TTFT at the
prompt (`whatif.Decode.HeldBefore`), which ends at the first output token, so
that step is in it; the fill is
`k = λ_rep·(H + (OL − 1)·B) / (C/KVreq − λ_rep·(OL − 1)·A)`, with the same
residence in the admission chain and the knee. A TTFT read with requests
waiting on decode capacity is a queue, and a waiting request holds no KV: it is
not used, nor is an unread one or one from a window whose decode backlog is
unread, and the figures are flagged `ResidenceUnread`. An engine that does not
export `num_requests_waiting_by_reason{reason="capacity"}` (vLLM releases
before it, other engines) never says why its requests wait, so its backlog is
always unread and the switch prices no residence there: the figures stay at the
closed form, the low (optimistic) side, flagged. `H` is read at the
recorded load and held at every rate, and it times the batch slots too, where a
request pulling its KV holds cache but not yet a running slot: a knee the slots
bind is priced low. With `H = 0` every figure is the closed form
above, exactly. At 8k prompts and 26 output tokens `H` is about a third of the
residence; at 1000/1000 under 1%. Planner-only replay switch
`decode-residence-pull`, off. Where `H` is at least one step `ITL(k)` it only
raises the fill, so no TPOT reads lower with it (the knee and the rate for a
target do drop); alone it moves the 0.6B staircase's mean TPOT further over (r1 B,
1.36 to 1.56 of measured), where the line already reads high. Beside
`itl-hold-steady-slope` and `itl-line-at-floor` it lifts the bursty phases they
read low (r2 C at Ca² 4, mean TPOT 0.79 to 0.85, steps read low 18 to 3 of 30):
it should go on with them (nothing enforces it).

**The fill a request sees under clustered arrivals, behind a switch (#291 (b)).**
Little's law gives the time-average fill; a request is counted where requests
arrive, and clustered arrivals put more of them beside it. For a stationary
stream with interarrival squared coefficient of variation `Ca²` the arrivals
expected beside a typical one, beyond the rate's share, number `Ca² − 1` (the
counts' variance over a long window is `Ca²` times their mean); each of `N_d`
decode replicas, taking a share at random, holds `e = (Ca² − 1)/N_d` of them, all
taken as overlapping the request's residence (hundreds of steps against clusters
of a few interarrival times; where the residence is short this reads high). As a
fill that is `ε = e·KVreq/C`, and the request's steps run at `ITL(k + ε)`, so the
fill is the fixed point `k = λ_rep·(H + S·B + S·A·ε) / (C/KVreq − λ_rep·S·A)`,
`S` the steps, and the mean TPOT is `ITL(min(k + ε, k_full))`. TTFT reads the
decode's first step (and the decode term) at the same fill, and the
below-band and extrapolated-fill flags are judged there too. The line was
fitted at the engines' own arrivals (Poisson on every recording that states
none), so only the excess over Poisson is priced: `Ca² ≤ 1` prices none. The
knee is unchanged (a full batch is no fuller), and so is the decode admission
chain, which stays Poisson. It reads the `Ca²` stated with `--arrival-cv2`,
flagged `AssumedArrivalCV2` on the decode figures. Planner-only replay switch
`decode-burst-fill`, off. With the hold, the lift and the residence on, the
staircase's bursty C phases at `Ca²` 4 read a mean TPOT of 0.98 to 1.06 of what
was measured (from 0.84 to 0.89 without it), and the Qwen3-32B C phases 1.04.
It stays off because, with all four on, other figures still read under what
was measured (the status is kept on issue #291). The per-cycle rates of a held
step are not used: their spread is the counts' noise (`cv² ≈ Ca²/(60λ)`), well
under the clustering inside a cycle.

The pull also loads the decode pods while their KV fill reads near idle: with
processor sharing on (the CLI's default) the pull is a stage on each decode pod,
`E[I]·κ/BW` of work at `λ/N_d`. The report's decode utilization carries it as a
`KV pull` row (`utilization.decode.kvPull`: the stage's utilization per pod and its
mean wait), on a P/D fleet with a decode line and a transfer, and says when it is
the larger wait in TTFT, on its own larger than decode admission's and than the
prefill side's. The row stands where the TTFT is refused, with its utilization
and no wait: at 1 or above the pull saturates the decode pods, the refusal's
reason; and at a prompt spread past processor sharing's, where first come's larger
price is taken and no pull stage is priced, with its utilization and no wait
(`unpriced` says which). Where the pull is the larger mean wait, that wait sits on
the decode pods, not the prefill pods: on the 0.6B warm-up at 9 prefill, decode 2, 3
and 4 gave p95 TTFT 322, 218 and 198 ms at a KV fill under 0.01. A missed TTFT names
the pull, not decode admission, in the verdict's reason.

Corrections: on the decode side `KVreq` is the measured resident KV per running request, or the whole context `IL + D·OL/2` with no reading (a prefix hit saves decode KV only where running requests share the blocks). The analyzers price `KVreq = ILeff + D·OL/2` with the output spread
`D = E[O²]/E[O]²` (ev-shindin/llm-scaling-manager#276), read from the output-length histogram, in the saturation
analyzer, the slo analyzer (switch `slo-kv-per-request-output-dispersion`), the
throughput analyzer (switch `throughput-kv-per-request-output-dispersion`, ev-shindin/llm-scaling-manager#433) and
[the CLI](#recording-mode-as-built-d3). TPOT per accepted token under speculative
decoding (ev-shindin/llm-scaling-manager#274, PR ev-shindin/llm-scaling-manager#430) is applied once, where the saturation analyzer fits its
line (`domain.ReplicaMetrics.ITLPerToken`). `cmd/capacity-planner` applies nothing of its
own: it prices that line, so it inherits the correction. That rests on reading the
code: no committed recording speculates. The slo analyzer still reads step time
([where decode is most wrong](#where-decode-is-most-wrong)).
`KVreq` assumes prompt and output length are
uncorrelated (the exact footprint is `E[IL·OL]/E[OL] + E[OL²]/(2·E[OL])`), so a
positive correlation makes the rate read high; and `whatif.ReachableFill` clamps `k`
to the batch-cap fill `batchCap·KVreq/C`.

### TPOT as a percentile over requests

**What it is.** Each request has its own TPOT,
`(e2e − TTFT)/(output tokens − 1)`, the average gap over its own generation. A
percentile target says that share `q` of requests must have their own TPOT at or
below the target. The router records exactly this, one observation per request,
in `llm_d_epp_request_streaming_tpot_seconds` (a histogram), for streaming
requests with at least 2 output tokens, and only when the response carries
`usage` (the client sends `stream_options.include_usage`, or vLLM runs with
`--enable-force-include-usage`). Without that, the series is empty even on a
router that publishes it.

**What is not supported: percentiles over token gaps** (ITL, every gap of every
request pooled). The ITL line models the mean step time against fill, and
nothing in the codebase models the spread of single steps: chunked prefill
landing in a step, a preemption, a speculative step accepting zero tokens. A
token-gap percentile also weights a long request by its length, so it is not a
per-request service level. It gives `TokenGapPercentile`.

**The model.** `TPOT_q = ITL(k) × R_q`, where `R_q` is the ratio of the `q`-th
percentile to the mean of per-request TPOT. `R_q` is above 1 because:

- a request's fill moves over its residence, so requests that live through the
  busy periods see a higher mean ITL;
- a short output averages few gaps, so its TPOT spreads more: `R_q` depends on
  output length, and is learned per output bucket where the data allows;
- speculative decoding accepts a variable number of tokens per step (ev-shindin/llm-scaling-manager#274);
- on aggregated pods, prefill chunks land in decode steps (ev-shindin/llm-scaling-manager#275).

**Learning `R_q`.** From the router's TPOT histogram, per window: the bucket
holding the `q` quantile, read at its **upper edge**, over the window's mean
(`_sum / _count`). `R_q` is the 90th percentile of those per-window ratios (as
built, the median plus a margin, and a coarse bucket bounded by the mean: see
"R_q, as built" below), and
never below 1. The histogram is model-wide, so it pools output lengths and
variants: a per-bucket answer uses the pooled `R_q` and is flagged, unless a
load generator's per-request log supplies the per-bucket ratio. The window mean
is request-weighted, while `ITL(k)` is a step-time mean, which is
token-weighted; multiplying one by a ratio over the other assumes the two
agree, the same assumption the mean TPOT target already makes.

**Resolution.** The router's default edges (`DefaultRequestTPOTBuckets`) are
0.5, 2.05, 5 and 10 ms, then coarser. At the worked example's 3.66 ms mean, the
p90 lands in `(2.05, 5]` or `(5, 10]`, so a window reads 1.37 or 2.73, whatever
the true spread: `R_q` is set by the grid, not the traffic. It stays
conservative (an upper edge never under-states), but coarse. So:

- the remedy is the router's `RequestTPOTBuckets` override, with edges a few
  percent apart around the target (for example every 0.25 ms from 2 to 8 ms
  for a 4 ms target);
- the basis prints the `q` bucket's width over the mean, and flags it above
  0.25;
- a `q` quantile in the `+Inf` bucket has no upper edge, and gives
  `TPOTQuantileUnbounded`.

The example's assumed 1.3 could not be learned from the default buckets: the
smallest ratio they can give there is 1.37.

**Sources.** The router histogram is the default, because it is what the client
sees and what the SLO is judged on. The engine's per-pod
`vllm:request_time_per_output_token_seconds` is the fallback: it is per variant,
needs no `usage` option and is read near the `k` it is applied at, but it misses
the router's own streaming path and exists for vLLM only. It is used, flagged,
when the router histogram is empty or its resolution is flagged. The SLO
analyzer's percentile ([SLO tiers](slo-tiers.md#later-a-tpot-percentile)) uses
the same rule and the same library.

As built in the CLI, with three choices the page left open. The engine's replaces a
coarse router only when it is not coarse itself: swapping one grid for another
buys nothing, and the router's is what the client sees. A router histogram that is
malformed, or whose quantile is unbounded, stands as its refusal: that is a reading,
not an absence. And with no router to fall back to, the engine's histogram answers
only where it resolves the percentile. A `q` bucket wider than the window's mean
(`whatif.MaxEngineBucketWidth`, four times the coarse flag's width, read at `R_q`'s
own rank) refuses `TPOTBucketTooWide`, and names `--assume-tpot-ratio`. That line is
stated, not measured. It is what `throughput-sweep-restart` needs: it has no router
latency, and vLLM's edges of 10, then 25 ms sit around a 3 ms mean, so p90, p99 and
p99.9 each read the same bucket's edge, 21.79 ms, and the window's bucket is 6.78
times the mean. No figure there answers the percentile asked. A refusal of the
engine's own, such as `TPOTQuantileUnbounded`, is returned as it is.

A coarse `R_q` is refused as well, `TPOTBucketTooWide`, on a variant whose decode
step is host-bound: a line with a measured intercept (an ols fit, a pinned or held
`B` that is not the default; not the least ITL above the band, not a borrowed line)
whose `B`, and its floor read below the band, are under 5 ms. On the 0.6B staircase
such a line priced p90 TPOT at the mean while the fleet measured a p90 1.3 times and
a p95 1.6 times its mean: the tail is host jitter (scheduling, sampling,
detokenizing), not the fill the line models, and the coarse bucket's grid would set
the percentile (#291). The refusal is per variant, so a variant with no line or a
slow step beside it still prices; it replaces only a figure, never a refusal the
library gave, so an overloaded fleet still reads `Saturated`; and it carries the
read's flags, `EngineTPOTHistogram` included where the engine's histogram was read.

The collector reads the engine's buckets and not its `_sum`, so the window's mean is
each row's `AvgITL`, weighted by its requests, the assumption the mean TPOT target
already makes. An answer from it is flagged `EngineTPOTHistogram`, and the row says
`R_q 1.2 from 40 engine TPOT windows, not the router's`, with
`inputs.tpot.ratioSource` `engine histogram`. No committed recording answers from it:
the case is held on built windows (`TestEngineTPOT_TheOrder`). A refusal priced on
`R_q` keeps what it rests on, `EngineTPOTHistogram`, `CoarseTPOTBucket` or
`AssumedTPOTRatio`, as an answer does.

**R_q by censored likelihood, behind a switch (#279).** Read at the `q`
bucket's upper edge and then at an order-statistic margin, the planner's p90/p50
read 1.55 on the Qwen3-32B shape-A phase against a measured 1.27 to 1.31 (#279,
at v0.12.2; 1.57 in this branch's replay).
`whatif.TPOTRatioCensored` fits every window a lognormal at the window's own
mean (`_sum/_count`) with one log-spread `σ` shared by all, each bucket count the
mass between two edges, and reads `R_q` as that lognormal's `q`-quantile over its
mean, `exp(σ·z_q − σ²/2)`, with no margin and never above the edge reading;
`byFill` is learned the same way. A window whose every request sits in one
bucket does not identify `σ` (its likelihood rises as `σ` falls): fitted alone,
the windows' median read a ratio of 1.01 on the Qwen3-32B shape-A phase, p90
TPOT 22 ms against a measured 38. Pooled, the windows that spill into the next
bucket set `σ`, where the second-fullest bucket holds real mass (3 requests and
2% of the window: a sliver past an edge would set it for every window pooled);
with none, or a fit at the floor of the `σ` range, the edge reading stands. By
fill, each bucket is fitted on its own windows, never above that bucket's own
edge reading, and one whose windows do not identify `σ` takes the global `R_q`
capped there. Flags and refusals are the edge reading's; a fitted read is not
replaced by a coarse engine histogram's edge reading where the router's buckets
are coarse, since the fit is what reads inside them, but a fine engine reading
stands over it, as without the switch: it is a measurement where the fit is a
model of one, and the switch then never refuses a host-bound variant's
percentile that it priced off. Requests past a window's last
finite edge are a cell of their own. Planner-only replay switch `tpot-ratio-censored`, off: on the
Qwen3-32B shape-A phase it reads p90 over p50 at about 1.22 where the edge read 1.57
(against a measured 1.27 to 1.31),
and the router's 10, 20 and 40 ms buckets hold the measured p50 and p90 in the
same bucket in nearly every step, so the backtest cannot say which is right
(both unresolvable); on the shorter-output phases it moves the p90 from about
the interpolated measured figure (19 ms) to 14 to 15 ms. Nothing there shows it
reads at or over the truth, so it stays off.

**Without a histogram**, a percentile TPOT is refused (`NoTPOTHistogram`).
`--assume-tpot-ratio R` gives a flagged answer instead. Recommendation: refuse
by default, because no default ratio has been measured; a stated default would
be read as one.

**R_q, as built.** Three changes to how `R_q` is
read, one rule kept: an `R_q` never reads below the truth.

- **A coarse bucket, bounded by the window's mean** (`whatif.readWindow`). Read
  at its upper edge, a bucket gives every percentile inside it the same ratio:
  on a 14 ms mean under the router's 10, 20 and 40 ms edges, p50, p90 and p99
  all read 20/14, and the planner printed one TPOT for all three. A `q` bucket
  wider than a quarter of the mean is now read at the lower of its upper edge
  and the most the window's sum allows. Every request is at least its bucket's
  lower edge, and the requests at or above the rank inside the `q` bucket are
  at least the quantile, so `sum >= floorSum + (cum - rank)*(x - lower)` caps
  the quantile `x`. That is a bound, not an estimate: it is never below the
  true quantile. It separates p50 from p90 where the mean allows it, and leaves
  p90 and p99 on the bucket's edge where it does not; the answer is flagged
  `MeanBoundedTPOTPercentile` when it read below the edge. The bound needs the
  sum of exactly the requests the buckets count, so it is skipped, and the
  bucket's edge read, where that is not shown: the engine fall-back, whose sum
  is its count times a step-time ITL (`TPOTWindow.SumMeasured` false), and a
  window whose buckets hold more requests than `_count`, scraped a moment
  apart. Reading inside the bucket linearly, as `histogram_quantile` does,
  under-states the truth (8 of 595 readings on the property test's lognormal
  draws, by up to 7.1%), and is not done.
- **The median window plus a margin, not the 90th percentile** (`ratioRank`).
  `R_q` is the lowest order statistic of the per-window ratios that is at or
  above their median with 90% confidence: `P(Binomial(n, 1/2) <= k) >= 0.9`.
  With 576 windows that is about the 304th; with 6 or fewer it is the largest,
  the worst window. Each window's reading is at or above its own quantile, so
  `R_q` is at or above the median window's true ratio with that confidence.
  The 90th percentile it replaces priced a p50 at a p90-of-p50 across windows.
- **R_q by fill** (`TPOTRatio.ByFill`, `whatif.FillRatio`). Each window
  carries its cycle's fill, the mean over serving decode rows of the `k` the
  ITL line pairs with (`learnreplay.decodeFill`), and `R_q` is read again per
  fill bucket of 0.2 by the same reading and rank. A bucket keeps its window
  count; under 5 windows (`whatif.MinFillRatioWindows`) it is priced at the
  global `R_q` and an answer read there is flagged `GlobalTPOTRatio` (in
  slo-to-rate, only where the TPOT target sets the rate). With no bucket
  learned, `ByFill` is nil and the answer is the one-ratio answer.
  - **Rising is imposed, not learned.** Each bucket is raised to the one below
    it, a running maximum over fill; `learned` keeps the bucket's own reading,
    and the human note prints both. Raising a ratio only prices a percentile
    higher, so it is safe, and it keeps `ITL(k)·R_q(k)` strictly rising so
    that slo-to-rate's bisection has one answer. Its cost is that one high
    bucket lifts every bucket above it.
  - **A step, not a line.** A fill reads its own bucket's value across
    `[Lo, Hi)`, never a blend with the bucket below, so no fill reads under the
    ratio its bucket priced. Where the product jumps past the target at a
    bucket's edge, slo-to-rate answers on the side below it.
  - **Small counts.** With 6 windows or fewer, in all or in one bucket, the
    median's margin reaches the largest: `R_q` is the worst window, and the
    human note says "(the worst of N)".
  - **Checked.** A curve that falls, holds a ratio below 1, or does not tile
    `[0, 1]` edge to edge is refused `InvalidInput`.
  - **Used** by replicas-to-slo, slo-to-rate and the `/v1/plan` curves. The
    frozen staircase file writes `byFill` beside the global `value`, and each
    bucket's `percentileTPOT` at the operating fill, which the staircase
    analyzer scores against (`staircase_analyze.py`); a file without them is
    scored, as before, at the mean times the global ratio. The learned state
    itself is replayed from the recording, not stored.

**Measured.** Qwen3-32B P/D, 2 + 2 replicas, learned from each run's warm-up
recording, against the client's per-step TPOT: q32j is 45 steps over three
shapes, q132d 2 steps at 8000/200 (its other 2 steps are void: the fleet was
short). The line is read at the real fill below the band (#167), on both
sides. Mean error of the prediction over the measurement, before (main) and
after, and the smallest margin over all steps after:

| Run | Reading | Steps | Before | After | Smallest margin after |
| --- | --- | --- | --- | --- | --- |
| q32j | mean | 45 | +2% | +2% | -5.1% |
| q32j | p50 | 45 | +89% | +12% | +3.4% |
| q32j | p90 | 45 | +78% | +63% | +51.1% |
| q32j | p99 | 45 | +69% | +66% | +48.3% |
| q132d | mean | 2 | -4% | -4% | -4.1% |
| q132d | p50 | 2 | +79% | +5% | +4.9% |
| q132d | p90 | 2 | +67% | +54% | +53.1% |
| q132d | p99 | 2 | +57% | +56% | +55.8% |

No percentile step reads below its measurement. The mean, which this change
does not touch, reads up to 5.1% low on 23 of the 45 q32j steps and on both
q132d steps: that is the line's reading below the band, not R_q. The
percentiles now separate: on the first q32j 8000/200 step p50, p90 and p99 read
12.2, 19.1 and 20.6 ms, where before all three read 20.8; q132d's first step
reads 12.7, 19.8 and 21.4, where before all three read 21.5. The gain is p50's,
from the coarse-bucket bound and the median rank, not from R_q by fill.

**p90 and p99 are still about 1.6 times the measurement** (+63% and +66% on
q32j), and that is R_q: it prices p90 over the mean at about 1.70, against
1.02 to 1.10 measured by the client. The router's 10, 20 and 40 ms edges cannot
place a percentile inside a 10 ms bucket around a 12 to 30 ms mean, and the
bound proves little above the median, so p90 and p99 sit near the bucket's
edge. R_q by fill moved these runs little: the A steps show p50's ratio rising
from 1.09 at the lowest fill to 1.25 near the knee, and p90's barely, because
the same coarse edges set every fill's reading. It is built and tested, and
not validated by these runs. Router TPOT edges a few percent apart around the
target are what would firm up R_q; until then a percentile TPOT from the router
histogram is a safe upper figure, not an estimate.

**Inversion.** Question 1 inverts `ITL(k)·R_q = t`: `k* = (t/R_q − B)/A`, then
the same clamps and cap as the mean. Question 2 reports TPOT at both the mean
and percentile `q` (`--tpot-percentile`; else the mean only, since the scaling
policy has no TPOT percentile today: setting one is a validation error).

### Decode admission

A birth-death chain on the requests a pod holds, with
the line at each state's own fill; [end-to-end TTFT](slo-capacity-planner-ttft.md#decode-admission)
has it. Its wait is negligible until close to the knee, then rises fast: in the
worked example the wait probability is 0.032 at 0.85 of the knee and 0.131 at
0.90, with a p90 wait of 203 ms there. That is why question 1 caps decode at the
operating point.

## TTFT, in one paragraph

TTFT is the wait before prefill (router and engine), the request's own prefill
`a + I/V_P`, the KV transfer, and decode's admission wait and first step.
`V_P` comes from busy minutes, an observed peak under a queue or saturation's
back-pressure bound, else the tool refuses (or takes `--assume-vp`, flagged).
Each prefill pod is an M/G/1 queue on prefill work, fed its share of arrivals
with the measured imbalance. EPP flow control adds a router queue only above
the rate where its gate closes; below it nothing changes. The parts are
combined by convolution where independent and by a union bound, with an
optimised split, across the prefill and decode sides. The full model is
[end-to-end TTFT](slo-capacity-planner-ttft.md).

## Inverting the models

### Question 1: from an SLO to a rate

**Decode, TPOT `t`.** For the mean, `k* = (t − B)/A` (`whatif.PriceTPOT`); for a
per-request percentile, `k* = (t/R_q − B)/A`. `TargetBelowFloor` if
`ITL(k_low)·R_q ≥ t` (`R_q` = 1 for the mean; `k_low` below). Clamp to the band's top and the batch cap.
Below the band's bottom, `k*` stands, flagged `BelowFittedBand`.
Rate `N_d·λ_rep(k*)`, **capped at the operating point**, because past it the
admission wait is no longer small. `--headroom 1` lifts the cap.

**Prefill, TTFT `T` at percentile `q`.** TTFT rises with the rate, so bisect
below the lowest knee (with flow control on, also below the decode gate's
onset) for the largest rate whose union-bound TTFT is at most `T`, decode
admission priced at the same rate. When the prefill side alone would allow more,
the answer is the rate decode admission holds it to, flagged. If own prefill,
transfer and `ITL(k_low)` alone exceed `T`, `TargetBelowFloor`.

**The fleet** carries the smaller of the two roles, then the operating-point cap.

### Question 2: from replicas to an SLO

1. **Knees.** Decode: `N_d·λ_rep(k_full)`, with `k_full` the lower of the
   policy's band top (`analyzerTuning.itlBand.maxObservableK`, 0.80 by default:
   the highest fill the line is fitted on, a policy knob, not a physical limit)
   and the batch-cap fill (physical). Prefill: `N_p·V_P/(f·E[I_eff])`. The
   binding role has the lower knee.
2. **Operating point.** `scaleUpThreshold` (0.85) times the knee, in rate,
   applied once (as `whatif.RealisedFill`), or `--rate`.
3. **Answer.** TPOT from the closed-form fill, as the mean and, when a TPOT
   percentile is asked, as `ITL(k)·R_q`; TTFT at percentile `q`
   (`--ttft-percentile`, else the policy's, else 90). Floors are printed: TPOT
   never beats `ITL(k_low)` (times `R_q`); TTFT never beats
   `a + I_q/V_P + ITL(k_low)`.

**The lowest fill the line is read at, `k_low`** (`whatif.LowestFill`). The
line is read below the band only when two things hold:

- **Its intercept `B` is not a guess**: an `ols` line's own `B`; a `pinned-B` or
  `held` line's `B`, which only a full fit of the variant's readings stores; or
  an `above-band` line's `B`, the least ITL read above the band, which is an
  upper bound on the engine's floor by construction, so reading below the band
  from it errs high. The default intercept (`itl.DefaultBaselineSec`, 6 ms), a
  `borrowed` line's donor `B` and a line of unknown tier are guesses. A
  `pinned-B` or `held` line on the default `B` is refused (`PinnedDefaultB`),
  unless B is stated (`--assume-itl-b`, flagged `AssumedITLB`; #225).
- **A floor was read below the band**: the 10th percentile of the variant's
  latest mean ITLs (at most 240) read off a ramp at a fill under the band's
  bottom, the readings the fit drops as idle, from at least 10 of them.

Then `k_low` is the fill where the line reaches that floor, clamped to
`[0, band.lo]`: below the band the line is read at the fill itself, never under
what the engines were seen to do there. Otherwise `k_low` is the band's bottom,
`analyzerTuning.itlBand.minObservableK`, 0.15 by default: with no evidence below
the band the line is not extrapolated there.

A fill below the band is flagged `BelowFittedBand` either way. Questions 1 and 2,
the knee, the admission chain and TTFT's decode step all read the same `k_low`,
so a rate from question 1 fed back to question 2 gives the target back. A
`held` line is never refitted, so it has no bootstrap band, below the band or in
it: its `B` and `A` are as old as the fit that stored them, and only the flags
`HeldLine` and `BelowFittedBand` say so.

Why: on the Qwen3-32B TP2 P/D staircases at 8000/200 the decode pods ran at a
fill of 0.02 to 0.06. Read at 0.15, the held line (A 42.5 ms, B 10.4 ms) priced
16.8 ms at every step; the clients measured 11.5 to 13.0 ms, so the mean read 29%
to 46% high. Read at the planner's own closed-form fill, which came within 0.01
of the measured KV fill, it reads -5% to +1% (31 steps; -4% on a second run, 4
steps). `TestMeanTPOTAtTheFill_Q32jStaircase` freezes it. The floor read under
the band was 10.82 and 10.83 ms on the two runs, at a fill of 0.009 and 0.016,
under every step: the floor is a margin, not a change to these figures. One model and
one engine back this; `throughput-sweep-restart` (below) is a held line that
would still read 32.6% slow at the fill below the band, so the reading is not
uniformly accurate there. Its learned window has no floor below the band, so
the planner keeps reading it at the band's bottom.

**Where the planner and the controller differ.** The controller's own pricing
keeps the band's bottom as its floor (`whatif.PriceTPOT`,
`whatif.ReachableFill`). Two cases follow:

- A TPOT target between `B` and `ITL(band.lo)`: the planner answers a rate, the
  controller marks the target infeasible and leaves the variant to saturation
  scaling.
- A batch cap that binds below the band (short requests): the planner reads the
  knee at the slots' own fill, the controller at the band's bottom, so the
  controller prices up to `ITL(band.lo)/ITL(slot fill)` less capacity a replica,
  1.6x on the q32j line, and may scale to more replicas than the planner says.

**Two headroom conventions.** The tool applies 0.85 in rate; saturation applies
it in fill (`whatif.PricingK` = `KvCacheThreshold × ScaleUpThreshold`, 0.68). The rate is
concave in fill, so a saturation-driven fleet runs hotter: `λ_rep(0.68)` is
12.99 r/s in the worked example, against 11.32. The tool prints the rate
convention only, the lower of the two here. **`--headroom-space fill`, proposed
here, is cut.** The headroom is a fraction of a knee in `whatif.SLOAtReplicas`,
`whatif.RateForTPOT`, the bands and the fleet row. A fill has no meaning for prefill,
so a fleet's operating point would mix two spaces.

### Token buckets and the current mix

A bucket is a range of prompt length, output length, or both, on
`classifyOutputLength`'s edges (under 100, 500, 1500, 3000, 6000, above), which
`classifyInputLength` reuses. A per-bucket answer means "if all traffic looked
like bucket `b`": `KVreq_b`, `OL_b`, and the prompt distribution restricted to
the bucket. An input-only bucket keeps the mix's output distribution. The spread
inside a bucket comes from the histogram restricted to it; without histograms it
is an assumed coefficient of variation of 1, flagged. The mix answer uses the
moments of the current distribution.

## Worked example: ols-sweep

From the `ols-sweep` golden: the last published line (`A` = 0.004438,
`B` = 0.001557 s), `C` = 131,072 tokens, batch cap 64, one rank, one prefill and
one decode pod. `IL` = `OL` = 1000, no prefix hits. `a` = 10.1 ms plus the
2.5 ms overhead, from the golden. (That 10.1 ms is an intercept fitted
against the long-window prompt mean; P1's fit against the effective prompt
gives 8.36 ms and the overhead 2.68 ms, so `a` is 11.04 ms, not 12.6
([end-to-end TTFT](slo-capacity-planner-ttft.md#what-is-derivable-today)).
The example is left as computed: `a` enters only the request's own
latency, not utilization or the knee, so the TTFT figures and the TTFT
floor below would each read about 1.6 ms lower.) **`V_P` = 30,000 tok/s is assumed**: the
golden's prefill pod never queued, so the tool refuses `V_P` from it. Prompt
spread: coefficient of variation 1, assumed. Flow control inferred off. The
figures are reproduced by two independent scripts.

The planner no longer prices this line. Since v0.14.1 it reads the golden's
decode line per group at its minute-mean fill (`itl-line-mean-fill-se-gate`):
`A` = 0.003785, `B` = 0.001691 s, and holds the knee at the line's top
reading, fill 0.572, under the batch cap's 0.732 (`fit top`, "Measured on the
goldens"). On it the CLI prints a knee of 12.97 r/s, an operating rate of
11.02 r/s, a mean TPOT of 3.23 ms (floor 2.26 ms, p90 4.21 ms), and question 1
answers 11.02 r/s (TPOT alone 12.97). The steps below are the hand
computation on the line before it, at the batch cap.

| Step | Value |
| --- | --- |
| Batch-cap fill `64·1500/131072` | 0.732, below the band top 0.80: the cap binds |
| Decode knee `64/(ITL(0.732)·1000)`, `ITL` 4.81 ms | **13.31 r/s** |
| Prefill knee `30000/1000` | 30.0 r/s |
| Operating rate `0.85·13.31` | **11.32 r/s** |
| Decode fill at it | 0.474 (41.4 sequences) |
| Mean TPOT `ITL(0.474)` | **3.66 ms** |
| TPOT p90, per request | 4.76 ms, with `R_q` = 1.3 **assumed** and flagged: `ols-sweep` carries no TPOT histogram, and the router's default buckets could not give a ratio below 1.37 here |
| Decode wait probability (the chain) | 0.032 |
| Prefill `ρ`, `θ` | 0.377, 53.5 ms |
| **TTFT p90**, optimised union bound | **160 ms** (decode share of the tail 0.032; independent 154 ms) |
| TTFT p95, optimised union bound | 231 ms (independent 210 ms; adding the p95s would give 224 ms) |
| Floors | TPOT 2.22 ms; TTFT 91.6 ms |
| Flow-control onsets, if it were on | decode 12.50 r/s (0.94 of the knee), prefill 25.6 r/s: above every answer here, so nothing changes |

**Question 1 on the same fleet: mean TPOT 4 ms, TTFT 200 ms.**

| Step | p90 | p95 |
| --- | --- | --- |
| TPOT inverts to `k*` = 0.551 | 12.03 r/s | 12.03 r/s |
| TTFT bisected below the decode knee | 11.64 r/s | **11.10 r/s** |
| Operating-point cap | 11.32 r/s | 11.32 r/s |
| **Answer** | **11.32 r/s**, the cap | **11.10 r/s**, TTFT p95 |

The round trip, question 1 at the SLO question 2 returned, gives back 11.32 r/s
only because both sit at the cap. The property case therefore runs below it: a
TPOT of 3.0 ms inverts to 9.47 r/s, and the fill there gives back 3.00 ms.

## What exists

One inventory: each input, where it comes from, and whether each mode can read
it. "R1" is the [recorder PR](analyzer-learner.md#29-recorder-fields-for-ttft-and-capture).

| Input | Series or source | Collected | Recording | Snapshot | Live |
| --- | --- | --- | --- | --- | --- |
| `(k, ITL)` per pod | `QueryKvUsageMean`, `QueryAvgITL` | yes | yes | lines only | yes |
| KV capacity | `QueryCacheConfigInfo` | yes | yes (`TotalKvCapacityTokens`) | no | yes |
| Batch cap | Deployment flags, annotation, learned | yes | store records | no | needs the Deployment |
| Shape means | prompt/output length, prefix hits | yes | yes | no | yes |
| Length histograms | `request_prompt_tokens_bucket`, `request_generation_tokens_bucket` | no | after R1 | no | yes |
| Engine TTFT mean | `QueryAvgTTFT` (`AvgTTFT`); read by no analyzer | yes | yes | no | yes |
| Service time, queue excluded | `QueryAvgServiceTime`; SGLang: e2e minus `queue_time` | yes | yes | no | yes |
| Prefill tokens per second | `QueryPrefillComputedTokenRate`, vLLM only | yes | yes | lower bounds | yes |
| Pod queue length | `QueryQueueLength` | yes | yes | no | yes |
| Queue-time, prefill-time, engine TTFT histograms | `request_queue_time_seconds`, `request_prefill_time_seconds`, `time_to_first_token_seconds_bucket` | no | after R1 | no | yes |
| KV transfer | `nixl_xfer_time_seconds` | no | after R1 | no | yes |
| Router TTFT histogram, TPOT mean | `QuerySLORouterTTFTBuckets`; streaming TPOT `_sum`/`_count` | yes | only when the SLO analyzer judges; every cycle after R1 | no | yes |
| Router per-request TPOT histogram | `llm_d_epp_request_streaming_tpot_seconds_bucket` | no (only `_sum` and `_count` today) | after R1 | no | yes |
| Arrival rate | `QueryModelArrivalRate`: flow-control enqueues, else scheduler placements | yes | yes | no | yes |
| Flow-control queue size | `QuerySchedulerQueueSize` | yes | yes (`SchedulerQueue`) | no | yes |
| Flow-control wait, saturation, outcomes | `flow_control_request_queue_duration_seconds`, `_pool_saturation`, `_requests_total` (per pool) | no | after R1 | no | yes |

`AvgTTFT`, `AvgServiceTime` and `QueueLength` have no presence bit today; R1
adds them, because the TTFT model reads a missing value as 0 otherwise.

## Data per mode

**Recording.** The tool replays the recording through the real analyzers, stops
after the cycle named and reads the learned state: the answer is what the
controller knew then. Of the real goldens, `ols-sweep` answers decode and the
prefill `a`; `pd-restart` publishes no line; `e1` and `e1-tuned` list slo as
notRun; none has router TTFT. **Capture** (`capacity-planner capture`) makes a recording
from Prometheus alone for a past window; it is specified with the recorder.

**Standalone.** The collector's query templates and
`prometheus.NewPrometheusSource` need only a Prometheus client;
`internal/whatifsource` builds `domain.ReplicaMetrics` from the series and a
pod-to-role map, refits the lines over the lookback, and takes every pod as
Ready without a kubeconfig (flagged "admitted without readiness"). It does not
apply saturation's P/D decode view. A snapshot (`scaling-manager-learned-state`) may supply
an ITL line when the lookback spans too little fill: `a, b`, the donor and the
age, no fit statistics, no learned batch cap.

**Controller.** A read-only handler on the metrics server, behind its existing
authentication and authorization filter, off by default; only if asked.

## Uncertainty

Every answer carries a **basis**: the tier of each term, its readings, range and
age. **Bands**: a block bootstrap, blocks of 4 cycles (15 s cycles over 1-minute
rates overlap by three quarters), admission and tier rerun per resample, 200
resamples, a fixed printed seed; "tier unstable" when more than 10% of resamples
change tier. A resample fitted pinned-B runs through its own intercept, the
pinned B moved by its resample's least-squares intercept less the median of
the resamples' (so the drawn B has median the pinned B), held under the floor
read below the band but never under the pinned B (issue
llm-d-incubation/llm-d-scaling-manager#307); a stated B is held. A band always
holds its own figure. This is the replay switch `itl-band-intercept`
(saturation.SwitchITLBandIntercept), on for the planner and off from the
controller's constructor; the controller prices no band today. Each band carries its effective sample size, `blocks` (the
distinct blocks of cycles drawn from), and is widened for it by
sqrt(G/(G-1)) t(0.90, G-1)/z(0.90): 1.34 at 5, toward 1. Under 5 blocks
(`whatif.FewBlocks`) no bootstrap band is published: a percentile of 2 to 4
blocks is no sampling distribution, and the widening there (3.4 at 2) makes a
band no reading supports. A window whose strata hold no more than one
block of cycles has nothing to resample (every draw would be the same) and
gets no band. A TPOT's band is then calibrated per class (issue
llm-d-incubation/llm-d-scaling-manager#558; replay switch `itl-band-conformal`,
saturation.SwitchITLBandConformal, on for the planner and off from the
controller's constructor): each edge is widened by e^q, where q is a
cluster-weighted split-conformal quantile at 0.8 of held-out error, per model
class (the decode engine's MoE class, `M=moe-ep` or `M=unknown` today), with
pooled rows for a class with no row. It is scored by leaving one recording
cluster out (held out 0.79 on `moe-ep`, 0.80 on `unknown`); a class of fewer
than 5 clusters ships its own row, marked wide. The rows are data in the shared envelope (`estimateBands`, source
`itl-band`), read by `whatif.Envelope.CalibrateITLBand`, which a controller
that bands its TPOT reads too. A line the tracker holds (its tier dwell, or a
window too short to fit) has no readings of its own to resample; it is banded
at the tier it holds, from the readings of the cycle it was last fitted on,
and then calibrated, so the band holds when the line does (issue
llm-d-incubation/llm-d-scaling-manager#565; replay switch `itl-band-held-tier`,
saturation.SwitchITLBandHeldTier, on for the planner and off from the
controller's constructor). `V_P` from a peak and `f` are extreme statistics, so they get a
[±15% sensitivity sweep](#ttft-as-built) instead. **Extrapolation**: a fill or prompt length
outside the window's range is flagged with the distance; outside the band the
tool clamps, as `whatif.PricingK` and `whatif.PriceTPOT` do. **The line check** runs on every
answer and a mismatch above 15% away from a ramp is printed
([as built](#the-line-check-as-built)).

## Where decode is most wrong

TTFT's rows are on [its page](slo-capacity-planner-ttft.md#where-it-is-most-wrong).

| Limit | Direction | Issue |
| --- | --- | --- |
| Decode assumed balanced across `N_d` | Over-promises | — |
| Output-length spread with no histogram (`D` read as 1; the CLI flags `OutputSpreadUnread`) | Over-promises by 7-44%. Where a histogram is read `D` is a lower bound, so it can still over-promise, by less | ev-shindin/llm-scaling-manager#276 |
| Prefix-cache hits still occupy KV | Over-promises, up to about 4x under multi-turn reuse | ev-shindin/llm-scaling-manager#277 |
| Positive prompt/output correlation | Over-promises | — |
| ITL depends on shape on aggregated pods | Either way; about 40% of ITL at 1000/500. The saturation analyzer prices it ([aggregated ITL by shape](aggregated-itl-shape.md)); the slo analyzer does not yet | ev-shindin/llm-scaling-manager#275 |
| SLO analyzer reads step time, not per token | Under-promises on speculating vLLM by `1 + E` | ev-shindin/llm-scaling-manager#274 |
| No saturation line for an unlabeled aggregated variant | Line fitted (switch `itl-line-fits-aggregated`, its own key); sized from once priced by shape and checked (ev-shindin/llm-scaling-manager#275) | ev-shindin/llm-scaling-manager#432 |
| Residence exponential in the admission chain | Either way; a constant ITL would over-promise near the knee | — |
| `R_q` learned under one load and applied at another | Learned at lower load and applied near the knee, over-promises (the spread grows with load); the reverse under-promises | — |
| `R_q` pooled across output lengths, applied to a short-output bucket | Over-promises | — |
| `R_q` pooled across output lengths, applied to a long-output bucket | Under-promises | — |
| `R_q` read off coarse buckets | Under-promises (an upper edge over-states the ratio) | — |
| KV-bound admission approximated by slots | Either way | — |

## Packaging

| Package | Holds | Layer (`hack/check-import-direction.sh`) |
| --- | --- | --- |
| `internal/signals/itl` | unchanged | 30 |
| `internal/signals/prefill` (new) | `V_P`, `a`, `f`, their windows and admission | 30 |
| `internal/signals/whatif` (new) | decode pricing (moved), the closed form, the chain, the queues, the inversions, bands, basis, `Answer`/`Unanswerable` | 32, an arm before `internal/signals/*`, above `floor` (31) so an edge from `floor` is caught |
| `internal/whatifsource` (new) | Prometheus to `ReplicaMetrics`, the role map, readiness fallback, snapshot reader, capture | outside the pipeline, like `controller`; the only new importer of `collector/source` and a client |
| `cmd/capacity-planner` | flags, output, exit codes | `make capacity-planner`; not in the manager image |

**D1 moves** `priceTPOT`, `reachableFill`, `replicaTokenRate`, `realisedFill`,
`fillBand`, `pricing` (from `slo/price.go`) and `deriveMuAtCap`,
`capacityTokensFor`, `derivedMu` (from `saturation/mu_from_itl.go`); `pricingK`
takes its thresholds as numbers; the batch-cap order stays in the analyzers (its
readers are methods behind replay switches); the two copies of the sequence-cap
arithmetic become one. About 64 test references in 12 files move, and paths in
`docs/developer-guide/saturation-analyzer.md` and `slo-analyzer.md` change.
**Accessors**, each in the PR that first calls it: the tracker's observations
per key; read-only views of the analyzers' trackers, batch cap and capacity; one
"replay to cycle N, return the learned state" function (D3 also corrects
`learnreplay`'s stale "test support only" doc).

## Validation

**Against the goldens**: learn on the first 60% of a golden's cycles, freeze,
predict the rest; signed, out of sample. An error report with bounds, not the
pass mark (goldens scale out):

| Check | Measured | Bound |
| --- | --- | --- |
| Mean TPOT at the observed fill | engine ITL mean | ±10% median signed error |
| Prefill own latency at the observed prompt | `AvgServiceTime` | ±15%; SKIPPED where `V_P` is refused or assumed |
| Decode knee | saturated throughput windows, at least 5 | ±15% |

A check with no data is **SKIPPED with a reason**, never passed. TTFT's pass mark
is [the staircase](slo-capacity-planner-ttft.md#ground-truth-and-the-staircase).

### Measured on the goldens

`TestDecodeValidation_OnTheGoldens` does this over all 23 goldens, the four staircase
ones among them, and freezes every line in
`cmd/capacity-planner/testdata/decode-validation.golden`: 56 lines, one per variant. Green means
the figures did not move. It is not a pass, and a row past its bound stays in the file
as `OUT`. The file sits there so that the goldens gate makes a PR name it.

Nothing here tunes the model. The error is predicted minus measured, so above 0 the
line reads slow on TPOT and fast on the knee. A figure needs at least 5 rows. The bound
reads the figure clamped as an answer is: to the band's top, and below the band to
`k_low`. The unclamped one is the line read at the row's own fill, and "rows clamped" is how
many rows sit outside the band. Where the line is read below the band the two columns
coincide there, unless a row sits under the variant's floor below the band.

| Golden | Tier at the freeze | Mean TPOT error | Unclamped | Rows | Rows clamped | Against ±10% | Knee error | Windows | Against ±15% |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `ols-sweep` | ols | -0.2% | -0.2% | 87 | 7 | in | SKIPPED: 2 windows | | |
| `ols-sweep-slo` | ols | +12.0% | +12.0% | 33 | 0 | **out** | +58.1% | 7 | **out** |
| `ols-sweep-slo-restart` | ols | -2.5% | -2.5% | 54 | 3 | in | +90.7% | 5 | **out** |
| `throughput-sweep` | ols | +6.2% | +6.2% | 33 | 0 | in | SKIPPED: none off a ramp | | |
| `throughput-sweep-restart` | pinned-B | +43.2% | +21.6% | 124 | 124, all below | **out** | SKIPPED: none off a ramp | | |
| `e1` model-02 | ols | -7.5% | -3.3% | 327 | 295 | in | +5.3% | 14 | in |
| `e1` model-03 | ols | +0.5% | +1.1% | 244 | 226 | in | +6.2% | 15 | in |
| `e1-tuned` model-02 | ols | -8.0% | -4.5% | 311 | 276 | in | +5.5% | 15 | in |
| `e1-tuned` model-03 | ols | -1.5% | -1.0% | 244 | 223 | in | +4.7% | 16 | in |
| `ttft-staircase-b-off` | ols | -4.0% | -4.0% | 210 | 23 | in | -4.9% | 16 | in |
| `ttft-staircase-b-on` | ols | -3.2% | -3.2% | 227 | 1 | in | -2.3% | 13 | in |
| `ttft-three-pods` | ols | -5.0% | -5.0% | 237 | 40 | in | SKIPPED: none off a ramp | | |
| `mu-paths` variant-01 (synthetic) | ols | -4.9% | 0.0% | 76 | 38 above | in | +30.5% | 38 | **out** |
| `mu-paths` variant-02 (synthetic) | ols | -9.8% | 0.0% | 95 | 57 above | in | -46.6% | 19 | **out** |
| `mu-paths` variant-03 (synthetic) | ols | 0.0% | 0.0% | 57 | 0 | in | SKIPPED: none off a ramp | | |
| `mu-paths` variant-04 (synthetic) | ols | 0.0% | 0.0% | 57 | 19 above | in | -36.3% | 19 | **out** |

**On a line the planner refuses** (`PinnedDefaultB`, or held from one), so the tool
prints no TPOT there and this is the line's error, not an answer's. All knees here
are SKIPPED for that refusal, or for no saturated window off a ramp:

| Golden | Mean TPOT error | Unclamped | Rows | Rows clamped | Against ±10% |
| --- | --- | --- | --- | --- | --- |
| `start-seed-restart-2` variant-01, variant-02 | +101.5%, +99.4% | +150.4%, +147.7% | 65, 23 | 65, 18 | **out**, **out** |
| `ttft-staircase-c-on` | -43.2% | -43.2% | 227 | 2 | **out** |

Since v0.14.1 the planner reads a decode group's line at its minute-mean fill
(`itl-line-mean-fill-se-gate`), and `e1`, `e1-tuned`, `mu-paths` variant-04,
`ttft-staircase-b-off`, `ttft-staircase-b-on` and `ttft-three-pods` moved from
this table to the one above: before it, on the default intercept, `e1` read
-3.0% and +59.9%, `e1-tuned` -4.8% and +75.2%, the B staircases -18.7% and
-22.1%, three-pods -9.4%, and `ttft-staircase-c-on` -21.2%.

**The knee is held at the line's top reading.** A line is not read past the
highest fill among the readings it was fitted on (`whatif.Decode.FitTop`): a
replica's slots stop at the sequences that fill holds, the knee's bound reads
`fit top`, and the knee is a lower bound, so its error is one-sided. Read past
its readings, a slope fitted at low fill under-reads the ITL: on
`ttft-staircase-b-off` the gate's line read ITL 36% low at fill 0.83-0.87, and
the knee there 39% high. Held at the top reading, `ttft-staircase-b-off` moved
from +14.4% to -4.9% and `ttft-staircase-b-on` from +15.3% to -2.3%, `ols-sweep-slo`
from +68.5% to +58.1%, its restart from +95.8% to +90.7%, and the synthetic
`mu-paths` from +43.0%, -41.5% and -21.9% to +30.5%, -46.6% and -36.3%. The
`e1` knees did not move: their readings reach the band's top. The controller
does not hold its replica there: a lower bound read while unsaturated never
floors it (`whatif.FloorOf`).

**What it says.**

- **Mean TPOT:** 14 of the 16 lines the planner answers on are in bound, of 19 lines
  with a figure. Four of the fourteen are synthetic, so the real runs are 10 of 12.
  `throughput-sweep-restart` reads 43.2% slow, and that is a low-fill tail: all 124
  held-out rows sit below the band, and its learned window read no floor there, so
  each is priced at the band's bottom. Unclamped it still reads 21.6% slow.
  `ols-sweep-slo` reads 12.0% slow.
- **Decode knee:** eleven figures. Six are in bound: `e1` and `e1-tuned`, both
  models, +4.7% to +6.2%, and the B staircases, -4.9% and -2.3%. Five are out: three high,
  from 30.5% (`mu-paths` variant-01) to 90.7%, and `mu-paths` variant-02 and
  variant-04, 46.6% and 36.3% low. Three of the five are synthetic, and two are
  `ols-sweep-slo` runs, recorded before `QueueMin`, so a "saturated window" is a
  queue seen at one instant, not a busy minute. The planner still treats a knee
  outside the envelope's region as not validated.
- **Prefill's own latency:** no figure. All 16 prefill variants are SKIPPED: P1
  refuses `V_P` on 14 (`NoPrefillCapacity`) and `a` on 2 (`TooFewLowLoadMinutes`) at
  the freeze. `TestDecodeValidation_ThePrefillArithmetic` holds the check's arithmetic
  on built rows; that is arithmetic, not validation.
- **The staircase:** `-a-off` has no line at the freeze. `-b-off` and `-b-on` form
  lines of their own, reading 4.0% and 3.2% fast on TPOT, their knees, held at
  the lines' top readings, 4.9% and 2.3% low. `-c-on` is still on the default
  intercept, reading 43.2% fast.

**A shrink holds at the decode knee's bound (#363).** `at-replicas` sizes decode a
second time with the decode knee reading as high as its label allows: the
validating row's upper error inside its region, 99.1% outside every row
(`needed.decodeAtErrorBound`). The goldens read at most 90.7% high since v0.14.1;
the bound keeps its earlier 99.1% as a floor. An OVER-PROVISIONED verdict never cuts decode
below that count. A decode replica is spare only where one fewer still meets it,
and the fleet needed cuts decode no lower. Otherwise decode reads `no spare: N
decode if the decode knee reads E% high`. Removing capacity is the costly
mistake, and a knee outside its region read 30% to 91% high on the goldens, so the
point estimate alone does not license the cut. The cost: outside the region,
N decode replicas show a spare only where the load is at most (N-1)/(1.991 N) of
decode's operating point: a quarter at 2, a third at 3, approaching half on a
large fleet. So fewer fleets read OVER-PROVISIONED on decode. An
UNDER-PROVISIONED verdict still grows decode to the point estimate and states
the bound count beside it; where its fleet needed trades decode for prefill, it
cuts decode no lower than the bound either.

**A shape priced lighter than the load (#361).** Asked for the measured shape
(`--shape measured`), `at-replicas` prices the load at the decode variant's last
cycles; by default it prices the load at its own cycles' shape, and this rule
does not apply. Where the measured shape is more than 20% shorter, in prompt or
output, than the cycles the load was read from (the same tolerance, read against
the load's shape, as `ShapeLoadMismatch`), the knee reads high for the load. An
OVER-PROVISIONED or RIGHT-SIZED verdict on
it can cut replicas the load needs, so neither is given: the verdict is NOT
JUDGED, no fleet is sized, and the summary names both shapes and `--shape load`.
An UNDER-PROVISIONED verdict stands, as a heavier load only makes it more true.
This is the mirror of the rule that withholds an UNDER on a shape priced heavier
than the load (#294, #297). A stated shape is the question's, and keeps every
verdict.

**An aggregated fleet's window check (#357).** The window check withholds an
UNDER-PROVISIONED verdict where the fleet priced, or a smaller one, served more
than 1.25x the fleet knee for 3 minutes. On an aggregated fleet, with no prefill
pods, prefill and decode share the pods, and the check judges that pool on its
own knee. That knee is the decode knee: the pool's line was fitted on the ITL of
pods that prefill too, so the prefill chunks in its steps are already in the line,
at the shape priced. No separate single-pool knee is built. A cycle within 20% of
the shape priced counts its served rate scaled down to that shape. Where prefill
binds, the scale is the prompt ratio. Where decode binds, it is the decode knee's
own: the knee is the sequences resident, fill x C / KVreq, each served once every
OL steps, so it goes as 1/(OL x KVreq), with KVreq = ILeff + D x OL / 2. The
scale is the cycle's OL x KVreq over the shape priced's, both read at the shape
priced's prefix hit and dispersion. The prompt's KV is resident on the decode
pods on a P/D fleet too, so a shorter prompt raises decode's knee there as well.
A cycle lighter in both lengths then scales below either length ratio: at 0.85 of
each, by 0.72 where IL = OL, not by 0.85. Where the batch cap binds, the knee moves
less with KVreq, so the KVreq ratio is taken only below 1: a cycle counts at or
below its share at the shape priced, never past it. One pool also prefills in its own steps, so a shorter prompt shortens
them too; it takes the prompt ratio where that is lower. The pool's run is
counted on its own replicas: more replicas than priced
break the run. `TestReport_AnAggregatedPoolIsJudgedOnItsOwnKnee` pins NOT JUDGED
where the pool served past its knee, and a verdict where it did not.

The rules the page leaves open, chosen here: the row is the unit, as `AvgITL` and
`generation_tokens` are per pod; a line is asked at the row's fill, clamped to the
band as an answer is; the knee is read at the row's own shape, on one replica, against
that replica's tokens, off a ramp by [the line check's rule](#the-line-check-as-built);
a saturated window is `QueueMin` above 0, or on a recording without it a queue above 0
at the cycle. No committed recording speculates, so `AvgITL` is per token on all of them.

**Property cases**, in `internal/signals/whatif` (`property_test.go`, in the
package so the chain's Erlang C case reaches its solver), each
mutation-checked:

- The rate never falls when a target loosens, never rises when prompts or
  answers lengthen.
- Round trip within 1e-6, with `--headroom 1`, at unclamped points only (fill
  inside the band, `n` under the cap, rate under the operating-point cap), for
  the mean TPOT and for a per-request percentile: question 1 at `ITL(k)·R_q`
  gives back the rate whose fill is `k`.
- `R_q` is never below 1, including from a histogram whose bucketed quantile
  falls below its mean.
- A known per-request TPOT distribution, bucketed on the router's default
  edges, gives an `R_q` at or above the true ratio; a quantile in `+Inf` gives
  `TPOTQuantileUnbounded`.
- The chain at constant ITL equals Erlang C; with `f` = 1 and one pod, the
  engine wait equals Pollaczek-Khinchine.
- The union bound is never below the independent figure; the optimised split is
  never above the even split; percentiles are never added.
- Below the flow-control onsets, flow control on equals off within the gate's
  closed fraction (or exactly, at `N_d` large enough that the mean score
  concentrates). Decode admission is counted once.
- Every `Unanswerable` reason has a case; NaN gives a reason, never 0 or +Inf.
- `V_P` is never above the busy-minute median on a synthetic pod.

### Calibration envelope, as built

Every figure the planner prints carries the envelope's verdict
(`whatif.Envelope`, `internal/signals/whatif/envelope.go`): `validated
in-sample: error LO..HI% (RANGE, n=N[ load levels, M readings]; SOURCE)` when
a measured row's region holds it (`validated on a holdout` for a row whose run
never tuned the planner, `EnvelopeRow.Holdout`), `OUTSIDE VALIDATED REGION
(why)` when none does. Validated means measured, not accurate.
For an operator's reading:
[how accurate each figure is](../guides/capacity-planner/accuracy.md).

**The rows are data**, in `internal/signals/whatif/envelope.json`, embedded. A
row is one figure kind on one shape class from one run. Its region holds every
input that shapes the figure as the run priced it:

- the prompts' spread (cv) and the arrivals (Ca²), each measured or stated, not
  defaulted;
- the flow-control state, known, not inferred from a missing series;
- the topology, accelerator, prefill and decode counts, and prompt and output
  lengths;
- the statistic, and the band of knee shares measured, ends included;
- the model, the tensor parallelism of each role, and the prefix hit rate.

Every pricing input is held by an allow-list, so anything new reads outside
until a run prices it:

- **Flags.** A figure may carry only the flags the run's own figures carried
  (`allowedFlags`, by source, written by the test). Any other flag puts it
  outside.
- **CLI flags.** Each flag of the two questions is either one the run's
  pricing allows (it picks the source, the question or the output, or states
  an input the class then holds to the run's), or one that types a term in
  (`--batch-cap`, `--assume-vp`, `--assume-router-hop` and the rest). The
  latter put every figure outside. `TestEnvelope_EveryFlagIsClassified` fails
  on a flag in neither list.

A row also says what kind of range its error is, and over how many independent
readings:

- p10-p90 with min-max, for 10 or more independent load levels (readings
  that repeat a level count once: `EnvelopeRow.Independent`);
- min-max, under 10;
- a bracket between ladder steps;
- one-sided, where the run stopped short.

The label always prints the count and the range's kind. The file lists the flags
that put a figure outside every row (`AboveFlowControlOnset`, `AssumedVP`,
`AssumedA`) and why each kind with no row has none. A new run adds rows under
its own `source`; nothing in code changes.

**A rate is judged by what bound it**, on the CLI and the API alike
(`whatif.RateFigure`):

- a TTFT bound: rate-at-ttft;
- decode's TPOT: rate-at-tpot, never measured;
- the operating-point cap alone: the cap, judged by the knee.

Its knee share is the rate over the lower knee, and a share that is not known is
outside any row that bounds one.

**The q32 rows** come from the Qwen3-32B TP 2 staircase on H200: 2 prefill and 2
decode Pods, buckets A, B and C, flow control off and on, one repeat, 47 steps.
`cmd/capacity-planner/testdata/staircase-q32/` holds:

- its warm-up recording, exported, so pseudonymised. The phases' own recordings
  are not committed: no figure reads them.
- the run's frozen file;
- the client's figures for every step.

`TestStaircaseQ32_TheErrorsAreFrozen` works in four steps:

1. It replays the warm-up once, in about 35 s.
2. It prices each bucket as `capacity-planner freeze` does, at the sent spread
   (cv 0.0577), arrivals and flow control.
3. It writes every step's model figure beside the client's to
   `testdata/staircase-q32-validation.golden`.
4. It draws the rows from those errors.

How the rows are drawn:

- **Spans.** A row's length, spread and Ca² spans reach 1.25x either way of what
  was sent. That is a stated tolerance, not a measured one.
- **Knee shares.** TTFT and TPOT rows span the shares of the steps they read.
- **Rate rows.** A rate row spans its one target's share, ±0.025: half the
  ladder's spacing there.
- **Left out.** Readings leave out void steps (under the run's noise floor, or
  with requests evicted). TTFT readings also leave out steps past the
  flow-control onset.
- **Knees and onsets.** A knee reading is the last step held and the first step
  not held. A step held when its completions came within 3% of those due and
  none failed; a void step counts, since the noise floor voids its percentiles,
  not its count. Knees are read with flow control off, where every phase held to
  the predicted knee: one-sided, at most +3%, since the 3% hold rule cannot see
  a fleet short by less. A knee row is bounded to flow control off: with it on,
  the router stopped buckets B and C near the prefill onset, 5% to 25% under
  the knee; those crossings are the flow-control-onset rows.
- **Rates.** A rate reading is where the client's percentile crossed the frozen
  target over valid steps.

At the ladder's rates, the golden shows the planner at this commit reproducing
the run's frozen curve.

<!-- envelope-table: begin (go test ./cmd/capacity-planner -run TestStaircaseQ32 -update) -->
| Figure | Shape | Error | Range | Readings | Knee share | Flow control |
| --- | --- | --- | --- | --- | --- | --- |
| decode-knee | 1000-token prompts, 1000 out, Ca^2 1 | at most +10% | one-sided | 1 |  | off |
| flow-control-onset | 8000-token prompts, 200 out, Ca^2 1 | -4..+2% | bracket | 1 |  | on |
| flow-control-onset | 8000-token prompts, 200 out, Ca^2 4 | -7..-4% | bracket | 1 |  | on |
| mean TPOT | 1000-token prompts, 1000 out, Ca^2 1 | -7..+11% | min-max | 6 load levels (12 readings) | 0.377 to 0.847 | any |
| mean TPOT | 8000-token prompts, 200 out, Ca^2 1 | +3..+5% | min-max | 6 load levels (12 readings) | 0.088 to 0.199 | any |
| mean TPOT | 8000-token prompts, 200 out, Ca^2 4 | +1..+3% | min-max | 6 load levels (10 readings) | 0.088 to 0.188 | any |
| prefill-knee | 8000-token prompts, 200 out, Ca^2 1 | at most +3% | one-sided | 1 |  | off |
| prefill-knee | 8000-token prompts, 200 out, Ca^2 4 | at most +3% | one-sided | 1 |  | off |
| rate-at-ttft p90 | 1000-token prompts, 1000 out, Ca^2 1 | +0..+6% | bracket | 1 | 0.825 to 0.875 | off, on |
| rate-at-ttft p95 | 1000-token prompts, 1000 out, Ca^2 1 | +0..+6% | bracket | 1 | 0.825 to 0.875 | off, on |
| rate-at-ttft p90 | 8000-token prompts, 200 out, Ca^2 1 | at most -6% | one-sided | 1 | 0.825 to 0.875 | off, on |
| rate-at-ttft p95 | 8000-token prompts, 200 out, Ca^2 1 | at most -6% | one-sided | 1 | 0.825 to 0.875 | off, on |
| rate-at-ttft p90 | 8000-token prompts, 200 out, Ca^2 4 | at most +0% | one-sided | 2 | 0.740 to 0.875 | off, on |
| rate-at-ttft p95 | 8000-token prompts, 200 out, Ca^2 4 | at most +2% | one-sided | 2 | 0.740 to 0.875 | off, on |
| ttft mean | 1000-token prompts, 1000 out, Ca^2 1 | -12..+3% | min-max | 6 load levels (12 readings) | 0.377 to 0.847 | off, on |
| ttft p90 | 1000-token prompts, 1000 out, Ca^2 1 | -9..+4% | min-max | 6 load levels (12 readings) | 0.377 to 0.847 | off, on |
| ttft p95 | 1000-token prompts, 1000 out, Ca^2 1 | -9..+3% | min-max | 6 load levels (12 readings) | 0.377 to 0.847 | off, on |
| ttft mean | 8000-token prompts, 200 out, Ca^2 1 | +8..+141% | min-max | 6 load levels (12 readings) | 0.400 to 0.900 | off, on |
| ttft p90 | 8000-token prompts, 200 out, Ca^2 1 | +4..+152% | min-max | 6 load levels (12 readings) | 0.400 to 0.900 | off, on |
| ttft p95 | 8000-token prompts, 200 out, Ca^2 1 | -3..+171% | min-max | 6 load levels (12 readings) | 0.400 to 0.900 | off, on |
| ttft mean | 8000-token prompts, 200 out, Ca^2 4 | +9..+122% | min-max | 6 load levels (9 readings) | 0.400 to 0.850 | off, on |
| ttft p90 | 8000-token prompts, 200 out, Ca^2 4 | +26..+164% | min-max | 6 load levels (9 readings) | 0.400 to 0.850 | off, on |
| ttft p95 | 8000-token prompts, 200 out, Ca^2 4 | +31..+184% | min-max | 6 load levels (9 readings) | 0.400 to 0.850 | off, on |
<!-- envelope-table: end -->

The TTFT readings are 6 load levels, each with flow control off and on (C on: 3
levels, below its onset). The two phases share the model's figure, so the error
grows with the knee share within a row: B's mean reads +7% at 0.40 of the knee
and +58% to +141% at 0.90.

**Negative controls.**

- `TestStaircaseQ32_WithoutProcessorSharingTheErrorsMove` prices first come,
  first served (`processorSharing` off, as `firstCome` does), and pins how many
  lines of the frozen table move.
- `TestStaircaseQ32_TheAssumedSpreadIsOutside` shows that the spread alone keeps
  a TTFT priced at the default cv 2 out. With the rows' spread dropped, the same
  figure would read validated. That is the bug the first draft shipped: +18..+108%
  claimed where the error was about +430%.
- The CLI goldens `ttft-q32-assumed-spread` and `ttft-q32-as-priced` show the
  same question asked plainly (outside) and as the run was priced (validated).

**What it does not cover.** These read outside:

- aggregated variants;
- prefill's own latency;
- TPOT percentiles;
- decode's rate at a TPOT target;
- a rate the cap alone set;
- p99;
- any prefill count but 2;
- any accelerator but H200.

The `UnvalidatedTTFT` flag stays: it marks the TTFT model as not a bound, which
a measured envelope does not change. The verdict is per figure.
`capacity-planner at-replicas` and `/v1/report` take the same verdicts when they
land.

## PR plan

Learner PRs follow [the learner rules](analyzer-learner.md): one behaviour change
per replay switch, goldens replayed on and off, a property case that fails on
`main` first. **The recorder lands before any recording this work depends on
is made.**

| PR | What | Goldens | Depends on |
| --- | --- | --- | --- |
| R1 | Recorder fields for TTFT: [the learner rules, 2.9](analyzer-learner.md#29-recorder-fields-for-ttft-and-capture) | regenerated, values unchanged | — |
| R2 | `capacity-planner capture` and the `Generate` replay mode; creates `internal/whatifsource`, which D4 extends | none | R1 |
| Recordings | Prefill-stress (30k prompts, 3 prefill pods, decode below its ceiling, fixed replicas); the staircase warm-ups, flow control off and on | — | R1 |
| Capture | The `ols-sweep-slo` window, from its Prometheus snapshot | — | R2 |
| D1 | Move the decode pricing into `capacity-planner` at layer 32. Proof: vectors captured from `main` before the move, frozen, asserted bit-identical; the fails-on-main rule is waived for a pure move | none move | — |
| D2 | Closed form, TPOT inversions, the admission chain, `Answer`/`Unanswerable`, property cases. Deletes D1's frozen vectors and `TestMovedPricingIsBitIdentical` if it changes a moved function (regenerable from bf493785a). Also D2: `PriceTPOT` with a NaN band edge returns `OK: true` with a NaN fill (only `PricingK` checks the band); `DerivedMu.CapAtMeasured`, set only by the saturation analyzer, and the string `Why` codes are candidates to move out or type | none | D1 |
| D3 | Accessors, the replay function, bands, basis, `cmd/capacity-planner` from a recording or snapshot, footer, exit codes | none | D2 |
| D4 | Standalone answers from `--prometheus`; no switch (adapter only) | none | D3, R2 |
| P1 | `internal/signals/prefill`, observing: `V_P`, `a`, `f`; logs only; switch `prefill-capacity-observe`. On `ols-sweep` it fits `a` and refuses `V_P` and `f` | none | — |
| P2 | The prefill-stress recordings as goldens, and P3 checked against them: runs 1 to 4 ([the recordings](slo-tiers.md#the-p2-recordings)). [As built](slo-capacity-planner-ttft.md#as-built-p2): P3 under-predicts the router's TTFT at light load and at saturation | adds four | P1, R1, the runs |
| P3 | The TTFT model in `capacity-planner`; UNVALIDATED; no switch. Built before P2, against closed-form and synthetic cases, because the prefill-stress runs were blocked on cluster access: [as built](slo-capacity-planner-ttft.md#as-built-p3) | none | P2 (to validate), D2 |
| TTFT CLI | `--ttft`, `--ttft-percentile`, `--assume-vp` and `--prefill` on both questions, from every source: [as built](#ttft-as-built) | none | P3, D4 |
| S1, S2 | The SLO analyzer prices TTFT, shadow then enforce, on the same `prefill` and `capacity-planner` library: [SLO tiers, phase 2](slo-tiers.md#phase-2-ttft) | with its switch | S1: P3. S2: S1, Q1, M2 |
| M1 | Per-bucket and mix answers; aggregated TTFT | none | P3, R1, ev-shindin/llm-scaling-manager#276 |
| M2 | The staircase run; an operator page in `docs/reference/`; drops UNVALIDATED if it passes | — | D4, P3 |
| Q1 | Issue the queue-minimum and KV-transfer-time queries every cycle, not only while a recording is on, and add the per-request computed-prefill-token histogram (`vllm:request_prefill_kv_computed_tokens_bucket`, per instance), for namespaces holding a model whose policy sets a TTFT target: busy minutes fire in production, the measured effective-prompt spread replaces S1's assumed `cv` 2, and `TransferOmitted` clears where a decode pod reads a transfer time. Before S2, not S1: [S1 decisions](slo-tiers.md#s1-decisions). [As built](slo-tiers.md#as-built-q1) | none: the queue minimum and transfer time are in recordings already; the histogram is new, so recordings made after Q1 carry it, and the switch `slo-ttft-measured-spread` replays those both ways | P1's busy minutes (PR ev-shindin/llm-scaling-manager#470) |
| Only if asked | The controller endpoint and two gauges | none | P3 |
| Later | Prefill line and learned batch cap in the snapshot; the floor's prefill mu from `V_P`; a shared prefill/decode budget; ev-shindin/llm-scaling-manager#275, ev-shindin/llm-scaling-manager#277 | — | — |

**P1 and busy minutes.** `V_P`'s first source, busy minutes, needs each pod's
least waiting count over the minute (`min_over_time` of
`num_requests_waiting`), which no query reads today. P1 takes it as
`prefill.Cycle.QueueMin` and is fed none, so busy minutes never fire and
`V_P` comes only from the lower-bound sources (the peak under a queue, the
back-pressure bound). R1 adds a per-pod `QueueMin` with a presence bit
(`QueueMinKnown`); once R1 merges, a follow-up to P1 wires it into the
observation.

*As built (the P1 follow-up).* The saturation analyzer passes each prefill
row's `QueueMin` to the observation where `QueueMinKnown` is set
(`prefill.QueueMins`), behind its own replay switch,
`prefill-busy-minutes`. A minute is busy when that minimum is above zero
(finite), the queue's peak is above zero, the prefill pod's KV is not full
(`kvFull` at the policy's `kvCacheThreshold`), and decode is not
back-pressuring prefill. `V_P` is the median computed-token rate over the
busy minutes of the last 30 minutes (`prefill.BusyWindow`), from at least 5.
A zero, a minimum that was not read, NaN or `+Inf` is not busy.

**A busy minute reads at or below capacity, never above**: at it when the
pod ran flat out, under it when it did not. Data-parallel pods and stalls
under-read:

- On a data-parallel pod the minimum is each rank's least, summed. Above
  zero, the pod held work every sample of the minute, but one rank may
  have idled while another queued. When any pod behind the busy minutes
  has more than one rank, `V_P` is flagged a lower bound
  (`vpLowerBoundReason=DataParallelRanks`).
- A stall can leave the queue non-empty while throughput falls. A KV-full
  prefill pod is excluded, and so is a cycle that the saturation test reads
  as decode back-pressure. Back-pressure that test does not catch (decode's
  KV full with a short queue) still counts, and under-reads.

The window exists because `V_P` depends on the prompt lengths a pod is fed,
and a median over the observation's six hours would keep a load long gone
and win over the fresher sources. Thirty minutes is six times the 5 busy
minutes needed, so a pod saturated one minute in six keeps its source.
`busyMinutes` is counted over this window and `queuedMinutes` over the six
hours kept, so the two are not comparable; nothing compares them, and the
log line is their only reader. One busy minute from a multi-rank pod flags
the whole median a lower bound: the conservative side for an observe-only
signal.

The observation log carries:

- `busyMinutesOn`, the switch;
- `queueMinPods`, the pods whose row read a minimum this cycle, whether or
  not the switch feeds them;
- `kvFullPods`;
- `vpLowerBoundReason`.

Three limits:

- The collector issues the queue-minimum query in a namespace with a TTFT
  target (Q1, [as built](slo-tiers.md#as-built-q1)) and while a learner
  recording is on. Elsewhere no row carries one and no new busy minute is
  read: `queueMinPods` reads 0 with `busyMinutesOn=true`. Busy minutes
  already read stay for the window, so for up to 30 minutes after a recording
  stops the log can show `vpSource=busy-minutes` with `queueMinPods=0`.
- The KV-full test reads the row's KV at the cycle, a one-minute row, so a
  pod that filled and drained within the minute is not caught.
- No committed recording carries a queue minimum, so no golden moves; the
  switch is held by its unit tests (`heldBy`). The prefill-stress recording
  (P2) is the first that will exercise it.

**P3 and the bias of `f`.** P1's `f` is de-biased for Poisson arrivals, and
the de-bias errs both ways
([where it is most wrong](slo-capacity-planner-ttft.md#where-it-is-most-wrong)).
On a real imbalance it reads low: four pods at 2:1:1:1 (`f` 1.6) read about
1.50 at 100 requests a pod, about 6% low, and about 1.57 at 1500. A low `f`
over-promises TTFT. On equal pods with variable prompts it reads high, by
about `√(1+Cs²)` times the request count's excess less that excess: about
1.03 at 100 requests a pod with `Cs²` = 1. P1 corrects neither; P3 carries
both as stated limits.

The `ols-sweep-slo` run (flow control off, scales out, router TTFT recorded)
is worth preserving now, before any capture tool exists, as a Prometheus
snapshot (the TSDB snapshot API or a `promtool tsdb` dump), while Prometheus
still holds its `_bucket` series. R2 captures it from the snapshot later.

## Risks

- **The answer is read as a promise.** The footer, UNVALIDATED, the asymmetric
  staircase pass mark and the refusals exist for that.
- **Means in, percentiles out.** Recordings before R1 carry means, so tails rest
  on an assumed spread.
- **`f` moves** between windows; the sensitivity sweep shows the effect.
- **Drift from the analyzers.** D1 removes the copies first, and S1 uses the
  same library.

## Open questions

TTFT's are on [its page](slo-capacity-planner-ttft.md#open-questions).

1. **Persist the learned batch cap in the snapshot?** *Recommend:* yes, in a
   separate PR; standalone uses flags, the annotation or `--batch-cap` until
   then.
2. **Per-request logs for the joint length distribution?** *Recommend:* an
   optional input; otherwise assume independence and say so.
3. **ITL per token in the SLO analyzer (ev-shindin/llm-scaling-manager#430's known limit).** *Recommend:* a
   separate PR with its own switch, not D1.

## CLI reference

### Modes

| | Recording | Standalone | Controller (only if asked) |
| --- | --- | --- | --- |
| Input | A recording, `--cycle N` or `last` | Prometheus and a pod-to-role map | The live trackers |
| Must have | The file | `--prometheus`, `--namespace`, and `--kubeconfig` or `--role-of` | The flag that turns it on |
| Batch cap | Recorded store records | Flags or annotation through a kubeconfig, else `--batch-cap`; no learned cap | Live |
| Length histograms | After R1 | Yes | No |

**Standalone flags**: `--prometheus URL` with `--bearer-token-file`, `--ca-file`,
`--insecure-skip-verify`; `--namespace`; `--lookback` (1h) and `--step` (15s).
Flow control is inferred from its series; `--flow-control on|off` overrides;
`--fc-queue-threshold`, `--fc-kv-threshold`, `--fc-max-concurrency` give the
detector's settings. **Kubeconfig**: read-only `get`/`list` on Pods,
Deployments and LeaderWorkerSets in the namespace, for roles, readiness and the
batch cap; nothing is written. **`--role-of <role>=<selector>`**, repeated, for
example `--role-of prefill=app=m-prefill`.

```
$ capacity-planner slo-to-rate --prometheus https://prom.example:9091 --namespace llm --model m --tpot 4ms
error: cannot tell prefill from decode pods: pass --kubeconfig, or --role-of <role>=<selector>
exit 2

$ capacity-planner slo-to-rate --prometheus https://prom.example:9091 --namespace llm \
    --role-of prefill=app=m-prefill --role-of decode=app=m-decode --model m --tpot 4ms
decode   refused: NoBatchCap (no kubeconfig and no --batch-cap)
exit 3

$ capacity-planner slo-to-rate --prometheus https://prom.example:9091 --namespace llm \
    --role-of prefill=app=m-prefill --role-of decode=app=m-decode \
    --batch-cap 64 --model m --tpot 4ms --input-bucket huge
decode   9.8 r/s   TPOT, fill 0.43   pinned-B (learned B), admitted without readiness [8.9 .. 10.4]
estimate from the last 1h, not a guarantee; see basis (-o json)
```

### Results and exit codes

Every answer is an `Answer{Value, Band, Basis, Flags}` or an
`Unanswerable{Reason}`; `-o json` carries a `schemaVersion`.

| Reason | When |
| --- | --- |
| `NoLine` | No ITL line, or an invalid fit |
| `PinnedDefaultB` | Only a `pinned-B` fit on the default 6 ms intercept; `--assume-itl-b` prices it, flagged |
| `NoCapacity` | No KV capacity reading or flag, or one whose band top holds no whole request |
| `NoBatchCap` | No batch cap known |
| `NoRoleMap` | Standalone with neither a kubeconfig nor `--role-of` |
| `NoTraffic` | No traffic in the window: an output length or KV footprint per request that is not positive |
| `NoPrefillCapacity` | No `V_P` from a conservative source (always on SGLang) |
| `NoFixedLatency` | No `a`: P1 refused its low-load fit, or the reading is not positive |
| `NoImbalance` | More than one prefill pod and no `f`, learned or assumed (`f` = 1 is never assumed silently: it over-promises) |
| `NoPrefillReplicas` | A TTFT question with no prefill pod to price |
| `TokenGapPercentile` | A percentile over token gaps (ITL); per-request TPOT percentiles are supported |
| `NoTPOTHistogram` | A per-request TPOT percentile with no router or engine TPOT histogram holding an observation (the router's needs `usage` on responses) and no `--assume-tpot-ratio` |
| `TPOTQuantileUnbounded` | The TPOT `q` quantile falls in the histogram's `+Inf` bucket |
| `TPOTBucketTooWide` | A TPOT percentile priced on a host-bound decode variant (its measured intercept and its floor under 5 ms, as a sub-1B model's) whose `R_q` was read off coarse buckets: its tail is host jitter the line does not model. It is decided per variant, never replaces a refusal the library gave (`Saturated` stands), and carries the read's flags. Or a TPOT percentile the engine's histogram was asked for, the router's holding no observation, with a `q` bucket wider than the window's mean (`whatif.MaxEngineBucketWidth`): the bucket's edge, whatever `q` was asked. It names `--assume-tpot-ratio`, and keeps `EngineTPOTHistogram` and `CoarseTPOTBucket` |
| `TargetBelowFloor` | The target is below what any number of replicas reaches |
| `TargetNearFloor` | A TPOT target above the floor by no more than the decode line's own error against its readings: the fill that meets it is read inside that error |
| `FlowControlUnknown` | Flow control on and the detector's thresholds unknown |
| `AboveDecodeOnset` | A TTFT asked at or above the decode gate's onset with flow control on, where the gate is not work conserving and TTFT is not priced |
| `DecodeTTFTUnderLoad` | No decode line, and the decode engine's TTFT that stands for it was read while requests waited on decode capacity, or within 90 s after (the TTFT is a one-minute mean, so it lags the queue): held at every rate, that queue would be the floor at zero load. The detail names the latest calm cycle in the source's own terms (`--cycle` or `--to` on the CLI, `source.cycle` or `source.to` in the API), and the CLI's JSON carries it as `decodeTTFTCalmCycle` from a recording, `decodeTTFTCalmAt` from a Prometheus window. A calm cycle reads a decode TTFT itself. Without vLLM's capacity series no backlog is read: the answer is flagged `DecodeQueueUnread`, and nothing is refused |
| `PastLowerBoundKnee` | A TTFT asked at or above a prefill knee priced from a `V_P` that is only a lower bound (flagged `VPLowerBound`): the true knee is at or above it, so the planner gives no price there and does not call the fleet saturated. Backtest and the self-check count such a step as not priced, not overloaded. Past the decode line's knee the fleet still reads `Saturated`, and past the decode gate's onset under flow control `AboveDecodeOnset`. The planner only: the SLO analyzer reads `Saturated` there |
| `Saturated` | Question 2's operating rate (`--rate`) or the decode admission chain at or above the knee, where no fill or admission wait exists; both saturate at the same rate. A TTFT at or above the prefill knee too (in the planner, `PastLowerBoundKnee` where `V_P` is a lower bound) |
| `NoDecodeReplicas` | No decode replica read from the fleet |
| `MalformedHistogram` | A TPOT histogram whose data cannot be read: a NaN, non-positive or falling edge, a negative or non-finite count, observations with no sum. Counts that dip, as `rate()` leaves them, are made monotone, not refused |
| `TooManySlots` | More than 1,000,000 slots on one replica (a cap or capacity read wrongly); the chain holds one state per slot |
| `KVBelowContext` | One engine rank's KV cache holds fewer tokens than its `max_model_len`: vLLM does not start such an engine, so the reading is not of one that serves. The detail names both figures; a model with sliding-window or hybrid layers is not judged |
| `InvalidInput` | A usage or configuration error, exit `2`, not `3`: a NaN or infinite target, rate or assumed ratio, a percentile outside (0, 1), an assumed `R_q` below 1, a headroom outside (0, 1] (outside (0, 1) for question 2), both `--rate` and a headroom for question 2, an invalid band |

**Flags**, never refusals: extrapolation (with its distance), a borrowed, held
or snapshot line, a lower-bound or assumed `V_P`, no readiness, an unstable
tier, an assumed `R_q`, a pooled `R_q` on a bucket, a coarse TPOT bucket, the
engine TPOT histogram used in place of the router's, a line the recording's rows
do not support (`LineMismatch`), a rate held down by decode
admission, flow control inferred off, above a
flow-control onset, and UNVALIDATED on TTFT ([several priority bands is cut](#ttft-as-built)). The decode
library's flags today: `AssumedTPOTRatio`, `CoarseTPOTBucket`,
`BelowFittedBand` (a fill, or the knee, below the band the line was fitted
over: read at the fill for a measured intercept, at the band's bottom otherwise) and `KVBoundSlots` (admission
slots set by the requests the band's top holds rather than the batch cap). The
TTFT model's (P3) are listed in
[its as-built section](slo-capacity-planner-ttft.md#as-built-p3).

Exit codes: `0` every role answered; `3` a role refused (output still printed);
`4` (at-replicas, and a report's `exitCode`) answered, and the self-check found
the figures a verdict rests on inconsistent, `3` taking precedence;
`2` usage or input error; `1` internal error. `whatif.ExitCode` applies them:
`2` if any result is `InvalidInput`, else `3` if any is refused, else `0`.
A command stopped by SIGINT or SIGTERM exits `130` or `143` and says so on
stderr; one that has not stopped 5 s after the signal is cut off, and a second
signal stops it at once (`execute` in `cmd/capacity-planner/main.go`). `serve`
is not cut off at 5 s: it stops within its `--shutdown-timeout`. After `130` or
`143`, stdout or a file being written may be incomplete.

### Recording mode, as built (D3)

`capacity-planner replicas-to-slo` and `capacity-planner slo-to-rate` answer for decode from a
recording, `--recording FILE --cycle N|last`. TTFT, prefill and the fleet row
came later: [TTFT, as built](#ttft-as-built).

- **Shape.** Each length is measured or assumed, and the output says which.
  Measured is the request-rate-weighted mean of the variant's last 20 cycles
  with traffic (5 minutes at a 15 s cycle), so a recording that ends idle is
  priced at the traffic it last served. `--assume-input-tokens` and
  `--assume-output-tokens` state a length instead, flagged `AssumedShape`;
  the worked example states IL = OL = 1000.
- **Output spread.** `KVreq` is `ILeff + D·OL/2`, as the analyzers price it. `D`
  is read over the same 20 cycles, from the cycles whose every row read the
  histogram's bound on `E[O²]`, and an assumed length keeps it: a spread is a
  figure of the traffic. Rows are weighted by request rate, as the analyzers
  weight them. With no reading `KVreq` is `ILeff + OL/2`, flagged
  `OutputSpreadUnread` and named in words. A larger `D` only lowers a rate and raises a TPOT
  (`TestOutputSpread_OnlyAsksForMoreReplicas`). Across a change of shape `D` reads
  high, where saturation holds it at 1: that side asks for more replicas. Measured
  on `throughput-sweep`, `D` 1.304 moves the knee from 31.78 to 30.88 r/s, and the
  batch-cap fill from 0.635 to 0.680.
- **Bands.** Each resample is refitted by the tracker's own choice of fit
  (`itl.Refit`): the full fit only on steady readings that are ready, else
  pinned-B on the readings the pinned fit reads, else the held slope. An
  above-band line is refitted on the above-band readings. The bootstrap is
  stratified: cycles holding steady readings are drawn among themselves
  until the resample holds exactly the steady window's count, and the other
  cycles among themselves. Whether the tracker takes the full fit turns on
  that count as much as on the spread; drawn freely, a 15-reading window
  gave resamples of 8 to 20, windows the tracker never had. `--seed` sets
  the bootstrap's seed; the JSON names it.
- **Tier flags.** When more than 10% of the resamples land at another tier
  (either way, a hold or no fit included), the answer is flagged:
  `TierUnstable` when those resamples' median figure lies more than 5% from
  the answer, the tier moving the figure; `LineNearGate`, informational,
  when it does not. Neither changes the exit code. The text gives the count:
  `TierUnstable (n/200 resamples changed tier)`, `LineNearGate (n/200)`.
- **The worked example is flagged `LineNearGate (22/200)`.** Its line rests on
  15 steady readings spanning 0.322 of fill, against the tracker's 0.30
  gate, so a resample that narrows below the gate refits pinned-B; the
  figures those resamples price stay within 5% of the answer, and the mean
  TPOT's whole band, [3.65 .. 3.70] ms, is under 2% wide. Nothing to do: the flag
  says the line sits near the gate, not that the answer is in doubt.
- **Exit codes.** A recording file that is missing or unreadable, or is not
  a learner recording, is an input error: exit `2`, like a model or cycle
  the recording does not hold. A recording that fails inside the analyzers,
  or a cancelled run, is exit `1`.

### Prometheus mode, as built (D4)

`capacity-planner replicas-to-slo` and `capacity-planner slo-to-rate` also answer from a window of
Prometheus, in place of `--recording`:

```
capacity-planner replicas-to-slo|slo-to-rate --prometheus URL --namespace NS
    (--kube-state-metrics | --role-of ROLE=SELECTOR ...) --from T0 --to T1
    [--step 15s] [--policy FILE] [--engine vllm|sglang] [--engine-args "ARGS"]
    [--batch-cap N] [--gpus-per-replica 1] [--accelerator NAME]
    [--bearer-token-file FILE] [--ca-file FILE] [--insecure-skip-verify]
    [--timeout 2m30s] [--force]
    [the question's flags: --cycle, --model, --decode, --tpot, -o json, ...]
```

- **What it is.** An adapter, with no switch and no pricing of its own. It
  captures the window into memory with `whatifsource.Capture`, the same call
  `capacity-planner capture` makes, then plays the capture through the analyzers with
  the same `Generate` call `capacity-planner generate` makes, then answers from that
  recording as `--recording` does (`learnreplay.StateAt` at `--cycle`, the
  last by default). The answer is the one the three commands give on files:

  ```
  capacity-planner capture --prometheus URL --namespace NS --role-of ... --from T0 --to T1 -o w.capture.jsonl.gz
  capacity-planner generate -in w.capture.jsonl.gz -o w.jsonl
  capacity-planner slo-to-rate --recording w.jsonl --namespace NS --tpot 4ms
  ```

  `TestPrometheus_TheAnswerIsTheFilesAnswer` holds the two to the same
  output, byte for byte in text and in JSON, but for `source`, which names
  where the answer was read from.
- **The window's flags are capture's**, with the same meaning, defaults and
  checks: [What-if capture](../guides/record-for-capacity-planner/README.md#capture-flags) lists
  them, and its safety holds here too (the timeout, the token sent over https
  to Prometheus' own host only, the CA file, the window and sample bounds
  that `--force` lifts, every sample on the step grid). Without
  `--prometheus` each of them is a usage error; `--recording` and
  `--prometheus` together are one too.
- **Memory.** Nothing is written to disk, so this mode holds more at once
  than `capture` does: the range queries' samples (as capture holds them,
  bounded by `whatifsource.MaxSamples` unless `--force`), then the gzipped
  capture, the capture unzipped, and the generated recording, all in RAM.
  `--force` lifts the bound on the first only; for a window near the bound,
  capture and generate to files instead.
- **`--namespace`** is required, and is both the namespace captured and the
  one answered for.
- **`--batch-cap`** is the engine's batch cap the window is captured with, as
  `capture --batch-cap`: the engine then prices at it, as a controller would
  have. It is not a second cap to price at. To price another cap, capture
  and generate the window once, then ask `--recording` with `--batch-cap`.
- **The standalone flags above that are not built yet** (`--kubeconfig`,
  `--lookback`, `--flow-control` and the `--fc-*` settings) are not in this
  mode. The role map is `--kube-state-metrics` or `--role-of`, as for
  capture.
- **Warnings** (`--insecure-skip-verify`, a batch cap given twice) and
  the capture's caveats, as `generate` prints them (`capacity-planner: caveat: ...`),
  go to stderr, so that `-o json` is still one object.
- **The text answer** opens with the window it was answered from:
  `answered for NS/MODEL from URL, T0 to T1 every STEP (captured and
  generated in memory)`. The rest, the footer included, is the text
  `--recording` prints on the files.
- **Secrets in the URL.** The URL is printed, in the source line and in
  `source.window`, as its scheme and host alone. Its userinfo (a user and
  password), path (a gateway's `/t/TOKEN/`), query (`?token=...`) and
  fragment are dropped, not redacted value by value, since any of them can
  carry a secret. In an error message (capture's too, in text and in the
  `-o json` error object), they are replaced by `REDACTED`, in one pass,
  since the HTTP client quotes a request's whole URL when it cannot send it.
  The userinfo, the whole query and each `key=value` pair are replaced at
  any length. The path, the password and each query value on its own are
  replaced only when at least 4 characters long, so that a short value
  (`x=1`) does not rewrite every `1` in the message. Each is matched as
  written and in both escapings of a space (`+` and `%20`). The
  `--bearer-token-file` token is never printed: it travels in the
  `Authorization` header, over https, to Prometheus' own host only.
- **Exit codes** are capture's and the question's. `2`: a usage error, a
  window too large without `--force`, a role map that attributes no Pod, a
  model or cycle the window does not hold. `1`: a failed range query
  (`whatifsource.ErrQueryFailed`), or a replay that fails inside the
  analyzers. `3`: a role refused. With `-o json`, an error is one JSON error
  object, as in recording mode.
- **The JSON** names the window in `source.window` (`prometheus`, the URL's
  scheme and host alone, `from`, `to`, `stepSeconds` and `roles`), and
  `source.recording` is empty. The field is new and optional, absent in
  recording mode, so it took no new `schemaVersion`.

### TTFT, as built

`capacity-planner replicas-to-slo` and `capacity-planner slo-to-rate` answer TTFT for one P/D
fleet, from `--recording`, from the files `capture` and `generate` write, and
from `--prometheus`. All three replay the same recording, so they give the
same answer: `TestPrometheus_TheTTFTAnswerIsTheFilesAnswer` holds them to it,
byte for byte, on both questions, answers and refusals. No flag about TTFT, no
TTFT: the decode answers are as they were.

| Flag | What it does |
| --- | --- |
| `--ttft 200ms@p95` | `slo-to-rate`: the end-to-end target, a mean (`200ms`) or a percentile. Without `--tpot`, only TTFT is asked |
| `--ttft-percentile 90` | `replicas-to-slo`: the percentile. Default: the policy's `slo.ttft`, else 90. On `slo-to-rate`, beside a plain `--ttft` |
| `--assume-vp 30000` | `V_P`, prompt tokens per second, in place of the learned one, as every `--assume-*` flag overrides the recording. Neither rescaled nor margined |
| `--assume-prompt-cv 1` | The prompt's `cv`, 0 to 3, in place of the measured one or the default 2, flagged `AssumedPromptSpread`, with any measured figure beside it (`promptCVRead` in the JSON). At 0 the JSON's `promptCV` is absent and `promptCVSource` says `assumed` |
| `--arrival-cv2 4` | `Ca²` at the prefill queue, above 0, in place of Poisson's 1, flagged `AssumedArrivalCV2`. 0 is refused: P3 reads it as Poisson. Decode's admission chain has no `Ca²`, so on a decode line it stays Poisson, and `AssumedPoissonArrivals` stays; with the replay switch `decode-burst-fill` a `--arrival-cv2` above 1 reads the decode's TPOT at the fill a request sees beside the clustered arrivals, flagged `AssumedArrivalCV2`. The closing note then quotes no P2 row: those were read at Poisson. Assumed, and not validated: the one bursty bucket says nothing of the model at any other `Ca²` ([the staircase](slo-capacity-planner-ttft.md#ground-truth-and-the-staircase)) |
| `--assume-router-hop 8ms` | The hop between the router and the engines, in place of the learned or default one, flagged `RouterHopAssumed` |
| `--prefill N` | Prefill pods to price; 0 takes the serving pods at the cycle |
| `--prefill-variant V` | The prefill variant to price, when the model has several: the CLI prices one fleet, and a usage error says so otherwise. It gets the whole rate, named as assumed |
| `--assume-a 11ms` | `a`, the fixed latency one request pays on a prefill pod, in place of the learned one, flagged `AssumedA` and printed `a ASSUMED`, with any learned figure beside it (`a 8.00 ms ASSUMED, learned 13.24 ms`, and `fixedLatencyLearned` in the JSON). For a fleet of one prompt length, which gives P1 no fit |
| `--assume-transfer-base 20ms` | The fixed part of the KV transfer per request; the rest of the measured transfer scales with the tokens moved. Held at the measured transfer; ignored with none. Default 0: all of it scales. Named on the `assumed` row, not raised as a flag; it puts the figures outside the validated region. `replicas-to-slo` and `slo-to-rate` only: `at-replicas` refuses it, and backtest, the day plan and the API do not take it |

**Where each input comes from.**

| Input | Source | With no source |
| --- | --- | --- |
| `V_P` | `--assume-vp`, flagged `AssumedVP` and printed `V_P ASSUMED`, with any learned figure beside it (`V_P 130000 ASSUMED, learned 115621`, and `vpLearned` in the JSON); else P1's estimate at the cycle, read through the replay | `NoPrefillCapacity`. It never defaults |
| `a` | `--assume-a`, flagged `AssumedA` (CLI only: S1 has no assumption for it); else P1's estimate at the cycle | `NoFixedLatency`, which names `--assume-a`. It never defaults |
| `f` | P1's own at the pod count, `--prefill N` included: a reading of that count, so unflagged, where S1 clamps at any other count | One pod: none, exactly 1. Otherwise `min(N_p, max(1.5, f))`, `f` the learned figure at the recorded count or the raw share, flagged `AssumedImbalance` (S1, decision 1). The raw share is the largest over the last 5 cycles that read one, at the current pod count: a pod with no rate counts as one that computed nothing, and an idle tail forgets nothing, as in S1. It reads serving rows, not S1's settled ones: a pod warming up reads low, which raises the share, the permitted side |
| Prompt | `--assume-input-tokens`, else computed tokens over requests on the prefill rows, over the last 20 cycles with traffic | The decode variant's `IL·(1 − hit)`, named. Neither is `NoTraffic` |
| `cv` | The computed-token histogram (Q1), pooled over the prompt's cycles and pods, through the window S1 keeps too (`whatif.PromptWindow`). Held at 3 and named `clamped` past the histogram's last bound. A recording made before Q1 has none. `--assume-prompt-cv` overrides all of it | 2, flagged `AssumedPromptSpread` (S1) |
| Arrivals | `--arrival-cv2`, on the prefill queue | Poisson, flagged `AssumedPoissonArrivals`, the S1 flag, kept in `cmd/capacity-planner` because P3 has none |
| `T_xfer` | Decode rows' `AvgKVTransferTime` over the measured prompt; with `--assume-transfer-base`, that base per request and the rest over the measured prompt | Left out, flagged `TransferOmitted` |
| Decode term | With a decode line: `D` and `R` as the recording's cycles teach them ([the decode term](slo-capacity-planner-ttft.md#as-built-the-decode-term)), in place of `T_xfer` and `ITL` | `D`: a quiet row's figure held at slope 10, flagged `DecodeStepSlopeAssumed`, or the old sum, flagged `DecodeTermOmitted`. `R`: 20 ms, or `--assume-router-hop`, flagged `RouterHopAssumed`. Each is named on the `assumed` row with why no fit stands, and in `ttft` in the JSON with the term as priced |
| Decode side | The decode variant's line, if `whatif.KneeRate` prices it | The decode engine's `AvgTTFT`, readings above 0 only: the largest of the last 5 cycles, with that cycle's prompt, flagged `DecodeEngineMeasured`. A cycle with no reading holds an empty slot, so the figure ages out of an idle tail. Else left out, flagged `DecodeSideOmitted` and `DecodeTTFTUnmeasured` |
| Flow control | On when the scheduler queue exists at the cycle, S1's rule (`domain.AnalyzerInput.FlowControlSeries`). A pool or a wait histogram does not count: both are filled only while recording, and wait buckets read at rate 0 within a run's first 3 to 4 minutes on runs `goldens.yaml` describes as off, cause not known (74 cycles across five committed recordings) | Off, flagged `FlowControlInferredOff`. On takes the upstream thresholds 5 and 0.8, and is named as assumed. On with no decode line is answered, flagged `DecodeOnsetUnchecked`; S1 refuses that case, a planner reads the flag. `--flow-control` is not built |

Every assumed input is named on the `assumed` row, and in `ttft.assumed` in the
JSON, the two whole-rate assumptions among them: `--prefill-variant` gives one
variant the whole rate, and with several decode variants each is priced at the
model's whole rate, as S1 prices decode. The assumed figures are S1's own: both
read them from `internal/signals/whatif/ttft_assumed.go`.

Two more flags are S1's (ev-shindin/llm-scaling-manager#486):

- **`RoutingBound`** is `f / N_p` of at least 0.8, sustained: a learned `f`, or a
  raw share at that level over all of a full 5-cycle window. **`ImbalanceNotSustained`**
  is that level not held: chance alone can read it at two pods. Either way the
  answer is priced at that `f`, the side that asks for more replicas, and the
  flag is read at the recorded count only.
- **`PromptSpreadAbovePeak`** is a `cv` above the peak of a mean-one gamma's
  quantile for the percentile: p70 0.79, p80 1.30, p85 1.66, p88 1.96, p90 2.22,
  p92 2.56, p93 2.78, p94 and up 3. Above it a larger `cv` can price a shorter
  floor and a higher rate. At the assumed 2 it is raised at p88 and below.

**Cut: several priority bands, and `edf` or `slo` ordering.** The spec prices the
highest band, flagged, and flags an ordering that breaks the first-come wait. Neither
is built, because no recording can say either. The collector sums the router's
flow-control wait over priority (`QueryFlowControlWaitBuckets`), the queue series
drop the label (`flow_control_pool_models`), and nothing reads the router's bands or
its ordering from its configuration: there is no such field in `domain` or `config`.
A flag raised from a stated `--priority-bands` would only repeat the flag it was
given. To build it, the collector needs the queue split by `priority` and the
ordering read from the router, and the recorder needs both. Until then TTFT prices one
band, first come, whatever the router runs, and the page's
[limit](slo-capacity-planner-ttft.md#where-it-is-most-wrong) stands.

**Reading the output.** Question 2 adds the rows below. The operating rate is the
headroom times the lower knee, so the prefill knee can set it. The TPOT is then
read at that rate, and a figure read there rests on `V_P`: the rate and TPOT
rows carry the knee's flags and print the verdict, and the decode role's JSON
gives `inputs.rate` and `inputs.rateSource`. On `ols-sweep` at `--assume-vp 8000`
the rate is 6.80 r/s and the mean TPOT 2.38 ms, against 11.32 and 3.66 with the
decode knee the lower. That rate has a sweep's band and no bootstrap: `V_P` has no
resamples. Question 1
adds a `prefill` row, the rate at the target alone, and a `fleet` row, the
smallest of the roles' rates and the operating point of the lower knee, each
named under `bound by`.

```
prefill knee    30.00 r/s   [25.50 .. 34.50] N_p 1 x V_P 30000 / (f 1 x 1000 tokens); UNVALIDATED; V_P ASSUMED
TTFT p90        373.4 ms    [302.6 .. 489.1] end to end; UNVALIDATED; V_P ASSUMED
                (bands: V_P +-15%, a sweep, not a confidence interval)
                (343.4 ms if prefill and decode waits were independent)
                (floor 133.3 ms, pooled 331.4 ms, worst pod utilization 0.377)
ttft inputs     V_P 30000 ASSUMED; a 11.04 ms learned; f 1 (one pod); N_p 1 (--prefill); prompt 1000 tokens (assumed); decode by its line, term omitted, hop assumed
assumed         V_P 30000 tok/s (--assume-vp); prompt 1000 tokens (--assume-input-tokens); prompt cv 2 (no computed-prompt histogram); decode term omitted (no fit, TooFewDecodeMinutes, and no quiet decode row): T_xfer + ITL stands for it; router hop 20 ms (no fit: NoRouterMean); --assume-router-hop supplies one; flow control off (no queue series); Poisson arrivals
```

That is the worked example with the CLI's `cv` of 2 and an assumed 20 ms hop. At
that spread the price is the larger of processor sharing's and the first-come
queue's (flag `SpreadBeyondProcessorSharing`), here first come's, so 373 ms where
the page, at `cv` 1 on the old sum, has 160 ms (processor sharing alone reads 250
ms); `a` is P1's 11.04 ms. Question 1 at 200 ms p95 reads 0.25 r/s where the page
has 11.10, and the JSON's note says the assumed term moved it from 1.19.
`--assume-prompt-cv 1`, the page's `cv`, reads 9.64 (processor sharing's, the
larger there), and `--arrival-cv2 4` on top of it 4.21
(`TestInputs_TheWorkedExampleAtTheStatedInputs`; 10.80 and 4.80 first come).
`TestTTFT_TheWorkedExampleFromTheRecording` puts `cv` 1, the old sum and the
first-come queue back on the fleet the CLI read, and gets the page's figures within
1 ms, 1.6 ms lower as the page says. `TestTTFT_HandComputedAtCV2` holds a figure at
`cv` 2 through the command, priced first come, to a calculation that reads no Go:
4.752942 s on run 4 at `--assume-vp 130000` (2.46 s as processor sharing).
Both check the arithmetic. Neither validates the model. The `ttft-*.golden`
files are regression pins, read back from the code.

**Every TTFT output says what it is.** Each figure prints `UNVALIDATED`, with
`V_P ASSUMED` when `--assume-vp` supplied it and `a ASSUMED` when `--assume-a` did. The closing line, and the JSON's
`note`, give the direction for what the CLI can print: "at the assumed prompt
cv 2 it read 1.2x to 4.1x the router's percentile on the P2 recordings; at the
sent spread (cv 0.06) up to 33% under it". At `cv` 2 the frozen table in
`ttft_validation_test.go` reads 13 of 14 levels over the 25% mark, none under,
and one pass; `TestTTFTFrozen_TheNotesFigures` holds the note to the table. With
a measured `cv` (Q1) the note keeps only the sent spread's half.

**Refusals.** A refusal is a row, not a number, and exit `3`, with the rest of
the output printed. A rate at or above the knee is `Saturated`. Aggregated TTFT
is `NoPrefillReplicas`, with a detail that names M1. `--input-bucket` is a usage
error that names M1. A bad flag is exit `2`, whatever the recording holds.

**The sweep.** TTFT has no bootstrap: `V_P`, `a` and `f` have no resamples, and a band
on the ITL line alone would read narrower than the truth. So the prefill knee, each
TTFT and each TTFT rate, the fleet row, and an operating rate the prefill knee sets
print a span instead: the figure at `V_P` and `f` each 15% either way, in the corners
(`whatif.SensitivityFleets`), `f` held between 1 and `N_p`. One pod has one `f`, so
only `V_P` moves there. An operating rate's span stops at the headroom on the decode
knee: past it a better `V_P` raises nothing. The rate of question 2 is held while
`V_P` moves: an operator
who believes the figure runs at that rate. So at a headroom of 0.85, where the prefill
knee sets the rate, `V_P` 15% down is the knee, and the span prints `Saturated` on its
worse side (`[2384.1 .. Saturated]`). That is the point of it: such an operating rate has
no 15% to spare. The JSON gives `sensitivity` beside `value`, with `refused` set.
It is a sweep, not a confidence interval, and it does not widen a decode figure read
at a rate `V_P` set: mean TPOT there keeps its line's band. `a` is not swept: it is
measured at low load, not a peak.

**What the committed recordings answer.** None of the four prefill-stress
goldens has both `V_P` and `a`, so none answers from learned figures alone:
`ttft-open-loop-short` learns `a` and answers with `--assume-vp`;
`ttft-saturated` learns `V_P`, and `ttft-three-pods` a lower bound on it, and
both refuse `NoFixedLatency`, or answer with `--assume-a`; `ttft-open-loop-long`
refuses `V_P` and `a`. On
all four the decode side is the decode engine's TTFT, or the refusal comes first:
none prices a decode line. A fleet with both figures is tested on a built
state (`TestTTFT_VPOrder`), not on a recording.

**The JSON** adds roles `prefill` and, on question 1, `fleet`; `ttft` on the
prefill role, with each input and its source; `results.ttft`, with `parts`
beside the value; `basis.prefillOnlyRate`; and `inputs.rateSource` on the decode
role. A TTFT rate's `basis.floor` and `basis.kneeRate` are the TTFT's. Every key
is new and absent with no TTFT asked, so it took no new `schemaVersion`, as for
`source.window`. `ttft.promptCVRead` and `ttft.arrivalCV2` are absent unless their
flags ask. `inputs.shape.outputDispersion` appears on a recording that reads a
spread, with no flag asking, so `schemaVersion` is `2`. The TTFT priced as
processor sharing ([the TTFT page](slo-capacity-planner-ttft.md#as-built-processor-sharing))
changed what `parts.engineWait` means (the prefill pods' stretch, not the busiest
pod's first-come wait), added `parts.kvPullWait`, and left `parts.waitScale` and
`parts.waitOffset` at 0, so `schemaVersion` is `3`. Naming the KV pull in decode
utilization added `parts.kvPullUtilization` beside `parts.kvPullWait`; the key is
new and additive, so `schemaVersion` stays `3`.

**Replay.** `learnreplay.State` gains `Prefill`, `FlowControlSeries` and each
variant's `DecodeTTFT` (`state_ttft.go`). They are read from the cycles' rows and
the saturation analyzer's stash, and nothing is fed back: no switch, no golden
moves.

### The line check, as built

Every answer on a line prints a `line check` row, and the JSON gives
`inputs.line.check`. It is the analyzers' GPS check over a window: the token rate
the line predicts against the `generation_tokens` rate each decode row reported,
at the row's own fill and shape, not the shape asked (`whatif.CheckLine`). A
median error above 15% prints `MISMATCH`, says which way the line reads, and
flags every answer on that line `LineMismatch`. The answer still stands: it is a
flag, not a refusal. When the rows' KV a request is more than 20%
(`shape.DefaultChangeTolerance`) from the KV priced, the verdict says `at another
shape` and gives both, and the JSON's status is `ok-at-another-shape`, or `mismatch`
with `otherShape`. That is not an ok for the traffic asked about.

| What | Rule |
| --- | --- |
| The rows | The variant's serving rows, on the replay up to the cycle asked, at fill 0.30 (`itl.DefaultGPSMinKForVerification`) or above, with a token rate |
| Off a ramp | The pod read for the steady gate's time (2 minutes), its fill within the gate's drift (0.10) and the KV a request holds within 20% (`shape.DefaultChangeTolerance`) over it. The last 20 cycles with such a row are compared, so a recording that ends on a ramp is checked where it last held still. Rows on a ramp are counted and left out |
| Above the band | Counted and left out: no answer reads the line there |
| Too old | A row older than 30 minutes at the cycle asked (`whatif.MaxLineRowAge`, the age the tracker's window drops a reading at) is counted and left out: a line says nothing of a load it can no longer have read |
| The figure | The median of the rows' errors, so one noisy minute decides nothing; the worst and the count past 15% print beside it |
| The price | Sequences capped at the batch cap, as every price is. `itl.GPSErrorPct` does not cap, and a replica at its cap would read as a mismatch |
| Too few | Under 5 rows (`whatif.MinLineRows`, the decode validation's floor) prints `not run`, and how many rows went where. It is not a pass, and raises no flag |

**Measured on the goldens, at the last cycle.** Of the 23 lines the goldens price,
three pass: `ols-sweep` (3.0%), `ttft-staircase-b-on` (8.0%) and `ttft-three-pods`
(2.0%). Three pass at another shape: `ols-sweep-slo` (8.3%, rows at KV 2992, priced at
1300), `ols-sweep-slo-restart` (0.9%, 6492 and 5382) and `throughput-sweep` (14.3%, 2992
and 1393). Eleven are `not run`: `e1` and `e1-tuned`, which rest on a ramp or above the
band, the six `start-*` lines, on a ramp or above the band, and `throughput-sweep-restart`,
whose 53 rows are all older than 30 minutes.
Six mismatch: the four lines of `mu-paths`, a synthetic run, up to 974%, and
`ttft-staircase-b-off` and `ttft-staircase-c-on`, 49.8% and 61.7% low. Those two
are pinned-B lines on the default intercept, which the planner refuses
(`PinnedDefaultB`), so no answer rests on them and the row prints beside the
refusal. `TestLineCheck_OnTheGoldens` freezes four of these. A row whose lengths lag a change
of shape reads as a false mismatch: without the KV rule `ols-sweep` reads 39.8% high,
its worst row 237%, against 3.0% with it. The check says the line and the
shape disagree with the tokens read. It cannot say which is wrong.

### JSON output

`-o json` (or `--output json`) writes one object. Abridged from the worked
example (`cmd/capacity-planner/testdata/replicas-to-slo-worked-json.golden`; of its
four results only `meanTPOT` is kept here):

```json
{
  "schemaVersion": 3,
  "question": "replicas-to-slo",
  "source": {
    "recording": "../../internal/engines/analyzers/learnreplay/testdata/goldens/ols-sweep/recording.jsonl.gz",
    "namespace": "ns-01",
    "model": "model-02",
    "firstCycle": 1,
    "lastCycle": 226,
    "totalCycles": 226,
    "firstAt": "2026-11-01T21:54:30.377845609Z",
    "lastAt": "2026-11-01T22:50:53.616794067Z"
  },
  "bands": {
    "method": "block bootstrap",
    "blockCycles": 4,
    "resamples": 200,
    "seed": 1,
    "loPercent": 10,
    "hiPercent": 90
  },
  "roles": [
    {
      "role": "decode",
      "variant": "variant-01",
      "inputs": {
        "line": {
          "a": 0.004437632383842851,
          "b": 0.0015568837184686396,
          "tier": "ols",
          "readings": 15,
          "observedFill": {
            "lo": 0.17953730856956665,
            "hi": 0.501466275659824
          },
          "fromCycle": 197,
          "toCycle": 220,
          "resamples": 200,
          "tierChanges": 22
        },
        "fillBand": {
          "lo": 0.15,
          "hi": 0.8
        },
        "capacityTokens": 131072,
        "kvPerRequest": 1500,
        "shape": {
          "inputTokens": 1000,
          "inputSource": "assumed",
          "outputTokens": 1000,
          "outputSource": "assumed",
          "prefixHitRate": 0,
          "fromCycle": 204,
          "toCycle": 223,
          "cycles": 20
        },
        "batchCap": 64,
        "batchCapSource": "flags",
        "ranks": 1,
        "replicas": 1,
        "replicasFrom": "recording",
        "headroom": 0.85,
        "tpot": {
          "percentile": 0.9,
          "ratio": 1.3,
          "ratioSource": "assumed",
          "windows": 0
        }
      },
      "results": {
        "meanTPOT": {
          "answer": {
            "value": 0.0036607509947803553,
            "unit": "s",
            "band": {
              "lo": 0.003646523903932082,
              "hi": 0.0036965490906630907
            },
            "basis": {
              "fill": 0.4740967917873882,
              "kneeRate": 13.313632625239457,
              "floor": 0.002222528576045067,
              "uncapped": 0,
              "boundBy": [],
              "tier": "ols"
            },
            "flags": [
              "LineNearGate",
              "AssumedShape",
              "OutputSpreadUnread"
            ]
          }
        }
      }
    }
  ],
  "exitCode": 0,
  "note": "estimate from 15 readings (cycles 197-220) of a 226-cycle recording, not a guarantee; see basis (-o json)"
}
```

| Field | Meaning |
| --- | --- |
| `schemaVersion` | The schema below. Removing, renaming or retyping a key, or changing its meaning, is a new version; a key absent unless a new flag asks for it is not. `cmd/capacity-planner` is in no release. |
| `question` | `replicas-to-slo` or `slo-to-rate`. |
| `source` | The recording, the model, `firstCycle` (1), `lastCycle` (the cycle answered at) and `totalCycles` (the recording's), with their clocks. With `--prometheus`, `recording` is empty and `window` names the window: `prometheus` (the URL's scheme and host alone), `from`, `to`, `stepSeconds`, and `roles` (`kube-state-metrics` or `role-of`); absent in recording mode. Absent on an error object. |
| `bands` | How the bands were drawn: block bootstrap, `blockCycles`, `resamples`, `seed`, the percentiles. Absent on an error object. |
| `roles[]` | One per decode variant priced: `inputs` (what it was priced from) and `results`. |
| `inputs.line.check` | The [line check](#the-line-check-as-built): `status` `ok`, `ok-at-another-shape`, `mismatch` or `not-run`, the rows `compared`, `onRamp`, `aboveBand`, `tooOld` and `past` 15%, the median, worst and signed errors in percent, the median `rowKVPerRequest` and `otherShape`. |
| `inputs.line` | The ITL line (`a` in seconds per unit of fill, `b` in seconds), its `tier`, the `readings` it was fitted from, their `observedFill` range and `fromCycle`-`toCycle`, and of the bootstrap's `resamples` how many (`tierChanges`) landed at another tier. |
| `inputs.shape` | Lengths in tokens, each with its source, `measured` (over `fromCycle`-`toCycle`) or `assumed`, and `outputDispersion`, `D` as read: absent with no reading, flagged `OutputSpreadUnread`. |
| `results` | `knee`, `operatingRate`, `meanTPOT`, `percentileTPOT` for question 2; `rate` for question 1. A question not asked has no key. |
| a result | Exactly one of `answer` and `refused`. |
| `answer` | `value` in `unit`: `r/s` (requests per second over the fleet) for a rate, `s` for a TPOT. `band`, when present, is in the same unit. `basis` is what it rests on (`fill`, `kneeRate` in r/s, `floor` in s, `uncapped` in r/s, `boundBy`, `tier`; a field that does not apply is 0). `flags` is always an array. |
| `refused` | `reason`, one of the reasons table above, and `detail`. |
| `inputs.tpot` | `targetSeconds` (question 1, seconds), `percentile` (0 to 1), `ratio` (R_q) and where it came from. |
| `exitCode` | The process's exit code, as above. |
| `error` | Present only when no answer was reached (exit `2` or `1`): `message`; the object then holds `schemaVersion`, `question`, `roles` (empty) and `exitCode` alone. |

To read a figure, for example the mean TPOT in milliseconds:

```
capacity-planner replicas-to-slo --recording run.jsonl.gz -o json | jq '.roles[0].results.meanTPOT.answer.value * 1000'
```

Every key path, with its JSON type, for `schemaVersion` 3 (the `cmd/capacity-planner`
tests hold the wire types to this list):

<!-- capacity-planner-json-schema-v3: begin -->
```
bands object
bands.blockCycles number
bands.hiPercent number
bands.loPercent number
bands.method string
bands.resamples number
bands.seed number
error object
error.message string
exitCode number
note string
question string
roles array
roles[] object
roles[].inputs object
roles[].inputs.batchCap number
roles[].inputs.batchCapSource string
roles[].inputs.capacityTokens number
roles[].inputs.engine object
roles[].inputs.engine.attention string
roles[].inputs.engine.blockSize number
roles[].inputs.engine.blockSizeSource string
roles[].inputs.engine.engine string
roles[].inputs.engine.gpuMemoryUtilization number
roles[].inputs.engine.gpuMemoryUtilizationSource string
roles[].inputs.engine.modelConfigSource string
roles[].inputs.engine.moe string
roles[].inputs.engine.stepBudget number
roles[].inputs.engine.stepBudgetBinding object
roles[].inputs.engine.stepBudgetBinding.boundTokens number
roles[].inputs.engine.stepBudgetBinding.class string
roles[].inputs.engine.stepBudgetBinding.nearTokens number
roles[].inputs.engine.stepBudgetBinding.overShare number
roles[].inputs.engine.stepBudgetBinding.promptBoundTokens number
roles[].inputs.engine.stepBudgetBinding.promptOverShare number
roles[].inputs.engine.stepBudgetBinding.prompts number
roles[].inputs.engine.stepBudgetBinding.reason string
roles[].inputs.engine.stepBudgetBinding.scheduledShare number
roles[].inputs.engine.stepBudgetBinding.scheduledTokens number
roles[].inputs.engine.stepBudgetBinding.share number
roles[].inputs.engine.stepBudgetBinding.topOpen boolean
roles[].inputs.engine.stepBudgetBinding.topTokens number
roles[].inputs.engine.stepBudgetSource string
roles[].inputs.engine.vllmVersion string
roles[].inputs.engine.vllmVersionFrom string
roles[].inputs.fillBand object
roles[].inputs.fillBand.hi number
roles[].inputs.fillBand.lo number
roles[].inputs.headroom number
roles[].inputs.kvPerRequest number
roles[].inputs.kvPerRequestSource string
roles[].inputs.line object
roles[].inputs.line.a number
roles[].inputs.line.assumedB object
roles[].inputs.line.assumedB.applied boolean
roles[].inputs.line.assumedB.defaultA number
roles[].inputs.line.assumedB.floorFill number
roles[].inputs.line.assumedB.floorSeconds number
roles[].inputs.line.assumedB.seconds number
roles[].inputs.line.assumedB.source string
roles[].inputs.line.assumedB.why string
roles[].inputs.line.b number
roles[].inputs.line.borrowedFrom string
roles[].inputs.line.check object
roles[].inputs.line.check.aboveBand number
roles[].inputs.line.check.compared number
roles[].inputs.line.check.fromCycle number
roles[].inputs.line.check.medianErrorPct number
roles[].inputs.line.check.onRamp number
roles[].inputs.line.check.otherShape boolean
roles[].inputs.line.check.past number
roles[].inputs.line.check.rowKVPerRequest number
roles[].inputs.line.check.signedErrorPct number
roles[].inputs.line.check.status string
roles[].inputs.line.check.toCycle number
roles[].inputs.line.check.tooOld number
roles[].inputs.line.check.worstErrorPct number
roles[].inputs.line.fromCycle number
roles[].inputs.line.observedFill object
roles[].inputs.line.observedFill.hi number
roles[].inputs.line.observedFill.lo number
roles[].inputs.line.readings number
roles[].inputs.line.resamples number
roles[].inputs.line.tier string
roles[].inputs.line.tierChanges number
roles[].inputs.line.toCycle number
roles[].inputs.ranks number
roles[].inputs.rate number
roles[].inputs.rateSource string
roles[].inputs.replicas number
roles[].inputs.replicasFrom string
roles[].inputs.resources array
roles[].inputs.resources[] object
roles[].inputs.resources[].basis string
roles[].inputs.resources[].component string
roles[].inputs.resources[].flags array
roles[].inputs.resources[].flags[] string
roles[].inputs.resources[].fleetKnee number
roles[].inputs.resources[].full object
roles[].inputs.resources[].full.source string
roles[].inputs.resources[].full.value number
roles[].inputs.resources[].headroom number
roles[].inputs.resources[].knee object
roles[].inputs.resources[].knee.source string
roles[].inputs.resources[].knee.value number
roles[].inputs.resources[].onset object
roles[].inputs.resources[].onset.source string
roles[].inputs.resources[].onset.value number
roles[].inputs.resources[].resource string
roles[].inputs.resources[].unit string
roles[].inputs.resources[].use number
roles[].inputs.resources[].utilization number
roles[].inputs.shape object
roles[].inputs.shape.cycles number
roles[].inputs.shape.fromCycle number
roles[].inputs.shape.inputSource string
roles[].inputs.shape.inputTokens number
roles[].inputs.shape.outputDispersion number
roles[].inputs.shape.outputSource string
roles[].inputs.shape.outputTokens number
roles[].inputs.shape.prefixHitRate number
roles[].inputs.shape.toCycle number
roles[].inputs.tpot object
roles[].inputs.tpot.percentile number
roles[].inputs.tpot.ratio number
roles[].inputs.tpot.ratioSource string
roles[].inputs.tpot.targetSeconds number
roles[].inputs.tpot.windows number
roles[].results object
roles[].results.knee object
roles[].results.knee.answer object
roles[].results.knee.answer.band object
roles[].results.knee.answer.band.blocks number
roles[].results.knee.answer.band.calibration object
roles[].results.knee.answer.band.calibration.calibration string
roles[].results.knee.answer.band.calibration.cell string
roles[].results.knee.answer.band.calibration.clusters number
roles[].results.knee.answer.band.calibration.coverage number
roles[].results.knee.answer.band.calibration.figures number
roles[].results.knee.answer.band.calibration.heldOutCoverage number
roles[].results.knee.answer.band.calibration.logQuantile number
roles[].results.knee.answer.band.calibration.statistic string
roles[].results.knee.answer.band.calibration.wide boolean
roles[].results.knee.answer.band.hi number
roles[].results.knee.answer.band.lo number
roles[].results.knee.answer.basis object
roles[].results.knee.answer.basis.batchBeyondFit object
roles[].results.knee.answer.basis.batchBeyondFit.fitted number
roles[].results.knee.answer.basis.batchBeyondFit.priced number
roles[].results.knee.answer.basis.batchBeyondFit.ranks number
roles[].results.knee.answer.basis.boundBy array
roles[].results.knee.answer.basis.boundBy[] string
roles[].results.knee.answer.basis.fill number
roles[].results.knee.answer.basis.floor number
roles[].results.knee.answer.basis.kneeRate number
roles[].results.knee.answer.basis.loopGain object
roles[].results.knee.answer.basis.loopGain.gain number
roles[].results.knee.answer.basis.loopGain.kneeGain number
roles[].results.knee.answer.basis.loopGain.move number
roles[].results.knee.answer.basis.loopGain.saturates boolean
roles[].results.knee.answer.basis.prefillOnlyRate number
roles[].results.knee.answer.basis.tier string
roles[].results.knee.answer.basis.uncapped number
roles[].results.knee.answer.flags array
roles[].results.knee.answer.flags[] string
roles[].results.knee.answer.kappa number
roles[].results.knee.answer.saturation object
roles[].results.knee.answer.saturation.events array
roles[].results.knee.answer.saturation.events[] object
roles[].results.knee.answer.saturation.events[].events number
roles[].results.knee.answer.saturation.events[].resource string
roles[].results.knee.answer.sensitivity object
roles[].results.knee.answer.sensitivity.hi number
roles[].results.knee.answer.sensitivity.lo number
roles[].results.knee.answer.sensitivity.refused string
roles[].results.knee.answer.unit string
roles[].results.knee.answer.validation object
roles[].results.knee.answer.validation.errorHi number
roles[].results.knee.answer.validation.errorLo number
roles[].results.knee.answer.validation.holdout boolean
roles[].results.knee.answer.validation.label string
roles[].results.knee.answer.validation.levels number
roles[].results.knee.answer.validation.outside string
roles[].results.knee.answer.validation.readings number
roles[].results.knee.answer.validation.shape string
roles[].results.knee.answer.validation.source string
roles[].results.knee.answer.validation.spread string
roles[].results.knee.answer.validation.validated boolean
roles[].results.knee.answer.value number
roles[].results.knee.refused object
roles[].results.knee.refused.assumedTermDecides boolean
roles[].results.knee.refused.detail string
roles[].results.knee.refused.flags array
roles[].results.knee.refused.flags[] string
roles[].results.knee.refused.reason string
roles[].results.meanTPOT object
roles[].results.meanTPOT.answer object
roles[].results.meanTPOT.answer.band object
roles[].results.meanTPOT.answer.band.blocks number
roles[].results.meanTPOT.answer.band.calibration object
roles[].results.meanTPOT.answer.band.calibration.calibration string
roles[].results.meanTPOT.answer.band.calibration.cell string
roles[].results.meanTPOT.answer.band.calibration.clusters number
roles[].results.meanTPOT.answer.band.calibration.coverage number
roles[].results.meanTPOT.answer.band.calibration.figures number
roles[].results.meanTPOT.answer.band.calibration.heldOutCoverage number
roles[].results.meanTPOT.answer.band.calibration.logQuantile number
roles[].results.meanTPOT.answer.band.calibration.statistic string
roles[].results.meanTPOT.answer.band.calibration.wide boolean
roles[].results.meanTPOT.answer.band.hi number
roles[].results.meanTPOT.answer.band.lo number
roles[].results.meanTPOT.answer.basis object
roles[].results.meanTPOT.answer.basis.batchBeyondFit object
roles[].results.meanTPOT.answer.basis.batchBeyondFit.fitted number
roles[].results.meanTPOT.answer.basis.batchBeyondFit.priced number
roles[].results.meanTPOT.answer.basis.batchBeyondFit.ranks number
roles[].results.meanTPOT.answer.basis.boundBy array
roles[].results.meanTPOT.answer.basis.boundBy[] string
roles[].results.meanTPOT.answer.basis.fill number
roles[].results.meanTPOT.answer.basis.floor number
roles[].results.meanTPOT.answer.basis.kneeRate number
roles[].results.meanTPOT.answer.basis.loopGain object
roles[].results.meanTPOT.answer.basis.loopGain.gain number
roles[].results.meanTPOT.answer.basis.loopGain.kneeGain number
roles[].results.meanTPOT.answer.basis.loopGain.move number
roles[].results.meanTPOT.answer.basis.loopGain.saturates boolean
roles[].results.meanTPOT.answer.basis.prefillOnlyRate number
roles[].results.meanTPOT.answer.basis.tier string
roles[].results.meanTPOT.answer.basis.uncapped number
roles[].results.meanTPOT.answer.flags array
roles[].results.meanTPOT.answer.flags[] string
roles[].results.meanTPOT.answer.kappa number
roles[].results.meanTPOT.answer.saturation object
roles[].results.meanTPOT.answer.saturation.events array
roles[].results.meanTPOT.answer.saturation.events[] object
roles[].results.meanTPOT.answer.saturation.events[].events number
roles[].results.meanTPOT.answer.saturation.events[].resource string
roles[].results.meanTPOT.answer.sensitivity object
roles[].results.meanTPOT.answer.sensitivity.hi number
roles[].results.meanTPOT.answer.sensitivity.lo number
roles[].results.meanTPOT.answer.sensitivity.refused string
roles[].results.meanTPOT.answer.unit string
roles[].results.meanTPOT.answer.validation object
roles[].results.meanTPOT.answer.validation.errorHi number
roles[].results.meanTPOT.answer.validation.errorLo number
roles[].results.meanTPOT.answer.validation.holdout boolean
roles[].results.meanTPOT.answer.validation.label string
roles[].results.meanTPOT.answer.validation.levels number
roles[].results.meanTPOT.answer.validation.outside string
roles[].results.meanTPOT.answer.validation.readings number
roles[].results.meanTPOT.answer.validation.shape string
roles[].results.meanTPOT.answer.validation.source string
roles[].results.meanTPOT.answer.validation.spread string
roles[].results.meanTPOT.answer.validation.validated boolean
roles[].results.meanTPOT.answer.value number
roles[].results.meanTPOT.refused object
roles[].results.meanTPOT.refused.assumedTermDecides boolean
roles[].results.meanTPOT.refused.detail string
roles[].results.meanTPOT.refused.flags array
roles[].results.meanTPOT.refused.flags[] string
roles[].results.meanTPOT.refused.reason string
roles[].results.operatingRate object
roles[].results.operatingRate.answer object
roles[].results.operatingRate.answer.band object
roles[].results.operatingRate.answer.band.blocks number
roles[].results.operatingRate.answer.band.calibration object
roles[].results.operatingRate.answer.band.calibration.calibration string
roles[].results.operatingRate.answer.band.calibration.cell string
roles[].results.operatingRate.answer.band.calibration.clusters number
roles[].results.operatingRate.answer.band.calibration.coverage number
roles[].results.operatingRate.answer.band.calibration.figures number
roles[].results.operatingRate.answer.band.calibration.heldOutCoverage number
roles[].results.operatingRate.answer.band.calibration.logQuantile number
roles[].results.operatingRate.answer.band.calibration.statistic string
roles[].results.operatingRate.answer.band.calibration.wide boolean
roles[].results.operatingRate.answer.band.hi number
roles[].results.operatingRate.answer.band.lo number
roles[].results.operatingRate.answer.basis object
roles[].results.operatingRate.answer.basis.batchBeyondFit object
roles[].results.operatingRate.answer.basis.batchBeyondFit.fitted number
roles[].results.operatingRate.answer.basis.batchBeyondFit.priced number
roles[].results.operatingRate.answer.basis.batchBeyondFit.ranks number
roles[].results.operatingRate.answer.basis.boundBy array
roles[].results.operatingRate.answer.basis.boundBy[] string
roles[].results.operatingRate.answer.basis.fill number
roles[].results.operatingRate.answer.basis.floor number
roles[].results.operatingRate.answer.basis.kneeRate number
roles[].results.operatingRate.answer.basis.loopGain object
roles[].results.operatingRate.answer.basis.loopGain.gain number
roles[].results.operatingRate.answer.basis.loopGain.kneeGain number
roles[].results.operatingRate.answer.basis.loopGain.move number
roles[].results.operatingRate.answer.basis.loopGain.saturates boolean
roles[].results.operatingRate.answer.basis.prefillOnlyRate number
roles[].results.operatingRate.answer.basis.tier string
roles[].results.operatingRate.answer.basis.uncapped number
roles[].results.operatingRate.answer.flags array
roles[].results.operatingRate.answer.flags[] string
roles[].results.operatingRate.answer.kappa number
roles[].results.operatingRate.answer.saturation object
roles[].results.operatingRate.answer.saturation.events array
roles[].results.operatingRate.answer.saturation.events[] object
roles[].results.operatingRate.answer.saturation.events[].events number
roles[].results.operatingRate.answer.saturation.events[].resource string
roles[].results.operatingRate.answer.sensitivity object
roles[].results.operatingRate.answer.sensitivity.hi number
roles[].results.operatingRate.answer.sensitivity.lo number
roles[].results.operatingRate.answer.sensitivity.refused string
roles[].results.operatingRate.answer.unit string
roles[].results.operatingRate.answer.validation object
roles[].results.operatingRate.answer.validation.errorHi number
roles[].results.operatingRate.answer.validation.errorLo number
roles[].results.operatingRate.answer.validation.holdout boolean
roles[].results.operatingRate.answer.validation.label string
roles[].results.operatingRate.answer.validation.levels number
roles[].results.operatingRate.answer.validation.outside string
roles[].results.operatingRate.answer.validation.readings number
roles[].results.operatingRate.answer.validation.shape string
roles[].results.operatingRate.answer.validation.source string
roles[].results.operatingRate.answer.validation.spread string
roles[].results.operatingRate.answer.validation.validated boolean
roles[].results.operatingRate.answer.value number
roles[].results.operatingRate.refused object
roles[].results.operatingRate.refused.assumedTermDecides boolean
roles[].results.operatingRate.refused.detail string
roles[].results.operatingRate.refused.flags array
roles[].results.operatingRate.refused.flags[] string
roles[].results.operatingRate.refused.reason string
roles[].results.percentileTPOT object
roles[].results.percentileTPOT.answer object
roles[].results.percentileTPOT.answer.band object
roles[].results.percentileTPOT.answer.band.blocks number
roles[].results.percentileTPOT.answer.band.calibration object
roles[].results.percentileTPOT.answer.band.calibration.calibration string
roles[].results.percentileTPOT.answer.band.calibration.cell string
roles[].results.percentileTPOT.answer.band.calibration.clusters number
roles[].results.percentileTPOT.answer.band.calibration.coverage number
roles[].results.percentileTPOT.answer.band.calibration.figures number
roles[].results.percentileTPOT.answer.band.calibration.heldOutCoverage number
roles[].results.percentileTPOT.answer.band.calibration.logQuantile number
roles[].results.percentileTPOT.answer.band.calibration.statistic string
roles[].results.percentileTPOT.answer.band.calibration.wide boolean
roles[].results.percentileTPOT.answer.band.hi number
roles[].results.percentileTPOT.answer.band.lo number
roles[].results.percentileTPOT.answer.basis object
roles[].results.percentileTPOT.answer.basis.batchBeyondFit object
roles[].results.percentileTPOT.answer.basis.batchBeyondFit.fitted number
roles[].results.percentileTPOT.answer.basis.batchBeyondFit.priced number
roles[].results.percentileTPOT.answer.basis.batchBeyondFit.ranks number
roles[].results.percentileTPOT.answer.basis.boundBy array
roles[].results.percentileTPOT.answer.basis.boundBy[] string
roles[].results.percentileTPOT.answer.basis.fill number
roles[].results.percentileTPOT.answer.basis.floor number
roles[].results.percentileTPOT.answer.basis.kneeRate number
roles[].results.percentileTPOT.answer.basis.loopGain object
roles[].results.percentileTPOT.answer.basis.loopGain.gain number
roles[].results.percentileTPOT.answer.basis.loopGain.kneeGain number
roles[].results.percentileTPOT.answer.basis.loopGain.move number
roles[].results.percentileTPOT.answer.basis.loopGain.saturates boolean
roles[].results.percentileTPOT.answer.basis.prefillOnlyRate number
roles[].results.percentileTPOT.answer.basis.tier string
roles[].results.percentileTPOT.answer.basis.uncapped number
roles[].results.percentileTPOT.answer.flags array
roles[].results.percentileTPOT.answer.flags[] string
roles[].results.percentileTPOT.answer.kappa number
roles[].results.percentileTPOT.answer.saturation object
roles[].results.percentileTPOT.answer.saturation.events array
roles[].results.percentileTPOT.answer.saturation.events[] object
roles[].results.percentileTPOT.answer.saturation.events[].events number
roles[].results.percentileTPOT.answer.saturation.events[].resource string
roles[].results.percentileTPOT.answer.sensitivity object
roles[].results.percentileTPOT.answer.sensitivity.hi number
roles[].results.percentileTPOT.answer.sensitivity.lo number
roles[].results.percentileTPOT.answer.sensitivity.refused string
roles[].results.percentileTPOT.answer.unit string
roles[].results.percentileTPOT.answer.validation object
roles[].results.percentileTPOT.answer.validation.errorHi number
roles[].results.percentileTPOT.answer.validation.errorLo number
roles[].results.percentileTPOT.answer.validation.holdout boolean
roles[].results.percentileTPOT.answer.validation.label string
roles[].results.percentileTPOT.answer.validation.levels number
roles[].results.percentileTPOT.answer.validation.outside string
roles[].results.percentileTPOT.answer.validation.readings number
roles[].results.percentileTPOT.answer.validation.shape string
roles[].results.percentileTPOT.answer.validation.source string
roles[].results.percentileTPOT.answer.validation.spread string
roles[].results.percentileTPOT.answer.validation.validated boolean
roles[].results.percentileTPOT.answer.value number
roles[].results.percentileTPOT.refused object
roles[].results.percentileTPOT.refused.assumedTermDecides boolean
roles[].results.percentileTPOT.refused.detail string
roles[].results.percentileTPOT.refused.flags array
roles[].results.percentileTPOT.refused.flags[] string
roles[].results.percentileTPOT.refused.reason string
roles[].results.rate object
roles[].results.rate.answer object
roles[].results.rate.answer.band object
roles[].results.rate.answer.band.blocks number
roles[].results.rate.answer.band.calibration object
roles[].results.rate.answer.band.calibration.calibration string
roles[].results.rate.answer.band.calibration.cell string
roles[].results.rate.answer.band.calibration.clusters number
roles[].results.rate.answer.band.calibration.coverage number
roles[].results.rate.answer.band.calibration.figures number
roles[].results.rate.answer.band.calibration.heldOutCoverage number
roles[].results.rate.answer.band.calibration.logQuantile number
roles[].results.rate.answer.band.calibration.statistic string
roles[].results.rate.answer.band.calibration.wide boolean
roles[].results.rate.answer.band.hi number
roles[].results.rate.answer.band.lo number
roles[].results.rate.answer.basis object
roles[].results.rate.answer.basis.batchBeyondFit object
roles[].results.rate.answer.basis.batchBeyondFit.fitted number
roles[].results.rate.answer.basis.batchBeyondFit.priced number
roles[].results.rate.answer.basis.batchBeyondFit.ranks number
roles[].results.rate.answer.basis.boundBy array
roles[].results.rate.answer.basis.boundBy[] string
roles[].results.rate.answer.basis.fill number
roles[].results.rate.answer.basis.floor number
roles[].results.rate.answer.basis.kneeRate number
roles[].results.rate.answer.basis.loopGain object
roles[].results.rate.answer.basis.loopGain.gain number
roles[].results.rate.answer.basis.loopGain.kneeGain number
roles[].results.rate.answer.basis.loopGain.move number
roles[].results.rate.answer.basis.loopGain.saturates boolean
roles[].results.rate.answer.basis.prefillOnlyRate number
roles[].results.rate.answer.basis.tier string
roles[].results.rate.answer.basis.uncapped number
roles[].results.rate.answer.flags array
roles[].results.rate.answer.flags[] string
roles[].results.rate.answer.kappa number
roles[].results.rate.answer.saturation object
roles[].results.rate.answer.saturation.events array
roles[].results.rate.answer.saturation.events[] object
roles[].results.rate.answer.saturation.events[].events number
roles[].results.rate.answer.saturation.events[].resource string
roles[].results.rate.answer.sensitivity object
roles[].results.rate.answer.sensitivity.hi number
roles[].results.rate.answer.sensitivity.lo number
roles[].results.rate.answer.sensitivity.refused string
roles[].results.rate.answer.unit string
roles[].results.rate.answer.validation object
roles[].results.rate.answer.validation.errorHi number
roles[].results.rate.answer.validation.errorLo number
roles[].results.rate.answer.validation.holdout boolean
roles[].results.rate.answer.validation.label string
roles[].results.rate.answer.validation.levels number
roles[].results.rate.answer.validation.outside string
roles[].results.rate.answer.validation.readings number
roles[].results.rate.answer.validation.shape string
roles[].results.rate.answer.validation.source string
roles[].results.rate.answer.validation.spread string
roles[].results.rate.answer.validation.validated boolean
roles[].results.rate.answer.value number
roles[].results.rate.refused object
roles[].results.rate.refused.assumedTermDecides boolean
roles[].results.rate.refused.detail string
roles[].results.rate.refused.flags array
roles[].results.rate.refused.flags[] string
roles[].results.rate.refused.reason string
roles[].results.ttft object
roles[].results.ttft.answer object
roles[].results.ttft.answer.band object
roles[].results.ttft.answer.band.blocks number
roles[].results.ttft.answer.band.calibration object
roles[].results.ttft.answer.band.calibration.calibration string
roles[].results.ttft.answer.band.calibration.cell string
roles[].results.ttft.answer.band.calibration.clusters number
roles[].results.ttft.answer.band.calibration.coverage number
roles[].results.ttft.answer.band.calibration.figures number
roles[].results.ttft.answer.band.calibration.heldOutCoverage number
roles[].results.ttft.answer.band.calibration.logQuantile number
roles[].results.ttft.answer.band.calibration.statistic string
roles[].results.ttft.answer.band.calibration.wide boolean
roles[].results.ttft.answer.band.hi number
roles[].results.ttft.answer.band.lo number
roles[].results.ttft.answer.basis object
roles[].results.ttft.answer.basis.batchBeyondFit object
roles[].results.ttft.answer.basis.batchBeyondFit.fitted number
roles[].results.ttft.answer.basis.batchBeyondFit.priced number
roles[].results.ttft.answer.basis.batchBeyondFit.ranks number
roles[].results.ttft.answer.basis.boundBy array
roles[].results.ttft.answer.basis.boundBy[] string
roles[].results.ttft.answer.basis.fill number
roles[].results.ttft.answer.basis.floor number
roles[].results.ttft.answer.basis.kneeRate number
roles[].results.ttft.answer.basis.loopGain object
roles[].results.ttft.answer.basis.loopGain.gain number
roles[].results.ttft.answer.basis.loopGain.kneeGain number
roles[].results.ttft.answer.basis.loopGain.move number
roles[].results.ttft.answer.basis.loopGain.saturates boolean
roles[].results.ttft.answer.basis.prefillOnlyRate number
roles[].results.ttft.answer.basis.tier string
roles[].results.ttft.answer.basis.uncapped number
roles[].results.ttft.answer.flags array
roles[].results.ttft.answer.flags[] string
roles[].results.ttft.answer.nonStreamed object
roles[].results.ttft.answer.nonStreamed.e2e object
roles[].results.ttft.answer.nonStreamed.e2e.met boolean
roles[].results.ttft.answer.nonStreamed.e2e.statistic string
roles[].results.ttft.answer.nonStreamed.e2e.target number
roles[].results.ttft.answer.nonStreamed.e2e.value number
roles[].results.ttft.answer.nonStreamed.generation number
roles[].results.ttft.answer.nonStreamed.mean number
roles[].results.ttft.answer.nonStreamed.measured number
roles[].results.ttft.answer.nonStreamed.outputTokens number
roles[].results.ttft.answer.nonStreamed.p50 number
roles[].results.ttft.answer.nonStreamed.p90 number
roles[].results.ttft.answer.nonStreamed.p95 number
roles[].results.ttft.answer.nonStreamed.refused string
roles[].results.ttft.answer.nonStreamed.share number
roles[].results.ttft.answer.nonStreamed.source string
roles[].results.ttft.answer.parts object
roles[].results.ttft.answer.parts.burstWait number
roles[].results.ttft.answer.parts.decodeEngine number
roles[].results.ttft.answer.parts.decodeKnee number
roles[].results.ttft.answer.parts.decodeShare number
roles[].results.ttft.answer.parts.decodeWait number
roles[].results.ttft.answer.parts.decodeWaitProbability number
roles[].results.ttft.answer.parts.engineWait number
roles[].results.ttft.answer.parts.firstStep number
roles[].results.ttft.answer.parts.independent number
roles[].results.ttft.answer.parts.kvPullUtilization number
roles[].results.ttft.answer.parts.kvPullWait number
roles[].results.ttft.answer.parts.onsets object
roles[].results.ttft.answer.parts.onsets.decode number
roles[].results.ttft.answer.parts.onsets.prefill number
roles[].results.ttft.answer.parts.ownPrefill number
roles[].results.ttft.answer.parts.pooled number
roles[].results.ttft.answer.parts.prefillKnee number
roles[].results.ttft.answer.parts.prefillUtilization number
roles[].results.ttft.answer.parts.routerHop number
roles[].results.ttft.answer.parts.routerWait number
roles[].results.ttft.answer.parts.tierLoad number
roles[].results.ttft.answer.parts.vpMarginApplied number
roles[].results.ttft.answer.parts.waitOffset number
roles[].results.ttft.answer.parts.waitScale number
roles[].results.ttft.answer.sensitivity object
roles[].results.ttft.answer.sensitivity.hi number
roles[].results.ttft.answer.sensitivity.lo number
roles[].results.ttft.answer.sensitivity.refused string
roles[].results.ttft.answer.unit string
roles[].results.ttft.answer.validation object
roles[].results.ttft.answer.validation.errorHi number
roles[].results.ttft.answer.validation.errorLo number
roles[].results.ttft.answer.validation.holdout boolean
roles[].results.ttft.answer.validation.label string
roles[].results.ttft.answer.validation.levels number
roles[].results.ttft.answer.validation.outside string
roles[].results.ttft.answer.validation.readings number
roles[].results.ttft.answer.validation.shape string
roles[].results.ttft.answer.validation.source string
roles[].results.ttft.answer.validation.spread string
roles[].results.ttft.answer.validation.validated boolean
roles[].results.ttft.answer.value number
roles[].results.ttft.refused object
roles[].results.ttft.refused.assumedTermDecides boolean
roles[].results.ttft.refused.detail string
roles[].results.ttft.refused.flags array
roles[].results.ttft.refused.flags[] string
roles[].results.ttft.refused.reason string
roles[].role string
roles[].ttft object
roles[].ttft.arrivalCV2 number
roles[].ttft.arrivalsSource string
roles[].ttft.assumed array
roles[].ttft.assumed[] string
roles[].ttft.decodeBaseSeconds number
roles[].ttft.decodeFromITLSeconds number
roles[].ttft.decodeHeldPromptTokens number
roles[].ttft.decodePerStep number
roles[].ttft.decodePerTokenSeconds number
roles[].ttft.decodeSide string
roles[].ttft.decodeStepCount number
roles[].ttft.decodeTTFTCalmAt string
roles[].ttft.decodeTTFTCalmCycle number
roles[].ttft.decodeTTFTPromptTokens number
roles[].ttft.decodeTTFTSeconds number
roles[].ttft.decodeTermRefused string
roles[].ttft.decodeTermSource string
roles[].ttft.decodeVariant string
roles[].ttft.fallbackLaw object
roles[].ttft.fallbackLaw.held boolean
roles[].ttft.fallbackLaw.heldBecause string
roles[].ttft.fallbackLaw.minutes number
roles[].ttft.fallbackLaw.refused string
roles[].ttft.fallbackLaw.s0Clamped boolean
roles[].ttft.fallbackLaw.shortOf number
roles[].ttft.fallbackLaw.singlePrompt boolean
roles[].ttft.fixedLatencyLearned number
roles[].ttft.fixedLatencySeconds number
roles[].ttft.fixedLatencySource string
roles[].ttft.flowControl string
roles[].ttft.hitAtCount object
roles[].ttft.hitAtCount.count number
roles[].ttft.hitAtCount.fitCount number
roles[].ttft.hitAtCount.fitHit number
roles[].ttft.hitAtCount.fitPromptTokens number
roles[].ttft.hitAtCount.hi number
roles[].ttft.hitAtCount.hit number
roles[].ttft.hitAtCount.lo number
roles[].ttft.hitAtCount.promptTokens number
roles[].ttft.hitAtCount.rule string
roles[].ttft.imbalance number
roles[].ttft.imbalanceCurveExcess number
roles[].ttft.imbalanceCurveFloor number
roles[].ttft.imbalanceCurveMinutes number
roles[].ttft.imbalanceSource string
roles[].ttft.percentile number
roles[].ttft.prefillEngine object
roles[].ttft.prefillEngine.attention string
roles[].ttft.prefillEngine.blockSize number
roles[].ttft.prefillEngine.blockSizeSource string
roles[].ttft.prefillEngine.engine string
roles[].ttft.prefillEngine.gpuMemoryUtilization number
roles[].ttft.prefillEngine.gpuMemoryUtilizationSource string
roles[].ttft.prefillEngine.modelConfigSource string
roles[].ttft.prefillEngine.moe string
roles[].ttft.prefillEngine.stepBudget number
roles[].ttft.prefillEngine.stepBudgetBinding object
roles[].ttft.prefillEngine.stepBudgetBinding.boundTokens number
roles[].ttft.prefillEngine.stepBudgetBinding.class string
roles[].ttft.prefillEngine.stepBudgetBinding.nearTokens number
roles[].ttft.prefillEngine.stepBudgetBinding.overShare number
roles[].ttft.prefillEngine.stepBudgetBinding.promptBoundTokens number
roles[].ttft.prefillEngine.stepBudgetBinding.promptOverShare number
roles[].ttft.prefillEngine.stepBudgetBinding.prompts number
roles[].ttft.prefillEngine.stepBudgetBinding.reason string
roles[].ttft.prefillEngine.stepBudgetBinding.scheduledShare number
roles[].ttft.prefillEngine.stepBudgetBinding.scheduledTokens number
roles[].ttft.prefillEngine.stepBudgetBinding.share number
roles[].ttft.prefillEngine.stepBudgetBinding.topOpen boolean
roles[].ttft.prefillEngine.stepBudgetBinding.topTokens number
roles[].ttft.prefillEngine.stepBudgetSource string
roles[].ttft.prefillEngine.vllmVersion string
roles[].ttft.prefillEngine.vllmVersionFrom string
roles[].ttft.promptCV number
roles[].ttft.promptCVRead number
roles[].ttft.promptCVSource string
roles[].ttft.promptFromCycle number
roles[].ttft.promptHitRate number
roles[].ttft.promptSource string
roles[].ttft.promptToCycle number
roles[].ttft.promptTokens number
roles[].ttft.rate number
roles[].ttft.rateSource string
roles[].ttft.replicas number
roles[].ttft.replicasFrom string
roles[].ttft.routerHopBaseSeconds number
roles[].ttft.routerHopHeldPromptTokens number
roles[].ttft.routerHopLearnedBaseSeconds number
roles[].ttft.routerHopPerTokenSeconds number
roles[].ttft.routerHopRefused string
roles[].ttft.routerHopSource string
roles[].ttft.routerPolicy object
roles[].ttft.routerPolicy.cacheAware string
roles[].ttft.routerPolicy.cacheReason string
roles[].ttft.routerPolicy.candidates number
roles[].ttft.routerPolicy.cycles number
roles[].ttft.routerPolicy.endpoints number
roles[].ttft.routerPolicy.halvesFalling number
roles[].ttft.routerPolicy.hitCycles number
roles[].ttft.routerPolicy.hitMinutes number
roles[].ttft.routerPolicy.hitReason string
roles[].ttft.routerPolicy.inFlightCV number
roles[].ttft.routerPolicy.kept number
roles[].ttft.routerPolicy.keptFallSE number
roles[].ttft.routerPolicy.keptHeavy number
roles[].ttft.routerPolicy.keptLight number
roles[].ttft.routerPolicy.loadAware string
roles[].ttft.routerPolicy.loadAwareByHit string
roles[].ttft.routerPolicy.loadAwareBySpread string
roles[].ttft.routerPolicy.loadHeavy number
roles[].ttft.routerPolicy.loadLight number
roles[].ttft.routerPolicy.placementCV number
roles[].ttft.routerPolicy.policy string
roles[].ttft.routerPolicy.producer string
roles[].ttft.routerPolicy.spreadBalancing number
roles[].ttft.routerPolicy.spreadCycles number
roles[].ttft.routerPolicy.spreadEven number
roles[].ttft.routerPolicy.spreadReason string
roles[].ttft.targetSeconds number
roles[].ttft.tierLoad object
roles[].ttft.tierLoad.fixedLatencyHolds boolean
roles[].ttft.tierLoad.measuredSeconds number
roles[].ttft.tierLoad.outerShare number
roles[].ttft.tierLoad.seconds number
roles[].ttft.tierLoad.shares map
roles[].ttft.tierLoad.transfers array
roles[].ttft.tierLoad.transfers[] object
roles[].ttft.tierLoad.transfers[].bytesPerSecond number
roles[].ttft.tierLoad.transfers[].bytesPerToken number
roles[].ttft.tierLoad.transfers[].kind string
roles[].ttft.tierLoad.transfers[].secondsPerToken number
roles[].ttft.transferSecondsPerToken number
roles[].ttft.transferSource string
roles[].ttft.vp number
roles[].ttft.vpLearned number
roles[].ttft.vpOrigin string
roles[].ttft.vpPromptHitRate number
roles[].ttft.vpPromptTokens number
roles[].ttft.vpSource string
roles[].ttft.vpWholePromptTokens number
roles[].ttft.wholePromptTokens number
roles[].variant string
schemaVersion number
selfCheck object
selfCheck.checks array
selfCheck.checks[] object
selfCheck.checks[].detail string
selfCheck.checks[].name string
selfCheck.checks[].passed boolean
selfCheck.covered object
selfCheck.covered.fleets array
selfCheck.covered.fleets[] object
selfCheck.covered.fleets[].decode number
selfCheck.covered.fleets[].prefill number
selfCheck.covered.rateHi number
selfCheck.covered.rateLo number
selfCheck.folds array
selfCheck.folds[] object
selfCheck.folds[].fitTo string
selfCheck.folds[].judged number
selfCheck.folds[].testFrom string
selfCheck.folds[].testTo string
selfCheck.issueUrl string
selfCheck.line string
selfCheck.seconds number
selfCheck.stated array
selfCheck.stated[] string
selfCheck.status string
selfCheck.tpot object
selfCheck.tpot.bias number
selfCheck.tpot.judged number
selfCheck.tpot.levels number
selfCheck.tpot.low number
selfCheck.tpot.minRatio number
selfCheck.tpot.nearKnee object
selfCheck.tpot.nearKnee.steps number
selfCheck.tpot.nearKnee.worst number
selfCheck.tpot.nearKneeUnsettled number
selfCheck.tpot.overloaded number
selfCheck.tpot.p90SameBucket number
selfCheck.tpot.p90Unresolvable number
selfCheck.tpot.pastKnee object
selfCheck.tpot.pastKnee.hi number
selfCheck.tpot.pastKnee.lo number
selfCheck.tpot.refused map
selfCheck.tpot.servedPastKnee number
selfCheck.tpot.statistic string
selfCheck.tpot.steps number
selfCheck.tpot.upperBound number
selfCheck.tpot.vpLowerBound number
selfCheck.tpot.vpLowerBoundUnder number
selfCheck.tpot.within number
selfCheck.tpot.withinBound number
selfCheck.trust string
selfCheck.ttft object
selfCheck.ttft.bias number
selfCheck.ttft.judged number
selfCheck.ttft.levels number
selfCheck.ttft.low number
selfCheck.ttft.minRatio number
selfCheck.ttft.nearKnee object
selfCheck.ttft.nearKnee.steps number
selfCheck.ttft.nearKnee.worst number
selfCheck.ttft.nearKneeUnsettled number
selfCheck.ttft.overloaded number
selfCheck.ttft.p90SameBucket number
selfCheck.ttft.p90Unresolvable number
selfCheck.ttft.pastKnee object
selfCheck.ttft.pastKnee.hi number
selfCheck.ttft.pastKnee.lo number
selfCheck.ttft.refused map
selfCheck.ttft.servedPastKnee number
selfCheck.ttft.statistic string
selfCheck.ttft.steps number
selfCheck.ttft.upperBound number
selfCheck.ttft.vpLowerBound number
selfCheck.ttft.vpLowerBoundUnder number
selfCheck.ttft.within number
selfCheck.ttft.withinBound number
selfCheck.untrusted array
selfCheck.untrusted[] string
selfCheck.why string
selfCheck.withoutStated array
selfCheck.withoutStated[] string
source object
source.firstAt string
source.firstCycle number
source.lastAt string
source.lastCycle number
source.model string
source.namespace string
source.recording string
source.totalCycles number
source.window object
source.window.from string
source.window.prometheus string
source.window.roles string
source.window.stepSeconds number
source.window.to string
```
<!-- capacity-planner-json-schema-v3: end -->

## See also

- [End-to-end TTFT](slo-capacity-planner-ttft.md): the TTFT model, flow control,
  percentiles and the staircase.
- [SLO tiers](slo-tiers.md): TPOT pricing, the router's TTFT, phase 2.
- [One learner lifecycle](analyzer-learner.md): the switch and golden rules, and
  the recorder.
- [Traffic shape shifts](shape-shift-treatment.md) and
  [a per-token economy](per-token-economy.md): the shape and units.
