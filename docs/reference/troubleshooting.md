# Troubleshooting

From a symptom to a fix. Every command uses `$NS` for the namespace the
**controller** runs in (see [Verifying the install](operations.md#verifying-the-install)),
and `<ns>` for the model's namespace, which is the same for a namespace-scoped
install. Steps marked **(cluster admin)** need rights a namespace owner does not
have.

Most runbooks start from the controller's two per-cycle log lines
([cycle log](cycle-log.md)). Set this once:

```bash
LOGS="kubectl logs -n $NS -l app.kubernetes.io/name=scaling-manager --tail=-1"
```

## Symptom index

| symptom | first signal | likely causes | runbook |
| --- | --- | --- | --- |
| will not scale up | `scaling-decision` shows `tgt` equal to `curr` under load; `limitedBy` in it names a limiter that held it back; `llmsm_model_scaling_blocked{reason="no-composite-signal"}` (it blocks scaling only when `saturation` is not listed) | utilization below `scaleUpThreshold` by the controller's measure, at its own max, a limiter, unscraped pods, stale metrics, no listed analyzer able to size it | [will not scale up](#a-model-will-not-scale-up) |
| under rescale, a P/D model's other role drops to its last pod | `composite holds a role` in the controller log for the role that keeps its pods | that role is held against scale-down and holds more than the model's share of the contended budget: it keeps what it holds, and the model's other roles share what is left of its share, down to their last pod | expected while the hold lasts; it clears when the hold lifts. See [will not scale up](#a-model-will-not-scale-up), step 3, for why a role is held |
| one role (often prefill) never moves | `composite holds a role` in the controller log; no blocked reason is set | a policy without `saturation` whose analyzers do not size that role, or a listed analyzer inside its staleness grace | [will not scale up](#a-model-will-not-scale-up), step 3 under `no-composite-signal` |
| will not wake from zero | `LLMSMModelParkedWhileRequestsRefused`; `llmsm_model_scaling_blocked{reason=~"no-wake-signal\|wake-no-capacity\|wake-nominal-lent-out"}`; `llmsm_model_replicas == 0` with requests queued | EPP flow control off or EPP not restarted, the direct EPP scrape failing, InferencePool API group mismatch, a limiter with no room for the wake, a borrowing cooldown | [will not wake](#a-model-will-not-wake-from-zero) |
| will not park at zero | `llmsm_model_scaling_blocked{reason=~"variant-floor\|policy-forbids-zero\|activation-retention\|engine-unsupported"}`; `LLMSMModelWillNotScaleToZero` | a variant floor, a policy that forbids zero, a just-woken model, a model running both vLLM and SGLang, an idle counter that does not exist yet | [will not park](#a-model-will-not-park-at-zero) |
| flapping, or a scale-up that never lands | `LLMSMReplicaScalingThrashing` (it counts every cycle that is not `no-change`); `tgt` alternating in `scaling-decision`, or `tgt` steady above `curr` | utilization crossing a narrow band, short stabilization windows, utilization-share swings; or actuation stuck, Pods Pending, slow replica starts | [flapping](#a-model-is-flapping); [actuation stuck](#desired-is-not-current-actuation-stuck) |
| a lightly loaded model reads busy | `util` in `analyzer-result` far above what its load implies; `eppQueueSize` above 0 in its `scheduler-queue-demand` line while its own router queues nothing | v0.10.0-rc2 and earlier: another namespace serving the same model name, whose router queue was read as this model's | [reads busy](#a-lightly-loaded-model-reads-busy) |
| pinned at max | `llmsm_variant_at_max_replicas == 1`; `"atMax":true` in `scaling-decision` | `maxReplicaCount` too low for the load | [pinned at max](#a-model-is-pinned-at-max) |
| one replica full while others idle | `LLMSMLoadImbalanced`; `llmsm_load_imbalanced == 1`; log `WARNING: load imbalanced` | the router's scorer weights (`prefix-cache-scorer` above `queue-scorer`, `active-request-scorer`, `kv-cache-utilization-scorer`), prefix caching off on the engines | [uneven load](#one-replica-is-saturated-while-others-idle) |
| replicas never move, though `llmsm_desired_replicas` does | `llmsm_passive_mode{mode=~"hold\|observe\|observe-unsafe"} == 1`; `Passive mode entered` in the log; `PassiveRecommendation` Events | the model is passive: `LLMSM_PASSIVE`, or `passive: true` on a scaling-policy entry | [passive](#a-passive-model-does-not-scale) |
| desired is not current | `llmsm_desired_replicas != llmsm_current_replicas` for many cycles | HPA stabilization window, KEDA not reaching the scaler, Pods Pending (GPUs, ResourceQuota), slow starts | [actuation stuck](#desired-is-not-current-actuation-stuck) |
| replicas asked for never become Ready | `LLMSMReplicasNotArriving`; `llmsm_replicas_not_arriving` above 0; `ReplicasNotArriving` events | a node rejecting pods at admission, no GPU free, a Kueue gate, an image that does not pull, a crash loop, a ResourceQuota | [never arrive](#replicas-asked-for-never-arrive) |
| a DisaggregatedSet role never moves | `RoleWriterRefused`, `RoleReplicasConflict`, `RoleReplicasWriteFailed` or `RoleScaleDownRefused` on the set; no `RoleReplicasWritten` | the role writer off or without its grant, the set refused (no model-id, bad bounds, slices above 1), another field manager owns `replicas`, a scale-down the cluster refuses until a drain, a passive model, the 5-minute scale-down window | [DisaggregatedSet role](#a-disaggregatedset-role-is-not-scaled) |
| replicas dropped under Kueue borrowing | fewer replicas with no scale-down asked for; `llmsm_model_scaling_blocked{reason=~"lender-reclaimed\|borrow-unplaced\|released-to-lender"}`; `BorrowedCapacityReleased` Event | Kueue preempted, a borrowed replica did not place and was released, a waiting lender was handed it back (opt-in), demand fell | [replicas dropped](#replicas-dropped-under-kueue-borrowing) |
| a lender's replica Pending after Kueue preempted | the lender's new pod `Pending` with no node; a borrower's Workload evicted with reason `Preempted`; later `reason="borrow-unplaced"` | Kueue preempts by priority, not by node: the GPUs it freed form no node the replica fits | [replicas dropped](#replicas-dropped-under-kueue-borrowing) |
| a Kueue-backed quota was never read | `LLMSMKueueNeverRead`; `llmsm_kueue_never_read == 1`; log `external quota source unreadable and never read` | Kueue CRDs absent, the controller may not list ClusterQueues, Kueue down at start | [never read](#a-kueue-backed-quota-was-never-read) |
| Kueue borrowing withheld | `llmsm_quota_borrow_withheld == 1`; its `reason` names the condition; `reason` in `limiterBudgets`; `withheldByNamespace` in the borrowing log line | a borrowing condition does not hold (withheld), Kueue cannot be trusted right now (frozen), or there is nothing to draw (counted, but 0) | [borrowing is withheld](#borrowing-is-withheld) |
| scaled past nominal | a model holds more GPUs than its ClusterQueue's `nominalQuota`; `used` above `guaranteed` in `limiterBudgets`; `llmsm_kueue_borrowed_gpus > 0` | expected: borrowing is on by default for a Kueue-backed namespace quota | [past nominal](#a-model-runs-past-its-kueue-nominal-quota) |
| a Kueue borrowing alert fires | `LLMSMKueueReaderStale`, `LLMSMKueueReaderStaleNamespace`, `LLMSMKueueControllerDown`, `LLMSMKueueBorrowDrift`, `LLMSMKueueVersionUnknown`, `LLMSMKueueVersionUntested`, `LLMSMKueueLenderWaitingPastCooldown` | a read is failing, the Kueue controller is not running, Kueue accounts differently, its version cannot be read or is untested, a lender is not getting its capacity back | [Kueue borrowing alerts](#kueue-borrowing-alerts) |
| GPUs held / quota spent | `ResourceConstrained` Event; `llmsm_decisions_limited_total` rising; `llmsm_model_scaling_blocked{reason="quota-short"}` | the quota or GPU inventory is used up, unresolved accelerators, a lowered quota (it does not evict) | [GPUs held](#gpus-held-or-quota-spent) |
| the router (EPP) crash-loops after a config change or a pod restart | EPP pod `CrashLoopBackOff`; its log says `failed to parse config - failed to decode configuration JSON/YAML: no kind "EndpointPickerConfig" is registered for version "llm-d.ai/v1"` | a router older than v1.0.0 started on an `llm-d.ai/v1` `EndpointPickerConfig`, which only v1.0.0 and newer read | bump the router image to v1.0.0, or set the config back to `llm-d.ai/v1alpha1` (v1.0.0 reads both). See [Migrating to v1.0.0](router-configuration.md#migrating-to-v100) for the order |
| EPP `/metrics` answers 500 | `returned status 500` for an EPP pod in the controller log; `tokenreviews.authentication.k8s.io is forbidden` in the EPP's log | the EPP's own ServiceAccount may not create tokenreviews and subjectaccessreviews | [EPP 500](#epp-metrics-returns-500) |
| a variant never scales, or a model scales too low while some replicas sit idle | `HeldNotInInferencePool` Event; `llmsm_unrouted_replicas > 0`; log `variant held: no InferencePool selects its pod template` or `replicas no InferencePool selects are not counted as supply` | a variant (a canary) or a Pod whose labels no InferencePool selects; the router sends it nothing, so it is not supply, and a variant outside every pool is held | add labels to its pod template that a pool selects, or create a pool that selects it; see [the steady-state engine](../concepts/steady-state-engine.md#3-the-scaling-signal) |
| metrics stale or missing | `MetricsUnavailable` Event; `llmsm_metrics_freshness_status{status!="fresh"} > 0`; `LLMSMMetricsCollectionFailing`; `llmsm_unmeasured_queue > 0` | ServiceMonitor or PodMonitor not selecting the pods, Prometheus unreachable, FMA launcher pods not scraped | [metrics](#metrics-stale-or-missing) |
| controller not Ready or crash-looping | pod `0/1` or `CrashLoopBackOff`; log `refusing to start unbounded`; readiness check `gpu-policy` failing | cluster policy unreadable, an invalid `default` entry in the ConfigMap the limiters come from, a `gpu-inventory` limiter declared alone with no node read, a Prometheus setting it refuses, an image older than the manifests | [controller not Ready](#the-controller-is-not-ready-or-crash-looping) |
| `x509: certificate is valid for ..., not ...` | the controller log at startup | a Prometheus address its certificate does not name | [certificate name mismatch](#prometheus-certificate-name-mismatch) |
| cluster policy not applied | `LLMSMPolicyNamespaceUnverified`; `llmsm_policy_namespace_unverified == 1` | the controller may not read Namespaces, so it runs on its own ConfigMap | [policy namespace unverified](#cluster-policy-is-not-applied-policy-namespace-unverified) |
| an HPA stays on the CPU default (KEDA 2.19 and older) | `LLMSMKEDAHPAUnwired`; `LLMSMKEDAHPAWiringUnread`; `llmsm_keda_unwired_hpas > 0`; HPA `TARGETS` reads only `cpu` | KEDA could not reach the scaler when it built the HPA and did not retry; the repair (`KEDA_HPA_REPAIR`) off, denied, or not taken up by KEDA | [HPA on CPU](#an-hpa-stays-on-the-cpu-default) |
| ScaledObject `READY False` or `TARGETS <unknown>` | `kubectl get scaledobject,hpa -n <ns>` | `scalerAddress` names a namespace with no scaler, `modelID` missing, the controller not Ready, KEDA backing off or keeping the old client certificate after a reinstall | [ScaledObject](#scaledobject-ready-false-or-targets-unknown) |
| capacity priced high after a restart | TTFT worse after an upgrade or leader change; `P3-k2`/`P4-k1` in `replica-capacity-summary` (or `k2-decision` at `--v=3`) where `P1-obs` was before | `LEARNED_STATE_SNAPSHOT` off, the Role missing, an engine configuration that changed or could not be read | [after a restart](#capacity-priced-high-after-a-restart) |
| a sequence-bound engine under flow control is short of replicas | TTFT high while the engines' own queues stay under `queueLengthThreshold` and the router holds a queue; `P3-k2` with `batchCapSource=default`, or `P4-k1`, in `k2-decision` at `--v=3`, for replicas whose KV sits well under `kvCacheThreshold` | the engine's `--max-num-seqs` cannot be read (a launcher script, or a value from an `envFrom`), so the replica is priced at 256 sequences or at its KV cache | declare it with the `llm-d.ai/max-num-seqs` annotation, or turn on [`enableBatchCapLearning`](scaling-policy.md#the-batch-cap-llm-daimax-num-seqs-and-enablebatchcaplearning) |
| a variant's replica count moved after an upgrade, with the same load | at `--v=3`, `derived-mu` and the `k2-decision` lines with `priority=P3-k2` log `outputDispersion` above 1; for a variant at zero replicas, `zero-replica-capacity-estimate` (at the default level) logs `modelOutputFactor` above 1 | expected on a workload whose output lengths vary. A long request stays resident longer, so the KV a resident request holds is more than the mean length says, by `outputDispersion` on its generated half. `modelOutputFactor` is the same correction expressed against the plain mean output length the zero-replica estimate reads: the multiplier that makes its generated half the fleet's request-weighted figure. A factor under 1 is priced as 1, as before the change. Two figures move, both towards the truth: the derived k2 rises, which orders fewer replicas where the batch cap binds, and the derived mu falls where the KV binds, which orders more. The spread is a lower bound read from the engine's output-length histogram (`vllm:request_generation_tokens_bucket`, or `sglang:generation_tokens_histogram_bucket`); equal lengths read 1 | nothing to do. `outputDispersion=1` on a workload you know varies has two causes. During a shape change (`derived-mu` shows `muShortWindow=true`, or a change was logged within `shapeChangeHoldSeconds`) every path reads 1 by design, until the window closes. Otherwise a generating replica's histogram is missing or refused: one such replica sets the fleet's spread to 1 for the derived mu and the zero-replica estimate, while `k2-decision` still prices each replica that reads its own histogram with its own spread, so look for the replica whose `k2-decision` line with `priority=P3-k2` shows `outputDispersion=1` (only that line carries the field: a replica priced from a saturated reading, a learned figure or a borrow logs none). Check that its engine publishes the series: `kubectl exec <pod> -n <namespace> -- curl -s localhost:<port>/metrics \| grep -E 'request_generation_tokens_bucket\|generation_tokens_histogram_bucket'`, with the engine's serving port (vLLM 8000, SGLang 30000 by default; SGLang needs `--collect-tokens-histogram`). Then check that no relabelling drops it |
| a variant with prefix caching runs more replicas after an upgrade, with the same load | at `--v=3`, `derived-mu` logs `kvReqPerSeq` above the prompt discounted by the hit rate plus `outputDispersion` times half the output, `residentKVBound=none`, `upper` or `above-context`, and `residentKVPerSeq` near or above `kvReqPerSeq` | expected. A prefix-cache hit saves compute, but it saves memory only when another running request holds the same block. A hit on a block a finished request left behind stays resident. Where the requests running are read (`vllm:num_requests_running`, `sglang:num_running_reqs`), the KV a running request holds is measured, from replicas whose KV fill is inside the ITL band, and kept at or above the hit rate's discount. Since v0.12.3 a reading above no discount is priced as read, except on SGLang. It is never priced under what v0.12.2 priced it at. The old discount priced each request at too little KV, so it fitted too many requests on a replica and ordered too few replicas. `residentKVBound=upper` is a reading held at no discount: on SGLang, which reports its busiest rank against the whole pod, so with data-parallel attention it may sit there (not verified); on vLLM, where v0.12.2's price is the higher, because the reading was taken over fewer than 8 running requests or was spread over requests holding KV without running (`residentHolding`). Since v0.12.3 a vLLM reading above no discount is priced as read: it logs `none` up to twice the context and `above-context` beyond it; see [the batch cap](scaling-policy.md#the-batch-cap-llm-daimax-num-seqs-and-enablebatchcaplearning) | nothing to do. `residentKVBound=no-reading` keeps the discount, as before the upgrade: no replica inside the ITL band, too few requests running for the shape (`residentRunning`) or fewer than a cache filled to the band's lower edge holds at the discounted size (few long requests sharing a large prefix), or the running-requests gauge not scraped. `residentKVBound=no-hit` is a variant without prefix-cache hits: nothing to take back, and nothing changes. To check the gauge: `kubectl exec <pod> -n <namespace> -- curl -s localhost:<port>/metrics \| grep -E 'num_requests_running\|num_running_reqs'` |
| a vLLM data-parallel variant woken from zero orders fewer replicas after an upgrade, or is now picked over another variant | `zero-replica-capacity-estimate` (at the default level) logs `engineRanks` above 1 and a capacity that many times larger | expected. The estimate for a vLLM decode or aggregated variant at zero replicas, derived or the stored fallback, is one engine rank's figure times the ranks one pod runs (`--data-parallel-size-local`, else `--data-parallel-size`), as a running replica is priced. Before, a pod of eight ranks was priced at one rank from zero, ordered about eight times what the load needed, and looked eight times as expensive per unit to the optimizer. Prefill, SGLang, and a LeaderWorkerSet group that states no local size stay at one rank | nothing to do. `boundedBy=own-k1` with `--num-gpu-blocks-override` set still holds it to about one rank: that flag states one engine's KV |
| one variant held larger than its load needs | `replica-capacity-summary` (or `k2-decision` at `--v=3`) keeps `P2-hist`, `P2-prior` or `P2-borrow` for one variant while its replicas run light | `P2-hist`: a k2 learned from a bad reading. `P2-prior`: the variant's own k2 from before its engine arguments changed; expected after a rollout that changes them, held for 30 minutes of serving, then relaxed over 6 hours of serving. `P2-borrow`: a sibling's figure that does not fit this variant | `P2-hist` or `P2-prior`: [reset one variant](#reset-one-variants-learned-state) (`disableK2Borrow` does not affect `P2-prior`). `P2-borrow`: [`disableK2Borrow`](scaling-policy.md#disablek2borrow) |
| a new decode variant reads low utilization at light load (an aggregated variant reads it too while its line is reported only: see the next row) | `itl-line-none` with `derivedMu=false`; `itl-window` shows `offered: 0` and `belowBand` equal to `replicas` | expected: below `analyzerTuning.itlBand.minObservableK` (0.15 of the KV cache) a replica teaches its ITL line nothing, so a variant that has never run in that band has no derived mu and is sized by KV occupancy alone, which at light load reads below the throughput share served. Once a line is learned it is kept through light load, up to `LEARNED_STATE_BUCKET_RETENTION` after it was fitted, until a change of engine arguments or a controller restart without the learned-state snapshot; `derived-mu` (at `--v=3`) then logs `lineHeld=true` | run the variant in the band once, or lower [`analyzerTuning.itlBand.minObservableK`](scaling-policy.md#advanced-tuning-analyzertuning-and-loadimbalance) |
| an aggregated variant (no `llm-d.ai/role` label) is not sized from its ITL line | `llmsm_service_rate_per_replica{source="derived-report-only"}` (`source="derived-aggregated"` once it sizes), or no rate at all; at `--v=3`, `derived-mu` logs `reportOnly=true` with `liftReason`, `priceCase`, `gpsMedianErrPct` (`no comparable cycle yet` before the first check), `gpsMedianErrOK`, `agreeCycles`, `prefillKnown` and `prefillRefused`; `itl-aggregated-no-occupancy` once per variant; `itl-aggregated-lift` when sizing starts or stops; `itl-aggregated-shape-moved` (at `--v=3`) when the request shape moves for 2 cycles in a row | expected while any of these holds. **No prefill reading** (`prefillKnown=false`, `itl-aggregated-no-occupancy`): the time a request spends in prefill is read from the running requests and the completion rate per pod. **SGLang** (`itl-aggregated-sglang-unverified`): its running count may leave out requests in chunked prefill, so an aggregated SGLang variant always stays reported only. **Speculative decoding with no accepted-token count** (`itl-aggregated-spec-unknown`): scrape `vllm:spec_decode_num_accepted_tokens_total`. **The check has not agreed yet**: the rate the line predicts at each replica's own fill must match its generated tokens within 15% on 3 cycles in a row. **A heavier request shape** than the one the line was fitted at by more than 20%, before two shapes have taught the prefill cost (`priceCase=shape-unpriced`): no rate at all, so an old line never prices a new shape. Up to 20% heavier it is priced at the worst case the line allows (`shape-worst-case`); a lighter shape at the measured line. Never lighter than the shape is. **After a shape change** it stays reported only for at least the 5-minute shape hold (when the request lengths changed), 2 cycles for the move to hold, a new fit at the new shape (one cycle once 3 or more replicas read inside the band and have settled, up to about 8 cycles while they settle), and 3 agreeing cycles: at 15-second cycles, roughly 6 to 8 minutes. The `liftReason` values: `lifted`; `checking` (agreeing, fewer than 3 cycles); `disagreed` (the last check was outside 15%); `shape-move-pending` (the shape moved for fewer than 2 cycles); `shape-changing` (the shape hold); `no-prefill-reading`; `itl-aggregated-sglang-unverified`; `itl-aggregated-spec-unknown`; or the `priceCase` when there is no figure. The `priceCase` values: `shape-covered` (at or below the line's shape), `shape-term` (heavier, through the learned prefill cost), `shape-worst-case` (up to 20% heavier, no prefill cost learned), `shape-unpriced` (heavier still: no figure), `line-shape-unknown` (a line from before this release, or a held slope that is not its line: no figure), `shape-unknown` (no capacity or length to compute the shape: no figure), `occupancy-unknown` (a prefill reading that is not a number: no figure). **A shape change outstanding.** `prefillRefused` counts readings refused because a request's residence was shorter than its own output steps | nothing to do: the variant is sized by KV occupancy and its measured throughput meanwhile, as before. Once lifted (`source="derived"`), the rate is never above a measured rate of the variant's own. For a vLLM variant with no prefill reading, scrape `vllm:num_requests_running` and `vllm:request_generation_tokens_count` |
| a vLLM variant with speculative decoding (`--speculative-config`, MTP) has no ITL line | `itl-withheld` with `reason="speculative flags, no vllm:spec_decode_num_accepted_tokens_total"` (logged once when it starts, and `itl-withheld-ended` once when it stops); `itl-line-none` with `derivedMu=false`; `itl-window` shows `noITL` equal to `replicas` while the variant serves | the engine's `vllm:spec_decode_num_accepted_tokens_total` is not scraped. vLLM's ITL is the time of one engine step, which emits several tokens under speculation, so without the accepted-token count the saturation analyzer cannot read it per token and takes no reading rather than pricing the replica low. The variant is sized from its saturated throughput and KV occupancy meanwhile, which at light load reads below the throughput share it serves. `reason="accepted tokens per step above num_speculative_tokens"` is a count no step can produce, a scrape or label fault: the readings are withheld rather than over-rating the replica | scrape the counter: it is a vLLM series beside `vllm:inter_token_latency_seconds`, published whenever a speculative configuration is set; a metric relabelling or allow-list that keeps only some `vllm:` series drops it. Check the engine publishes it with `kubectl exec <pod> -n <namespace> -- curl -s localhost:8000/metrics \| grep spec_decode_num_accepted_tokens_total`, then that Prometheus has it with `vllm:spec_decode_num_accepted_tokens_total{namespace="<namespace>"}`. An idle variant also shows `noITL` equal to `replicas`, but logs no `itl-withheld` line |
| the throughput line is silent | `throughput analyzer: ITL line` with `"silent": true` (logged once when it starts, and once with `"silent": false` when it ends); the throughput analyzer's `reason` is `T2-failed` | `cause` names it: `too-few-readings`, `restart`, `shape-change`, `rollout`, `all-above-band-below-ksat`, `fit-declined` or `no-healthy-rows` (see [the cycle log](cycle-log.md#reason-values-reason-field)). Read the counts against the floors: the line needs 10 readings in `held`, 3 of them settled. `belowBand` equal to the replicas means the fleet is too lightly loaded to teach the line; `aboveBand` equal to the replicas with `aboveBandHeld` under 10 means the fleet sits above the band, and readings under k 0.85 cannot price it (a replica at its sequence cap is counted in `atCap` instead, and teaches the band's line: see the next row); a high `settling` means replicas just joined or load just came back. After a shape change the line comes back once 10 new readings arrive: about 4 cycles with 3 replicas in the band. After a controller restart or leader change every replica first waits its settle (`steadyFor`, 2 minutes by default); a pod that became Ready less than `steadyFor` before the restart still waits. Measured in simulation at 15 s cycles with `steadyFor` 2 min: with 3 or 4 replicas in the band the line came back after 2 to 2.5 minutes, with one after 2.5 minutes; with 4 replicas all above the band the above-band line does not wait, and it came back after about 45 seconds. It takes longer with a longer `steadyFor`, and with fewer replicas once 10 readings take longer than `steadyFor` to arrive. A first cycle with no healthy row logs `no-healthy-rows`, not `restart`. A rollout shows no `restart`. With no new pod serving the line holds what it has (`rolloutHeld` `true`), and stays live: the window for 30 minutes, then the held slope, whether or not the arguments changed. Once a new pod serves, the line takes the new pods' rows alone. Under the same arguments the slope holds until 10 new readings arrive. Under new arguments the old line is forgotten and `cause` is `rollout` until then: at most 16 cycles measured with one new pod at 15 s (simulation). A silence with no new pod serving means the hold ended, past `BucketRetention` (7 days by default). After a rollout, its new pods being joiners, `cause` can read `too-few-readings` with a high `settling` | expected while it lasts. While silent, the throughput analyzer orders no scale-up and leaves the scale-down vote, so the other listed analyzers decide: with `saturation` listed, saturation sizes the role. A policy that lists `throughput` alone has no saturation floor: the role holds where it is until the line comes back, so a role under need after a restart stays under need for those minutes plus its pods' start (see [installer options](install-options.md#the-throughput-analyzers-line)). To end a long silence, bring the fleet into the band (the policy's `analyzerTuning.itlBand`) |
| the throughput line ignores a replica at its sequence cap | the variant's only loaded replica runs at `--max-num-seqs` with requests waiting, above the band, and the throughput analyzer's `reason` is `T2-above-band` or `T2-failed`; in `throughput analyzer: ITL line`, `atCap` is 0 and the replica is counted in `aboveBand` | a replica at its cap teaches the band's line only when the cap is stated and it is not preempting: `batchCapSource` `none` means neither `--max-num-seqs` (or `--max-num-active-seqs`) on the engine nor the `llm-d.ai/max-num-seqs` annotation states it, and a cap the engine picks by default is not read; with a cap stated, the running batch must be exactly the cap on every engine rank, requests must be waiting, and the preemption rate must have been read and be at most `analyzerTuning.itlBand.capMaxPreemptionRate` (0 by default) | state the cap: `--max-num-seqs` on the engine, or the [`llm-d.ai/max-num-seqs` annotation](scaling-policy.md#the-batch-cap-llm-daimax-num-seqs-and-enablebatchcaplearning) on the scale target. A replica that preempts is short of memory, not held by its cap: raise `capMaxPreemptionRate` only if a small steady preemption rate is normal for the engine. Once its readings are admitted (`atCap` above 0), the variant is priced from its own line after 10 readings (`T2-default`, `T2-pinned` or `T1-ols`), not the above-band fallback. Until the variant learns its intercept B in the band, the price is one-sided (`pinnedAtLeastITL` true): without noise never under the true line at k 0.85, so the fleet orders about as many replicas as under the fallback, never fewer than it needs; with 2 % gauge noise it was at most 0.5 % under in simulation, within the 5 % known-truth bound. Where the line was silent the analyzer is live again, ordering scale-ups and voting on scale-down. `atCap` going above 0 or back to 0, and a change of `batchCapSource`, each log the line once even while the line stays live; a replica that moves on and off its cap logs once per flip ([cycle log](cycle-log.md#reason-values-reason-field)) |
| a saturated replica's k2 is not recorded | the replica's `replica-capacity-summary` entry ends in `/P1-obs-unsettled` (`k2-decision` at `--v=3` says more) while the replica's queue is over `queueLengthThreshold` | expected for about a minute at a load step, while a replica's batch is still filling, or when a replica first reaches a limit at low occupancy: the queue is deeper than everything the replica holds, so the reading waits until the replica completes at the rate on record while holding most of its k2 on record, or holds the queue for a minute with flat residency. A noisy KV gauge can stretch that to a few minutes. Every cycle at steady load means the queue keeps out-running a batch that is still growing | nothing to do for a few cycles; see [`P1-obs-unsettled`](cycle-log.md#reason-values-reason-field). For the first minute after the controller restarts, every replica's saturated reading reads `P1-obs-unsettled`: each waits a minute from the controller's first sight of it, and [`learner-start`](cycle-log.md#learner-start) says when that ends |
| P/D prefill grows only after its queue builds | no `throughput-demand-floor` line with `role=prefill`; no `llmsm_service_rate_per_replica{role="prefill"}` series | prefill has no rate yet: it never queued past `queueLengthThreshold`, or its engine does not publish `vllm:request_prefill_kv_computed_tokens` (SGLang), or its engine arguments changed. Prefill queued only behind a full decode is priced only with `enablePrefillThroughputBound` on, which is off by default | expected until prefill queues on its own once. To size prefill from the router's arrival rate sooner, turn on [`enablePrefillThroughputBound`](scaling-policy.md#enableprefillthroughputbound), and check it in the `Effective scaling policy` line |
| P/D prefill held larger than its load needs | `throughput-demand-floor` with `role=prefill` and `lowerBound=true`; `llmsm_service_rate_per_replica{role="prefill",source="lower-bound"}` | prefill is sized on a lower bound learned while it queued behind a full decode, which reads its capacity low | expected. It ends only when prefill queues on its own with decode healthy, which a prefill held this large may never do, so it can last. If it costs too much, [reset the variant's learned state](#reset-one-variants-learned-state), or remove [`enablePrefillThroughputBound`](scaling-policy.md#enableprefillthroughputbound) from the entry that turned it on (a per-model entry cannot turn off what the `default:` entry turned on) |
| misses its SLO, or is never judged | `LLMSMModelSLOAttainmentLow`; `LLMSMModelSLOMissed`; `LLMSMModelSLOUnjudged`; an empty SLO dashboard row | tier thresholds too loose for the SLO (observe only), a fleet that never holds still, too little traffic, the router not scraped or not streaming | [SLO](#a-model-misses-or-is-never-judged-against-its-slo) |
| a capacity-planner figure reads outside, or inside, once `--model-config` is given | the figure carries, or loses, `MLAAttention` or `HybridAttention` | these two engine flags follow the model config, not the model's name: a config that reads MLA, a window or hybrid layers raises them, one that reads full attention clears an MLA name match. A hybrid the name says is never cleared, and the note then says the config reads otherwise | expected; see [capacity planner flags](../guides/record-for-capacity-planner/) |
| utilization-share optimizer does nothing | `llmsm_utilization_share_mode`, `llmsm_utilization_share_actionable` | shadow mode, not planned, held, swinging | [optimizer](#the-optimizer-evaluates-but-never-moves-anything) |

Alerts that point here are listed in [Prometheus: the shipped alerts](prometheus.md#the-shipped-alerts).
Events are listed in [Monitoring: Events](monitoring.md#events).

## A model will not scale up

**Symptom**: load rises, latency rises, the replica count does not.

Read the model's last decisions:

```bash
$LOGS | grep scaling-decision | grep '"modelID": "<model>"' | tail -5
$LOGS | grep analyzer-result  | grep '"modelID": "<model>"' | tail -5
```

| what the lines show | means | go to |
| --- | --- | --- |
| `tgt` above `curr`, for several cycles | the decision is right; it is not being carried out | [actuation stuck](#desired-is-not-current-actuation-stuck) |
| `"atMax":true` | the variant is at its own `maxReplicaCount` | [pinned at max](#a-model-is-pinned-at-max) |
| `util` below `scaleUpThreshold` | by the controller's measure the model is not saturated; check the measure next | the metrics below |
| no line for the model | the controller is not deciding for it: no ScaledObject names this scaler, or its metrics are missing | [ScaledObject](#scaledobject-ready-false-or-targets-unknown), [metrics](#metrics-stale-or-missing) |

Then check the silent causes, in this order:

```promql
llmsm_model_scaling_blocked{model_name="<model>"}           # any reason holding it back
llmsm_node_access_denied == 1                               # gpu-inventory alone, nodes unreadable: nothing scales up
llmsm_constraint_provider_skipped == 1                      # a declared limiter is left out; the others still bound
increase(llmsm_decisions_limited_total[15m]) > 0            # a limiter capped it
llmsm_unmeasured_queue{model_name="<model>"} > 0            # requests queue for pods it cannot see
llmsm_metrics_freshness_status{status!="fresh"} > 0         # decided on stale or missing data
```

`llmsm_node_access_denied` is covered in [controller not Ready](#the-controller-is-not-ready-or-crash-looping);
a limiter in [GPUs held](#gpus-held-or-quota-spent); the last two in
[metrics](#metrics-stale-or-missing).

**`no-composite-signal`**: no analyzer the policy lists could size any variant
this cycle. With `saturation` listed, the model is sized on saturation's own
result, as before the composite existed; without it, the model holds where it
is, up and down. The
dashboard's *Models blocked from scaling* panel counts it.

1. Check each listed analyzer reports the model:
   `llmsm_analyzer_target{model_name="<model>"}`, one `analyzer_name` per listed
   analyzer.
2. Run the controller at `--v=3` and read the `composite-contributors` line: per
   variant, which analyzers sized it (`contributors`) and the replicas they
   needed (`totalReplicas`).
3. Look for `composite holds a role` in the log. Its `reason` says why the
   role is held: no listed analyzer can size it, the other P/D role cannot
   grow, a listed analyzer's missed reading (up to three cycles), or a
   saturation hold another analyzer's demand replaced
   ([cycle log](cycle-log.md)). It is logged for a single held role too,
   which sets no blocked reason.
4. Look for the line that names the cause:
   - `listed analyzer reports no per-role demand, so it cannot size this P/D
     model`: the analyzer reports model-level demand only, so on P/D it sizes
     neither role.
   - `no listed analyzer can size this model this cycle, so it holds where it
     is`: the policy leaves `saturation` out and lists nothing else that
     sizes, for example `slo` alone.
   - `a listed analyzer's need is dropped: saturation has no per-replica
     capacity for the variant`: saturation has no capacity estimate for the
     variant yet, so another analyzer's need cannot be expressed for it.

## A model will not wake from zero

**Symptom**: the workload stays at 0 replicas while requests are pending.

First check whether a limiter refused the wake: the model sees its queue,
and nothing fits.

```bash
$LOGS | grep 'Scale-from-zero: no variant woken' | grep '"modelID": "<model>"' | tail -3
```

While the wake is refused, `llmsm_model_scaling_blocked{reason="wake-no-capacity"}`
is set for the model. The log line's `reason` is the outcome (`no-capacity`,
`prefill-required`, `nominal-lent-out`), `gpuBudgets` what the wake was measured
against, and `demand` what it asked for. Free GPUs or raise the quota, as in
[GPUs held](#gpus-held-or-quota-spent). It is also set while the model is in a
borrowing cooldown (`borrowCooldown`) after a borrowed replica of it was
released: until the cooldown ends, the wake places only into a free node hole
and borrows none. `wake-nominal-lent-out` in its place
means the ClusterQueue lent its nominal to a peer it cannot reclaim from: see
[past nominal](#a-model-runs-past-its-kueue-nominal-quota).

With no such line and no such reason, work through these in order. Do not run
`hack/verify_scale_from_zero.sh` during an incident: it parks the model first.

1. **The InferencePool.**
   ```bash
   kubectl get inferencepool -n <ns>
   ```
   The scaling manager watches a single InferencePool API group
   (`inference.networking.k8s.io` or `inference.networking.x-k8s.io`). If the
   cluster's pools use the other group, the datastore stays empty and
   scale-from-zero never gets a recommendation. Create the InferencePool, and
   let it be reconciled, before the workload's ScaledObject.

2. **Labels.** The workload's pod labels must match the InferencePool selector:
   ```bash
   kubectl get deployment <deployment> -n <ns> -o jsonpath='{.spec.template.metadata.labels}'
   kubectl get inferencepool <pool> -n <ns> -o jsonpath='{.spec.selector}'
   ```

3. **The EPP.** It must exist and export its flow-control queue:
   ```bash
   kubectl get svc -n <ns> | grep epp
   ```
   A model with no queue metric at all shows
   `llmsm_model_scaling_blocked{reason="no-wake-signal"}`. That reason means the
   EPP answered without the metric; an EPP that cannot be scraped, or has no
   Ready pod, does not set it (see [the EPP scrape is failing](#the-epp-scrape-is-failing-but-the-scaling-manager-still-wakes-models-slowly)). Enable the EPP's
   `flowControl` feature gate, then restart the EPP: it reads its config once
   at start.

4. **The queue itself.** Read it straight from the EPP, with the token the
   controller uses. The EPP's metrics port varies by release; find it first
   and use it in place of `9090` below:
   ```bash
   kubectl get svc <epp-service> -n <ns> -o jsonpath='{.spec.ports}'; echo
   TOKEN=$(kubectl -n "$NS" get secret scaling-manager-epp-metrics-token -o jsonpath='{.data.token}' | base64 --decode)
   kubectl port-forward -n <ns> svc/<epp-service> 9090:9090 &
   curl -s -H "Authorization: Bearer $TOKEN" localhost:9090/metrics \
     | grep -E 'llm_d_epp_flow_control_queue_size|inference_extension_flow_control_queue_size'
   kill %1
   ```
   llm-d's EPP exports `llm_d_epp_flow_control_queue_size`; upstream
   gateway-api-inference-extension exports
   `inference_extension_flow_control_queue_size`. The scaling manager reads
   whichever exists. A queue that stays at 0 means requests are not reaching the
   EPP: send them through the inference gateway, not straight to model pods.

### The EPP scrape is failing but the scaling manager still wakes models (slowly)

**Symptom**: the log carries

```text
Scale-from-zero: EPP metrics scrape failing; reading the flow-control queue from
Prometheus instead. Wakes still work but are slower and bounded by the scrape
interval — fix the direct path.
```

and `llmsm_scale_from_zero_queue_fallback_active{pool="..."}` is `1`.

The scrape failure itself is logged once, when every EPP pod starts failing:

```text
EPP metrics scrape failing on every pod; logged once until a scrape succeeds
  {"namespace": "<ns>", "service": "<epp-service>", "pods": 2, "error": "pod <epp-pod> returned status 401, body \"Unauthorized\""}
```

The error quotes the first 200 bytes of the EPP's answer. A `500` with body
`Authentication failed` or `Authorization for user ... failed` comes from the
EPP's own TokenReview or SubjectAccessReview call: see
[EPP /metrics returns 500](#epp-metrics-returns-500). While every pod keeps failing, the scaling manager does not
repeat the failure as `Optimization error` on every retry. It still does when
the Prometheus fallback below fails too, and when another model fails in the
same cycle.

`EPP metrics scrape recovered` follows once a scrape succeeds again. The
per-pod line, `Failed to scrape pod` with `namespace`, `pod` and `error`, is
logged only at `-v=3`. The fallback needs every pod to fail: while one EPP pod
still answers, the scaling manager reads the queue from that pod.

An EPP with no Ready pod (crash loop, rollout, readiness probe failing, or
scaled to zero) also counts as a failed scrape, and the fallback engages the
same way. There is no once-per-change line for it; `kubectl get pods -n <ns>`
on the EPP shows it. With no EPP serving, the queue in Prometheus is the last
one the EPP reported, so a model can wake on demand up to 90 s old. That is
deliberate: a wrong wake costs one replica until scale to zero parks it again,
and a missed wake parks a model with real demand for as long as the EPP is down.

**What it means**: the scaling manager reads the flow-control queue by scraping
the EPP pod **directly** (pod IP, EPP metrics port, bearer token projected at
`/var/run/secrets/epp-metrics/token`). Only this path bypasses Prometheus, so it
can fail alone. Then the scaling manager reads the same metric from Prometheus:
models still wake, but at the scrape interval instead of a 100 ms loop. A sample
older than 90 s is ignored, so a drained queue cannot wake anything.

Check, in order:

1. **The token.** `Failed to read EPP metrics token` in the log means the
   projected volume is missing, so the unauthenticated scrape is rejected. The
   image has no shell, so check the Secret has a token and the Deployment
   mounts it:
   ```bash
   kubectl get secret scaling-manager-epp-metrics-token -n "$NS" -o jsonpath='{.data.token}' | wc -c
   kubectl get deploy scaling-manager-controller-manager -n "$NS" \
     -o jsonpath='{.spec.template.spec.volumes[?(@.name=="epp-metrics-token")]}'; echo
   ```
   A count of `0` means the token controller never filled the Secret; an
   empty second line means the volume is missing from the Deployment.
2. **The EPP's own ServiceAccount** (cluster admin). A `500` means it may not
   create tokenreviews or subjectaccessreviews; see
   [EPP /metrics returns 500](#epp-metrics-returns-500).
3. **Network reachability to the EPP pod IP.** A NetworkPolicy that admits the
   monitoring namespace but not the controller's breaks this path only.

Once the direct path works, the gauge returns to `0` and the log says the scrape
recovered.

### Slow wakes

**Symptom**: the model wakes, but late. `llmsm_scale_from_zero_wake_seconds`
shows the time from activation to serving.

- **Many models waking at once.** The scale-from-zero engine processes at most
  `SCALE_FROM_ZERO_ENGINE_MAX_CONCURRENCY` decisions at a time (default `10`).
  Raise it for a cluster with many parked models:
  ```bash
  kubectl set env -n "$NS" deploy/scaling-manager-controller-manager SCALE_FROM_ZERO_ENGINE_MAX_CONCURRENCY=50
  ```
  This restarts the controller. A later `make deploy-scaling-manager` re-applies the
  Deployment, so check it is still set.
- **The replica itself starts slowly.** Compare with `llmsm_replica_start_seconds`;
  see [Preparing a workload](workload-preparation.md).
- **Requests bypass the gateway.** Requests sent straight to model pods never
  queue in the EPP and never wake anything.

### E2E and infra-only deploys

- [`deploy/install-epp.sh`](../../deploy/install-epp.sh) turns on EPP flow
  control when `ENABLE_SCALE_TO_ZERO=true` (it adds the `flowControl` feature
  gate to the GAIE standalone chart).
- The **InferenceObjective** `e2e-default` comes from the scale-from-zero e2e
  tests (`test/e2e/fixtures`), not from the install scripts.

## A model will not park at zero

**First signal**: `llmsm_model_scaling_blocked` for the model:

```promql
llmsm_model_scaling_blocked{model_name="<model>"}
```

| reason | fix |
| --- | --- |
| `variant-floor` | a variant still has `minReplicaCount > 0`; set every variant to 0 |
| `policy-forbids-zero` | the model's resolved policy has `scaleToZero` off; turn it on for every tier the model's variants name (the `default` entry or its `defaultPolicy` tier when they name none), or on the model's per-model entry, or accept that it stays up |
| `activation-retention` | just woken and held for its retention period; clears by itself |
| `engine-unsupported` | the model runs both vLLM and SGLang; run one engine per model |

No reason, and still not parked? A model that has never served a request has
no request counter yet, so the controller keeps it where it is. Send one
request. Full runbook: [scale-to-zero
guide](../guides/scale-to-zero/README.md#when-a-model-will-not-park).

## A lightly loaded model reads busy

**Symptom**: two namespaces serve the same model name. One carries a fraction
of the other's load, yet its `util` in `analyzer-result` is close to the busy
one's.

v0.10.0-rc2 and earlier read the router's queue (`llm_d_epp_flow_control_queue_size`)
by model name alone, so each namespace was charged the sum of both routers'
queues. The quiet model carried its busy twin's queue as its own demand.

1. **Read the queue the controller charged** to the quiet model:
   ```bash
   $LOGS | grep scheduler-queue-demand | grep '"namespace": "<ns>"' | tail -5
   ```
2. **Read the queue its own router holds**, in Prometheus:
   ```promql
   sum by (namespace, model_name, target_model_name) (llm_d_epp_flow_control_queue_size)
   ```
   If `eppQueueSize` in step 1 matches the other namespace's queue and not this
   one's, this is the cause. Upgrade the controller. It reads each namespace's
   router queue on its own.

The controller tells the namespaces apart by the `namespace` label Prometheus
adds when it scrapes the router. ServiceMonitors and PodMonitors add it. A
custom scrape job that drops it leaves the queue unattributed, and every
namespace reads it as before. A router deployed outside its model's namespace
is read by no model.

## A model is flapping

**Symptom**: replicas go up and down every few minutes. `LLMSMReplicaScalingThrashing`
fires at more than two decisions a minute for one variant.

That alert is not proof of flapping. Its counter, `llmsm_replica_scaling_total`,
rises on every cycle that is not `no-change`. A scale-up that is asked for and
never lands fires it too (actuation stuck, Pods Pending, slow starts). Step 1
tells them apart: if `tgt` is steady above `curr`, go to [actuation
stuck](#desired-is-not-current-actuation-stuck).

1. **Read what the controller decided**, cycle by cycle:
   ```bash
   $LOGS | grep scaling-decision | grep '"modelID": "<model>"' | tail -40
   ```
   `tgt` alternating between two values is the controller flapping. `tgt`
   steady while the replica count moves is the HPA or something else moving
   the workload: see [actuation stuck](#desired-is-not-current-actuation-stuck).
2. **Read why**:
   ```bash
   $LOGS | grep analyzer-result | grep '"modelID": "<model>"' | tail -40
   ```
   Compare `util` with `scaleUpThreshold` and `scaleDownBoundary` on the same
   line. `util` crossing back and forth over one of them is load sitting on the
   edge of the band. Widen the band in the scaling policy (lower
   `scaleDownBoundary`): see [Changing policy safely](operations.md#changing-policy-safely)
   and [scaling policy](scaling-policy.md).
3. **Check the HPA's stabilization windows.** KEDA's HPA acts on the
   controller's number through the ScaledObject's
   `advanced.horizontalPodAutoscalerConfig.behavior`:
   ```bash
   kubectl get scaledobject <name> -n <ns> \
     -o jsonpath='{.spec.advanced.horizontalPodAutoscalerConfig.behavior}'
   ```
   The generated ScaledObjects use scale-up `stabilizationWindowSeconds: 0` and
   scale-down `300`, set at generation by `LLMSM_SO_SCALE_UP_STABILIZATION` and
   `LLMSM_SO_SCALE_DOWN_STABILIZATION` ([installer options](install-options.md)). A
   scale-down window shorter than the model's load cycle releases a replica it
   will need again. Raise it on the object:
   ```bash
   kubectl patch scaledobject <name> -n <ns> --type=merge -p \
     '{"spec":{"advanced":{"horizontalPodAutoscalerConfig":{"behavior":{"scaleDown":{"stabilizationWindowSeconds":600}}}}}}'
   ```
   or set `LLMSM_SO_SCALE_DOWN_STABILIZATION` before `make scaledobjects-apply`.
   If the ScaledObject is managed by GitOps, change it there.
4. **Under the utilization-share optimizer**, a model whose load swings faster
   than a transfer lands shows `swinging` or `fast-swing-capped`; see
   [the optimizer runbook](#the-optimizer-evaluates-but-never-moves-anything).

## A model is pinned at max

**Symptom**: `llmsm_variant_at_max_replicas == 1`, or `"atMax":true` in
`scaling-decision`, and latency is high.

At max is normal for a well-sized variant under load. It is a problem only when
`util` in `analyzer-result` is still above `scaleUpThreshold`: demand goes
unserved, and more GPUs will not help. Raise the ceiling.

```bash
kubectl get scaledobject <name> -n <ns> -o jsonpath='{.spec.maxReplicaCount}'
kubectl patch scaledobject <name> -n <ns> --type=merge -p '{"spec":{"maxReplicaCount":<n>}}'
```

Check for free GPUs first; without them a higher ceiling gives Pending pods
([GPUs held](#gpus-held-or-quota-spent)). A benchmark pinned at its ceiling
measures the ceiling, not the autoscaler.

## One replica is saturated while others idle

**Symptom**: `LLMSMLoadImbalanced` fires, or `llmsm_load_imbalanced == 1`; the
controller log has `WARNING: load imbalanced across a role's replicas` naming
a `busiestPod` and `idlePods`; latency stays high however many replicas the
role has.

The router (EPP) picks the replica for each request. When its scorers keep
choosing one replica, that replica fills and queues while its siblings idle.
A replica count is unlikely to fix this: the warning needs an idle replica
that has been Ready for at least 2 minutes (by default; `loadImbalance.idleAfterReady`), so the role already has capacity
the router is not using, and new replicas are routed to no more than the idle
ones are. A scale-up in progress does not raise it: a replica is not counted
idle until 2 minutes after it became Ready and the controller first saw it
Ready. A warm-pool Pod lent to the role counts from when it was lent. After a
controller restart every replica waits those 2 minutes again, unless the
learned-state snapshot is on and its Ready time has not moved. The usual cause is the role's scheduling profile, where
the largest weight wins ties it should not. With `prefix-cache-scorer: 3`
against `queue-scorer: 2`, the replica that saw a prefix gets the request
however busy it is. One measured prefill fleet held 439 queued requests on one
replica while three of its four sat idle.

1. Measure the spread, per role:

   ```promql
   llmsm_load_kv_max_to_mean_ratio
   llmsm_load_queue_max_to_mean_ratio
   llmsm_load_idle_replicas_while_saturated
   ```

   A ratio near the replica count means one replica holds almost everything.

2. Read the scheduling profile the router loaded for that role, and look at
   the weights of `queue-scorer`, `active-request-scorer` and
   `kv-cache-utilization-scorer` against `prefix-cache-scorer`. How the
   weights combine is in
   [scheduling profiles](router-configuration.md#scheduling-profiles-decide-whether-ordered-replicas-get-used);
   how to print and patch the profile is in
   [changing router configuration](router-configuration.md#changing-router-configuration).

3. Check that the affinity you pay for exists: with prefix caching off on the
   engines, the prefix scorer steers toward KV that was never kept
   ([what to check first](router-configuration.md#what-to-check-first)).

4. Change one weight, restart the router, and measure the spread again over
   repeated runs. No weight set is known to be right for every workload.
   **Restarting the router drops traffic**: it runs as one replica with the
   `Recreate` strategy, so requests fail for 10 to 30 s while it restarts
   ([changing router configuration](router-configuration.md#changing-router-configuration)).
   Do it in a quiet window, not in the middle of the incident that paged you.

What the scaling manager does meanwhile: capacity is learned per replica from
that replica's own readings. But a deep queue pinned on one replica still
counts as demand, so the role may grow while the imbalance lasts, by replicas
that the router then leaves idle.

## A passive model does not scale

**Symptom**: the replica count stays where it is while `llmsm_desired_replicas`
moves, and the model gets `PassiveRecommendation` Events instead of `ScaledUp`.

That is passive mode doing its job ([passive](scaling-policy.md#passive)).

1. **Which mode, and who set it.** `llmsm_passive_mode{model_name="<model>"} == 1`
   names the mode. The `Passive mode entered` log line names the layer in
   `source`: `perModel`, `tier:<name>`, `default`, `namespaceDefault` or
   `LLMSM_PASSIVE`. Set `passive: false` there, or on the model's own entry, to
   scale it.
2. **`hold` and the count is not what you want.** Scale the workload yourself
   (`kubectl scale`): the trigger answers the live count, so it sticks.
3. **`observe` and KEDA does not scale either.** Our trigger answers 0 and
   inactive; the other triggers decide. Check them in the HPA
   (`kubectl describe hpa keda-hpa-<scaledobject>`).
4. **`observe-unsafe`.** The ScaledObject's `scalingModifiers` formula names
   our trigger, so our 0 enters the formula. Remove our trigger from the
   formula.
5. **At zero with requests waiting.** A passive model is not woken. Scale it
   by hand, or make it active.
6. **A held count moved by one.** A rollout that holds exactly one surge pod
   at 9 or more replicas (`maxSurge: 1`), or a pod that cannot be created at 11
   or more, moves it inside the HPA's tolerance
   ([how exact the hold is](scaling-policy.md#how-exact-the-hold-is)). Roll a
   held model with `maxSurge: 0` to rule out the first.
   For a count that must not move, use `autoscaling.keda.sh/paused-replicas`.
7. **`LLMSM_PASSIVE` edited, nothing changed.** It is read at start: the log says
   `restart required` and the ConfigMap gets a `PassiveRestartRequired` event.
   Restart the controller, or re-run `make deploy-scaling-manager`, which restarts it.

## Desired is not current (actuation stuck)

**Symptom**: `llmsm_desired_replicas` differs from `llmsm_current_replicas` for many
cycles; `scaling-decision` shows `tgt` not equal to `curr` cycle after cycle.

The controller decided; KEDA, the HPA or the workload did not follow. Check the
chain in order:

1. **The scale-down window.** A scale-down waits out the HPA's
   `stabilizationWindowSeconds` (300 s by default). Several minutes of
   `tgt < curr` is the design.
2. **KEDA got the number.**
   ```bash
   kubectl get scaledobject,hpa -n <ns>
   kubectl describe hpa keda-hpa-<name> -n <ns>
   ```
   `READY True` and a numeric `TARGETS` mean KEDA reads the controller. Otherwise
   go to [ScaledObject](#scaledobject-ready-false-or-targets-unknown). In the
   HPA's conditions, `ScalingLimited` means it hit `minReplicaCount` or
   `maxReplicaCount`.
3. **The Pods.**
   ```bash
   kubectl get pods -n <ns> --field-selector=status.phase=Pending
   kubectl get events -n <ns> --field-selector reason=FailedScheduling
   kubectl get events -n <ns> --field-selector reason=FailedCreate
   ```
   `FailedScheduling` with insufficient `nvidia.com/gpu` is a full cluster.
   `FailedCreate` with `exceeded quota` is a Kubernetes ResourceQuota
   (`kubectl describe resourcequota -n <ns>`), which the scaling manager does
   not see.
4. **Slow starts.** Pods created but not Ready for minutes: compare
   `llmsm_replica_start_seconds` with what you expect, and see
   [Preparing a workload](workload-preparation.md).

## Replicas asked for never arrive

**Symptom**: `LLMSMReplicasNotArriving` fires, or a `ReplicasNotArriving`
event appears on a ScaledObject. A variant has fewer Ready replicas than it
asked for, and none has arrived for longer than twice its start time (at
least 5 minutes). A rollout or a scale-up that lands a replica now and then
is not reported.

1. **Read the cause.** The event and the status line say why, from the pods:
   ```bash
   kubectl get events -n <ns> --field-selector reason=ReplicasNotArriving
   kubectl get configmap scaling-manager-controller-status -n "$NS" \
     -o jsonpath='{.data.replicasNotArriving}'
   ```
   A line reads like this:
   ```
   models/decode (decode): 1/2 Ready, none arrived since 2026-11-20T10:00:00Z: admission-rejected on node gpu-node-7: UnexpectedAdmissionError: Allocate failed due to no healthy devices present; cannot allocate unhealthy devices rdma/ib
   ```
2. **Act on the reason.**

   | reason | what it means | what to do |
   | --- | --- | --- |
   | `admission-rejected` | the scheduler places pods on a node and its kubelet refuses them, usually because a device plugin reports devices unhealthy that the node still advertises. The ReplicaSet replaces each pod on the same node, so rejected pods pile up | (cluster admin) cordon the node (`kubectl cordon <node>`), then fix its devices: the device plugin, the GPU operator, node remediation. Delete the rejected pods, selected by the variant's pod labels: `kubectl delete pods -n <ns> -l <key>=<value> --field-selector=status.phase=Failed` |
   | `unschedulable` | no node fits; the line carries the scheduler's message, for example `Insufficient nvidia.com/gpu` | free GPUs, or lower the model's max; see [GPUs held](#gpus-held-or-quota-spent) |
   | `scheduling-gated` | Kueue has not admitted the pods | see [Kueue borrowing alerts](#kueue-borrowing-alerts) and [GPUs held](#gpus-held-or-quota-spent) |
   | `image-pull` | the image does not pull | check the image name and the pull secret |
   | `crash-loop` | the engine starts and exits; the line has the last exit reason | `kubectl logs -n <ns> <pod> --previous` |
   | `container-config` | the container cannot be created: a missing Secret or ConfigMap | `kubectl describe pod -n <ns> <pod>` |
   | `failed` | pods ended Failed for another reason (evicted, killed) | `kubectl describe pod -n <ns> <pod>` |
   | `not-ready` | the engine runs and its readiness probe does not pass | the engine's log; a node with broken networking hangs a multi-GPU engine here |
   | `starting` | pods are still pulling or loading, slower than usual | see [Preparing a workload](workload-preparation.md) |
   | `no-pods` | the workload controller created no pods | `kubectl get events -n <ns> --field-selector reason=FailedCreate`; often a ResourceQuota |
   | `unknown` | the controller could not list the pods | the controller's log |

**What the scaling manager does.** It counts only Ready replicas as supply.
Pods that are rejected, unschedulable, gated or failing are not counted as on
their way either, and neither is a pod that has not become Ready in twice its
role's start time (at least 5 minutes), so the controller orders replacements.
On a cold node, where pulling the image or the weights takes longer than
usual, that can order one replica too many; it is removed once both arrive. That last rule
applies only once the start time is measured or declared on the ScaledObject,
and not to LeaderWorkerSet groups of more than one pod. It
does not cordon, taint or steer pods away from a node: node health is the
platform's to judge, for every workload on the node at once.

The report lifts when a replica arrives (a `ReplicasArrived` event); the
variant must then keep what it asked for for a minute before its record is
dropped. It restarts its clock when the controller restarts.

## GPUs held or quota spent

**Symptom**: the controller wants more replicas and does not get them, or a
model cannot grow while others hold GPUs.

| signal | means |
| --- | --- |
| `ResourceConstrained` Warning Event on the ScaledObject | a limiter capped this cycle's decision |
| `llmsm_decisions_limited_total` rising | same, as a counter per `limiter_name` |
| `llmsm_available_gpus` | GPUs the `gpu-inventory` limiter sees per accelerator type |
| `llmsm_unattributed_gpus > 0` | GPUs held by workloads whose accelerator did not resolve, charged to no pool, so every pool looks freer than it is |
| `llmsm_model_scaling_blocked{reason="quota-short"}` | under the utilization-share optimizer, the whole group is short |
| A Kueue-backed namespace stops below its ClusterQueue's `nominalQuota`; a non-zero `charge` on its rows in the `Kueue borrowing applied` log line | other workloads Kueue admitted in the queue (a training job, another namespace on a shared queue) hold that much of it, and the figure is charged with it. Expected: Kueue would hold more replicas pending. See [What a quota is charged](quota-limiter.md#what-a-quota-is-charged) |
| `GPU constraint provider skipped; the other limiters still bound scaling` in the log, `llmsm_constraint_provider_skipped == 1` | a declared limiter is left out of decisions; the others still bound, but nothing checks what it would deny. `reason`: `unobserved`: its GPU usage is not observed yet. A Kueue-backed quota entry that has never read Kueue is not skipped: it still bounds with its finite caps, and shows as `llmsm_kueue_never_read` instead (see [never read](#a-kueue-backed-quota-was-never-read)). Other reasons: `failed` (it could not compute, e.g. a Kueue read or a node list failed; the log line says why), `node_read_denied` (`gpu-inventory` beside a quota, no node read: grant it with `make setup-prereqs`), `no_constraints` (the limiter answered with no figures at all; the shipped limiters always answer, so report it as a bug with the log line). `GPU constraint provider bounds scaling again` ends it |
| `Physical limiter: replicas are not fitted to nodes this cycle` | the physical limiter bounds scaling but no node snapshot younger than 2 minutes exists, so replicas are fitted to the pool only, as before node fit; `reason` says why. Usually the GPU usage observation is failing (the same cause skips the provider soon after). `Physical limiter: replicas are fitted to nodes again` ends it. See [A replica must fit one node](gpu-limiter.md#a-replica-must-fit-one-node) |
| A model with free GPUs in `llmsm_available_gpus` does not grow; `ResourceConstrained` on its ScaledObject ends `(limited by node-fit)`; `llmsm_decisions_limited_total{limiter_name="node-fit"}` rising | the free GPUs are split across nodes in holes smaller than one replica (or one pod of it), on nodes tainted against it, or held for a replica still starting (the in-flight hold: up to 5 minutes, or a Kueue flavor's `placementTimeout` when longer, tripled while a cluster-autoscaler scale-up is pending): with the physical limiter a replica must fit one node. A P/D model needs a node for a prefill **and** a decode replica. Nothing to fix in the scaling manager; free a node, or use smaller replicas. See [A replica must fit one node](gpu-limiter.md#a-replica-must-fit-one-node) |
| A new group of an exclusive-topology LeaderWorkerSet stays Pending (`FailedScheduling` on pod affinity), and `llmsm_pod_access_denied` is 1 | a namespace-scoped controller that may not list Pods cluster-wide sees only its own namespace's Pods, so it misses other namespaces' LeaderWorkerSet groups. A topology domain where only such a group runs looks free, and a group is ordered into it. Grant `list` on `pods` cluster-wide. See [When policy demands a limiter the controller cannot serve](gpu-limiter.md#when-policy-demands-a-limiter-the-controller-cannot-serve) |
| `ResourceConstrained` ends `(limited by pd-pair-borrows-whole)`; `llmsm_decisions_limited_total{limiter_name="pd-pair-borrows-whole"}` rising | Kueue borrowing: the model's next P/D pair would put one role on guaranteed and the other on borrowed capacity, and a pair borrows only whole. The GPUs are there; the rule holds the pair back, because Kueue could reclaim one half alone. It grows once a whole pair fits borrowed capacity, or guaranteed capacity holds both roles. See [Cohort borrowing](quota-limiter.md#cohort-borrowing) |
| A Job's pods fail to create (`FailedCreate`, `exceeded quota`) in a namespace where serving pods wait at Kueue's admission gate | a `ResourceQuota` counts gated pods, Kueue does not. A serving replica ordered past what Kueue admits holds the namespace's `ResourceQuota` while it waits, and the Job Kueue did admit cannot create its pods. Find the gated pods with `kubectl get pods -n <ns> -o jsonpath='{range .items[?(@.spec.schedulingGates)]}{.metadata.name}{"\n"}{end}'`, and lower the serving model's `maxReplicaCount` so it stops ordering past Kueue's grant |
| `Upgrade note (transitional): this policy declares a physical GPU limiter and quotas, and both now bound scaling` | expected once after upgrading a policy that declares both kinds: the listed variants get a different target than the quota alone gave them, because the GPUs that exist now bound them too. Nothing to fix unless the physical bound is not wanted; then drop the `gpu-inventory` entry. Logged only when the set of variants changes, and removed in the next release |

A **fully** spent quota shows the same signals: a model the last GPUs did not
reach gets the `ResourceConstrained` Event and counts in
`llmsm_decisions_limited_total`, named after the limiter that ran out, though its
decision is `no-change`. The `scaling-decision` line carries the same name as
`limitedBy`. To see where the GPUs went, compare the quota with what the models
hold. First find where the limiters come
from: when a policy namespace governs this controller (`scaling-manager-policy` by default),
the limiters there apply and any in the controller's own ConfigMap are ignored:

```bash
$LOGS | grep -E 'Cluster policy comes from|Loaded cluster policy from the policy namespace|Ignoring limiters in the controller.s own ConfigMap' | tail -5
kubectl get configmap scaling-manager-scaling-policy-config -n "$NS" -o yaml | grep -A10 limiters
kubectl get configmap scaling-manager-scaling-policy-config -n scaling-manager-policy -o yaml | grep -A10 limiters   # (cluster admin) the policy namespace, if the log names another, use that
kubectl get pods -n <ns> -o custom-columns='NAME:.metadata.name,GPUS:.spec.containers[*].resources.limits.nvidia\.com/gpu'
```

What to do:

- Raise the quota, or free GPUs by lowering another model's `minReplicaCount`
  or `maxReplicaCount`. Lowering a quota does not evict: models move back under
  it only as they scale down.
- Resolve accelerators: set a GPU product `nodeSelector` or `nodeAffinity` on
  each workload (`AcceleratorNotResolved` Event names them).
- A `gpu-inventory` limiter counts allocatable GPUs on nodes, not GPUs free
  for scheduling.
- `LLMSMGPUResourceExhausted` (zero allocatable GPUs of a type): **(cluster admin)**
  check what the nodes advertise and that the device plugin runs on them. A node
  that is NotReady, or has no running device plugin, advertises zero.
  ```bash
  kubectl get nodes -L nvidia.com/gpu.product \
    -o custom-columns='NAME:.metadata.name,READY:.status.conditions[?(@.type=="Ready")].status,GPUS:.status.allocatable.nvidia\.com/gpu'
  kubectl get pods -A -o wide | grep -i device-plugin
  ```
  On AMD nodes read `amd\.com/gpu` instead.

See [the GPU limiter](gpu-limiter.md) and [the quota limiter](quota-limiter.md).

## Replicas dropped under Kueue borrowing

**Symptom**: a model on a Kueue quota, usually one that counts borrowing, went
from, say, 6 to 4 replicas, and nobody lowered it.

There are four causes, five with `releaseToNonReclaimingLenders`. Check them
in this order; the first that matches is
the answer.

| cause | how to tell |
| --- | --- |
| 1. Kueue preempted pods | `llmsm_model_scaling_blocked{reason="lender-reclaimed"}` for the model; `llmsm_kueue_preempted_pods_total` rising; a Workload evicted with reason `Preempted` |
| 2. A replica did not place | `reason="borrow-unplaced"`; `llmsm_kueue_unplaced_pods` for the variant; a `BorrowedCapacityReleased` Event with cause `placement-timeout`. A replica a lender grew into its own lent-out nominal, ordered without a free node because Kueue was to preempt a borrower for it, is released the same way when it never places. On an entry that counts no borrowing (`countBorrowable: false`, a queue in no cohort), a replica Kueue held at its admission gate, waiting for quota, past `placementTimeout` is released too: its Event has cause `kueue-gate`, and `llmsm_borrow_releases_total{cause="kueue-gate"}` counts it. If Kueue was preempting lower-priority work in the queue for it, raise `placementTimeout` above that work's termination grace period |
| 3. Another model here reclaimed the nominal it borrowed | `$LOGS \| grep 'Kueue reclaim: a model of this controller grows'` names the variant (`replicasByVariant`). A model of a lending namespace in the same cohort grew into nominal its queue lent out, and Kueue preempts a borrowed replica to admit it, so the borrower gives the replica back in the same cycle. When a wake from zero grew it, the borrower gives it back in the next cycle. Expected; the borrower borrows again when the cohort has free GPUs |
| 3b. Handed back to a waiting lender | `reason="released-to-lender"` while it is in flight; a Normal `BorrowedCapacityReleased` Event with cause `lender-waiting` naming the lender's ClusterQueue; `llmsm_borrow_releases_total{cause="lender-waiting"}`. Only with `releaseToNonReclaimingLenders` on: a lender Kueue does not reclaim for waited for what this model borrowed. Expected; the model borrows nothing new in that cohort for `borrowCooldown` |
| 4. Demand fell | none of the above; the model's `scaling-decision` line shows `tgt` below `curr` at low `util` ([cycle log](cycle-log.md)) |

Commands, in the same order:

```bash
kubectl get workloads.kueue.x-k8s.io -n <ns> -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.conditions[?(@.type=="Evicted")].reason}{"\n"}{end}'
kubectl get events -n <ns> --field-selector reason=BorrowedCapacityReleased
$LOGS | grep -E "Releasing borrowed capacity|Releasing replicas held at Kueue|Kueue preempted a pod" | tail
kubectl get pods -n <ns> --field-selector status.phase=Pending
```

To see the budget the controller used, per quota entry, namespace and
accelerator (`guaranteed`, `borrowable`, `used`, and the `reason` borrowable is
0):

```bash
kubectl get configmap scaling-manager-controller-status -n "$NS" -o jsonpath='{.data.limiterBudgets}'
```

What to do:

- **Preempted or released, often** (`LLMSMKueueBorrowThrashing`): the model
  keeps growing onto capacity its lenders take back. Raise its ClusterQueue's
  `nominalQuota`, lengthen `borrowCooldown`, or set `countBorrowable: false` on
  the quota entry.
- **Did not place**: a replica waiting for a node the cluster autoscaler is
  adding counts as unplaced. The placement timeout waits up to three times as
  long while the autoscaler reports `TriggeredScaleUp` on the pod. If new nodes
  take longer than that on your cluster, raise `placementTimeout`, or borrowed
  replicas are given back while their node is still coming.
- **A lender's replica stays Pending after Kueue preempted a borrower**:
  Kueue picks the borrowers to preempt by priority, not by node. A lender
  growing into the nominal it lent out gets its quota back, but the GPUs
  freed may not form a node its replica fits: two 4-GPU borrowers preempted
  on two different nodes free no 8-GPU node, and a borrower that was itself
  `Pending` frees none. The scaling manager orders such a replica without a
  free node, so it watches it under the placement timeout: if it never
  places, it is released (`borrow-unplaced`), and the model's growth into
  lent-out nominal needs a free node until `borrowCooldown` ends. To avoid it,
  keep borrowed replicas whole-node in a cohort of whole-node lenders, or
  leave a node free for the lender.
- **A prefill stays unplaced after a partner was released**: when a P/D
  model's last prefill does not place, the scaling manager releases a decode
  to free GPUs for it. The freed GPUs may sit on nodes the prefill cannot use,
  for example a prefill pinned to RDMA nodes. It then stays `Pending`, and
  `LLMSMKueuePodsUnplaced` fires. Check the pod's scheduling message with
  `kubectl describe pod`; free or add a node it can use.
- **Borrowing is frozen as `stale`**: see
  [LLMSMKueueReaderStale](#llmsmkueuereaderstale).
- **The Kueue controller is down** (reason `kueue-controller-down`): see
  [LLMSMKueueControllerDown](#llmsmkueuecontrollerdown).
- **A lender waits past the cooldown**: see
  [LLMSMKueueLenderWaitingPastCooldown](#llmsmkueuelenderwaitingpastcooldown).
- **Pods refused by a ResourceQuota**: no shipped alert covers this. No
  scaling-manager metric carries the refusal, and the shipped alerts depend on
  no kube-state-metrics series (`kube_resourcequota` would). Check by hand:
  `kubectl get events -n <ns> --field-selector reason=FailedCreate | grep -i quota`.

Timings are in [installer options](install-options.md#kueue-borrowing-timings); the
series in [Prometheus](prometheus.md#kueue-borrowing-metrics).

## A Kueue-backed quota was never read

**Symptom**: `LLMSMKueueNeverRead` fires; `llmsm_kueue_never_read{limiter_name}`
is 1.

The quota entry has `kueue.enabled: true` and caps at least one accelerator
type at `-1`, so Kueue is meant to supply that figure. No Kueue read has
succeeded since the controller started, so a type at `-1` is bounded only by
the other limiters, and borrowing is not counted. The entry's finite caps still
bound, so it is not reported as a skipped provider.

This is not fail-closed, and it is not over-allocation. The other limiters
still bound, and Kueue still gates every pod past its quota at admission, so
replicas ordered past Kueue's quota wait as gated pods. The cost is churn:
replicas created, held Pending at Kueue's gate, and their GPUs not delivered.

```bash
$LOGS | grep 'external quota source unreadable and never read' | tail -3
kubectl get crd clusterqueues.kueue.x-k8s.io localqueues.kueue.x-k8s.io resourceflavors.kueue.x-k8s.io
kubectl auth can-i list clusterqueues.kueue.x-k8s.io \
  --as=system:serviceaccount:<controller-namespace>:<controller-serviceaccount>
```

What to do:

- **CRDs absent**: Kueue is not installed. Install it, or set
  `kueue.enabled: false` and give the type a number.
- **Forbidden**: re-run the install so the controller's ClusterRole carries
  the Kueue reads (see [the quota limiter](quota-limiter.md)).
- **Meanwhile**: replace `-1` with a number in the entry to bound the type.

The scaling manager does not refuse to scale while the entry is unread, by
design: see above.

## Borrowing is withheld

**Symptom**: a model on a Kueue quota stops at its nominal quota (or its
guaranteed figure) while its cohort has idle GPUs;
`llmsm_quota_borrow_withheld == 1` names a reason.

```bash
kubectl get configmap scaling-manager-controller-status -n "$NS" -o jsonpath='{.data.limiterBudgets}' \
  | jq -c '.entries[] | select(.reason) | {namespace, accelerator, reason}'
# the line reads "applied", or "frozen at the last figures" while stale or Kueue is down
$LOGS | grep -E 'Kueue borrowing applied|borrowing frozen at the last figures' | tail -1
```

Each namespace shows one reason: the first in this table that applies. Every
reason below is published on `llmsm_quota_borrow_withheld`. "Re-run the admin
phase" means a cluster admin runs `NAMESPACE=<ns> make setup-prereqs` with the
variables the install used, adding `KUEUE_NAMESPACE=<kueue-ns>` where Kueue
runs elsewhere than `kueue-system`. `<controller SA>` is
`system:serviceaccount:$NS:scaling-manager-controller-manager`; `<kueue-ns>` is where
Kueue runs.

**Withheld**: borrowable is 0, and the namespace is capped at its nominal
quota, as with `countBorrowable: false`. One that holds borrowed capacity now
is frozen at its guaranteed figure instead, until it scales down.

| reason | what it means | what to do |
| --- | --- | --- |
| `not-selected` | the entry's `borrowNamespaces` is set and does not list this namespace | add it to `borrowNamespaces`, or remove the list to borrow everywhere ([pilot](../guides/kueue-borrowing/#pilot-on-a-few-namespaces)) |
| `lenders-unreadable` | the controller cannot list Kueue Workloads in every namespace (a namespace-scoped install whose admin phase predates the grant or whose policy did not count borrowing when it ran, a Forbidden, a failed list), so it could not see a lender wait. A read revoked while the controller runs shows here within about 5 minutes. Granted again, borrowing resumes at the next check, while the Workload cache may still hold what it last listed before the revoke: up to about 30 more seconds, until its watch re-lists, a lender's Workload created in the gap is not seen | **(cluster admin)** re-run the admin phase with the install's `LLMSM_LIMITER` and `LLMSM_QUOTA_KUEUE`: it grants the cluster-wide Workload read when that policy counts borrowing. `kubectl auth can-i list workloads.kueue.x-k8s.io --all-namespaces --as=<controller SA>` must then say yes. An install that must not read other namespaces cannot borrow safely: set `countBorrowable: false` |
| `not-kueue-managed` | a GPU pod in the namespace is not backed by a Workload with quota reserved, owned by a kind a Kueue integration manages; or the controller may not read the pod's owner | find it: `kubectl get workloads.kueue.x-k8s.io -n <ns>` against `kubectl get pods -n <ns>`. Put the workload behind a LocalQueue (`kueue.x-k8s.io/queue-name`), or move it out of the namespace. For a Forbidden owner read, re-run the admin phase |
| `resourcequota-unreadable` | the namespace's ResourceQuotas cannot be read: Forbidden, or failing for five refresh intervals | `kubectl auth can-i list resourcequotas -n <ns> --as=<controller SA>`; re-run the admin phase |
| `no-gpu-bound` | nothing checks that borrowed GPUs exist: no `gpu-inventory` limiter, and no GPU `ResourceQuota` at most nominal plus `borrowingLimit` | declare one ([prerequisites](../guides/kueue-borrowing/#prerequisites)) |
| `multi-queue-namespace` | more than one of the namespace's GPU ClusterQueues grants this accelerator type (a flavor without a product label grants every type). The controller does not read which one a variant uses, so the type is capped at the smallest single queue's figure, not at their sum. A type one queue grants is not affected | `kubectl get localqueues -n <ns>` lists them. Move serving to a namespace with one LocalQueue, or point every GPU LocalQueue of the namespace at one ClusterQueue |
| `kueue-version-unknown` | the `kueue-controller-manager` Deployment was read, but its image carries no version tag (a digest-only image, say) | check the image: `kubectl get deploy kueue-controller-manager -n <kueue-ns> -o jsonpath='{.spec.template.spec.containers[*].image}'`. If it runs a [tested version](quota-limiter.md#supported-kueue-versions), set `kueue.assumeTestedVersion: true` on the entry |
| `kueue-version-untested` | Kueue runs a release outside the tested range | run a [tested version](quota-limiter.md#supported-kueue-versions); the nominal cap applies meanwhile |
| `no-cohort` | the namespace's ClusterQueue is in no cohort, so there is nothing to borrow from | set `spec.cohortName` on the ClusterQueue, if borrowing is wanted |
| `inactive` | the ClusterQueue admits nothing: `stopPolicy` is `Hold` or `HoldAndDrain`, or it names a flavor that does not exist | `kubectl get clusterqueue <cq> -o yaml`: read its `Active` condition |
| `malformed` | a `nominalQuota`, `borrowingLimit` or `lendingLimit` of the queue does not parse | fix the quantity on the ClusterQueue |
| `no-status` | a queue in the cohort has no reservation status yet | wait one refresh; if it stays, check that Kueue's controller is reconciling (its log) |
| `hierarchical-cohort` | the cohort has a parent or child Cohort | not supported: flatten the cohort, or set `countBorrowable: false` |
| `hierarchy-unknown` | Cohort objects cannot be read, so a nested cohort cannot be ruled out | `kubectl auth can-i list cohorts.kueue.x-k8s.io --as=<controller SA>`; re-run the admin phase |
| `effective-quotas` | a queue in the cohort uses `status.effectiveQuotas` | not supported |
| `fair-sharing` | Kueue Fair Sharing is on | not supported |
| `topology-aware` | a GPU flavor in the cohort has a `topologyName` (Topology-Aware Scheduling) | not supported |
| `admission-checks` | a queue in the cohort has admission checks, MultiKueue included | not supported |
| `borrow-within-cohort` | a queue in the cohort sets `preemption.borrowWithinCohort` other than `Never`, so a borrower could preempt another queue's work | set `borrowWithinCohort.policy: Never` (or remove it) on every queue in the cohort |
| `flavor-unpinned` | more than one flavor of the queue offers the GPU, and a variant's pod template does not select the flavor's `nodeLabels`, so Kueue could admit it on another flavor than the one counted. A queue with one GPU flavor never shows it | add the flavor's `nodeLabels` to the variant's `nodeSelector` |
| `co-resource-bound` | the GPU flavor's resource group also covers other resources (CPU, memory) and a variant's per-replica request for one of them cannot be read from its pod template | set requests for every covered resource on the variant's containers |

**Frozen**: nothing new is borrowed, the last figures are kept, and nothing
borrowed is taken away.

| reason | what it means | what to do |
| --- | --- | --- |
| `stale` | the last Kueue read failed, or is older than twice `refreshInterval`; or one namespace's ResourceQuota read is failing (for five refresh intervals at most; then `resourcequota-unreadable`) | `$LOGS \| grep 'external quota source unreadable'` names the read; usually RBAC or a missing CRD. Alerts `LLMSMKueueReaderStale` (per entry) and `LLMSMKueueReaderStaleNamespace` |
| `kueue-controller-down` | Kueue's leader Lease was not renewed within twice its `leaseDuration` (with no Lease, the Deployment has no ready replica), or the controller cannot read the Deployment or the Lease at all: never found, or Forbidden for want of the Role in the Kueue namespace | see [LLMSMKueueControllerDown](#llmsmkueuecontrollerdown): check Kueue runs, then the controller's read of its Deployment and Lease in `<kueue-ns>`; re-run the admin phase. Kueue elsewhere: set `kueue.controllerNamespace` too |

**Counted, but 0 this cycle**: borrowing is on, and there is nothing to draw.

| reason | what it means | what to do |
| --- | --- | --- |
| `lender-cannot-reclaim` | the cohort's only unused capacity belongs to lenders Kueue would not reclaim for: `reclaimWithinCohort: Never`, or `LowerPriority` whose Workloads do not outrank this model's. A `LowerPriority` lender with no GPU Workloads at all (idle) has no priority to compare, so it counts as cannot-reclaim too, even though its capacity is free. The namespace stays counted, at its guaranteed figure | set `reclaimWithinCohort: Any` on the lender's ClusterQueue, if serving may use its capacity; or give the serving model a lower `WorkloadPriorityClass` than the lender; or, experimental, set `releaseToNonReclaimingLenders: true` on the quota entry so the scaling manager counts that capacity and gives it back when the lender waits |
| `lender-waiting` | a lender waits for capacity it lent. What is borrowed stays until Kueue preempts it; nothing new is borrowed in the cohort, until `borrowCooldown` after the wait ends | nothing: Kueue reclaims for the lender. If it lasts, see [LLMSMKueueLenderWaitingPastCooldown](#llmsmkueuelenderwaitingpastcooldown) |
| `cohort-pool-empty` | the cohort's free pool holds no GPUs, after what is in flight and held at Kueue's gate | nothing: the cohort is in use |
| `no-borrow-cap` | `borrowingLimit`, the static entry or the namespace ResourceQuota stops the namespace at guaranteed | raise the one that binds, if borrowing is wanted |
| `preemptions-unreadable` | Kueue's preemptions in the namespace could not be read this cycle | transient; if it repeats, check the controller's `get`/`list`/`watch` on Workloads and pods |

Two more labels you may meet:

- `nominal-lent-out` is not a withheld reason. It qualifies a guaranteed
  figure below nominal: a peer holds part of the queue's nominal and need not
  give it back. On `llmsm_model_scaling_blocked`, it marks a serving model
  capped for that reason, and `wake-nominal-lent-out` a parked model that
  cannot wake for it. To get the nominal back, set `reclaimWithinCohort:
  Any` on the queue.
- `borrow-namespaces-split` is a warning in the log: two Kueue entries govern
  one cohort and only one sets `borrowNamespaces`. Nothing is withheld; set
  the list on both entries, or on neither.

## A model runs past its Kueue nominal quota

**Symptom**: a model holds more GPUs than its ClusterQueue's `nominalQuota`.

This is borrowing, on by default for a namespace-scope quota entry with
`kueue.enabled`. Confirm it:

```bash
kubectl get configmap scaling-manager-controller-status -n "$NS" -o jsonpath='{.data.limiterBudgets}' \
  | jq -c '.entries[] | select(.namespace == "<ns>") | {accelerator, guaranteed, borrowable, used}'
kubectl get clusterqueue <cq> -o jsonpath='{.status.flavorsReservation}'
```

`used` above `guaranteed`, and Kueue's own `borrowed` above 0, is a model on
borrowed capacity. `llmsm_kueue_borrowed_gpus` shows what this controller holds
borrowed, per cohort and flavor.

What to do, if it is not wanted:

- Set `countBorrowable: false` on the entry, or pilot with
  `borrowNamespaces` ([pilot](../guides/kueue-borrowing/#pilot-on-a-few-namespaces),
  [turn off](../guides/kueue-borrowing/#cleanup)). This
  evicts nothing: the cap only stops growth, and models move back under
  nominal as they scale down.
- To hand GPUs back now, lower the model's `maxReplicaCount` on its
  ScaledObject.
- To stop a queue borrowing for anyone, set its `borrowingLimit` to 0 in
  Kueue.

## Kueue borrowing alerts

Runbooks for the alerts on Kueue borrowing. `LLMSMKueuePodsUnplaced` and
`LLMSMKueueBorrowThrashing` point at
[replicas dropped](#replicas-dropped-under-kueue-borrowing);
`LLMSMKueueNeverRead` at [never read](#a-kueue-backed-quota-was-never-read).
In the commands, `<kueue-ns>` is where Kueue runs: `kueue-system`, or the
entry's `kueue.controllerNamespace`.

### LLMSMKueueReaderStale

**Fires when** borrowing has been frozen as `stale` for 5 minutes. Nothing new
is borrowed and nothing is given back. Two alerts, so one fault pages once:

- **`LLMSMKueueReaderStale`**, one per quota entry, while two or more of its
  namespaces are stale. Its value is how many. The entry's last Kueue read
  failed, or is older than twice `refreshInterval`.
- **`LLMSMKueueReaderStaleNamespace`**, one per namespace, only while it is the
  entry's only stale one. Either the entry covers that namespace alone and
  its Kueue read failed, or the namespace's ResourceQuota read is failing.
  A failing ResourceQuota read becomes `resourcequota-unreadable` after five
  refresh intervals, so at the default 30s it never reaches this alert; it
  does only with a `refreshInterval` above one minute.

`llmsm_quota_borrow_withheld{reason="stale"}` lists the frozen namespaces.

```bash
$LOGS | grep 'external quota source unreadable' | tail -3
kubectl auth can-i list resourcequotas -n <namespace> --as=system:serviceaccount:$NS:scaling-manager-controller-manager
```

The log line names the read that failed; usually RBAC or a missing CRD. To
hand capacity back by hand meanwhile, lower the borrowing model's
`maxReplicaCount` on its ScaledObject, or set `countBorrowable: false` on the
entry, which caps the namespace at nominal.

### LLMSMKueueControllerDown

**Fires when** borrowing has been frozen as `kueue-controller-down` for 5
minutes: Kueue's API answers, but no running Kueue controller is seen.

Nothing new is borrowed, nothing is given back, and nothing borrowed is taken
away. Kueue itself admits and preempts nothing while it is down.

```bash
kubectl get deploy kueue-controller-manager -n <kueue-ns>
kubectl get lease c1f6bfd2.kueue.x-k8s.io -n <kueue-ns> -o jsonpath='{.spec.renewTime}{"\n"}'
kubectl auth can-i get deployments/kueue-controller-manager -n <kueue-ns> \
  --as=system:serviceaccount:$NS:scaling-manager-controller-manager
kubectl auth can-i get leases.coordination.k8s.io/c1f6bfd2.kueue.x-k8s.io -n <kueue-ns> \
  --as=system:serviceaccount:$NS:scaling-manager-controller-manager
```

- **Kueue is not running**, or its Lease is not renewed: fix Kueue.
- **`no` above**: a namespace-scoped install needs the Role in the Kueue
  namespace. A cluster admin runs `NAMESPACE=<namespace>
  KUEUE_NAMESPACE=<kueue-ns> make setup-prereqs`, with the other variables the
  install used.
- **Kueue runs elsewhere than `kueue-system`**: set
  `kueue.controllerNamespace` on the entry.
- **Kueue runs with a custom leader-election ID**: the scaling manager reads
  only the default Lease, `c1f6bfd2.kueue.x-k8s.io`, so such a Kueue always
  reads as down. Borrowing cannot be counted there; set
  `countBorrowable: false`.

### LLMSMKueueBorrowDrift

**Fires when** `llmsm_kueue_borrow_drift_gpus` is above 0 for 15 minutes: for a
ClusterQueue, the borrowed GPUs the scaling manager computes (usage past
nominal) differ from Kueue's own `status.flavorsReservation` borrowed figure.

Borrowing still runs. The figures it counts are from a model of Kueue's
accounting, and that model no longer matches this cohort, so borrowable may be
too high or too low.

```bash
kubectl get clusterqueue <cluster_queue> -o jsonpath='{.status.flavorsReservation}'
kubectl get configmap scaling-manager-controller-status -n "$NS" -o jsonpath='{.data.limiterBudgets}' | jq -c '.entries[]'
$LOGS | grep -E 'Kueue borrowing applied|borrowing frozen at the last figures' | tail -1     # kueueBorrowed per queue row
```

Usual causes: a Kueue feature borrowing does not detect (`waitForPodsReady`
with `blockAdmission`), or a Kueue release whose accounting changed. Brief
drift while Kueue admits or preempts is normal; 15 minutes is not. If it
persists, set `countBorrowable: false` on the entry and report the two
figures.

### LLMSMKueueVersionUnknown

**Fires when** `llmsm_kueue_controller_version_known` has been 0 for 10 minutes,
per controller instance: the controller cannot tell which Kueue release runs,
and withholds borrowing as `kueue-version-unknown`.

The gauge is 1 once the version is read, or when the entry sets
`kueue.assumeTestedVersion: true`. It is published only while some quota
entry counts borrowing, so a cluster with borrowing off never fires. A
Deployment that cannot be read also sets it to 0, but freezes borrowing as
`kueue-controller-down`; this alert then stays quiet and
[LLMSMKueueControllerDown](#llmsmkueuecontrollerdown) pages instead.

```bash
kubectl get deploy kueue-controller-manager -n <kueue-ns> \
  -o jsonpath='{.spec.template.spec.containers[*].image}{"\n"}'
kubectl auth can-i get deployments/kueue-controller-manager -n <kueue-ns> \
  --as=system:serviceaccount:$NS:scaling-manager-controller-manager
```

- **The image has no version tag** (a digest only): if the release is a
  [tested one](quota-limiter.md#supported-kueue-versions), set
  `kueue.assumeTestedVersion: true` on the entry. The alert clears.
- **The Deployment cannot be read** (`no` above, or not found): borrowing is
  frozen as `kueue-controller-down`, which `assumeTestedVersion` does not
  lift. See [LLMSMKueueControllerDown](#llmsmkueuecontrollerdown).

### LLMSMKueueVersionUntested

**Fires when** (severity `info`) Kueue has run a release outside the
[tested range](quota-limiter.md#supported-kueue-versions) for 30 minutes.

Borrowing is withheld (`kueue-version-untested`): every namespace stays at
its nominal quota, and nothing is evicted. Run a tested release to count
borrowing again. `assumeTestedVersion` does not lift this reason: it only
stands in for a version that cannot be read.

### LLMSMKueueLenderWaitingPastCooldown

**Fires when** a lender ClusterQueue has waited for capacity it lent longer than
`llmsm_kueue_borrow_cooldown_seconds` (the configured `borrowCooldown`), while a
namespace this controller governs still borrows in its cohort. In a cohort
whose quota entries set `releaseToNonReclaimingLenders`, it waits also for
that cohort's `llmsm_kueue_borrow_release_latency_seconds`, the time a release
there takes to land (at most 30 minutes); every other cohort pages at the
cooldown.

By default the scaling manager counts only what Kueue would reclaim for its
lender, so Kueue is expected to preempt for it. New borrowing in the cohort
stopped at the first sighting (reason `lender-waiting`), and the scaling
manager hands nothing back itself.

With `releaseToNonReclaimingLenders` on, it hands a lender Kueue does not
reclaim for (`Never`, or `LowerPriority` below the model) what it waits for.
Check that it did:

```bash
$LOGS | grep 'Releasing borrowed capacity' | grep 'lender-waiting'
kubectl get events -n <borrowing ns> --field-selector reason=BorrowedCapacityReleased
kubectl get events -n <borrowing ns> --field-selector reason=LenderReleaseBlocked
```

A `LenderReleaseBlocked` Event, or
`llmsm_kueue_lender_release_blocked{cluster_queue="<lender>"}`, says why
nothing was handed back:

- `unservable`: what this controller can give back on the lender's flavor,
  in whole units and never below `minReplicas` or a guaranteed figure, would
  not admit the lender's next Workload -- the rest of what it waits for is
  held by a borrower this controller does not govern, or a model's smallest
  unit is far larger than the need. Nothing is handed back, so nothing sits
  idle. Free the rest by hand, or set `reclaimWithinCohort: Any` on the
  lender.
- `taken-by-another-borrower`: a release landed, but another borrower took
  the GPUs before Kueue admitted the lender. Nothing more is handed to it
  while it waits.

A release line and no block, but the lender still waits: the release has not
landed yet (the model's scale-down window and termination grace).

No line of either kind: the lender's wait has not triggered a release yet
(two reads in a row, or a Workload waiting over a minute), its Workload is in
Kueue's requeue backoff, or it waits behind a `StrictFIFO` head that does not
fit. A ledger that cannot be read also holds every release
(`llmsm_kueue_borrow_ledger_unread`).

```bash
kubectl get workloads.kueue.x-k8s.io -n <lender namespace> \
  -o custom-columns='NAME:.metadata.name,PRIORITY:.spec.priority,ADMITTED:.status.conditions[?(@.type=="Admitted")].status'
kubectl describe workload <pending workload> -n <lender namespace>
```

A long wait usually means:

- the lender's pending Workload does not outrank the borrowers'
  (`LowerPriority`), so Kueue will not preempt for it;
- the GPUs it waits for are held by a borrower this controller does not
  govern;
- the pending Workload does not fit where the borrowed GPUs are (another
  flavor, or CPU or memory short).

To free capacity by hand, lower the borrowing model's `maxReplicaCount` on its
ScaledObject, or set `countBorrowable: false` on the quota entry. For a lender
on `Never` or a `LowerPriority` lender below the model, the opt-in
`releaseToNonReclaimingLenders: true` does it for you
([quota limiter](quota-limiter.md#lenders-kueue-does-not-reclaim-for)).

## EPP /metrics returns 500

**Symptom**: the controller log names an EPP pod that `returned status 500,
body "Authentication failed"`, every cycle. The EPP's own log says why:

```text
Failed to make webhook authenticator request: tokenreviews.authentication.k8s.io is forbidden:
User "system:serviceaccount:<ns>:<epp-sa>" cannot create resource "tokenreviews" ...
```

**Cause**: the EPP checks every `/metrics` scrape by asking the API server who
the caller is (a TokenReview) and whether it may read `/metrics` (a
SubjectAccessReview). It asks as its **own** ServiceAccount. When that
ServiceAccount may not create those reviews, the EPP cannot answer and returns
500, to the scaling manager and to Prometheus alike. A caller without the right
gets 401 or 403, never 500. llm-d's router chart grants this; an EPP installed
another way may not have it.

**Check** (`make check-prereqs` and `make verify-deployment` warn about it too):

```bash
kubectl auth can-i create tokenreviews.authentication.k8s.io --as=system:serviceaccount:<ns>:<epp-sa>
kubectl auth can-i create subjectaccessreviews.authorization.k8s.io --as=system:serviceaccount:<ns>:<epp-sa>
```

**Fix (cluster admin)**: grant it to the EPP of every InferencePool the
scaling manager manages. `DRY_RUN=true` prints the plan and the commands and
changes nothing.

```bash
make epp-metrics-auth NAMESPACE=<ns> DRY_RUN=true
make epp-metrics-auth NAMESPACE=<ns>
```

The EPP caches review results, so the 500 can last up to about 5 minutes after
the grant. Restarting the EPP pod clears it at once.

It finds each pool's endpoint picker Service, the Deployment behind it and the
ServiceAccount that Deployment runs as. It binds the ServiceAccounts that are
not already allowed, and those allowed only through another install's binding,
which that install's uninstall would remove. `make setup-prereqs` does the same
(`LLMSM_EPP_METRICS_AUTH=false` skips it), and `make undeploy-scaling-manager` removes what
either made.

- An EPP running as the namespace's `default` ServiceAccount is not bound: every
  pod there that names none would get the grant too. Give the EPP its own
  ServiceAccount, or pass `LLMSM_EPP_METRICS_AUTH_DEFAULT_SA=true`.
- A pool whose endpoint picker is not a Service is skipped with a warning;
  check its EPP by hand.

The script exits 1 while an EPP is left ungranted (for example, a pool whose
Service does not exist), including a `DRY_RUN=true` run that has something to
grant, as `scaledobjects-rewire` does. It exits 2 when the pools cannot be
listed, and 3 when one could not be checked. `make` reports any of these as
`Error <code>` and itself exits 2.

By hand, the same grant:

```bash
kubectl create clusterrole scaling-manager-epp-metrics-auth --verb=create \
  --resource=tokenreviews.authentication.k8s.io,subjectaccessreviews.authorization.k8s.io
kubectl create clusterrolebinding scaling-manager-epp-metrics-auth-<ns>-<epp-sa> \
  --clusterrole=scaling-manager-epp-metrics-auth --serviceaccount=<ns>:<epp-sa>
```

A binding made by hand has no label, so `make undeploy-scaling-manager` leaves it.

## Metrics stale or missing

**Symptom**: decisions look wrong or absent; a `MetricsUnavailable` Warning Event
on the ScaledObject; `LLMSMMetricsCollectionFailing` firing.

1. **Is Prometheus reachable?** `llmsm_metrics_collection_errors_total` rising, or
   Prometheus errors in the controller log, mean the query fails. Check the
   Prometheus URL and TLS settings ([Prometheus](prometheus.md#configuration)).
2. **Are the model pods scraped?** `llmsm_metrics_pods_discovered` should be above
   0 per model, and `llmsm_metrics_freshness_status{status="fresh"}` equal to the
   pod count.
   ```bash
   make verify-deployment
   kubectl get servicemonitor,podmonitor -n <ns>
   ```
   Then confirm the targets are up on Prometheus' `/targets` page.
3. **Requests queue for pods it cannot see?** `llmsm_unmeasured_queue > 0`, or an
   `UnattributedReadyPods` Warning Event (`<variant> has N ready pod(s) but none
   attributed`):
   ```bash
   kubectl get events -n <ns> --field-selector reason=UnattributedReadyPods
   ```
   The serving pods are not scraped, or their ownerReferences do not reach the
   scale target. On FMA, see [FMA launcher pods](operations.md#fma-launcher-pods).

While a variant's metrics are unavailable it keeps its current replica count.
Details: [Metrics health](metrics.md).

## Capacity priced high after a restart

A controller that restarts forgets what it measured, and prices each replica
from the deployment-derived capacity until the model saturates again; that is
higher than the measured figure, so the fleet is smaller and TTFT worse for a
while after every upgrade or leader change. `LEARNED_STATE_SNAPSHOT=true`
carries the measured state across ([installer options](install-options.md#learned-state-across-a-restart)).
With it on, `llmsm_learned_state_restores_total{outcome}` counts the variants by
how their state was restored, `llmsm_learned_state_snapshot_errors_total{operation}` the
failed reads and writes, and the log says why (logger `learned-state`):

- `Learned state: no snapshot to restore` -- the first start with the store,
  or after a flush. Expected once.
- `Learned state: snapshot restored` -- read back; `pendingVariants` wait for
  their first cycle, `aged`, `unusable` and `unattributable` count entries
  not restored, `startKeys` counts the start estimates read back, and
  `sightings` the replicas that may skip their wait if their Ready time has
  not moved. `Learned state: the snapshot is too old to keep its replica
  sightings` means the controller was away longer than 2 minutes from the last
  write, or a crash found an older document: every replica waits, as expected.
  Then, per variant on its first cycle, one of:
  - `learned state restored`;
  - `learned state restored without the ITL baseline: the engine image
    changed, the arguments did not` -- a new release rolled out while the
    controller was down. Capacity, throughput and start time are kept; the
    ITL line, and so the derived mu, is fitted again from fresh readings;
  - `learned state restored as lower-only figures: the variant's engine
    arguments changed, so its k2 windows become previous figures (P2-prior)
    for the buckets they were measured in` -- its flags changed while the
    controller was down. Expect it for every variant on the first restart
    after an upgrade that changes the `fingerprint_version` label on
    `llmsm_engine_config` (from v0.10.2 or earlier, which use 3); a variant
    whose flags were only partly read logs the `unread configuration` line
    below instead. The old capacity is used only where it is lower, and
    expires (30 minutes of serving from a bucket's first use, then a 6-hour
    relaxation). The old service rate comes back too, and holds the
    throughput floor hold-only -- it may keep the fleet, never grow it -- for
    the same 30 minutes plus 6 hours of serving at most, until the new flags
    measure their own. A saturated throughput already measured under the
    flags it runs now -- a rollback made while the controller was down -- is
    kept as its own;
  - `learned state restored under the unread configuration: ...` -- a flag
    such as `--max-num-seqs $VLLM_MAX_NUM_SEQS` whose value comes from an
    `envFrom`. Its windows are its own only if the variant runs the same
    unread configuration, and lower-only figures otherwise (with the old
    service rate holding the floor hold-only, as above).
    `llmsm_engine_config`'s `unresolved` label names the flag;
  - `learned state restored as lower-only figures: the document recorded no
    engine arguments and its configuration differs, ...` -- a snapshot
    written by an older release. Expect it for every variant after an upgrade
    from a release that did not record engine arguments. Only the k2 is kept;
    the old service rate is not;
  - `learned state restored as a hold-only service rate: no k2 window was
    recent enough, ...` -- a lower-only case where no k2 could be kept, but
    the old saturated throughput could: it holds the throughput floor,
    hold-only, until the new arguments measure their own. Nothing to do;
  - `learned state not restored: the variant's engine configuration changed,
    and no k2 window was recent enough, on the hardware it runs now, to keep
    as a lower-only figure` -- one of the two lower-only cases above, with
    nothing to keep: the windows were old, or were measured on another
    accelerator or GPU count;
  - `learned state not restored: the variant's engine configuration could not
    be read completely, and no k2 window was recent enough, on the hardware
    it runs now, to keep` -- the unread-configuration case with nothing to
    keep, for the same reasons. Nothing to do; the variant learns again;
  - `learned state not restored: ... and the snapshot held no k2 window of
    the variant's own to keep` (either case) -- the variant never measured a
    k2 of its own before the restart: it had borrowed one, or had not
    saturated. Nothing was lost. Nothing to do;
  - `learned state not restored: the variant's engine configuration could not
    be read completely, and the snapshot recorded no engine arguments to check
    its windows against` -- an unread configuration and a snapshot from a
    release that did not record arguments: nothing can be matched, so nothing
    is kept. To restore it next time, make the configuration readable: give
    flags literal values in the container's `args` or `env` rather than from
    an `envFrom` or another source the controller cannot resolve
    (`llmsm_engine_config`'s `unresolved` label names them).

  Each of these lines carries an `outcome` field: `whole`, `args`, `prior`,
  `incomplete` or `differs`, and `itlOtherUnit`. `itlOtherUnit=true` is a
  vLLM variant with speculative decoding whose ITL baseline and slope were
  learned per engine step, by a release before the speculative-decoding
  correction, and were left out: its ITL line, and so the derived mu, is
  fitted again from fresh readings. Expect it once per such variant on the
  first restart after the upgrade. Until the line refits -- which needs the
  replicas inside the ITL band, so under light load it may wait for the next
  busy period -- the variant has no derived mu and is sized from its
  measured saturated throughput and KV occupancy, as a new variant is. Once
  it refits, its service rate (`llmsm_service_rate_per_replica`) steps up by
  the tokens a step emits, 1.5-3x on typical acceptance: the over-provision
  this release fixes. Nothing to do. After a rollback to such a release the
  per-token entries are read as step times: the line predicts an ITL too low
  by the tokens a step emits, so mu is over-rated by that factor and the
  variant is **under**-provisioned until its line refits, which a held slope
  can put off for up to `LEARNED_STATE_BUCKET_RETENTION`. If the snapshot is
  on and any variant runs speculative decoding, delete it before rolling back
  (`kubectl delete configmap scaling-manager-learned-state -n <controller-namespace>`),
  or roll back to a Deployment that itself sets `LEARNED_STATE_SNAPSHOT=false`
  ([rolling back](install-options.md#learned-state-across-a-restart)).
- `Learned state: could not read the snapshot; nothing restored, and nothing
  will be written until a read succeeds` -- the read failed; the error says
  why. Not a missing `scaling-manager-learned-state-role`: in every install mode the
  manager Role reads ConfigMaps in the controller's namespace. Look for an
  API server or network error, or a `scaling-manager-manager-role` or its binding in the
  controller's namespace that was edited or removed (re-run
  `NAMESPACE=<controller-namespace> make setup-prereqs` to restore it).
  Retried every minute;
  the stored state is not overwritten meanwhile, and `Learned state: the
  snapshot can be read again` marks recovery. For the first 10 minutes
  lower bounds (`P2-borrow`, `P2-prior`) are held at full strength and none
  starts; after that they start as usual, and a read that succeeds later
  keeps those over the stored ones -- a borrow the snapshot had as spent
  runs its hold and relaxation again. Fix the cause within 10 minutes to
  avoid it.
- `Learned state: could not write the snapshot` -- typically Forbidden: the
  Role `scaling-manager-learned-state-role` or its binding is missing. The snapshot is
  still read and restored -- the manager Role reads it -- but nothing learned
  since is kept for the next restart, which restores the snapshot as it was
  when writing stopped. Ask an admin to re-run
  `NAMESPACE=<controller-namespace> make setup-prereqs`. Logged once, not
  every minute; `Learned state: the snapshot can be written again` marks
  recovery.
- `Learned state: snapshot not restored` -- the document names no writer, or
  a controller in another namespace wrote it (a ConfigMap copied by hand).
- `Learned state: the snapshot was over its size bound` -- the least recently
  used entries were left out; they are relearned after a restart.
- `Model windows: the window was not written` (logger `model-windows`; only
  with the slo analyzer's window switch on, which is off in this release) --
  typically Forbidden: the Role `scaling-manager-model-window-role` or its
  binding is missing, or a window was over its 900 KiB bound. The window stays
  in memory, and a restart starts that model's v2 window empty. Logged once
  per model, with `retryIn`: the next try, 1 minute after the first failure,
  doubling to every 15 minutes. `Model windows: the store works again` marks
  recovery. No metric counts these yet. With `no free slot`, every one of the
  16 slots holds a kept window or a ConfigMap the controller does not own.
- `Model windows: a slot whose document does not read was freed` (or `... is
  reclaimed`) -- a slot's `v1` document did not decode, was of another
  version, or named no writer (edited by hand, or half written). The
  controller frees it at once when its annotations name no model it keeps,
  and otherwise after 15 minutes; the `reason` says which. It never frees one
  that decodes as another kept model's document.

To flush it -- after a model's engine or hardware changed in a way the
configuration check cannot see, say -- delete the ConfigMap:

```bash
kubectl delete configmap scaling-manager-learned-state -n <controller-namespace>
```

The running controller notices within a minute or two and forgets everything
it learned too, rather than writing it straight back (`Learned state: the
snapshot was deleted; everything learned is forgotten`). Every model then
prices from the derived capacity until it saturates again, as after a restart
with no store. To forget one variant instead, see the next section.

## Reset one variant's learned state

Use this when one variant is priced from its own history you no longer trust:
it holds more replicas than its load needs, and `replica-capacity-summary` (or
`k2-decision` at `--v=3`) shows `P2-hist` or `P2-prior` for it. It forgets that variant only; every other variant keeps
what it has learned.

- `P2-hist` is the variant's own measured k2.
- `P2-prior` is its own k2 from before its engine arguments changed, or from
  the output-length bucket its traffic just left. It is expected after a
  rollout that changes them, or a lasting change of output length, and wears
  off by itself: held
  for 30 minutes of serving, then relaxed over 6 hours of serving. Forget it
  only to end it sooner; `disableK2Borrow` does not affect it.
- `P2-borrow` is a sibling's figure. Forgetting ends a running borrow, but the
  variant can borrow again on new evidence. To stop borrowing, set
  [`disableK2Borrow`](scaling-policy.md#disablek2borrow) for the model instead.

1. Annotate the variant's scale target -- the Deployment or LeaderWorkerSet
   itself, not its pod template, so nothing restarts. The value is any string;
   a timestamp is convenient:

   ```bash
   kubectl annotate deployment <name> -n <namespace> --overwrite \
     llm-d.ai/forget-learned-state="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
   ```

2. Check the controller log on the variant's next cycle:
   `Learned state forgotten for one variant, on request`, with the variant,
   the number of `entries` dropped, `sloEntries`, the number of ITL
   windows, intercepts and accelerator memos the SLO analyzer dropped, and
   `throughputEntries`, the number of ITL windows and intercepts the
   throughput analyzer dropped. It counts entries, not lines: a line with a
   learned intercept is 2.

   `sloEntries` of 0 means the SLO analyzer held nothing for that variant,
   and nothing failed. That happens when the model's policy does not list
   the SLO analyzer, when the variant is new, or when its line was evicted
   after the state timeout. (A variant parked at zero is forgotten only
   once it is analysed again, and the line it kept while parked is
   dropped then.)

   `throughputEntries` of 0 means the same for the throughput analyzer. It
   also reads 0 when no saturation config entry enables `throughput`, and
   when the line was evicted after an hour unseen.

   For each line either analyzer dropped, it also logs
   `Learned state forgotten for one key, on request`. Its `analyzer` field
   says which, and its `key` field names the line: namespace, model, variant,
   and for the SLO analyzer accelerator and GPU count.

What is forgotten: the variant's measured k2 and throughput, its ITL line
(including one it lent to siblings), its replica start estimate, and its
capacity record. Also its previous k2 (`P2-prior`), the old service rate
that holds the throughput floor after a change of arguments, and the
windows set aside under earlier arguments for a rollback. The SLO and
throughput analyzers each keep an ITL line of their own for the variant, and
those are forgotten too: the readings, including those above the band and at
the sequence cap, the intercept and the held slope.
The variant then prices as a new variant would until it saturates again:
from its deployment-derived figure, or from a lower measured k2 of a
compatible sibling where one exists (the k2 borrow), which orders more
replicas, not fewer. Expect more replicas or a higher price for a while,
depending on which figure was wrong. That is the saturation figure. The
throughput analyzer's line differs, below.

A k2 borrow the variant was running is ended, not dropped: it does not start
again unless the sibling's figure or the variant's configuration changes. A
dropped one would have started again at full strength on the next cycle.

**After a forget, the throughput analyzer's line goes silent.** It needs 10
new readings to price again. That is a minimum, not a recovery time. With
readings flowing, capacity came back on cycle 4 with 3 replicas and on cycle
10 with 1. A fleet that offers no reading stays silent for as long as it
offers none, even though the same fleet was priced before the forget. In a
test of 40 cycles on three replicas:

| Fill k | Priced without a forget | Priced after a forget | `cause` |
| --- | --- | --- | --- |
| 0.82, no stated sequence cap | 40 of 40 | 0 of 40 | `all-above-band-below-ksat` |
| 0.10 | 40 of 40 | 0 of 40 | `too-few-readings` |

While the line is silent:

- **Saturation listed, one variant:** scale-down is held for 3 cycles
  (`analyzer-in-grace:throughput`), then runs on saturation alone.
- **Throughput listed without saturation:** the role is frozen both ways
  (`no-listed-analyzer-sizes-role`). At k 0.80 to 0.85 with no stated cap such
  a policy cannot scale up after a forget until k leaves that range.

To see it, read two log lines: `throughput analyzer: ITL line` (`silent` and
`cause`) and `composite holds a role`. For the throughput analyzer,
`llmsm_analyzer_demand` reads 0 during the silence and `llmsm_analyzer_target` is
absent. A demand of 0 here means no line, not no load.

**When the line comes back it can be wrong in either direction.** With its
intercept gone, a fleet whose replicas sit at one fill pins the default 6 ms,
the same as a new variant. In the band that price is not one-sided, so "more
replicas, not fewer" does not hold for this line. Measured capacity against
the truth, on a true slope of 50 ms per unit of k:

| True intercept | k 0.30 | k 0.50 | k 0.70 |
| --- | --- | --- | --- |
| 2 ms | 1.20x | 1.07x | 1.02x |
| 20 ms | 0.71x | 0.86x | 0.95x |

The error ends when the variant's load spreads across fills enough for a full
fit to learn the intercept again.

- **Acted on once per value.** Leaving the annotation in place does nothing
  more, across controller restarts too when `LEARNED_STATE_SNAPSHOT` is on.
  To forget again, set a new value.
- **A variant parked at zero** is forgotten on the first cycle it is analysed
  again, once it has a replica.
- **To stop a variant borrowing** a sibling's figure rather than forget what it
  has, set [`disableK2Borrow`](scaling-policy.md#disablek2borrow) for the model.
- **Remove the annotation before rolling the controller back** to a release
  without this feature. That release rewrites the snapshot without the
  record of which value was acted on, so upgrading again with the annotation
  still in place forgets the variant a second time.

## The controller is not Ready or crash-looping

```bash
kubectl get pods -n "$NS" -l app.kubernetes.io/name=scaling-manager
kubectl describe pod -n "$NS" -l app.kubernetes.io/name=scaling-manager
kubectl logs -n "$NS" deploy/scaling-manager-controller-manager --previous    # after a crash
```

A NotReady controller has no endpoints on the `scaling-manager-external-scaler` Service, so
KEDA cannot reach it and **no** model scales. To see which readiness check fails:

```bash
kubectl port-forward -n "$NS" deploy/scaling-manager-controller-manager 8081:8081 &
curl -s 'localhost:8081/readyz?verbose'
kill %1
```

| failing check, or log line | means | fix |
| --- | --- | --- |
| `gpu-policy`: `cluster policy declares a gpu-inventory limiter but this controller cannot confirm it may list nodes` | a `gpu-inventory` limiter, declared alone, is in cluster policy and the node list failed. Kept NotReady on purpose: otherwise every variant would silently stop scaling up. For `forbidden`, `llmsm_node_access_denied` and `LLMSMNodeAccessDenied` report the same; `Unauthorized` and `no answer yet` do not set them. The error after the colon says which: `forbidden` is missing node read; `Unauthorized` means the API server rejected the controller's credentials; `no answer yet` means the API server has not answered since the pod started (2s timeout per try) | Forbidden: (cluster admin) grant node read: `make enable-physical-limiter` grants every controller it finds and verifies when it runs, so re-run it after a new install. Or remove the limiter. Unauthorized: check the controller's ServiceAccount token, then restart the pod. No answer yet: check the API server; no action unless it persists ([details](gpu-limiter.md#when-policy-demands-a-limiter-the-controller-cannot-serve)) |
| `Cluster policy declares gpu-inventory beside quota limiters, but this controller may not list nodes` (an error line; the pod stays Ready) | the physical limiter is skipped and only the quota bounds; `llmsm_constraint_provider_skipped{reason="node_read_denied"}` is 1. Only a definite answer (`forbidden` or `Unauthorized`) sets it: a node list that gets no answer keeps what was last reported | (cluster admin) grant node read: `make setup-prereqs` for the install, or `make enable-physical-limiter`. Or drop `gpu-inventory` to keep the quota alone |
| `readyz`: `initial ConfigMap bootstrap not complete`, with `cannot read cluster policy from <ns>/<name>, refusing to start unbounded` in the log | the controller cannot read the cluster policy ConfigMap in the policy namespace (`scaling-manager-policy` by default). It refuses to run without its limits | (cluster admin) grant it get/list/watch on ConfigMaps there; `make enable-physical-limiter` does this for every controller it finds and verifies when it runs (re-run it after a new install) |
| `CrashLoopBackOff`, log `refusing to start unbounded: the "default" entry of ConfigMap <ns>/<name> is invalid` | the `default` entry of the ConfigMap the limiters come from has an invalid value. It carries the GPU limits, so the controller will not start without it. The entry was often edited while the controller ran: then the old entry stayed in force, and a `ConfigEntryRejected` event warned that the next restart would fail | fix the entry the log names, then let the pod restart. The line before it gives the reason: `Scaling-policy entry rejected: entry "default" rejected (<reason>)` |
| `external-scaler` | the gRPC scaler KEDA calls is not serving | read the log around startup for the bind error |
| pod restarts (`CrashLoopBackOff`) at startup, log `Shutdown requested during startup` after Prometheus connection errors, exit code 143 (read it with `kubectl get pod <pod> -n "$NS" -o jsonpath='{.status.containerStatuses[0].lastState.terminated.exitCode}'`) | the controller cannot reach Prometheus at startup and keeps retrying. Its health endpoint is not served yet, so the startup probe kills it after about 60s and the pod restarts | make Prometheus reachable: check the URL, TLS settings and network policy ([Prometheus](prometheus.md#configuration)). The restarts stop once it connects |
| `CrashLoopBackOff`, log names a Prometheus setting | a plain `http://` URL without `PROMETHEUS_ALLOW_HTTP=true` (setting `prometheusAllowHTTP`), with a token still set on the Deployment or in config.yaml (`refusing to send bearer token`), or TLS settings combined with plain HTTP | `smt install -n <namespace> --prometheus-url http://<prometheus>:9090 --allow-http`: it applies the Deployment with `PROMETHEUS_TOKEN_PATH` empty, also over a crash-looping one. By hand, or for the other causes: the preflight's `prometheus.reachable` line prints the command ([Prometheus](prometheus.md#configuration)) |
| `CrashLoopBackOff`, `unknown flag` | the image is older than the manifests | deploy an image built from the same release as the manifests ([Upgrade](upgrade-and-uninstall.md)) |
| `CrashLoopBackOff`, `x509: certificate signed by unknown authority` | verification is on by default now, and a private CA signed the Prometheus certificate | re-run the install: it copies the CA from the Prometheus TLS Secret and mounts it. If it cannot read that Secret it names the command an admin runs ([Prometheus with TLS](prometheus.md#prometheus-with-tls-eg-kube-prometheus-stack-on-a-managed-gpu-cloud)) |
| `CrashLoopBackOff`, `x509: certificate is valid for <names>, not <host>` | the controller trusts the certificate, but it was issued for other names than the host in `PROMETHEUS_BASE_URL` | [Prometheus certificate name mismatch](#prometheus-certificate-name-mismatch) |

### Prometheus certificate name mismatch

**Symptom**: the controller exits at startup with

```text
x509: certificate is valid for llmd-kube-prometheus-stack-prometheus.llm-d-monitoring.svc, ..., not prometheus-operated.llm-d-monitoring.svc.cluster.local
```

The CA is fine; the address is not. A kube-prometheus-stack issues its
certificate for its own Service, `<release>-kube-prometheus-stack-prometheus`,
and not for `prometheus-operated`, which installers before this fix picked.

**Fix**: re-run the install. It now picks the Service the certificate names and
checks the name before it reports success
([how the address is chosen](install-options.md#how-the-prometheus-address-is-chosen)).
To choose the address yourself, pass one of the names from the error:

```bash
PROMETHEUS_URL=https://llmd-kube-prometheus-stack-prometheus.llm-d-monitoring.svc:9090 \
  NAMESPACE=<namespace> make deploy-scaling-manager
```

Add every other variable you installed with. The re-run restarts the
controller. The installer stops with the same names if you pass a
`PROMETHEUS_URL` the certificate does not name.

## Cluster policy is not applied (policy namespace unverified)

**Symptom**: `LLMSMPolicyNamespaceUnverified` firing, or
`llmsm_policy_namespace_unverified == 1`.

The controller may not read Namespaces, so it cannot see whether a cluster
admin published policy for it. It runs on the ConfigMap in its own namespace,
and any limiters or quotas an admin published are **not** in force for it.

```bash
$LOGS | grep -E 'Cannot tell whether a cluster admin published policy|Could not read the managed Namespace' | tail -3
```

Fix **(cluster admin)**: grant the Namespace read, then restart the controller.
The gauge is set once at startup.

```bash
NAMESPACE=<controller namespace> make setup-prereqs
kubectl rollout restart deployment/scaling-manager-controller-manager -n "$NS"
```

After the restart, the log says where policy comes from:

| log line | policy in force |
| --- | --- |
| `Cluster policy comes from the namespace this one is labelled with` | the admin's, from the namespace in the `scaling-manager.llmd.ai/policy-namespace` label |
| `Cluster policy comes from the well-known namespace` | the admin's, from `scaling-manager-policy` |
| `Cluster policy comes from this controller's own namespace` | this controller's own ConfigMap; no admin policy exists. Logged at `-v=1`, which the default `-v=2` shows |

## ScaledObject READY False or TARGETS `<unknown>`

```bash
kubectl get scaledobject,hpa -n <ns>
kubectl get scaledobject <name> -n <ns> -o jsonpath='{.spec.triggers[0].metadata}'
kubectl get endpoints -n "$NS" scaling-manager-external-scaler
```

| sign | cause | fix |
| --- | --- | --- |
| `scalerAddress` names a namespace where no scaler runs | the ScaledObject points at another or a removed install | `make scaledobjects-repoint` |
| `make verify-deployment` names the ScaledObject as on the plaintext address or without the `authenticationRef` | the scaler serves mutual TLS, and the trigger uses the plaintext address or lacks KEDA's `authenticationRef`. It may be Ready now, riding another ScaledObject's connection | `make deploy-scaling-manager LLMSM_SCALER_TLS=true LLMSM_SCALER_TLS_MIGRATE=true`, or edit the trigger ([what it needs](install-options.md#external-scaler-mutual-tls)) |
| Every ScaledObject on the TLS address stopped after a KEDA operator restart; the controller logs `refused a TLS handshake` | a ScaledObject on that address without the `authenticationRef` connected first, so KEDA's one connection for the address has no client certificate | fix that ScaledObject (`make verify-deployment` names it in the namespaces it watches), then (cluster admin) `kubectl rollout restart deployment/keda-operator -n <KEDA namespace>` |
| Every ScaledObject not-Ready after the scaler's CA changed (reinstall, provider switch, OpenShift service CA rotation) | KEDA keeps the TLS of a connection until it restarts | (cluster admin) `make setup-prereqs`, then `kubectl rollout restart deployment/keda-operator -n <KEDA namespace>` |
| The install or `make verify-deployment` says `Cannot tell which CA KEDA trusts` | KEDA's side was written by an older installer, which did not record the CA | (cluster admin) `make setup-prereqs` |
| `make verify-deployment` says KEDA's side is not usable | the cluster admin has not run `make setup-prereqs` since TLS was turned on, or KEDA's copy of the client certificate expired | (cluster admin) `make setup-prereqs` with the install's variables |
| the trigger has no `modelID` | the controller cannot tell which model to answer for | set `modelID` to what the container serves; `make verify-scaledobjects` |
| `scaling-manager-external-scaler` has no endpoints | the controller is not Ready | [controller not Ready](#the-controller-is-not-ready-or-crash-looping) |
| `make verify-deployment` warns that the external scaler NetworkPolicy admits `:9090` ONLY from a namespace KEDA does not run in | the NetworkPolicy admits the wrong namespace, so KEDA's calls are dropped while the controller reads healthy | (cluster admin) `KEDA_NAMESPACE=<namespace KEDA runs in> make setup-prereqs` with the install's other variables ([details](upgrade-and-uninstall.md#the-external-scaler-networkpolicy)) |
| `TARGETS` reads `cpu: <unknown>/80%` | KEDA never got a metric spec and fell back to CPU | one of the above |
| The scaler's CA changed while KEDA's operator kept running (a reinstall after the namespace was deleted, or the CA Secret removed): the ScaledObject reads Ready but not Active, the HPA carries only `cpu`, `status.externalMetricNames` is empty, and the controller logs `No active Variants found` every cycle. KEDA logs `certificate signed by unknown authority` and `got empty metric spec`; the controller logs `refused a TLS handshake` with `remote error: tls: bad certificate` or `certificate signed by unknown authority` from KEDA's Pod IP, about once a minute. After five minutes `scalerUnreachable` appears in `scaling-manager-controller-status`, `llmsm_scaler_keda_unreachable` is 1 and `LLMSMExternalScalerUnreachable` fires. `make verify-deployment` says `KEDA's operator still presents an OLD client certificate` and fails | KEDA keeps one connection per scaler address and never closes it, with the CA and client certificate of the old install. An ordinary uninstall keeps the CA so a reinstall avoids this ([what it leaves](upgrade-and-uninstall.md#what-it-leaves)). Changing the ScaledObject (`scalingManagerRewire`) does not help | (cluster admin) `kubectl rollout restart deployment/keda-operator -n <KEDA namespace>` |
| `make verify-deployment` or `make check-prereqs` says `KEDA cannot reach the external scaler` and that the CA KEDA trusts does not verify the scaler's serving certificate, or that the client CA does not verify KEDA's | the Secret KEDA's `ClusterTriggerAuthentication` reads in KEDA's namespace holds other certificates than the scaler's Secrets | (cluster admin) `make setup-prereqs`, then `kubectl rollout restart deployment/keda-operator -n <KEDA namespace>` |
| A fresh install fails with that same `does not verify the scaler's serving certificate`, a few lines after it printed `KEDA trusts the current CA` | one of two causes. A real mismatch: KEDA's copy holds other certificates (the row above). Or, the most likely cause when nothing changed the certificates, a misread: installers up to v0.11.0 read kubectl's error output together with the object, and a notice kubectl prints on a read that succeeds (`memcache.go ... "Unhandled Error"` while an aggregated API, such as KEDA's external metrics, is briefly unavailable) made KEDA's copy read as an empty Secret. `KEDA trusts the current CA` cannot tell the two apart: it does not read KEDA's copy, it compares the CA recorded when KEDA's side was written with the scaler's client CA | run `make verify-deployment` again. If it passes, it was the misread and nothing needs fixing. If it fails again, it is a real mismatch: follow the row above. Later installers read past such a notice: a read that succeeds is read correctly whatever kubectl printed on stderr. They say `Could not check ...`, with kubectl's error, only when a read failed or printed no JSON, and on a real mismatch they name both certificates (subject, issuer, SHA-256) and what kubectl printed while reading them |
| `make verify-deployment` says KEDA did not wire the scaler's metric onto the HPA; the ScaledObject reads Ready, the HPA carries only `cpu` | KEDA asks for the metric spec only when the spec changes. The call failed then (the scaler was restarting or moving TLS mode), and KEDA does not retry. On KEDA 2.19 and older this happens to any ScaledObject created up to two minutes after a controller restart or outage, a KEDA bug fixed in 2.20 ([details](keda.md#unwired-hpa-before-keda-220)) | upgrade KEDA to 2.21. On older KEDA, once the scaler answers, run `make scaledobjects-rewire` or restart the KEDA operator (or let the [controller repair](#an-hpa-stays-on-the-cpu-default) do it). Run it with the same `NAMESPACE`, `LLMSM_NS` and `SCOPE` as `verify-deployment`; `DRY_RUN=true` only lists them. It changes the trigger key `scalingManagerRewire`, which the scaler ignores, and never deletes a ScaledObject. It exits non-zero while one stays unwired |
| the replica count never moves, and `llmsm_scaler_undecided_targets` stays above 0 for the namespace | the scaler answers the current count because the model has no usable decision. For a cycle or two after a controller restart or leader change that is normal. `llmsm_scaler_undecided_answers_total` says why: `reason="not-managed"`, or `no-decision` that never stops, means the model is never planned, usually a trigger value that does not parse; `stale` means its decision stopped being republished, so read that model's `scaling-decision` lines | [a bad value freezes the model](scaledobject-trigger.md#model-keys); `external scaler has no decision for this target` names the ScaledObject, and the controller log at `--v=4` names the key |
| the `Fallback` condition `True`, or `KEDAScalerFailed` that persists | KEDA cannot reach the scaler: the controller is down or not Ready, or the Service has no endpoints | [controller not Ready](#the-controller-is-not-ready-or-crash-looping) |
| `no children to pick from` in KEDA's log, after an uninstall and reinstall | KEDA's gRPC client is still backing off on a name that did not resolve | (cluster admin) restart the KEDA operator ([details](operations.md#no-children-to-pick-from-after-a-reinstall)) |

More rows: [First-line troubleshooting](operations.md#first-line-troubleshooting).
Removing or reinstalling the controller: [Upgrade and uninstall](upgrade-and-uninstall.md).

## An HPA stays on the CPU default

On KEDA 2.19 and older, a ScaledObject created or changed within about two
minutes of a controller restart can get an HPA without the scaler's metric
([why](keda.md#unwired-hpa-before-keda-220)). The HPA then scales on CPU, and
the scaling manager's decisions reach nothing. Upgrading KEDA to 2.21 ends it.

Check one ScaledObject. KEDA records its HPA's name in the ScaledObject's
status; `keda-hpa-<name>` is only the default, and the HPA's labels can carry
the ScaledObject's own values instead of KEDA's:

```bash
HPA=$(kubectl get scaledobject <scaledobject> -n <namespace> -o jsonpath='{.status.hpaName}')
kubectl get hpa "$HPA" -n <namespace> -o jsonpath='{.spec.metrics[*].type}'
# External: wired. Resource only: unwired.
```

Without the repair, run `make scaledobjects-rewire` or restart the KEDA
operator. To let the controller do it, turn on `KEDA_HPA_REPAIR`
([how](keda.md#the-controller-repair-keda_hpa_repair)). With it on:

```bash
# What it asked for, per ScaledObject
kubectl get events -n <namespace> --field-selector reason=HPARewireRequested
# Its log lines
kubectl logs -n <controller-namespace> deploy/scaling-manager-controller-manager | grep -E 'annotated it so KEDA|KEDA wired|Could not read every HPA|Not allowed to annotate'
```

| sign | cause | fix |
| --- | --- | --- |
| `LLMSMKEDAHPAUnwired`, and `HPARewireRequested` Events keep coming | KEDA still cannot reach the scaler, so each request fails the same way. KEDA logs `got empty metric spec` | check `LLMSMExternalScalerUnreachable` and that the controller is Ready. Then (cluster admin) `kubectl rollout restart deployment/keda-operator -n <KEDA namespace>` |
| `HPARewireFailed` Events, `llmsm_keda_hpa_rewires_total{outcome="forbidden"}` rising, log `Not allowed to annotate an unwired HPA` | the controller has no `patch` on `horizontalpodautoscalers`: the repair was turned on by hand or in the settings ConfigMap, not through the installer, or a later `make setup-prereqs` ran without `KEDA_HPA_REPAIR=true` and removed the grant | re-run the install (or, split, `make setup-prereqs` as a cluster admin and then `make deploy-scaling-manager`) with `KEDA_HPA_REPAIR=true` and the install's other variables |
| `LLMSMKEDAHPAWiringUnread`, log `Could not read every HPA or ScaledObject` | the controller has no `get` or `list` on `horizontalpodautoscalers` (same causes as the row above), or no `get` on `scaledobjects` in that namespace. The repair does nothing there, and `llmsm_keda_unwired_hpas` keeps its last value | re-run the install (or, split, `make setup-prereqs` as a cluster admin and then `make deploy-scaling-manager`) with `KEDA_HPA_REPAIR=true` and the install's other variables |
| the HPA is unwired and no Event names it | the repair is off, the HPA is younger than 30 seconds, the ScaledObject is paused, or its trigger names another install's scaler | turn on `KEDA_HPA_REPAIR`, or `make scaledobjects-repoint` for a trigger pointing elsewhere |
| a GitOps tool shows drift on the HPA, or the HPA keeps a `scaling-manager.llmd.ai/keda-rewire` annotation | the repair's annotation. KEDA removes it only when it rewrites the HPA; while it still cannot reach the scaler, or if the repair is turned off before KEDA rewires, it stays | harmless: KEDA and the controller read nothing from it. `kubectl annotate hpa <hpa> -n <namespace> scaling-manager.llmd.ai/keda-rewire-` removes it. HPAs KEDA owns are rarely in a GitOps source |

## A DisaggregatedSet role is not scaled

For a Static role scaled by the [role writer](disaggregatedset.md). An
External role is scaled by KEDA: see
[ScaledObject](#scaledobject-ready-false-or-targets-unknown).

**LeaderWorkerSet is too old for KEDA.** The preflight
(`lws.disaggregatedset`, or `make check-prereqs`) and the controller log, once,
say `serves DisaggregatedSet but not DisaggregatedSetRoleScaler`. That is
LeaderWorkerSet v0.9.x: a role has no `/scale` for KEDA, and only the role
writer can scale it. In passive mode the roles are then not observed at all:
KEDA never calls the trigger, so no would-be count is published. Turn on the
[role writer](disaggregatedset.md#turn-on-the-role-writer) for Static roles,
which reads them and, for a passive model, writes nothing; or upgrade. The
preflight also warns when the CRDs are new but the LeaderWorkerSet
controller's image is older than v0.10.0. Upgrade LeaderWorkerSet to v0.10.0 or later, the way it
was installed (on OpenShift, through its operator). If it was installed with
the upstream Helm chart, apply the new CRDs first, because `helm upgrade`
never updates them:

```bash
helm pull oci://registry.k8s.io/lws/charts/lws --version 0.10.0 --untar
kubectl apply --server-side --force-conflicts -f lws/crds
helm upgrade lws oci://registry.k8s.io/lws/charts/lws --version 0.10.0 -n <namespace>
```

Use the release name, and the namespace LeaderWorkerSet runs in.

Upgrade the controller too: new CRDs alone create no role scalers. Then set
`scaling.mode: External` on each role and run `make scaledobjects-plan` again. The install deploys `LWS_CHART_VERSION` (default `0.10.0`) only where
no LeaderWorkerSet is installed; it never upgrades one. The controller picks up
the role scalers after the upgrade without a restart; the warning already in its
log is from before the upgrade and no longer applies.

1. Look at the set's events:
   `kubectl describe disaggregatedset <set> -n <namespace>`.
   - `RoleWriterRefused`: the message says why. A missing
     `scaling-manager.llmd.ai/model-id`, `spec.slices` above 1, or a
     `min-replicas` or `max-replicas` that is not a count (`min` 0 or more,
     `max` 1 or more, `min` not above `max`).
   - `RoleReplicasConflict`: another field manager owns `replicas`. See
     [Ownership](disaggregatedset.md#ownership-of-replicas).
   - `RoleReplicasWriteFailed`: the set refused the write; the message has the
     API's answer.
   - `RoleScaleDownRefused`: the cluster refused a lower count, typically
     an admission policy that wants a drain first. The writer holds the
     role there. See
     [When the cluster refuses a scale-down](disaggregatedset.md#when-the-cluster-refuses-a-scale-down).
2. No events at all: check the writer runs. The controller log says
   `DisaggregatedSet role writer is on` at start. If it says
   `may not list DisaggregatedSets`, the grant is missing: install with
   `DSET_ROLE_WRITER=true` rather than setting the variable alone. If it says
   `no watched namespace is readable`, the writer does not run at all.
3. The model is passive: the log says `Passive: the role writer registers
   this set's Static roles but writes no replicas`. See
   [passive](#a-passive-model-does-not-scale).
4. A lower count is held for 5 minutes, as the HPA holds a KEDA-scaled one.
   A count that has not dropped after that is the engines' decision: see
   [will not scale up](#a-model-will-not-scale-up) and
   [will not park](#a-model-will-not-park-at-zero).

## A model misses, or is never judged against, its SLO

**Symptom**: `LLMSMModelSLOAttainmentLow` or `LLMSMModelSLOMissed` (warning), or `LLMSMModelSLOUnjudged` (info)
fires, or the SLO dashboard row stays empty for a model whose policy sets
targets. All three carry `component: slo`, so they can be routed apart from
pages.

**On this release the slo analyzer only observes**, so neither alert means the
autoscaler failed: the fleet is sized by the saturation analyzer, and a miss
says that tier's thresholds do not meet the SLO. A `tpot` target does bound
how far saturation packs decode, but only on a decode line the variant
measured: read `itlBoundWhy` on the `k2-itl-bound` line
([TPOT and decode packing](scaling-policy.md#how-a-tpot-target-bounds-decode-packing)). It is a tuning finding to act
on in working hours, not an outage. Set up in
[`slo`](scaling-policy.md#slo-observes-bounds-decode-packing).

The `llmsm_slo_*` series carry the model's namespace as `exported_namespace`
(see [the labels](prometheus.md#slo-analyzer-metrics)); filter on that, not on
`namespace`.

### `LLMSMModelSLOAttainmentLow` or `LLMSMModelSLOMissed`

- `LLMSMModelSLOAttainmentLow` (TTFT): over the last 30 minutes fewer requests
  met the target than the objective promises (90% for `p90`), every judged
  request counted once. It needs at least 15 judged minutes, holding at least
  half the half hour's requests: at p99 a window needs 1000 requests to be
  judged, and a model judged only in its busy bursts is not judged at all.
- `LLMSMModelSLOMissed` (TPOT): the mean was over target in at least half of the
  judged minutes of the last 30, and in at least 7.

**1. Check the target can be met at all.** If it cannot, more replicas do not
help: loosen the target, or move the model to faster hardware.

```promql
# tpot: 1 for "infeasible" -- even an almost empty replica is over the target
llmsm_slo_source{model_name="<model>", source="infeasible"} == 1
# ttft: the objective's percentile of prefill time alone (vLLM), queue left
# out; at or above the TTFT target, no replica count meets it. Use the same
# percentile as the objective (0.90 for p90): a mean under the target hides a
# tail of long prompts that no replica count can make faster.
histogram_quantile(0.90, sum by (le) (rate(vllm:request_prefill_time_seconds_bucket{namespace="<ns>", model_name="<model>"}[5m])))
```

The prefill buckets are coarse above 2s (2.5s, then 5s), so a reading in the
bucket that holds the target is inconclusive. On P/D, read the prefill pods
alone (decode pods report almost no prefill time and pull the percentile
down), and the KV transfer to decode is extra time on top.

`infeasible` read from a `pinned-default` line is not reliable: that line's
intercept is a default for no particular card.

**2. If it can, mitigate:** give the model more capacity than saturation asks
for:

- raise its floor: `minReplicaCount` on each variant's ScaledObject
  (`kubectl edit scaledobject <so> -n <ns>`; where a tool generates the
  ScaledObject, change it there, or the next apply undoes it), or
- lower the tier's `scaleUpThreshold` (and write the tier's other fields out,
  see [Turn it on](scaling-policy.md#slo-observes-bounds-decode-packing), step 3).

**3. Then find the cause**, per objective:

```promql
# tpot: the mean ITL the variant would show sized for the target, against the target
llmsm_slo_predicted_itl_seconds{model_name="<model>"}
llmsm_slo_target_seconds{model_name="<model>", objective="tpot"}
# and the fill the target allows, before headroom: below kvCacheThreshold
# (0.80 by default), the target needs more replicas than the tier gives
llmsm_slo_fill{model_name="<model>"}
# ttft: the engine's queue wait against its prefill time, per pod (vLLM)
rate(vllm:request_queue_time_seconds_sum{namespace="<ns>"}[5m]) / rate(vllm:request_queue_time_seconds_count{namespace="<ns>"}[5m])
rate(vllm:request_prefill_time_seconds_sum{namespace="<ns>"}[5m]) / rate(vllm:request_prefill_time_seconds_count{namespace="<ns>"}[5m])
```

A queue that grows while prefill time stays flat is a capacity miss; a prefill
time that grows is a slow prefill (long prompts, a cold prefix cache). The
router's TTFT pools every priority band, so where its flow control holds a
low-priority band back on purpose, that wait counts as a miss too. Only
completed requests count, so under shedding the alert can resolve while
requests are refused: read `llm_d_epp_request_error_total` too.

`LLMSMModelSLOAttainmentLow` resolves once a judged reading of the last 5
minutes meets the objective. A window excluded while a replica starts does not
resolve it, so the miss that brought the replica on stays one alert. It also
ends when too few minutes are judged to hold half the requests.
`LLMSMModelSLOMissed` resolves once the judged minutes that meet the target
outnumber the misses in the last 30, so it stays up for a while after a fix.
Changing the tier's TTFT percentile clears the old percentile's alert at once;
the new one needs 15 judged minutes before it can fire.

### `LLMSMModelSLOUnjudged`, or nothing judged at all

A target set for 55 of the last 60 minutes, and no window judged in the hour. The alert
needs `llmsm_slo_target_seconds`, which exists only when the policy is right, so
**for the alert, skip to the router side below**. For an empty dashboard row
with no alert, start with the policy side -- the model's last
`Effective scaling policy` line in the controller log (logged when the policy
changes, so on a long-running controller it may have rotated out; restarting
the controller logs it again):

```bash
$LOGS | grep 'Effective scaling policy' | grep '"modelID": "<model>"' | tail -1
```

| the line shows | means |
| --- | --- |
| `"scalingPolicy"` is not the tier you set | the model's variants do not all name it (the alphabetically first name wins), or the tier is defined only in the global map and the namespace has its own map, which replaces it whole |
| `"slo": "off"` | the tier it reached has no `slo` block, and does not list the analyzer |
| `"slo"` ends `(analyzer not listed)` | targets set, `slo` not under `analyzers:` (also logged as `SLO policy is half-configured`) |
| `"slo"` ends `(observe)` | the policy is right: read the router side below |

Then the router side:

```promql
llmsm_slo_window_requests{model_name="<model>"}   # requests the router recorded, per objective
llmsm_slo_excluded{model_name="<model>"} == 1     # the reason a window is not judged
# the share of the last day it was not excluded (for either objective)
1 - avg_over_time(max by (exported_namespace, model_name) (llmsm_slo_excluded{model_name="<model>"})[1d:5m])
```

| what you see | means | fix |
| --- | --- | --- |
| `excluded` 1 for `starting` or `zero-replicas`, most of the time | the fleet never holds still for the window plus its grace: constant scale-ups, or a replica that keeps starting | check the starts are real (`kubectl get pods -n <ns>`). If the replica count goes up and down (`llmsm_desired_replicas`), the fleet flaps, which is a tuning question for the tier's band, not for the SLO. If it only climbs, it is growing, and the model is judged once it settles. Silence the alert meanwhile |
| `excluded` 1 for `unobserved` | the analyzer did not analyze the model on the cycle before: just after a controller restart, or the engine keeps skipping the model | if it persists, the model's replicas lack metrics on some cycles: [metrics](#metrics-stale-or-missing) |
| requests present but low, nothing excluded | too little traffic: a p90 needs 100 requests in the 5-minute window, a p95 200, a p99 1000, a TPOT mean 50 | nothing to do: the alert does not fire for this, and the model is judged once traffic returns |
| `tpot` requests `0` while the router serves streaming requests | clients do not send `stream_options.include_usage`; or the router does not publish `llm_d_epp_request_streaming_tpot_seconds`; or the router's TPOT query fails (`llmsm_metrics_collection_errors_total{query_type="router_latency"}` rising) | have clients send it, or run vLLM with `--enable-force-include-usage`; check the router publishes the series (`count(llm_d_epp_request_streaming_tpot_seconds_count{namespace="<ns>"})`); for a failing query, [metrics](#metrics-stale-or-missing) |
| no `window_requests` series at all | the router's histograms are not read | below |

When there is no `window_requests` series, check:

```promql
# Does Prometheus have the router's histogram for the model, and where?
sum by (namespace, model_name, target_model_name, streaming) (rate(llm_d_epp_request_ttft_seconds_count[5m]))
```

Here `namespace` is right: it is the router's own scrape label.

- **No series anywhere**: the router (EPP) is not scraped, or is too old to
  publish `llm_d_epp_*`. Check its ServiceMonitor / PodMonitor and version.
- **A series in another namespace**: the EPP runs outside the model's
  namespace. That is not supported: the analyzer reads the router in the
  model's namespace only, and nothing configures another. Run the EPP in the
  model's namespace.
- **Only `streaming="false"`**: the clients do not stream; only streaming
  requests are counted.
- **A series under another name**: the analyzer takes the model from
  `target_model_name`, or `model_name` where that is empty; clients that address
  an alias or an objective name show up under it, not under the model ID the
  controller logs. So do requests to a LoRA adapter: they are counted under the
  adapter's name, never the base model's.

## Utilization-Share Optimizer

Configuration: [`optimizer` in the scaling policy](scaling-policy.md#optimizer-cluster-default-only-live).
Metrics and blocked reasons: [utilization-share metrics](prometheus.md#utilization-share-optimizer-metrics).

### The optimizer evaluates but never moves anything

Work down the list in order.

1. **Is it selected at all?** Exactly one `llmsm_utilization_share_mode` series
   is `1`: `off`, `invalid`, `shadow` or `active`.
   - For `invalid` (alert `LLMSMUtilizationShareModeInvalid`) or `off`, the log says why: `Utilization share: invalid
     optimizer block; keeping today's optimizer` (a misspelled key, a value out
     of range, an empty `clusterNamespaces` entry, or `needs a limiters: list`,
     no budget to share).
   - A block in a namespace-local scaling-policy map is ignored: `ignoring
     optimizer blocks in namespace-local scaling-policy maps`.
   - A namespace-scoped install that reads cluster policy from a separate policy
     namespace reads an edit there only at start. Restart it after the change.
2. **Is it in shadow mode?** `llmsm_utilization_share_mode{mode="shadow"} == 1`.
   The log says `Utilization share: would rebalance (shadow)`, not `Utilization
   share: rebalancing`, and `llmsm_utilization_share_promised_gpus` is absent (it
   is published only while acting). Set `shadow: false` (or remove the key) to
   act. Both lines are written when the set of actionable roles changes, not
   every cycle, so a quiet log is not a stopped optimizer.
3. **Is the model planned?** The two lines above, and at `--v=4` the per-cycle
   `Utilization share: evaluation`, carry a `frozen` field. It lists the
   group's models left to today's optimizer this cycle, with the reason: no live
   analyzer result, a role with demand but no measured capacity, a
   namespace-local scaling-policy map (not planned in the cluster group), or a
   namespace not in `clusterNamespaces`. These models are in no group at all
   and publish no role series: variants on more than one accelerator type, a
   namespace with `enabled: false`, only a `gpu-inventory` limiter without
   `physicalGroups: true`, or a namespace a namespace quota lists in `exclude`
   with no finite cluster bound for its accelerator type (logged once as
   `Utilization share: not sharing models no quota bounds`).
4. **Is any role actionable?** `llmsm_utilization_share_actionable` is `1` only
   for a role outside its tolerance band *and* off its whole-replica target. All
   `0` means the fleet is where the optimizer wants it, or every imbalance is
   under one replica (counted by
   `llmsm_utilization_share_withheld_total{reason="not-actionable"}`).
5. **Does it stay actionable?** A role must be actionable on **two consecutive
   cycles** before a transfer is planned, so a role that flickers never moves.
   A hard imbalance (step 6) does not wait. At most two replicas move per role
   per cycle, and two transfers run per group at once.
6. **Is it held?** `withheld_total{reason="reversal-hold"}` rising, or the
   blocked reason `reversal-hold`, means a role that just gave is kept from
   receiving (or the reverse) until the hold in
   `llmsm_utilization_share_effective_seconds{param="reversal-hold"}` passes. This
   is the anti-oscillation rule working, not a fault.
   - The hold lasts about twice a release time from the start of the transfer
     it gave in: about 12 minutes with a 300 s scale-down window.
   - It is lifted for a **hard imbalance**: a role at 0.9 or more of its
     scale-up threshold receives at once from a role at 0.6 or less of its own
     after giving (`utilizationShare.stabilization.skipWaitsWhen`). The log
     shows `skippedWaits=true`, and the role does not show `reversal-hold`
     while such a donor exists. A role held short for the whole hold means no
     other role is that lightly loaded.
   - A cancelled transfer holds only its own donor -> receiver pair; each role
     can still move with any other role.
   - A transfer is called off on its donor while its replica is still
     draining if the donor's demand comes back so that, after the move, it
     would be one whole replica or more under its target: the move is
     exactly reversed. A busy model whose load dips for a cycle or two and
     comes back keeps its replica, however many replicas it runs, with whole
     8-GPU replicas as with 1-GPU ones. Once the donor's pod has gone, or
     the transfer is older than the release window (the donor's scale-down
     window), the move is no longer called off.
   - Such a cancel holds that donor -> receiver pair like any other, so a
     real swap in the same direction right after the dip is delayed by up to
     `waitBeforeReverseMove`. Measured with a 6-minute release (a 12-minute
     hold), a swap one minute after the dip lands after 17.5 minutes against
     7.5 with no dip. The delay shrinks as the swap comes later and is gone
     once the hold has run out.
   - The counter also counts moves withheld by a donor's back-off after an
     aborted release, or by a donor that has given all it can.
   - A donor's calm is judged on the higher of its current and peak need (two
     readings in a row) over its scale-down window, so a model in a trough of
     its normal demand is not "lightly loaded". For a receiver whose bursts
     outlast a move, the donor is judged on its current need alone: the move
     lands inside the burst.

   Three more reasons on the same counter are not holds:
   - `donor-peak`: while the quota holds every model's peak, a model already at
     its need takes no headroom that would leave its donor below the donor's
     own recent peak (its peak over its scale-down window, or over the swing
     window once it has peaked twice within it, more than a scale-down window
     apart), by a single move or a donor set.
   - `awaiting-return`: a short model is credited with returns still releasing
     whose pods hold its pods, in whole replicas; only the rest is funded by
     draining other models. The model shows blocked reason `awaiting-release`.
   - `scale-down-band`: a return the model did not make because it would go
     lower than today's optimizer scales down to (demand a quarter of the way
     from `scaleDownBoundary` to `scaleUpThreshold`). A return is today's
     scale-down, and goes no lower.
7. **Is it swinging, paced, or at the transfer limit?** Blocked reasons:
   - `swinging` (`llmsm_utilization_share_swinging == 1`): the role reversed
     direction `stabilization.swingReversals` times (three by default)
     within the swing window (a transfer called off on a reversal counts as
     the move it would have made; one called off because the donor's own
     demand came back is a change of direction only the second time the
     donor gave and wanted the replica back within the window) and is
     planned on its mean need, so it
     may look short and still not receive. The controller logs
     `Utilization share: planned on its mean need` with the role,
     `meanNeedGPUs`, `currentNeedGPUs`, the `flappingWindow` and
     `swingReversals` when the rule takes a role, and
     `planned on its current need again` when it lets go.
     With the default, two models that swap loads and swap back once are not
     a swing: the swap back follows current demand. A load that swaps a
     second time within the window is: the move that follows waits until the
     busy model's mean catches up, or its need has stayed high for longer
     than the earlier halves did. A shorter `stabilization.flappingWindow`
     shortens this; a higher `stabilization.swingReversals` lets more swaps
     through before it starts.
   - `transfer-limit`: the group already runs two transfers with a donor;
     clears as they land.
   - `burst-ending`: the role is short with a hard imbalance, but its model's
     burst should end (by the length of its last completed burst) before a
     transfer lands, so it receives one replica a cycle instead of its whole
     shortfall.
   - `fast-swing-capped`: the role swings faster than a move while another model
     bursts for longer than one; its headroom is capped on its mean need, and it
     serves each crest from what it holds.

   `burst-ending` and `fast-swing-capped` are passing states; give the model a
   floor if it must not lag.
8. **Did the controller just restart?** After a restart, after the optimizer
   starts acting, or when a group first appears, every planned model of the
   group holds what it runs (or its restored target) for one fill timeout, about
   three minutes by default, and nothing in it scales. A fill in flight before
   the restart has no mark, and its receiver's pods must not lose their GPUs
   meanwhile. Expect this on every upgrade or leader change.
   - While it lasts, every planned model shows blocked reason `quiet-period`,
     and the log line `Utilization share: ledger started` carries
     `planningFrom`.
   - A freeze that does not end shows `marks-unreadable` (alert
     `LLMSMUtilizationShareMarksUnreadable`): the controller cannot read the
     transfer marks on the donors' pods. The Error line `Utilization
     share: could not read transfer marks; retrying next cycle` says why,
     typically a missing RBAC grant to list pods in one model's namespace.

   **The need history.** The models' demand history survives a restart in the
   ConfigMap `scaling-manager-utilization-share-history` in the controller's namespace.
   - `Utilization share: need history restored` says it was read back.
     `rolesKnownNow` counts roles whose peaks are known at once; `peaksKnownAt`
     is when the first restored role's peak is known (in the past when some are
     known now).
   - With no usable history (none stored, or one ending more than ten minutes
     before the restart), the headroom cap is on until a
     `stabilization.flappingWindow` of history exists and the peaks are known
     ([a model shrinks while no other model grows](#a-model-shrinks-while-no-other-model-grows)).
     `llmsm_utilization_share_headroom_capped` is not published during the quiet
     period, when the planner does not plan.
   - A history shorter than today's `flappingWindow` (the window was raised
     since) is restored, but its peaks are known only once today's window is
     covered. `Utilization share: stored need history not used` says why an
     entry was ignored (`reason`; `older than its window` when every sample has
     aged out).
   - `Utilization share: could not read the stored need history; the models'
     peaks are unknown for a swing window and their headroom is capped
     meanwhile. Retrying every minute; nothing is written until a read
     succeeds` (with the `group`): the read failed with something other than
     NotFound, typically Forbidden because the Role
     `scaling-manager-utilization-share-history-role` or its binding is missing. Nothing is
     restored or written until a read succeeds, so the stored history is not
     overwritten. `Utilization share: could not store the need history; a
     restart now forgets the models' peaks` is the same for the write. Both are
     logged per group, once per change of the error; `Utilization share: the
     need history store works again` marks recovery.
   - On an install upgraded from before the store existed, the controller-only
     `make deploy-scaling-manager` reports the Role and binding as optional and installs
     without them. Ask an admin to re-run `make setup-prereqs` in the install's
     shape: `NAMESPACE=<ns> make setup-prereqs`; out of reach
     `NAMESPACE=<managed ns> make setup-prereqs LLMSM_NS=scaling-manager-<managed ns> LLMSM_WATCH_NS=<managed ns>`;
     cluster-scoped `make setup-prereqs SCOPE=cluster LLMSM_NS=<controller ns>`.
   - The ConfigMap stays below the API server's 1 MiB limit: at most 128 roles
     per group, and an equal share of 900 KiB per group written. A group over
     either bound leaves out the roles with the smallest stored peaks, which
     count at their `maxReplicas` after a restart. `Utilization share: need
     history truncated; the roles left out count at their ceiling after a
     restart` names them (`dropped`, the first ten), once per change.

   To flush the history (say a model's load changed for good and its old peaks
   keep the cap on), delete the ConfigMap:
   ```bash
   kubectl delete configmap scaling-manager-utilization-share-history -n <controller-namespace>
   ```
   The controller notices on its next read or write (within a minute or so) and
   forgets its in-memory history too, instead of writing it back: `Utilization
   share: the need history ConfigMap was deleted; every model's need history is
   forgotten`. For one window the cap then treats every model as after a
   restart with nothing stored. Editing one group's key by hand does not flush
   it; the next write replaces it from memory. Entries the controller cannot
   parse are removed by its next write, and entries of another format version
   once a week old. `make undeploy-scaling-manager` deletes the ConfigMap.
9. **Could it not mark the donor?** `Utilization share: could not mark a donor pod;
   transfer not started` means a fault stopped the donor's pod being steered: a
   sibling's deletion cost leaves no room for the mark (see [which pod
   leaves](scaling-policy.md#for-model-owners-what-the-optimizer-may-take-and-how-to-protect-a-model)),
   or the patch failed. The donor backs off, shows blocked reason
   `donor-not-steerable`, gets a `UtilizationShareDonorNotSteerable` Event naming
   the cause and the end of the back-off, and is retried after it.

   Two donor states are holds, not failures. In both, the receiver tries another
   donor, and the donor counts no abort, does not back off, and gets no Event:
   - **Its workload is changing:** mid-rollout (by its status, pods of two
     ReplicaSets, or LWS groups of two revisions at or above its partition), a
     pod not yet created, scheduled or Ready, or an LWS group missing or being
     replaced. Logged as `Utilization share: donor's workload is changing;
     transfer not started`, then `donor held while its workload is changing`
     every cycle, with the cause. The donor and the model whose transfer it
     refused show blocked reason `donor-changing`. The hold ends once the workload
     reads stable for `stabilization.consecutiveCyclesBeforeMove` cycles, and
     after one release timeout at the latest. A paused Deployment or a held LWS
     canary rollout stays "changing", and does not give, until resumed or
     finished.
   - **It has nothing left:** every pod (or LWS group) is already given to
     transfers in flight. It is held until one of those releases lands, or for
     one release timeout, and is not counted as `reversal-hold`. At `--v=4`:
     `Utilization share: donor has nothing left to give; transfer not started`.

Other cases:

- **`whole-replica-short`:** the model serves below its need because the quota
  covers the needs in fractions but not in whole replicas (with 8-GPU replicas,
  a quota a few GPUs short of every need rounded up to whole nodes). Moves go to
  the model worse off by weight, and this one gave. Raise the quota by a
  replica, lower a floor, or accept the trade.
- **A P/D model with a blocked reason:** `llmsm_model_scaling_blocked` has no
  `role` label. Read `llmsm_utilization_share_headroom` and
  `llmsm_utilization_share_actionable` by `role`.
- **A lowered quota does not shrink the fleet:** the optimizer does not evict.
  A group above its quota plans over what it holds and moves back under only as
  models scale down.
- **Transfers start but the model does not grow:** read its
  `llmsm_model_scaling_blocked` reasons.

### A model shrinks while no other model grows

**Symptom**: under the utilization-share optimizer a model loses one or more
replicas, at least a few cycles plus one scale-down window after its load fell, and no other
model in the quota group grows to take the GPUs.

**What it means**: the model gave headroom back to the quota. This happens only
while the quota is **contended**.

- **Contended** means the quota cannot hold every model at its peak need over
  the last `stabilization.flappingWindow` at once (a peak counts once two
  readings in a row reach it). While the peaks fit, the whole spare stays spread
  by weight and nothing is given back.
- **Unknown peaks count high.** While no model's peak is known (a new group, or
  every model after a restart with no usable stored history, see step 8 above),
  each counts at its `maxReplicas` (the whole quota without one) until a
  `flappingWindow` of history shows the peaks fit. A model that joins a group
  whose peaks are known counts at what it holds, and does not turn the cap on
  by itself.
- **The cap.** While contended, each model (each role of a P/D model) keeps at
  most `maxHeadroomReplicas` (default `1`) times its weight, rounded up, above
  its need. The rest of the quota stays unassigned, so a model whose demand
  rises can start pods at once instead of waiting for another model's pods to
  finish their requests.
- **The return.** A model that held more than its need plus headroom for
  `stabilization.consecutiveCyclesBeforeMove` cycles in a row (two by default),
  typically after a burst ended, gives all the extra back in one cycle. The
  release then waits its scale-down window, as today's scale-down would. It
  returns only while:
  - no model in the group that can grow is short of its need;
  - its load would stay at or below `stabilization.returnSpareWhenLoadAtMost`
    (default `0.6`) on what it keeps, not counting headroom.

  While more than 0.6 x `queueLengthThreshold` requests (3 by default) wait on
  one of its pods for `consecutiveCyclesBeforeMove` cycles in a row, the return
  also waits, for at most its scale-down window. A decode pod of a P/D model
  counts only while its KV cache is full; prefill pods are not counted.
- **The floor.** It never goes below its need (the higher of current and
  average need while it swings) plus headroom, below what the other models'
  recent peaks leave of the quota in whole replicas, its `minReplicaCount`, or
  its last replica. A model that bursts alone keeps its spare; GPUs are returned
  only when another model's recent peak could use them.
- **Calling it off.** If, during the scale-down window, the model is short of
  its target again or busier than that load on what it keeps, the return is
  called off and it keeps the replica. If another model turns short while the
  return is still releasing, the returned GPUs go to the unassigned GPUs as
  usual, and the idle fill raises that model into them once the replica is
  released.

**How to tell**: the donor's scale target carries a `UtilizationShareGiving`
Event that names "the quota group's unassigned GPUs" and says "because it holds more headroom than maxHeadroomReplicas gives it while no model is short, and stays calm without it; the replica drains after its scale-down window, and is kept if its demand comes back before then; a model whose demand rises takes the GPUs at once". A return called off carries a
`UtilizationShareCancelled` Event: "this model's demand came back, so it keeps
the replica it was giving back". The controller log has
`Utilization share: transfer started` with `returned` set to true and no
`receiver`, then `Utilization share: spare returned to the quota` when the
replica is released. `llmsm_utilization_share_starts_total{kind="return"}`
counts returns per quota group. A model that holds more than its headroom and
is not giving it back shows why in `llmsm_utilization_share_withheld_total`:
`return-not-calm` (its load is above `returnSpareWhenLoadAtMost`),
`return-pod-busy` (its load would let the return go, but more than
`returnSpareWhenLoadAtMost` x `queueLengthThreshold` requests are waiting on
one of its pods; counted until the scale-down window bound passes),
`return-role-short` (another model is short of its need) or
`return-receiver-unplaceable` (the only models below their target are ones no
node can hold a new replica of, so the GPUs would sit unassigned).

Whether the cap is on: `llmsm_utilization_share_headroom_capped == 1` for the
group (published only while the optimizer acts, not in shadow mode, and not
during the restart quiet period, when the planner does not plan). The log says
when it flips, with `peakClaimGPUs` (the models' peaks summed in whole
replicas), `budget` and a `cause`. It turns on with one of:

- `cause=peaks-unknown`: `Utilization share: the models' peaks are not known
  yet -- ...`, with `unknownPeaks` naming the roles counted at their
  `maxReplicas`. This is the new-group rule above, or the restart rule when
  no `need history restored` line preceded it: it turns off
  once a `flappingWindow` of history exists
  (`llmsm_utilization_share_effective_seconds{param="swing-window"}`), if the
  recorded peaks fit.
- `cause=peaks-exceed-budget`: `Utilization share: the models' recent peaks do
  not fit the quota together; each keeps at most maxHeadroomReplicas of
  headroom, and the rest is returned`. The recorded peaks really do not fit.

It turns off with `Utilization share: the models' recent peaks fit the quota
together again; the spare is spread by weight`. Each line carries `scope` as
the metrics label it (`cluster` for the cluster group), so it joins the
group's series.

```bash
kubectl get events -n <model-namespace> --field-selector reason=UtilizationShareGiving | grep unassigned
kubectl logs -n <controller-namespace> -l app.kubernetes.io/name=scaling-manager --tail=-1 | grep 'spare returned to the quota'
kubectl logs -n <controller-namespace> -l app.kubernetes.io/name=scaling-manager --tail=-1 | grep -E 'recent peaks|peaks are not known'
```

**What to do**: nothing, if the model still serves within its targets. The GPUs
are free for whichever model needs them next, and this model takes them back the
same way when its demand rises. Otherwise:

- **More spare on each model:** raise `utilizationShare.maxHeadroomReplicas`. A
  value as large as the models' `maxReplicas` spreads the whole spare by weight
  even while contended and leaves little to return, but a model whose demand
  rises must then wait for another model's pods to drain.
- **Keep replicas longer after demand falls:** lower
  `stabilization.returnSpareWhenLoadAtMost`.
- **Protect one model:** raise its `minReplicaCount`. A higher `weightClass`
  gives it more headroom replicas (weight times `maxHeadroomReplicas`, rounded
  up) but does not shield them from another model's need.

See the [scaling policy reference](scaling-policy.md#optimizer-cluster-default-only-live).

### A role is held by floors or by a release that failed

Read the role's reason first:

```promql
llmsm_model_scaling_blocked{reason=~"floor-pinned|floors-exceed-quota|donors-at-floor|release-timeout|release-taken|release-shape-mismatch"} == 1
```

| reason | means | what to do |
| --- | --- | --- |
| `floor-pinned` | the model's `minReplicaCount` holds at least one replica more than it needs; the share cannot give those GPUs to others | lower `minReplicaCount` if the floor is not deliberate |
| `floors-exceed-quota` | the floors of the group's models add up to more than its budget; every model of the group shows it | lower a floor or raise the quota |
| `donors-at-floor` | the role is short, and no other role holds more than its floor to give | lower another model's `minReplicaCount`, or raise the quota |
| `release-timeout` | the role, as a donor, did not scale down within the release timeout; the release was aborted and it backs off before it is asked again | check the donor's ScaledObject scale-down window, its pods' termination grace, and that KEDA acts on it |
| `release-taken` | the role's last fill timed out: the GPUs its donors released were taken by a pod the scaling manager did not place. Cleared after one release timeout | look for other workloads scheduling onto that accelerator; a `ResourceQuota` or a dedicated node pool keeps them off. For a whole-node model, a `priorityClassName` above the other GPU pods lets its Pending pod evict the one that took the GPU, at the cost of evicting lower-priority pods whenever it waits (see [whole-node models](scaling-policy.md)) |
| `release-shape-mismatch` | the role's last fill timed out: enough GPUs were free in total, but on no node enough for its largest pod. Cleared after one release timeout | the GPUs are fragmented; free a whole node, or use smaller replicas |

The reasons and their timing are in
[utilization-share metrics](prometheus.md#utilization-share-optimizer-metrics).

### A model shows `no-compatible-donor`

**Symptom**: `llmsm_model_scaling_blocked{reason="no-compatible-donor"} == 1` on a
model that is short, while other models on the same accelerator type hold more
than they need.

**What it means**: each of the model's pods needs a donor pod at least as large.
A 4-GPU pod cannot be funded by two 2-GPU pods, since nothing shows they share a
node. No donor in the group has pods large enough.

**What to do**: no optimizer setting changes this. Raise the quota for that
accelerator type, or lower a model whose pods are at least as large. With pods
of more than one size (P/D roles with different GPU counts), each role is judged
on its own pods; find the short one with `llmsm_utilization_share_headroom < 0`.

### A large model cannot be placed

**Symptom**: a model with large replicas (often one whole 8-GPU node each)
stays short, and no transfer toward it starts. It shows one of these reasons:

```promql
llmsm_model_scaling_blocked{reason=~"no-node-fits|no-compatible-donor|release-shape-mismatch|release-taken"} == 1
```

All four mean the same thing for an operator: the optimizer cannot get a
replica of the model onto a node. Alert on all four together (see
[monitoring](monitoring.md#the-metrics-that-answer-specific-questions)).

- `no-node-fits`: no node can hold one replica, even if every pod the other
  models in its group could give on that node went. The rest of each node is
  held by pods the scaling manager does not plan, or by a held role's pods
  (then it clears when the hold ends). It is set every cycle while the model
  is short. It needs node information (a cluster-scoped install, or the
  `gpu-inventory` limiter).
- `no-compatible-donor`: no donor pod, or set of donor pods on one node, can
  host a replica. Without node information, fragmentation shows as this.
- `release-shape-mismatch` and `release-taken`: a transfer's GPUs came free,
  but the replica still did not land. Each expires one release timeout later.

**What it means**: the GPUs are fragmented. The quota may have room, but no
node has a whole replica's GPUs free. While this model is the only one below
its target, the other models keep their spare rather than give it back to
GPUs that would sit unassigned; each cycle this happens is counted as
`return-receiver-unplaceable` in `llmsm_utilization_share_withheld_total`.
Without the optimizer, the same quota would order a replica that stays
Pending.

**What to do**: keep the large model's nodes whole. Put it on its own node pool
or behind a taint it alone tolerates, or use a bin-packing scheduler profile so
small pods fill nodes before they spread. Lowering another model's floor does
not help with `no-node-fits`: it already counts every pod those models could
give.

### Transfer marks left on pods after a downgrade

**Symptom**: after moving to a version without the utilization-share optimizer,
some pods still carry `llm-d.ai/utilization-share-transfer` and a low
`controller.kubernetes.io/pod-deletion-cost` (`-1000`, or lower when a sibling's
cost was lower), so the ReplicaSet removes them first on every scale-down. The
same happens after renaming a controller's `CONTROLLER_INSTANCE`: the controller
removes only marks carrying its current instance, so those written under the old
name stay.

**Prevention**: before downgrading (or renaming `CONTROLLER_INSTANCE`), set
`shadow: true` (or remove the `optimizer:` block) and wait one optimization
cycle. The controller removes its marks and restores each pod's previous
deletion cost. A namespace-scoped install that reads cluster policy from a
separate policy namespace needs a restart for the edit: edit, restart, wait a
cycle. Then check none are left. Both commands below read every namespace
(cluster admin); a tenant uses `-n <ns>` instead of `-A`:

```bash
kubectl get pods -A -o json | jq -r '.items[]
  | select(.metadata.annotations["llm-d.ai/utilization-share-transfer"] != null)
  | .metadata.namespace + "/" + .metadata.name'
```

**Cleanup after the fact**: the mark records the pod's deletion cost from before
the transfer as `prevCost`; restore it, or remove the cost when the mark has
none, and remove the mark (cluster admin as written; `-n <ns>` for a tenant):

```bash
kubectl get pods -A -o json \
  | jq -r '.items[]
      | select(.metadata.annotations["llm-d.ai/utilization-share-transfer"] != null)
      | [.metadata.namespace, .metadata.name,
         ((.metadata.annotations["llm-d.ai/utilization-share-transfer"] | fromjson? | .prevCost) // "none")]
      | @tsv' \
  | while read -r ns pod prev; do
      if [ "$prev" = "none" ]; then
        kubectl annotate pod -n "$ns" "$pod" \
          llm-d.ai/utilization-share-transfer- \
          controller.kubernetes.io/pod-deletion-cost-
      else
        kubectl annotate pod -n "$ns" "$pod" --overwrite \
          llm-d.ai/utilization-share-transfer- \
          "controller.kubernetes.io/pod-deletion-cost=$prev"
      fi
    done
```

A mark that is not valid JSON is treated as having no previous cost. If several
controllers with different `CONTROLLER_INSTANCE` values share the cluster, each
mark names its writer in its `instance` field; run the cleanup only for the
instances that were downgraded (or renamed), by adding that field to the
`select`. A controller with `CONTROLLER_INSTANCE` unset writes no `instance`
field at all, so match it with `== null`, not `== ""`:

```jq
# marks of the instance named old-name
select((.metadata.annotations["llm-d.ai/utilization-share-transfer"] | fromjson? | .instance) == "old-name")
# marks of a controller with CONTROLLER_INSTANCE unset
select((.metadata.annotations["llm-d.ai/utilization-share-transfer"] | fromjson? | .instance) == null)
```
