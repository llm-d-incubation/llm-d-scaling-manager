# A shared knee: the lowest of every resource's limit

**Status:** proposed; nothing built. Part of the controller and capacity
planner convergence ([predicted latency in the controller](predicted-latency-in-controller.md),
rule #169: one model, two callers). The pieces it reuses are built: the
planner's decode and prefill knees (`internal/signals/whatif`), the
saturation analyzer's k1, k2, mu and step-budget cap
(`internal/engines/analyzers/saturation`), the tier-load price
(`whatif.TierLoad`, `slo-ttft-tier-load`) and the KV transfer queries
(`internal/collector/registration/kv_transfers.go`).

## The task

Give the controller and the planner **one knee** for each role: the request
rate at which one replica saturates. The knee is the **lowest** of the limits
set by each resource a replica spends. The saturation analyzer learns each
limit from its own series. The planner's day plan, its sizing and its panel,
and the controller's composite all read the same figure and the same "bound
by" name.

Today the two callers see different resources:

| Resource | Planner today | Controller today |
| --- | --- | --- |
| Compute and latency | decode knee from the ITL line (`whatif.KneeRate`), prefill knee from `V_P` (`whatif.PrefillKnee`) | mu, measured or derived from the ITL line; the prefill throughput bound |
| KV memory on the GPU | the band top, `Band.Hi x CapacityTokens` (`BoundBandTop`) | k1 = `kvCacheThreshold x` the KV capacity, k2 measured at saturation, `min(k1, k2)` |
| KV storage tier (CPU offload, peer tier) | the load time per cached token, inside TTFT only | nothing |
| KV transfer bandwidth (P to D, tier to GPU) | the load time per token, inside TTFT only | nothing |
| Batch and step budget | the batch cap, held to the step budget (`planner-cap-at-step-budget`, on) | the batch cap; the step budget only with `mu-at-step-budget`, off |

So a fleet whose CPU tier runs out, or whose transfer link fills, is priced
past its real knee by both. And the two callers can name different resources
for the same fleet.

## The rule

For a role `r` at the current mix:

```
knee_r = min over resources x of knee_r,x
bound_by_r = the x (or the x's, on a tie) that gave the minimum
```

- Every `knee_r,x` is in **requests per second per replica** at the current
  mix (prompt and output lengths, prefix hit). The planner's knees are already
  in that unit. Each resource converts its own unit (tokens, sequences, bytes a
  second) through the mix, as the sections below say.
- Each `knee_r,x` carries a **source**: `measured` (a saturation point was
  seen), `stated` (the engine's own configuration fixes it), `derived` (a
  model of the other learners), or `lower-bound` (never saturated; at least
  the most it carried). It also carries a band.
- **Units.** Each limit is computed per engine rank (per pod for a link) and
  multiplied by the ranks a row runs, as the analyzer does today
  (`cycle.engineRanks`). Each data-parallel rank has its own KV cache and
  scheduler, so the KV and batch limits add over ranks. MoE ranks run their
  forward passes together, so the compute limit is the slowest rank's step,
  which the ITL line already measures. Uneven load over ranks is the hot-rank
  hold's job (`hot_rank_hold.go`), not a smaller limit. Where each rank is its
  own pod, each row is one rank and nothing is multiplied.
- **A missing series drops the resource.** A resource with no capacity
  reading (no connector, SGLang, an older vLLM, a Forbidden query) is left out
  of the minimum and shown as "not seen". It is never a zero limit.
- **A lower bound is never the minimum on its own.** It is reported, and the
  planner marks its knee "at least" (the existing `PastLowerBoundKnee` refusal
  and the lower knee). It becomes `bound_by` only when it is lower than every
  measured, stated or derived limit, and then the knee keeps the flag.
- **A lower bound read while unsaturated never floors the controller.** A
  window max over unsaturated readings equals the most a replica ever carried.
  Flooring on it gives `N / headroom` replicas at every new high, so the fleet
  would ratchet up for a resource that never saturated. The controller's floor
  uses measured, stated and derived limits only. The prefill throughput bound
  (row 7) is different: it is read only while a replica queues, and it floors
  the controller today.
- **Band and ties.** The knee's band is the lowest low and the lowest high of
  the limits. `bound_by` is the limit that gave the minimum, with exact ties
  listed as `Basis.BoundBy` lists them today. Where another limit's band
  overlaps the winner's, the panel shows it as the runner-up; it is not added
  to `bound_by`.
- **The minimum is optimistic where resources interact.** A transfer or
  tier-load wait lengthens residence, and a longer residence lowers the KV
  limit. Each limit is computed with the measured residence, which carries the
  other resources' waits. What is left of the interaction is inside the band.
- **The controller uses it as a floor, not a count.** Latency (the slo
  analyzer) sets the count. Saturation's need, `ceil(demand rate / (headroom x
  knee_r))`, is a floor on it. Headroom stays the burst allowance; no new
  parameter. Uneven routing is not a factor here: the analyzer already prices
  each replica and charges each queue where it stands (`imbalance_test.go`),
  and the max-to-mean ratios (`internal/signals/balance`) stay diagnostics, as
  that package says. The planner assumes even routing, as it does today. The
  composite already takes the largest need
  ([composite analyzer](composite-analyzer.md), step 1), so a floor needs no
  new combining rule. On scale-down the floor stops the fleet before any
  resource passes its knee.
- **The planner uses it as its knee.** `Basis.KneeRate`, the operating-point
  cap (`headroom x` the lower knee), the `Saturated` refusal and the panel's
  knee marker all read `knee_r`. `Basis.BoundBy` names the resource.

## Which resource a saturation event names

A saturation event (a queue standing at a replica: the k2 write and, with it,
measured mu) is **one** reading of the whole replica, not of one resource. The
symptom that came with it names the resource:

| Symptom in the same window | `bound_by` |
| --- | --- |
| `running` at the step cap | batch and step budget |
| a capacity wait with `running` under the cap, and KV at `kvCacheThreshold` or preemptions | GPU KV |
| `num_requests_kv_fetch_by_stage{stage="in_progress"}` standing while the bytes a second stop rising | KV transfer, or the tier when the load is a tier load |
| a router-held queue (EPP flow control) | none: the existing `prefill flow-control onset` or `decode flow-control onset` caps the fleet rate, as `RateForTTFT` does today |
| none of these | compute and latency |

How vLLM counts these (v0.32.0 and v0.34.0, `vllm/v1/core/sched/scheduler.py`,
`make_stats` and the waiting loop):

- `reason="capacity"` is every request waiting for scheduling capacity: a
  free slot, token budget or KV blocks. On its own it does not name GPU KV,
  so the step cap is checked first. Preemptions are KV only.
- `reason="deferred"` is every request the scheduler skipped this step: a KV
  load in progress, a structured-output grammar still compiling, a LoRA over
  `max_loras`, a streaming input. Every async load passes through it, so it
  names nothing on its own.
- `waiting_to_start` and `completed_waiting` wait on this replica (a free
  slot or KV blocks), not on the link. The collector already reads
  `completed_waiting` as a local queue (`LandedQueueLength`). Only
  `in_progress` is the link. The stage series exists only on a KV consumer.
  From v0.34.0, `--max-num-inflight-kv-loads` is a stated cap on loads in
  flight; where it is set, loads stand at it before the link fills.

Without this, one event would be two "measured" limits under two names. The
router case matters because EPP flow control that queues before the engine
does keeps every engine limit a lower bound for ever.

## What is new, and why each piece is needed

The rule is to reuse what exists ([analyzer-learner](analyzer-learner.md)
inventory, [shared evidence](shared-evidence-per-consumer-estimates.md)).
What this proposal adds:

| New | Why an existing one does not do it |
| --- | --- |
| Three `whatif.Bound` values: `kv tier`, `kv transfer`, `kv at saturation` (a measured k2) | `Bound` is the existing vocabulary for "what set a rate". These are values of it, not a new type. The step budget keeps `batch cap`: `StepBudgetCap` already holds the cap to it, and the refusal detail names the flag |
| A `whatif` function that takes the per-resource limits and returns the minimum with its `Basis` | Today the minimum is written twice, once in `Decode.full()` and once in `computeReplicaCapacity`. One function is what makes the two callers agree |
| A tier mode of `prefill.FitHitModel` | The hit model is already Che's horizon over a reuse-gap law for the GPU cache. A second cache level is the same law with the tier's blocks. No new learner |
| A transfer-capacity window, kept beside the prefill throughput bound (`LowerBounds` in the snapshot) | It reuses row 7's fold and persistence: a window that only rises, held in the unit read (bytes a second, as row 7 holds tokens) and converted when read. Unlike row 7 it reads every serving row, not only queuing ones, so it is the "unsaturated" lower bound above and never floors the controller. It takes row 7's held-confidence form (`prefill_bound_held.go`), because a plain max picks the noise |
| One info query, `vllm:kv_offload_config_info`, read into `capacity.EngineParams` | It is the only series that states the tier's size in tokens and bytes. The planner's capture lists it already (`whatifsource/optional.go`); the controller's collector does not read it. `cache_config_info` is read the same way today |
| A `bound_by` label on `llmsm_service_rate_per_replica` | The family is already the per-replica saturated rate. Still one series per variant; when `bound_by` changes, the old series is deleted as it is today when `source` changes (`serviceRatePublished`). The per-resource limits go to the log line and the planner panel, not to new series |

Nothing else is new: no package, no learner, no metric family.

## The resources

### 1. Compute and latency

- **Unit.** Decode: `N_d x c / residence(ITL(k_full))`, the planner's knee
  formula. Prefill: the computed-token throughput `V_P` over the computed
  tokens per request.
- **Demand series.** Request rate, the computed-token rate
  (`vllm:request_prefill_kv_computed_tokens`), running requests, ITL.
- **Capacity.** The ITL line (saturation row 1, slo row 13, the controller's
  online per-token line `itl_per_token.go`), mu measured at saturation (row 5)
  or derived from the line (row 6), and `V_P` with its sources.
- **Learned or bounded.** Measured where a replica saturated (mu's `P1-obs`
  write), derived from the line otherwise, with the line's band.
- **Persistence.** The ITL B, its stash and held slope, and the mu window are
  already in the snapshot. The planner's v2 fits are not yet
  ([predicted latency in the controller](predicted-latency-in-controller.md),
  "Not built").
- **Change.** None to the models. The controller reads the planner's
  `whatif.KneeRate` and `PrefillKnee` with its live inputs, as the slo
  analyzer already does for TTFT and TPOT.

### 2. KV memory on the GPU

- **Unit.** Tokens a rank holds: k1 from the stated size. That is converted
  to a rate by the residence time, `slots = k / KV per request` and `rate =
  slots / residence`, the same conversion `Decode.full()` makes for the band
  top. "KV per request" is the occupancy averaged over the residence (the
  prompt plus about half the output on decode), over the mix, not the final
  length. On the prefill side the residence includes the wait for decode to
  pull the blocks.
- **Models whose state is not linear in context.** For hybrid (Mamba) and
  sliding-window models, `num_gpu_blocks x block_size` is wrong; vLLM's
  `kv_cache_size_tokens` is per engine rank and counts every KV group, and
  the collector already reads it. Part of a sequence's state does not grow
  with its length, so the slots also have a ceiling: `cache_config_info`
  states `kv_cache_max_concurrency`, per rank at `max_model_len`, which is the
  floor of that ceiling for shorter requests (`vllm/config/cache.py`,
  v0.34.0).
- **Demand series.** `vllm:kv_cache_usage_perc` times the stated size,
  `vllm:num_requests_running`, `vllm:num_requests_waiting_by_reason{reason="capacity"}`,
  `vllm:num_preemptions_total`.
- **Capacity series.** `vllm:cache_config_info` (`kv_cache_size_tokens`,
  `num_gpu_blocks`): stated and exact. k2 (row 3) is the occupancy at which a
  queue stood, whatever caused it; it names GPU KV only when the event shows
  the KV symptom (see "Which resource a saturation event names"). A borrowed
  k2 is a lower bound (row 4).
- **Learned or bounded.** `stated` for the physical size, `measured` for k2
  where a queue stood with the GPU KV symptom, otherwise k1.
- **Persistence.** k2 and the borrowed k2 are in the snapshot, keyed by output
  bucket.
- **Change.** The planner reads k2 where one is measured (#169 items 1 and 3,
  as a mode of the k2 learner behind a saturation switch). Elsewhere it keeps
  the band top. That way a fleet that saturated before is priced at the fill
  where it saturated, not at the top of the fit range.

### 3. KV storage tier

A full tier has no knee of its own. When the tier is too small, its hit rate
falls, the computed tokens per request rise, and **the prefill knee falls**.
So this resource enters through the hit rate in the prefill limit:

```
knee_prefill,tier = V_P / computed tokens per request at hit(tier, rate, N)
```

- **Unit.** Tokens the tier holds a pod. Its effect is reported as a request
  rate, through the prefill compute.
- **Demand series.** `vllm:prompt_tokens_cached_by_source` (host, disk, p2p),
  `vllm:prompt_tokens_by_source`, `vllm:kv_offload_tiering_chunk_hits` and
  `_queries` by tier, the store rate `vllm:kv_offload_total_bytes{transfer_type="GPU_to_CPU"}`,
  the reuse gaps `vllm:kv_block_reuse_gap_seconds`, and the eviction idle
  time `vllm:kv_block_idle_before_evict_seconds` (sampled, off by default).
  LMCache's own series where it is the connector: the names
  `whatifsource/optional.go` lists already, both the in-process `lmcache:`
  and the server's `lmcache_mp_` names, which changed between LMCache
  releases.
- **Capacity series.** `vllm:kv_offload_config_info` (`cpu_kv_cache_size_tokens`,
  `cpu_kv_cache_size_bytes`, per tier): stated. Where only the flags are
  known, `EngineParams.KVOffloadingSize`.
- **Learned or bounded.** The tier's horizon is `T_tier = tier bytes / store
  bytes a second`: how long a block stays before it is overwritten. The hit
  model's tier mode reads the tier hit as `F(T_tier)` over the same reuse-gap
  law the GPU mode fits. A **measured** point is a hit that falls as the store
  rate rises at a steady mix. Without one, the hit at the plan's rate is
  `derived`, and the band is the model's band.
- **Persistence.** The hit model's fit, with the shared evidence
  ([shared evidence](shared-evidence-per-consumer-estimates.md)).
- **Why it matters.** On the production days below, the CPU tier served 9 to
  22% of prompt tokens while prefill computed only 2 to 4%. If the tier's
  share were computed instead, prefill compute would grow 3 to 10 times. That
  makes the tier the largest lever on the prefill knee that neither caller
  sees today.

### 4. KV transfer bandwidth

- **Unit.** Bytes a second, a pod, by transfer kind (`domain.KVTransferRate`:
  NIXL, offload load, tier read). It is converted through bytes per token and
  the tokens each request moves: `knee_x = bandwidth / (bytes per token x
  tokens moved per request)`.
- **Bytes per token.** The counters are the source (`TierTransfer.BytesPerToken`,
  bytes moved over the tokens of the tier). The prior is the engine's own
  figure (`cpu_kv_cache_size_bytes / cpu_kv_cache_size_tokens`, or the GPU
  pool's bytes over `kv_cache_size_tokens`). The model-config formula
  (`capacity.ModelConfig`: layers x KV heads x head dimension x 2 x dtype
  bytes, or layers x (`kv_lora_rank` + rope dimension) x dtype bytes for MLA)
  is only the fallback: it misses a sparse-attention indexer cache, fp8 scales
  and draft-model layers, which the engine's figure includes. On the
  production days the counters read 1.02 to 1.05 of the engine's figure for
  tier loads, but 0.66 to 1.03 of it for P to D pulls.
- **Demand series.** `vllm:nixl_bytes_transferred_sum`, `vllm:nixl_xfer_time_seconds_*`,
  `vllm:kv_offload_load_*`, `vllm:kv_offload_total_*`, `vllm:kv_offload_tiering_read_*`;
  the tokens moved come from `prompt_tokens_by_source{source="external_kv_transfer"}`
  and the tier sources.
- **Capacity.** No vLLM series states a link's bandwidth (node and DCGM
  series can, see "Data and metrics"). The capacity is learned:
  - **measured**: loads in flight (`kv_fetch_by_stage{stage="in_progress"}`)
    standing while the bytes a second stop rising. Fetches waiting to start
    and the deferred count do not name the link (see "Which resource a
    saturation event names"). The steady-mix test is the analyzer's existing
    admission (row 3), not a new one. Where `--max-num-inflight-kv-loads` is
    set, loads standing at it are that stated cap, not the link.
  - **lower bound** otherwise: the most bytes a second a pod carried, in the
    transfer-capacity window ("What is new"). Its band is one-sided: at least that much. It is
    kept in process from each cycle's reading, never a `max_over_time` query.
  - Do not read NIXL's transfer seconds a second as a utilization. Handles
    overlap, and it reached 4 to 6 seconds a second on the production days.
    The offload load's seconds a second do behave as a busy share (0.25 to
    0.46 at the busiest pod-minute).
- **Effect on TTFT.** Already priced by `whatif.TierLoad`
  (`SecondsPerRequest`, `WaitPerRequest`) under `slo-ttft-tier-load`. The knee
  adds the rate limit. The two read the same counters.
- **Persistence.** The window max in `LowerBounds`, keyed like the prefill
  bound, cleared by an args change or a forget.

### 5. Batch and step budget

- **Unit.** Sequences an engine rank runs a step:
  `whatif.StepBudgetCap(max_num_seqs, max_num_batched_tokens, k)`, then the
  decode knee formula at those slots. For prefill, `max_num_batched_tokens`
  is a ceiling on the computed tokens a step.
- **Demand series.** `vllm:num_requests_running`, `vllm:iteration_tokens_total`,
  `vllm:num_requests_waiting_by_reason{reason="capacity"}`.
- **Capacity.** Stated by the flags (`EngineParams`) and exact. There is
  nothing to learn. The check is that `running` plateaus at the cap.
- **Persistence.** None needed. It comes from the engine's arguments.
- **Change.** The controller's `mu-at-step-budget` follows the validated
  switch rule: run the lab check below, then turn it on. The planner already
  has it on.
- **Caution.** On the production days the prefill `iteration_tokens` mean per
  minute went past its stated 8192-token budget (p99 two to four times it).
  The cause is in vLLM (v0.27.1 to v0.34.0, `vllm/v1/metrics/loggers.py` and
  `stats.py`): a sample is the computed prompt tokens (cached ones excluded)
  plus the generated tokens, and a request's whole computed prompt is added
  on the step its prefill finishes. A chunked long prompt lands as one large
  sample, so the series is not budget fill on any engine with chunked
  prefill. The plateau of `running` is the only check.

## How it reaches each caller

| Caller | Reads | Shows |
| --- | --- | --- |
| Planner day plan (`whatifapi/dayplan.go`) | `knee_r` per bucket | a bucket past the knee is refused under the existing term `decodeKnee`, or the prefill knee. Its `DayRefusal.Detail` names `bound_by` |
| Planner sizing (`replicas-to-slo`, at-replicas) | the operating-point cap from `knee_r` | `Basis.BoundBy` with the new values |
| Planner panel | `markers.decodeKnee`, `markers.prefillKnee` | the knee marker labelled with its resource, "at least" for a lower bound, and the runner-up ("bound by GPU KV at 3.1 req/s; next: compute at 3.4"); a resource without data shows "not seen" |
| Controller composite | saturation's need `ceil(rate / (headroom x knee_r))` | `llmsm_service_rate_per_replica{bound_by}`; a floor that raises the count logs all five limits and the winner in one line |

The operator sets nothing new. Each resource arrives behind its own switch, so
a wrong limit is turned off without a release.

The controller and the planner call the same function with the same learned
state, so a recording replayed through `learnreplay` gives the same `knee_r`
and `bound_by` as the live cycle. That is the parity test, the same one
[predicted latency in the controller](predicted-latency-in-controller.md)
uses.

## What the production days show

These are four production days of a large MoE model served P/D, with a CPU
tier and a peer tier on prefill. No resource came close to saturation:

| Resource | Closest approach |
| --- | --- |
| GPU KV, decode | fill p99 0.25 to 0.50, max 0.48 to 0.79; no capacity wait, no preemption |
| GPU KV, prefill | fill p99 0.37 to 0.44; at or above 0.95 in at most 3 per million samples |
| Batch, decode | running at most 31% of `max_num_seqs`; step tokens 3 to 6% of the budget |
| Batch, prefill | at its `max_num_seqs` in 0.4 to 1% of samples |
| CPU tier | chunk hit 0.88 to 0.96 a day (p05 a minute 0.55 to 0.85); the tier holds 2.6 to 3.8 hours of writes |
| Tier to GPU loads | busy share median 0.01 to 0.04, p99 0.09 to 0.19, max 0.25 to 0.36 a pod |
| NIXL, P to D | mean transfer 11 to 13 ms against a decode TTFT of 0.41 to 0.53 s (2.5 to 2.7%); no failed transfers |

On the same fleet, during the inventory, two aggregated models with small
caches did saturate their GPU KV: pod p99 fill 0.94 to 0.995, a capacity wait
in 9 to 16% of minutes, and preemptions over the day. So passive production
data can measure k2 for some models, but not the tier, the transfer or the
step budget. Those need lab runs.

## Data and metrics

**No new metric is required.** The engine already states every capacity but a
link's. Node and GPU exporter series help only with the link and with
warnings, so they are used when present and never required.

| Data | What it adds | Where it comes from | Verdict |
| --- | --- | --- | --- |
| KV pool on the GPU | the stated KV limit, exact | `vllm:cache_config_info` (`num_gpu_blocks`, `block_size`, `gpu_memory_utilization`, `cache_dtype`) and the engine flags | required; read today |
| GPU memory total and used | nothing to the knee: the pool is allocated up front, so used is about `gpu_memory_utilization` x total. Only a planner what-if ("KV at a higher `gpu_memory_utilization`") | DCGM `DCGM_FI_DEV_FB_USED`, `_FREE`; per GPU, joined to the pod by the exporter's pod labels | skip for the knee; use when present in the what-if |
| Host memory and the pod's limit | not a knee: a check that the CPU tier's bytes plus pinned buffers fit under the container limit, or the pod is killed. Caps a "bigger tier" what-if | the tier's bytes from `kv_offload_config_info`; kube-state-metrics `kube_pod_container_resource_limits{resource="memory"}`; cAdvisor `container_memory_working_set_bytes` | use when present: a panel warning |
| CPU limit and throttling | explains a worse ITL line; already inside the compute limit | kube-state-metrics CPU limit; cAdvisor `container_cpu_cfs_throttled_periods_total` | use when present: a flag on the compute limit's band |
| PCIe bytes and link speed | the tier load's link use and capacity, turning its lower bound into a stated limit | DCGM `DCGM_FI_PROF_PCIE_TX_BYTES`, `_RX_BYTES` (profiling fields, not on every install), `DCGM_FI_DEV_PCIE_LINK_GEN`, `_WIDTH` | use when present |
| NVLink bytes | tensor and expert parallel traffic, inside the compute limit | DCGM `DCGM_FI_PROF_NVLINK_TX_BYTES`, `_RX_BYTES` | skip |
| RDMA and NIC bytes and speed | the P to D link's capacity, and its use by every pod on the node (the shared-link question) | node_exporter infiniband and netclass collectors (`node_network_speed_bytes`), joined to the pod by `kube_pod_info{node}` | use when present, per node |
| Loads in flight | the measured saturation signal for transfer and tier loads | `vllm:num_requests_kv_fetch_by_stage{stage="in_progress"}` (v0.32.0 and later, KV consumers only), read by widening the stage of the query that reads `completed_waiting` today | use when present |
| Disk or remote tier throughput | a disk or remote tier's limit | node_exporter `node_disk_*`; LMCache's or the store's own series | skip until a fleet uses one |

Known holes on the production days:

- No series states a link's capacity. Without the node or DCGM rows the
  transfer limit stays a lower bound.
- The peer tier's read time is listed but empty: bytes, no busy share. Its
  limit is a lower bound; worth raising upstream.
- NIXL transfer seconds overlap across handles (up to 5.7 seconds a second a
  pod), so they are not a utilization. Use the loads in flight and the time
  per transfer.
- No LMCache series under any name, so the tier is vLLM's own offload.
- The NIXL series on prefill are zero: decode pulls, so only decode counts.

Query cost: the tier and transfer queries run only for variants whose
arguments name a connector or an offload (step 5 below). Histograms (reuse
gap, idle before evict) are read only where the hit model needs them.

## Validation

Each resource needs a run that saturates it, and a control run where it is
far from saturation:

| Resource | Saturating run | Control |
| --- | --- | --- |
| Compute and latency | existing goldens `ttft-saturated`, `ttft-staircase-*` (prefill); `ols-sweep`, `throughput-sweep` (decode) | the production days: `knee_r` and `bound_by` must not change |
| GPU KV | `ols-sweep`, `throughput-sweep` (1024 decode blocks), `pd-restart`; production aggregated models | the production P/D days |
| Step budget | **new**: a small model with a drafter (`k` of 1 to 3) and a step budget under `max_num_seqs x (1 + k)`, concurrency staircase; `running` must plateau at `ceil(budget / (1 + k))` | the same model at the default budget, where nothing must move |
| CPU tier | **new**: OffloadingConnector with a small tier (2 to 4 times the GPU KV), multi-turn prompts with a working set about 10 times the tier, a rate staircase. The tier hit must fall. Fit at one rate and pod count, predict at another | the same run with a tier larger than the working set |
| KV transfer | **new**: P/D, long prompts (32k to 128k), a rate staircase, with the transport held to one slow path (for example UCX over TCP) so the link saturates first. Bytes a second must plateau while the time per byte rises. Tier loads: the tier run above, read for the load busy share reaching 1 | the same with the fast transport |

Two rules from the existing protocol apply:

- **A negative control for each resource.** Every new limit must leave the
  four production days' knees unchanged, bit for bit, with the same
  `bound_by`. On the commit before the change, the saturating run must show
  today's knee past the measured one, and the failing figure goes in the PR.
- **Lower bounds stay honest.** On every run where a resource did not
  saturate, its lower bound must sit at or under the rate where the
  saturating run saw it saturate. A control run at a rising rate that never
  saturates must not move the controller's floor (no ratchet).

## Order of work

1. **The minimum, with today's resources.** The `whatif` function that takes
   the limits and returns `knee_r`, its `Basis` and `bound_by`. Use it in
   `Decode.full()` and `computeReplicaCapacity` with only compute, KV and
   batch cap. Goldens and planner answers stay byte-identical.
2. **Step budget.** Run the lab check, then turn `mu-at-step-budget` on in
   the controller. It is the cheapest piece: built in both, stated, nothing
   to learn.
3. **GPU KV.** The planner reads measured k2 (#169 items 1 and 3), behind a
   saturation switch. Evidence: the existing goldens and the production
   aggregated models.
4. **CPU tier.** The tier info query, the tier mode of `FitHitModel`, the
   hit's effect on the prefill knee, and the tier lab run. This is the
   largest lever on the production days.
5. **KV transfer.** Bytes per token from the counters with the config as
   prior, the capacity window, and the transfer lab run. The tier and
   transfer queries move from record-only to scaling cycles only for
   variants whose arguments name a connector or an offload
   (`EngineParams.KVConnector`, `KVOffloadingSize`), so other fleets pay
   nothing.
6. **Exposure.** The `bound_by` label, the panel marker, and
   the day plan's refusal detail.

Each step is its own PR, with a switch where it moves a figure, and the
recordings it needs listed in its description.

## Open questions

- **Which mix the knee is read at.** The planner reads it per bucket and the
  controller per cycle. The tier and transfer limits move with the prompt
  length more than the others do, so a bucket's own mix may be needed where
  the controller uses one window.
- **A link shared by pods.** A NIC or PCIe switch shared by several GPUs
  saturates for all of them together. The per-pod window cannot see that.
  It needs the node, which the collector does not read today (the node rows
  in "Data and metrics").
- **Uneven routing in the planner.** The planner assumes even routing. If a
  production day shows the hottest replica past its knee while the mean is
  not, the planner may need the spread; the controller does not, since it
  prices each replica.
- **The peer tier.** Its hit (0.46 to 0.55 a day) depends on other pods'
  tiers, so its horizon is the fleet's, not the pod's. The tier mode may need
  the pod count as an input, as the GPU hit model already has.
