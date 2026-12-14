# Capacity planner: troubleshooting

Every refusal and error the [capacity planner](README.md) gives, with its fix.
Find the message you see; the sections follow the order you meet them.

## Starting the server

| You see | Fix |
| --- | --- |
| Serve exits: "serve needs --prometheus, --recordings or both" | Give a source: a recordings directory, a Prometheus, or both. |
| Serve exits: "--from: serve reads the window each request names" (or `--to`) | Drop `--from` and `--to`. The page's **Source**, or the request's `source`, names the window. |
| Serve exits: `--recordings` is not a directory | Give a directory that holds the recordings (`run.jsonl.gz`), not a file. |
| Serve exits: an address that is not loopback needs `--auth=kubernetes` | Keep `--listen 127.0.0.1:8080` and [tunnel to it](install-options.md#run-it-for-others), or set up [Kubernetes authentication](api.md#kubernetes-authentication). In a container whose port is published to `127.0.0.1` only, the image's default command already sets `--listen-all-in-container`. |
| Serve exits: `--listen-all-in-container` refused | It is refused in a Kubernetes Pod, with `--auth=kubernetes`, and with any address but `0.0.0.0:PORT`, `[::]:PORT` or `:PORT`. In a Pod use `--auth=kubernetes` with TLS. |
| Serve exits: `--auth=kubernetes` needs TLS | Give `--tls-cert-file` and `--tls-key-file`. |
| Serve exits: `--plan-budget` out of range | Give 0 (the default, 5m) up to 9m. |
| Serve exits: `--prometheus` needs a namespace | Give `--namespace` or `--allowed-namespaces`. |
| Serve exits: "namespace "x": ..." | A namespace in `--namespace` or `--allowed-namespaces` is not a DNS-1123 label (lower case letters, digits and `-`, at most 63). Fix its spelling. |
| Serve exits: "--namespace x is not among --allowed-namespaces" | Add it to `--allowed-namespaces`, or drop `--namespace`. |

## The page

| You see | Fix |
| --- | --- |
| "This server reads no source" | The recordings directory is empty, or holds no recording (with the image, the directory you mounted at `/recordings`). Put a `run.jsonl.gz` from [Record a window](../record-for-capacity-planner/), or [the sample](README.md#get-the-planner), in it and reload the page. |
| "the model has 2 decode variants (a, b)" | The page prices one P/D fleet. Open **Source**, type one name in **Decode variant** (or **Prefill variant**), and press **Load**. If it adds that all were recorded as serving both roles, the recording has no roles: record again with `--role-of`, or with a role label such as `llm-d.ai/role` on the Pods. |
| Live Planned is lower than the planner's Needed, and misses the SLO | `serve` ran with `--policy` and Planned is the controller's at that policy, which sizes by utilization, not latency. The red dot gives the planner's price at Planned. Without `--policy`, Planned is the planner's, sized to your SLO, and the controller is the dashed line `our controller, default policy ...`, off by default. |
| Refused figures everywhere | A term was not learned. See [Refused figures](#refused-figures). |
| "Pricing..." for several seconds | A new replica count, statistic or view prices whole curves; a rate move is fast. A size takes about 20 to 45 s. |
| A scenario, link or import is refused | It names a recording or namespace this server does not read, or fails the page's checks; the status line gives the reason. Start the server on the same source. |
| The **Bucket edges** box is marked red | Give 1 to 8 edges, smallest first, each at most 1024k. The reason is under the box. |
| A bucket line is dimmed and dotted (`EdgeBeyondContext`) | Its edge plus the output length passes the engines' `--max-model-len`. Lower the edge, or read the line as a request the engine would refuse. |
| Nothing flagged past the context window, but you expect it | The source does not know the window (`maxModelLen` refused under **Inputs**). Pass the engine arguments (`--engine-args`, and `--prefill-engine-args` for a P/D fleet) when you record or serve, or check your edges by hand. |

## Refused figures

A refused figure has a reason instead of a number. The page shows it on hover
and under **Inputs**; the API puts it in `refused`.

| Reason | What it means | Fix |
| --- | --- | --- |
| `NoPrefillCapacity` | No prefill capacity V_P: the prefill Pods never queued for compute long enough to learn it (deferred requests, such as those waiting for a cached prefix to load, do not count). SGLang always lands here; it exports no computed-token series. | Record a busier window, or assume V_P (**Assume a term**, API `assume.vp`). On a fleet that never queues prefill, `--prefill-vp-plateau` (API `prefillVPPlateau`) reads V_P from the occupancy plateau instead: experimental, flagged `VPFromPlateau`, OUTSIDE VALIDATED REGION ([the page](page-and-commands.md#when-a-term-is-refused)). |
| `NoFixedLatency` | No fixed latency a: it is learned from low-load minutes at more than one prompt length. | Record a window with quiet minutes and mixed prompts, or assume a (`assume.a`). |
| `NoFixedLatency` with detail `P1 refused a: NoPromptSpread` or `TooFewLowLoadMinutes` | The quiet minutes did not span enough prompt lengths, or were too few, to tell the fixed cost a from the per-token cost. | As for `NoFixedLatency`. |
| `NoImbalance` | More than one prefill Pod and no f, the busiest Pod's share of the work. f = 1 is never assumed silently. | Record a window in which every prefill Pod carried load. |
| `NoLine` | No inter-token latency line to price TPOT from. | Record a window in which decode's KV-cache use spans 0.30 or more between 0.15 and 0.80 full. If the recording has later cycles, answer at one where the line is learned (`--cycle N`, the page's **Cycle** box); the refusal offers this only when one exists ([what the line needs](metrics.md#what-your-prometheus-must-keep)). |
| `PinnedDefaultB` | The decode line rests on a 6 ms default for its intercept B, the per-token latency with the cache empty. No engine measured it: no window spread the decode Pods' KV fill enough for a full fit. Common on real P/D windows. The controller takes B from the Pods' low-load readings where it has them; the planner does not unless asked, so it can refuse a cycle whose controller line was priced. `--assume-itl-b floor` reads the latest low-load readings in the recording, of any age. | Add `--assume-itl-b floor` (API `assume.itlBFromFloor: true`) to take B from what the decode Pods read at low KV fill, or a value: `--assume-itl-b 12ms` (API `assume.itlB: 0.012`; page **Assume a term**, ITL B in ms, which shows the floor's value: the page has no floor switch). Figures are flagged `AssumedITLB`. On a `held` or `borrowed` line it does nothing: pick a cycle where the line is `pinned-B` (`--cycle N`, the page's **Cycle** box). |
| `NoCapacity`, `NoBatchCap` | No KV capacity, or no batch cap, for the replica. | Make sure Prometheus keeps `vllm:cache_config_info`; pass the engine arguments (`--engine-args`, and `--prefill-engine-args` for a P/D fleet) or `--batch-cap` when you record or serve. |
| `KVBelowContext` | One decode engine rank's KV cache holds fewer tokens than its `--max-model-len`. vLLM does not start such an engine, so the recording is not of one that serves: a simulator, or a context window or a KV capacity read wrong. The detail names both figures. Models with sliding-window or hybrid layers, and a model whose config was not read, are not checked. | Record an engine that runs, or check the `--max-model-len` the engine arguments state against the KV cache the engine reports. |
| `NoTPOTHistogram` | A TPOT percentile asked with no ratio R_q of percentile to mean. | Type an assumed ratio (**TPOT percentile**, API `assume.tpotRatio`), or ask for the mean. |
| `TargetBelowFloor` | The target is under what any number of replicas reaches. | Raise the target. More replicas do not help. |
| `TargetWithinFloorError` (flag) | The TPOT target is under the lowest TPOT decode was measured to reach, by less than the ITL line's own error: the decode sized can run at that floor, and the target is not met as priced. See [A TPOT target under the lowest TPOT measured](#a-tpot-target-under-the-lowest-tpot-measured). | Raise the TPOT target to the floor. |
| `TargetNearFloor` | The TPOT target is above the decode line's floor by less than the line's own error against its readings. The fill that meets it cannot be read: a little error in the line would move the answer several times over. The controller refuses the same target and keeps its k1/k2 capacity (`boundBy=target-near-floor`). | Raise the TPOT target, or record a window where decode ran at more than one load. |
| `TargetNearFloor` on a TTFT target, flag `TTFTAtFloor` (day plan) | The TTFT target is at the prefill TTFT floor for this prompt: above the TTFT at no load, but under that floor when V_P and f are each 15% worse than learned. More prefill Pods barely move the rate that meets it, so no count is shown to. The detail gives the floor, its band, and the least target clear of the band; a day plan sizes prefill at that target and says so, instead of running to **Search up to**. The controller publishes `target-near-floor` and reads the target as missed. | Raise the TTFT target to the one in the detail, or shorten the prompt. More replicas do not help. |
| `DecodeTTFTUnderLoad` | Decode has no ITL line, so TTFT uses the decode engine's measured TTFT. That TTFT was measured while requests waited on decode capacity, so it is a queue, not a floor. | For a recording, answer at the cycle the message names: the **Cycle** box (API `source.cycle`). For a Prometheus window, end the window at the time the message names (API `source.to`). On the CLI these are `--cycle` and `--to`. |
| `Saturated` | The rate is at or past the lower knee. | Lower the rate, or add replicas of the role whose knee is lower. |
| `PastLowerBoundKnee` | The rate is at or past a prefill knee priced from a V_P that is only a lower bound (the prefill Pods queued for compute only at a light load), so the true knee may be higher. The planner gives no TTFT there and does not call it saturated: `at-replicas` marks the cell `LB` and judges no verdict on that knee (NOT JUDGED, the knee "at least" its rate). Past decode's knee it still reads `Saturated`. Below that knee the TTFT is priced from that lower bound and flagged `VPLowerBound`; it is no bound either way, as only its V_P terms read high: over its target it is marked `LV`, and the verdict is NOT JUDGED, not UNDER-PROVISIONED. In a backtest such a step is scored apart (`vpLowerBound`) unless it read more than 20% low, which is a miss; the score counts how many read under the measured figure, and the self-check fails the TTFT where more than half did. A V_P from the occupancy plateau that has not flattened (`--prefill-vp-plateau`, flagged `VPFromPlateau` too) is such a lower bound. | Record a window in which the prefill Pods queue under load, or assume V_P (**Assume a term**, API `assume.vp`). |
| `AboveDecodeOnset`, `FlowControlUnknown` | With router flow control on, the rate is at the decode gate's onset, or the onsets cannot be placed. | Lower the rate; record with the router's series ([metrics](metrics.md#router-epp)). |
| `WindowGapAtPeak` (at-replicas load, day-plan bucket) | A gap in the window at least 2 minutes long (the time between the cycles either side of it, less one cycle; any gap, not only the largest) borders its busiest stretch: a cycle either side of the gap lies in the busiest 2 minutes or is the busiest cycle (at-replicas), or in the busiest sized bucket (day-plan). The gap could hide minutes busier than any the window holds, so the load, or that bucket's need, could read low. at-replicas does not judge the observed load (`NOT JUDGED`, exit 3); day-plan answers that bucket anyway, its need a lower bound, flagged `AnsweredRefusal` and `RefusedWindowGapAtPeak`, and exits 0. | Capture the window again so that it holds the gap's minutes. Or, for at-replicas, state the load you plan for with `--load-seen` (API `loadSeen`), which is never refused; for a day plan from Prometheus, plan a window without the gap (`--from` and `--to`). A model parked at zero also leaves a gap, though nothing was lost there: state the load. |
| `ReplicaBoundReached` (size) | No fleet within **Search up to** serves the rate. | Raise **Search up to** (API `maxReplicas`, at most 64), lower the rate, or raise the target that binds. |
| `AggregatedTTFTNotPriced`, `DecodeOnlyFleet` (day plan, size: a fleet with no prefill role) | The aggregated TTFT model abstained (its detail says why: too short a window, no router TTFT, its own mean or p90 off on the fit window), the source gave no per-rank series, or the fleet is a decode variant alone. The pods are sized on TPOT and the knee alone: each need is at least (`needed.atLeast`), flagged `TTFTNotPriced`. | Record a longer window with the router's TTFT histogram and the pods' own series ([a fleet with no prefill role](api.md#a-fleet-with-no-prefill-role)), or ask no TTFT target (`--ttft none`). |
| `AggregatedTPOTNotPriced`, `AggregatedNothingPriced` (day plan, size: a fleet with no prefill role) | Neither the planner's decode line nor the aggregated TPOT line prices the TPOT; with no TTFT priced and no knee read either, nothing bounds the pods and nothing is sized. On a recording of synthetic or simulated pods the pods' own ITL, KV fill and running sequences are often not recorded. | As for `NoLine` and `PinnedDefaultB`; or record the pods' per-rank series, which the aggregated TPOT line is fitted on. |
| A refused term in a size | The search hit a refusal no replica count changes. | Fix that term as above, or raise the target. With **Size for the worst corner** ticked, untick it. |
| `NoPerRequestLengths` on the observed rate and bucket shares | Expected: the source carries no per-request lengths. | Nothing; the mix line uses the mean prompt and output. |
| `NotRecorded`, `UnreadableArgument` on `maxModelLen` | No `--max-model-len` in the recorded arguments, or one the planner cannot read. | Pass the engine arguments as the engine ran them. |

A TTFT flagged `TTFTFallback` is one the TTFT model refused, priced anyway
(`slo-ttft-fallback-band`, on in the planner): the flag beside it names the
refusal (`FallbackForNoPrefillCapacity`, `FallbackForNoFixedLatency`,
`FallbackForPastLowerBoundKnee`). V_P and a come from the prefill engines'
own timing of each request against the tokens it computed, which needs no
queue for compute and no quiet minute. Its estimate (`source`
`ttft-fallback`) carries a band of 1.57x either way, and a rate or a size is
read on the band's upper side. The band is provisional: on the one P/D fleet
it was calibrated on, the figure read 20-30% low, and a day held out fell
outside it. `FallbackAboveServed` widens the upper side where the rate asks
more of a Pod than any Pod served; `FallbackVPAtServedPeak`,
`FallbackSlopeUncertain` and `FallbackLawHeld` say the timing was weaker
than usual. To clear them, record a window where the prefill Pods queue for
compute and run quiet for a few minutes.

A TTFT flagged `DecodeQueueUnread` uses a decode TTFT the planner cannot check
for a queue: the engine does not report why requests wait (SGLang, or vLLM
before v0.20.0). If the floor is seconds where your clients see far less, it
was measured while decode was saturated. Answer at an earlier cycle or window.

A figure flagged `AssumedShape`, `AssumedTPOTRatio`, `AssumedITLB` or with an assumed term
stands, but rests on a value you typed. The **Flags** drawer says what clears
each flag. A TPOT percentile flagged `GlobalTPOTRatio` is priced at a fill the
source saw fewer than 5 windows at; record a window with more time at that load.

## Engine configurations the planner does not model

The decode model was checked on dense models, one data-parallel rank and
NIXL. Speculative decoding is priced through the measured ITL, and flagged
where its batch meets the step budget or the CUDA-graph ceiling. Where the recorded engine arguments say the
engine is outside that, every decode figure carries a flag naming what the
model cannot vouch for. The figure is still printed; read it as a guess on
that point.

| Flag | What it means | What to do |
| --- | --- | --- |
| `DecodeFallbackLine` | Decode's KV fill never spread far enough for a full ITL line (`NoLine` or `PinnedDefaultB` before). The planner priced decode anyway, on a line through the floor read below the band with the slope of its readings. Each decode figure carries an estimate with source `decode-fallback-line` and a band calibrated on recordings where the full line was known: by default its decode engine's model class's (a factor of about 1.4 either way on the planner's decode line), with `decode-fallback-band-class` off the single band of 2.57. The line reads high, so the counts lean toward more replicas. | Treat the counts as provisional. Record a window where decode ran at more than one load for a full fit. |
| `DecodeFallbackHeld` | Beside `DecodeFallbackLine`: the readings that drew the fallback line aged out of the window. A decode reading is taken only at a KV fill at or above the band's floor and is kept 30 minutes, so a stretch of short prompts, whose sequences hold a sliver of the cache, empties the window. The planner holds the last line the readings gave, as it holds the last prefill law, rather than fall to the class prior. The answer names the time the line was read. | Treat the counts as provisional, as for `DecodeFallbackLine`. A window in which decode ran at a fill at or above the band's floor reads a new line. |
| `DecodeClassPrior` | Decode had too few readings for even the fallback line: a fresh fleet, or one just started. The planner priced decode on its model class's prior, a line through the latest readings with the slope its class holds. The estimate's source is `decode-class-prior`, and its band says how far off it may be; on a class with few recordings it is marked wide. | Treat the counts as provisional. Let the fleet run at its load for a few minutes and ask again. |
| `MoEDataParallel` | A MoE model on vLLM with more than one data-parallel rank, with or without expert parallelism. The class comes from the model config, or, with no config, from `--enable-expert-parallel`. The ranks step together at the busiest rank's pace, but the fill priced is the mean over ranks, so the busiest rank can run out of KV first. | Leave headroom below the band's top. |
| `StepBudgetBindsBatch` | The batch priced, times 1 plus the speculative tokens, is more than the step budget (`--max-num-batched-tokens`). The engine runs fewer sequences than the knee assumes. Wide-EP engines with a batched all-to-all default to 256 tokens a step. | Raise the budget, or price at the budget's batch with `--batch-cap`. |
| `PastCUDAGraphCeiling` | The batch priced is past the largest CUDA graph the engine captures, or the engine runs without graphs (`--enforce-eager`, `-O0`, `cudagraph_mode` NONE, SGLang `--disable-cuda-graph`). Those steps run slower than the line. | Drop `--enforce-eager`; raise `--max-cudagraph-capture-size` (SGLang: `--cuda-graph-max-bs`); or lower `--batch-cap`. |
| `HybridAttention` | The model config reads sliding-window, chunked-local, linear or state-space layers (for example gpt-oss, Gemma 2 and 3, Llama 4, Qwen3-Next, Nemotron-H, Jamba). Never raised without a model config. KV per request and the ITL line are not those of full attention. | Treat the figure as a rough guess. |
| `MLAAttention` | The model config reads multi-head latent attention (for example Kimi K2 and Moonlight). Never raised without a model config. KV is small, so the batch cap or the step budget usually bounds the batch. The CLI's `flags:` line says which one. | Nothing. This flag is for information. |
| `HostBoundTPOTTail` | A TPOT percentile on an engine whose per-token latency with an empty cache is under 5 ms. The tail is host jitter and reads low. | Size on the mean TPOT. |
| `KVConnectorUnmodeled`, `KVOffload` | A KV connector other than NIXL, or KV offloading past GPU memory. The KV transfer was modeled on NIXL only, and only the GPU's KV is priced. | Treat the figure as a rough guess. |
| `SGLangNoMixedChunk` | An aggregated SGLang Pod without `--enable-mixed-chunk`. Each prefill step stalls every running sequence. | Add `--enable-mixed-chunk`. |
| `ExtensibleKVCache` | vLLM v0.34's extensible KV cache. The KV capacity read at start-up can grow later. | Record after the cache has grown, or turn it off. |
| `DefaultBatchCapBelowRelease` | The arguments set no `--max-num-seqs`, so the planner priced 256. This vLLM release runs 1024 on this accelerator, so the decode figures can ask for up to 4x too many replicas. | Set `--max-num-seqs` on the engine, or pass `--batch-cap`. |
| `BatchCapUnresolved` | The arguments set `--max-num-seqs`, but the planner could not read its value, so it priced the default (256). The engine may run fewer sequences, so the decode figures can ask for too few replicas. The controller does not price such a replica at the planner's fill; its decision line says `boundBy=batch-cap-unresolved`. | Pass `--batch-cap` with the engine's value, or set `--max-num-seqs` to a plain number. |
| `KVFewFullContexts` | One engine rank's KV cache holds at least one request at `--max-model-len` but fewer than two. vLLM starts it, and a second request of the full context preempts the first. | Give each rank more KV memory, or lower `--max-model-len` to the longest request you serve. |
| `BatchBeyondFit` | Not an engine setting, and only on the figures it applies to. At the figure's load a decode Pod (each engine rank, on a Pod of several data-parallel ranks) runs more sequences than the most the rows the ITL line was fitted on held (for a held line, the rows of the fit it was held from), at any prompt or output length. ITL also rises with the batch, which the line does not carry, so TPOT may read low and the decode knee high. The flags line says both batches: "the decode line was fitted on up to N sequences a pod; this load runs about M". | Record a window that runs this many sequences a Pod. |

## The planner and the controller disagree on TPOT

The planner reads the decode line below its fitted band, at the fill a replica
actually runs at; the controller keeps the band's bottom (0.15 by default) as
its floor. Two things follow:

- A TPOT target between the line's intercept and its value at the band's bottom
  gets a rate from the planner, but the controller marks it infeasible and
  scales the variant on saturation alone.
- With short requests whose batch cap binds below the band, the controller
  prices up to about 1.6x less capacity a replica than the planner, so it may
  run more replicas than the planner sized.

Both are expected. They apply only to a line fitted on the variant's own
readings, in a window whose replicas also ran below the band: a borrowed or
default line, or one with no readings below the band, is read at the band's
bottom by both. A figure read below the band carries `BelowFittedBand`.

The planner never reads the line under the lowest ITL its replicas showed below
the band, the floor. That floor stands for the number of requests a replica ran
when it was read, and for more. A figure the floor would hold up, at fewer
requests a replica than any of those readings, is held instead to the floor
extended down to its own count, and carries `ExtrapolatedBelowFloor`.

### "Past the measured range" on a decode figure

A decode priced on its class prior or the fallback line is never sized past the
most requests a replica ran in any one cycle, times the class's edge band. That
band is the narrowest of three: the class prior's band, the class's fallback
band, and the band of the line it is priced on. So the edge is the same on
either line. The controller holds its decode to the same edge only with its
`decode-class-prior` switch on, which is off by default. The edge is never below
the requests the busiest cycle ran, and never past them times the band. Ask for a rate past that,
and the page says the figure is past the measured range: the
TPOT is the line read past its data, within its band, and the rate itself is not
sized there. It is not saturation: nothing queues at that rate. The figure
carries `PastMeasuredSequences`. Record a window where decode ran more requests
a replica to move the edge.

### A TPOT target under the lowest TPOT measured

The lowest TPOT the planner measured decode at is the floor at the fewest
requests a replica its readings ran. No reading ran a replica faster, and
adding decode does not lower it according to the data.

| Target | What you get | Flag or reason |
| --- | --- | --- |
| At or above the floor | The rate that meets it, as usual. | none |
| Under the floor by no more than the ITL line's own error | The decode count that runs at the floor. The target and the floor cannot be told apart, so the count is not reported as meeting it. | `TargetWithinFloorError` |
| Under the floor by more than that error | Refused: target below the measured TPOT floor, not reachable by adding replicas. The day plan shows no count for the bucket and leaves it out of the peak. | `TargetBelowFloor` |
| A p90 or p95 target under the floor, but inside the histogram bucket the floor's percentile is read from | Refused, and said as "the TPOT percentile cannot be resolved this low with this histogram". The floor's percentile is read at that bucket's upper edge, so the target may be met, and the planner cannot tell. | `TargetBelowFloor`, flag `TPOTPercentileUnresolved` |

The day plan's summary lists those buckets before the need, by time
(`summary.unreachable` and `summary.unresolved`). It counts them apart from
"beyond the bound", and the need then holds "every sized bucket", not every
bucket. The GPU-hours needed leave them out.

Every surface says it in plain words: the day plan's bucket tooltip and
summary, the Live tab's replica and TPOT tooltips and its
planner-versus-controller line, and the main planner's TPOT panel. For
example: *The lowest TPOT this fleet has been measured at is 11.12 ms; adding
decode will not lower it according to the data. The 11.00 ms target is within
the measurement error of it, and not met as priced.*

On one live bucket with a floor of 11.12 ms and an error of 0.42 ms, every
target from 11.12 ms down to 10.70 ms needed 11 decode, and 10.69 ms and under
were refused. To meet a target under the floor, raise the target to the floor,
or record a window in which the decode replicas ran fewer requests each, so
the floor is measured lower.

The controller prices such a target the same way when
`SwitchDecodeAtPlannerFill` is on.

## API errors

| You see | Fix |
| --- | --- |
| `400` | The message names the field. Fix it; the [fields](api.md#the-scenario) list what each takes. |
| `401` | Send a bearer token (`Authorization: Bearer ...`); with a token for another audience, start the server with `--token-audiences`. |
| `403` "this server answers loopback names only" | The browser or a proxy named another host. Open `http://127.0.0.1:8080/`, or make the proxy keep the `Host` header. |
| `403` on a namespace | Add it to `--allowed-namespaces`, and with `--auth=kubernetes` grant the user `get` on `pods` there ([RBAC](api.md#kubernetes-authentication)). |
| `403` "may not get /whatif/..." | Grant `get` on the non-resource URL `/whatif/*` ([RBAC](api.md#kubernetes-authentication)). |
| `404` on an `inputsId` | The server no longer holds it, or restarted. Call `POST /v1/inputs` again. |
| `415` | Send `Content-Type: application/json`. |
| `503` with `Retry-After` | Busy: every plan slot is taken. Ask again after the delay. |
| `503` with `PlanBudgetExceeded` | The plan took longer than `--plan-budget` (default 5m) and was stopped. Since v0.14.1 a P/D decode line reads 30 minutes of readings, so a day plan of a long P/D recording takes about 3.5 times as long as in v0.14.0. For a plan, untick "Show if all traffic were bucket b" on the planner page or use fewer bucket edges. For a day plan, use a longer step. Or plan a shorter window, run `capacity-planner day-plan` instead (no budget), or restart the server with a larger `--plan-budget` (at most 9m). [Details](api.md#the-plan-budget). |
| `503` "the request ended before it was priced" | The client went away or timed out. Ask again. |
| `500` | A server error; the message, or with `--auth=kubernetes` the server's stderr, says what. |
| `504`, or the connection closes with no answer, while a long recording loads | A proxy in front of the planner gave up first: an OpenShift Route and oauth-proxy wait 30 s by default. Raise both to 31m ([Long recordings load slowly](in-cluster.md#long-recordings-load-slowly)). The planner itself lets a request run 30 minutes. |

## A recording is refused: engine rows do not stand for the fleet

You see "the engine rows do not stand for the fleet" (CLI exit 2, or a
`400` from the server). The planner reads a replica as its engine rows. It
refuses a recording where:

- the engine rows' request rate is more than 20% under the router's, over
  the cycles where the router's queue is empty (4 such cycles or more), or
- a role's engine rows are under three quarters of its serving replicas, in
  the median cycle.

Both happen on multi-Pod groups (LeaderWorkerSet, DisaggregatedSet) where
only one rank's engine is scraped. Every per-replica figure would read low.

Fix: scrape every rank's engine metrics (a PodMonitor or ServiceMonitor
that selects every Pod of the group, not only the leader), then record
again. Until then the planner cannot price this fleet.

The router's rate can also read high. If a coordinator sits in front of
the router (series named `llm_d_coordinator_*`), it sends each request to
the router once per phase, prefill then decode. Every router counter then
counts a request twice, whether one router runs both phases or each phase
has its own, and the engine rows read about 50% of the router's rate. The
planner reads the arrival rate from `llm_d_coordinator_request_total`
instead, which counts each request once. A recording or capture made
before the planner did this keeps the doubled rate: keep that series in
Prometheus and record the window again.

## The measured TTFT behind a coordinator

Symptom: the measured TTFT reads far under what clients see, or a day
plan's buckets carry `TTFTCombinedFromPhases` or `TTFTDecodePhaseOnly`.

Cause: a coordinator (series named `llm_d_coordinator_*`) makes two calls
for each request. The prefill phase is a non-streaming call for one token
that returns when the prompt is prefilled and its KV is ready. The decode
phase is the streamed call, and the router's TTFT for it starts only when
the prefill phase has ended. Without the coordinator's own
`llm_d_coordinator_request_ttft_seconds`, the router's TTFT misses the
whole prefill phase.

What the planner does:

- `TTFTCombinedFromPhases`: the TTFT is combined from the phases, as
  [Metrics](metrics.md) describes. The mean is exact up to the
  coordinator's own time; the percentiles take the two phases as
  independent.
- `TTFTDecodePhaseOnly`: one router serves both phases, so the prefill
  phase cannot be told apart, and the TTFT is the decode phase's alone. It
  reads low by the prefill phase.

Fix: run a coordinator that exports `llm_d_coordinator_request_ttft_seconds`,
and the planner reads it exactly. Until then, for the combined figure keep
`llm_d_epp_request_duration_seconds` and
`llm_d_coordinator_request_duration_seconds` in Prometheus. A recording
made before the planner combined the phases holds the decode phase alone:
record the window again.

## Recording a window

The [record guide](../record-for-capacity-planner/) commands exit `0` when
done, `2` for your input, `1` for a failed query, and `3` (answer commands
only) for a refused role.

| You see | Fix |
| --- | --- |
| Exit 2: no replica with a KV-cache series | The namespace or window is wrong, or Prometheus does not keep `vllm:kv_cache_usage_perc` (`sglang:token_usage`). Check both. |
| Exit 2: window too large | The window passes the load bounds. Shorten it, lengthen `--step`, or add `--force` knowing the load ([Load on Prometheus](../record-for-capacity-planner/README.md#load-on-prometheus)). |
| Exit 2: overlapping `--role-of` selectors | Two selectors pick the same Pod, or their name prefixes nest. Make them distinct. |
| Exit 1: `query.max-samples` | One query returned more samples than Prometheus allows. Shorten the window, lengthen the step, or capture off-peak from a copy. |
| Exit 1: the token is refused over http | A token is sent over https only. Forward to Prometheus' https port and pass `--ca-file` ([Prometheus with a token](../record-for-capacity-planner/README.md#prometheus-with-a-token)). |
| The capture stops: samples off the step grid | A query frontend (Thanos, Mimir) aligned the range query. Query Prometheus itself, or use the curl and jq path. |
| `flag:` or `caveat:` lines | Not errors: something the window could not show. Read them before the answers. |
| `vLLM release not recorded` on every engine line | The recording was made before v0.12.0, the first release that reads the vLLM release, so it cannot show which release ran, nor that a variant ran two. Record the window again with v0.12.0 or later: the capture names each variant's release and adds a `flag:` line when a variant ran more than one ([the engine's release](../record-for-capacity-planner/README.md#the-vllm-release)). |
| Curl path: `MISSING` or `FAILED` lines, `bad=1` | Fetch those chunks again before you pack. On "too many samples", lower `CHUNK`. |
| Curl path: `0` series for `vllm:kv_cache_usage_perc` | The namespace or window is wrong. |
| Curl path: `window.txt NOT written` | A Deployment or its engine container was not found. Fix `DECODE_DEPLOYMENT` or `ENGINE_CONTAINER` and rerun the step. |
| Curl path: "the line above is not expanded" | Edit `DECODE_ARGS` (and `PREFILL_ARGS`) in `planner-export/window.txt` to the flags the engine really ran with. |
| Loading: a `STOP:` line | `window.txt` is not what the describe step writes. Do not go on; ask for a fresh export. |
| Loading: the converter refuses the export | A failed query, a chunk one metric has and another lacks, native histograms, or no sample at all. Fetch the export again. |
