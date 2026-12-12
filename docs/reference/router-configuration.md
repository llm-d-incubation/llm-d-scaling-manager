# Router configuration

What to set on the llm-d inference router (the Endpoint Picker, EPP) so the
signals the scaling manager reads mean what it assumes.

The scaling manager does not configure the router or route anything. It *reads*
the router, and two router settings decide what it sees:

- **flow control** bounds the gateway queue, which the scaling manager reads as
  demand;
- **scheduling profiles** pick the replica for each request, and so decide
  whether the replicas the scaling manager orders get used.

Neither default is wrong. Both suit short prompts and behave differently under
long ones, and neither tells you when it is what limits you.

## Flow control bounds the demand signal

`internal/collector/registration/saturation.go` and `throughput_analyzer.go`
both read

```
llm_d_epp_flow_control_queue_size or inference_extension_flow_control_queue_size
```

as the model's queued demand. Requests in that queue have reached no engine
yet. `estimateSchedulerQueueDemand` charges them to the roles, and on a
disaggregated fleet they are most of what sizes prefill. **The bound on that
queue is the ceiling on the demand the scaling manager can see.**

Ask the router what it resolved, not the ConfigMap: defaults are filled in at
load and the ConfigMap does not show them:

```bash
# Print the flow-control configuration the router resolved
kubectl -n <ns> logs deploy/<model>-router-epp -c epp \
  | grep -o 'FlowControlConfig:{.*}' | head -1
```

An unconfigured `llm-d-router-endpoint-picker:v0.9.0` answers, in substance:

```
Controller:{DefaultRequestTTL:0s ExpiryCleanupInterval:1s ...}
Registry:{MaxBytes:0 MaxRequests:0
          PriorityBands:[{Priority:0 Queue:ListQueue MaxBytes:1000000000 MaxRequests:0}]}
```

That is three facts:

| setting | value here | meaning |
|---|---|---|
| `DefaultRequestTTL` | `0s` | **no expiry.** A queued request waits until the client gives up. |
| `MaxRequests` (band) | `0` | no count bound applied on this version. |
| `MaxBytes` (band) | `1000000000` | 1 GB — the only bound that actually applies. |

**Check your own version; do not copy this table.** These are what *this*
router resolved with no `flowControl` block. Defaults differ between versions: a
newer one defaults `defaultRequestTTL` to 60s and gives each band a count bound.
The command above prints what yours resolved.

So the queue is bounded by *bytes*, and prompt length decides how many requests
that is. Measured on a 30,000-token prompt trace at 12 req/s, against a fleet
that could not keep up:

| | observed |
|---|---|
| queue depth, peak | **4,772 requests** |
| queue bytes, peak | **814 MB — 81% of the 1 GB band cap** |
| mean time a request spent queued | **181 s** |
| requests evicted, all as `client disconnected: request evicted from queue: request context cancelled` | 246 |

At ~170 KB per queued request the byte cap is reached at about 6,000
requests, so here *bytes* bind first and the count never does. With 500-token
prompts the same cap is tens of thousands of requests, and the queue is in
effect unbounded. The same configuration behaves very differently with prompt
length.

Two consequences for the scaling manager:

1. **An unbounded queue is an unbounded demand signal.** The scaling manager
   keeps ordering replicas for queued work, including work whose client has
   already timed out. The 246 evictions above were all `client disconnected`,
   not the router shedding by policy: with `DefaultRequestTTL: 0s` it never does.
2. **A request queued for 181 seconds is not demand you can serve.** With a
   30-second time-to-first-token objective, a request queued for three minutes
   has already failed. Scaling for it buys nothing and costs GPUs.

### A TTL has to cover two different kinds of waiting

A request cannot dispatch for one of two reasons, and they need opposite
budgets:

| regime | meaning | what waiting buys | right budget |
|---|---|---|---|
| **saturated** | endpoints exist, all busy | a slot frees in seconds | short — keep TTFT inside the objective |
| **empty pool** | no endpoints at all | a pod starts: image pull + weight load | long — minutes |

**This matters more here than usual, because the scaling manager scales to
zero.** Every scale-from-zero is the empty-pool case, and the wait is a pod
start: **60-64 seconds** measured on this stack. A TTL set for a
time-to-first-token objective (30 seconds, say) sheds every scale-from-zero
request about half a minute before its pod is ready. The autoscaler then looks
like it failed to scale, when the router gave up.

v0.11.0 and newer split the two: `defaultRequestTTL` for the saturated case,
`noEndpointRequestTTL` for the empty pool. Each is charged from the later of
enqueue time and the last regime change, so a regime change restarts the
budget. **v0.9.0 does not**: it has `DefaultRequestTTL` and no empty-pool
budget, so one number serves both and the only safe choice is the longer one.
That is why this repo pins v0.11.0 or newer; it pins v1.0.0 today.

### Which router version you need

The two-budget split decides whether a scale-to-zero deployment works or
sheds its own cold starts, so it decides the version. From the shipped binaries,
not release notes:

| flow-control feature | v0.9.0 | v0.11.0 | v1.0.0 |
|---|---|---|---|
| `noEndpointRequestTTL` — the scale-from-zero waiting room | **absent** | present | present |
| `enableEviction` — in-flight eviction | absent | present | present |
| `priority-holdback-policy`, `soft-reflective-ceiling-policy` | absent | present | present |
| `sheddable-eviction-filter` | absent | present | present |
| `slo-deadline`, `edf-ordering`, round-robin and program-aware fairness | present | present | present |

**On v0.9.0 no `defaultRequestTTL` serves a scale-to-zero deployment.** Short
enough for a time-to-first-token objective kills cold starts. Long enough for a
cold start gives up the objective whenever the pool is just busy. Upgrade, or
accept one of those.

#### Migrating to v0.11.0: three changes

A P/D config does not start on v0.11.0 unchanged. Each of these is a startup
failure, and none is in a release note:

**1. `disagg-headers-handler` is gone.**

```
configuration validation failed: plugin type 'disagg-headers-handler' is not registered
```

**Delete the line**; there is no replacement. Upstream `runner.go` registers
only `disagg-profile-handler` (now `disagg.HandlerFactory`, via
`RegisterWithPluginDependencies`) and the three PD deciders. The v0.9.0 types
`disagg.HeadersHandler` and `disagg.PdProfileHandler` merged into one
`disagg.Handler` taking a `StageOrder`. (`header-profile-handler` in v0.11.0 is
*not* it: it is an unrelated Alpha plugin that picks a profile from a header.)

**2. `deciderPluginName` was removed.**

```
failed to parse parameters of the disagg-profile-handler
  json: unknown field "deciderPluginName"
```

Use `deciders.prefill`. v0.9.0 warned at every startup: *"Deprecated parameter
'deciderPluginName', use 'deciders.prefill' instead"*. Before any upgrade, grep
your router's log for deprecation warnings: they are the migration notes.

```yaml
- type: disagg-profile-handler
  parameters:
    deciders:
      prefill: always-disagg-pd-decider
```

**3. Declare the metrics data source.** This one does not crash, which makes
it the dangerous one.

v0.9.0 injected a working `metrics-data-source`; v0.11.0's auto-created producer
does not reach the engines. Without engine metrics every endpoint reads stale,
and the utilization detector scores a stale endpoint as **fully saturated** (it
fails closed). The router starts and reports healthy, then one request against
an idle fleet takes 19-30 s or is shed at the TTL with a 429. Declare it:

```yaml
- type: metrics-data-source
  parameters:
    scheme: "http"
    path: "/metrics"
    insecureSkipVerify: true
- type: core-metrics-extractor
```

After these three, the `flowControl` block resolves as written:
`DefaultRequestTTL: 30s, NoEndpointRequestTTL: 3m0s, PriorityBands:
[{Priority: 0, MaxBytes: 1073741824, MaxRequests: 2000}]`.

**Then verify the P/D split, not just that it starts.** A mistake in the
disaggregation plugins does not crash: it quietly routes everything to one role,
and a benchmark still gives plausible numbers. Drive a dozen completions and
check that *both* roles' `vllm:request_success_total` moved:

```bash
# Read the success counter on one pod per role, before and after the traffic
kubectl -n <ns> exec <pod> -c vllm -- \
  sh -c 'curl -s localhost:$VLLM_INFERENCE_PORT/metrics | grep ^vllm:request_success_total'
```

Measured here after the migration: completions in 27-120 ms (v0.9.0 was
44-113 ms), and 12 requests incremented both roles by exactly 12.

**Pin the router version**; do not inherit it from a benchmark harness. An
unpinned router can change how requests spread and how the queue is bounded
between runs, with nothing in the output saying so.

#### Migrating to v1.0.0

A v0.11.0 config loads on v1.0.0 unless it uses one of the removed plugins
or fields below. From v0.9.0, apply
[Migrating to v0.11.0](#migrating-to-v0110-three-changes) first.

**In this order**, so that nothing goes blank and no router pod is left on a
config it cannot load:

1. **Dashboards and alerts.** Move every query to the `llm_d_epp_*` names in
   the [table below](#metric-names-old-to-new). Routers before v1.0.0 already
   export the `llm_d_epp_*` names, so move dashboards and alerts first;
   nothing goes blank in between.
2. **InferenceObjectives.** Recreate any you keep in
   `inference.networking.x-k8s.io` in `llm-d.ai`; see
   [InferenceObjectives](#inferenceobjectives). Write them as
   `llm-d.ai/v1alpha2` with `spec.poolRef` while routers before v1.0.0 still
   run: those read only that version. Move them to `llm-d.ai/v1` after step 5.
3. **Removed plugins and fields.** Replace anything from the
   [table below](#removed-plugins-and-fields), then bump the router image to
   v1.0.0. Keep the apiVersion at `llm-d.ai/v1alpha1` for now: v1.0.0 still
   reads it, with a deprecation line in the log.
4. **The apiVersion.** Once every router pod runs v1.0.0, change the
   `EndpointPickerConfig` apiVersion to `llm-d.ai/v1`. Not before: a pod of an
   older router that restarts on a `llm-d.ai/v1` config crash-loops (see
   [troubleshooting](troubleshooting.md)). `inference.networking.x-k8s.io/v1alpha1`
   is rejected by v1.0.0 outright.
5. **Verify** what the router loaded, not the ConfigMap:

   ```bash
   # The apiVersion the router parsed, and any deprecation it logged
   kubectl -n <ns> logs deploy/<release>-epp -c epp \
     | grep -o -E '"apiVersion":"[^"]*"|DEPRECATION[^"]*' | sort | uniq -c
   ```

Two more changes that need no step:

- `--pool-group inference.networking.x-k8s.io` is rejected at startup.
- `llm-d.ai/role: both` no longer matches the role filters; use
  `prefill-decode`.

##### Metric names, old to new

v1.0.0 exports only the `llm_d_epp_*` names. Routers v0.9.0 to v0.11.x export
both columns side by side. The scaling manager reads the new name first and
the old one only as a fallback, so it needs no change; this table is for
dashboards, alerts and scripts of your own. Labels not listed are the same.

| Old (gone in v1.0.0) | New | Label changes |
|---|---|---|
| `inference_objective_request_total` | `llm_d_epp_request_total` | adds `fairness_id` |
| `inference_objective_request_error_total` | `llm_d_epp_request_error_total` | adds `fairness_id`, `priority` |
| `inference_objective_request_duration_seconds` | `llm_d_epp_request_duration_seconds` | adds `fairness_id`, `priority` |
| `inference_objective_request_sizes` | `llm_d_epp_request_size_bytes` | adds `fairness_id`, `priority` |
| `inference_objective_response_sizes` | `llm_d_epp_response_size_bytes` | adds `fairness_id`, `priority` |
| `inference_objective_input_tokens` | `llm_d_epp_request_input_tokens` | adds `fairness_id`, `priority` |
| `inference_objective_output_tokens` | `llm_d_epp_request_output_tokens` | adds `fairness_id`, `priority` |
| `inference_objective_prompt_cached_tokens` | `llm_d_epp_request_cached_tokens` | adds `fairness_id`, `priority` |
| `inference_objective_running_requests` | `llm_d_epp_request_running` | was `model_name` only; adds `target_model_name`, `fairness_id`, `priority` |
| `inference_objective_normalized_time_per_output_token_seconds` | `llm_d_epp_request_ntpot_seconds` | adds `fairness_id`, `priority` |
| `inference_pool_average_kv_cache_utilization` | `llm_d_epp_average_kv_cache_utilization` | none (`name`) |
| `inference_pool_average_queue_size` | `llm_d_epp_average_queue_size` | none (`name`) |
| `inference_pool_average_running_requests` | `llm_d_epp_average_running_requests` | none (`name`) |
| `inference_pool_ready_pods` | `llm_d_epp_ready_endpoints` | none (`name`) |
| `inference_pool_per_pod_queue_size` | `llm_d_epp_per_endpoint_queue_size` | `model_server_pod` becomes `model_server_endpoint` |
| `inference_extension_scheduler_attempts_total` | `llm_d_epp_scheduler_attempts_total` | `pod_name` becomes `endpoint_name` |
| `inference_extension_scheduler_e2e_duration_seconds` | `llm_d_epp_scheduler_e2e_duration_seconds` | none |
| `inference_extension_plugin_duration_seconds` | `llm_d_epp_plugin_duration_seconds` | none |
| `inference_extension_info` | `llm_d_epp_info` | none |
| `inference_extension_model_rewrite_decisions_total` | `llm_d_epp_model_rewrite_decisions_total` | none |
| `inference_extension_flow_control_queue_size`, `_queue_bytes` | `llm_d_epp_flow_control_queue_size`, `_queue_bytes` | none |
| `inference_extension_flow_control_pool_saturation` | `llm_d_epp_flow_control_pool_saturation` | none in v0.9.0; v1.0.0 adds `stage` |
| `inference_extension_flow_control_request_queue_duration_seconds`, `_request_enqueue_duration_seconds`, `_dispatch_cycle_duration_seconds` | the same names under `llm_d_epp_` | none |
| `llm_d_inference_scheduler_datalayer_poll_errors_total`, `_extract_errors_total` | `llm_d_epp_datalayer_poll_errors_total`, `_extract_errors_total` | none |

Checked against the metric declarations of llm-d-router v0.9.0, which
registers every row's old and new series together, and v1.0.0, which
registers only the new ones.

##### Removed plugins and fields

These fail the load on v1.0.0:

| Removed | Replacement |
|---|---|
| `by-label`, `by-label-selector` | `prefill-filter` / `decode-filter` / `encode-filter` for roles, `label-selector-filter` otherwise |
| `precise-prefix-cache-scorer` | `precise-prefix-cache-producer` plus `prefix-cache-scorer` with `prefixMatchInfoProducerName` |
| `tokenizer` | `token-producer` |
| `pd-profile-handler` | `disagg-profile-handler` (nested `profiles`/`deciders`) |
| `data-parallel-profile-handler` | `single-profile-handler` |
| top-level `saturationDetector` | `flowControl.saturationDetector` |
| top-level `parser` | `requestHandler.parsers` |

##### InferenceObjectives

v1.0.0 reads `InferenceObjective` only from `llm-d.ai`: `v1` first, `v1alpha2`
as a deprecated second. **An objective left in `inference.networking.x-k8s.io`
is ignored without an error**, and its requests run at the default priority 0.
Routers before v1.0.0 read `llm-d.ai/v1alpha2` and fall back to the x-k8s
group.

The `llm-d.ai` CRD comes from the llm-d-router repository, not from the
router chart, and GAIE ships only the x-k8s one. `deploy/install-epp.sh`
installs the Gateway API and GAIE CRDs only, so install it yourself:

```bash
# Install the llm-d.ai InferenceObjective (and InferenceModelRewrite) CRDs
kubectl apply -k "https://github.com/llm-d/llm-d-router/config/crd?ref=v1.0.0"
```

`v1` targets pools with a list; `v1alpha2` and the x-k8s group with one
reference:

```yaml
# x-k8s / llm-d.ai v1alpha2           # llm-d.ai/v1
spec:                                 spec:
  priority: 10                          priority: 10
  poolRef:                              poolRefs:
    group: inference.networking.k8s.io    - group: inference.networking.k8s.io
    name: my-pool                           name: my-pool
```

Check what the router can see:

```bash
# Objectives in the group v1.0.0 reads, and any left behind in the old one
kubectl get inferenceobjectives.llm-d.ai -A
kubectl get inferenceobjectives.inference.networking.x-k8s.io -A
```

##### P/D routing sidecar

The disaggregation sidecar is released with the router
(`ghcr.io/llm-d/llm-d-router-disagg-sidecar`). v1.0.0 drops `--vllm-port` and
`--connector`; use `--model-server-port` and `--kv-connector`. The
llm-d-modelservice chart renders these flags: v0.4.16 renders the new ones,
v0.4.15 the old ones. Move the chart and the sidecar image together, or every
decode pod crash-loops on `unknown flag: --vllm-port` (or `--connector`).

### What to set

```yaml
# EndpointPickerConfig  (v0.11.0 or newer)
flowControl:
  defaultRequestTTL: 30s        # saturated: your TTFT objective
  noEndpointRequestTTL: 180s    # empty pool: pod start + margin.
                                # Size this from YOUR measured startup --
                                # 60-64 s on this stack, so 180 s is ~3x.
  priorityBands:
    - priority: 0
      maxRequests: 2000         # a COUNT bound, so behaviour stops depending
                                # on prompt length
      maxBytes: 1Gi
```

On v0.9.0, with no split, the only safe single value clears pod start
(`defaultRequestTTL: 180s`), and the TTFT objective goes unserved while the pool
is busy.

Two easy mistakes:

**A TTL acts only if the caller waits at least as long.** Set a gateway request
timeout no shorter than the TTL. Otherwise the client disconnects first, and the
request is evicted as a cancelled context, not shed by policy. That is what all
246 evictions above were (`request context cancelled`): the router had no
budget, so the caller set the only bound.

**Set the count bound explicitly.** With only a byte bound, the depth at which
the router starts rejecting moves tenfold with prompt length, and nothing says
so. On some versions a per-band `0` means "unset, take the default", not "no
limit", so `0` is not reliably unbounded. Read the resolved configuration from
the log.

### The prerequisite that fails closed

Dispatch needs **fresh** model-server metrics. The default saturation
detector scores an endpoint whose metrics are older than its staleness threshold
as *fully saturated*: it fails closed, not open. If the router loses its scrape
path to every endpoint (a NetworkPolicy, a port change, TLS, a starved refresh
loop), saturation pins high, dispatch stalls, and queued requests leave at their
TTL, or with no TTL, never.

Keep the metrics refresh interval well inside the staleness threshold. Watch
`llm_d_epp_flow_control_pool_saturation` next to queue size. On the run
above it peaked at 28.8 with the queue 4,772 deep: saturation was reported, but
the queue had no bound to act on it.

## Scheduling profiles decide whether ordered replicas get used

A P/D router carries one profile per role. The stock prefill profile is:

```yaml
- name: prefill
  plugins:
    - pluginRef: prefill-filter
    - pluginRef: prefix-cache-scorer
      weight: 3
    - pluginRef: queue-scorer
      weight: 2
    - pluginRef: kv-cache-utilization-scorer
      weight: 2
```

Scores are normalised to `[0,1]` and weighted-summed, so **the largest weight
wins ties it should not**. With `prefix-cache-scorer: 3` against
`queue-scorer: 2`, a prefix hit adds up to 3, while the whole gap between an
idle and a saturated replica adds at most 2. A replica that has seen the prefix
gets the request however busy it is.

Measured on the same trace, prefill side, at 8-10 ready replicas:

- the busiest replica held **65-100% of the waiting queue** at the median,
  where even sharing would be ~15%
- fewer than 40% of ready replicas had any queued request at all
- work per replica spread from 34% of the total down to 3%

The scaling manager ordered ten prefill replicas, about four times what the
load needed, and the queue still passed 1,300. **When a scaled-out fleet's
latency does not improve, measure the spread before scaling further.** Routing
can cap latency where no replica count helps.

### What to check first

Check that the affinity you pay for exists at all. Without prefix caching on
the engines, the prefix scorer steers toward KV that was never kept:

```bash
# on an engine pod: is prefix caching even on?
kubectl -n <ns> get deploy <model>-prefill -o json \
  | jq -r '.spec.template.spec.containers[]|select(.name=="vllm")|.args|join(" ")' \
  | tr ' ' '\n' | grep -i prefix

# and is it being used?  0.0 everywhere means it is not
kubectl -n <ns> exec <engine-pod> -- \
  curl -s localhost:8000/metrics | grep '^vllm:prefix_cache_queries_total'
```

On a stack started with `--no-enable-prefix-caching`, those counters read `0.0`
on every replica for the whole run: the highest-weighted prefill signal is
optimising for a cache that does not exist.

### What is NOT established

Swapping the weights (`queue-scorer: 3`, `prefix-cache-scorer: 2`) on this
workload **did not improve prefill latency**: phase-2 time-to-first-token went
from 54 s to 80 s, and the busiest replica's queue share from 65% to 100%. One
run does not show the swap is harmful either: two runs with the weights
*unchanged* scored 100% and 65%, so run-to-run spread is wider than the effect.

Measure the weights on your own workload, over repeated runs; there is no
known-good value. What holds today: *if* your prefill replicas are unevenly
loaded, look at the scorer weights, and measure the spread before changing them.

## Which plugins to add — usually none

The router ships ordering, fairness and usage-limit policies and a saturation
detector. Most are driven by something the *client* sends. A plugin your
traffic cannot drive changes nothing and makes the config harder to read. Check
the input first:

| plugin | needs | inert without it |
|---|---|---|
| `round-robin-fairness-policy`, `program-aware-fairness` | `x-llm-d-inference-fairness-id` per request | every request lands in one `default-flow` and there is nothing to rotate between |
| `slo-deadline-ordering-policy` | a TTFT SLO header, in milliseconds | all requests get a far-future deadline and sort identically |
| sheddable-band tuning (`defaultNegativePriorityBand`) | an `InferenceObjective` with `priority < 0` | unclassified traffic defaults to priority 0, which is **non-sheddable**, so the negative band is never used |
| `priority-holdback-policy` | several priorities *and* `--allow-experimental-plugins` | nothing to hold back |

A benchmark harness sending plain OpenAI completions drives none of these, nor
does most single-tenant production traffic. The flow-control block above is what
matters. The plugins are for genuinely distinct classes of traffic, and then the
first step is the `InferenceObjective`s that classify them.

Worth knowing even unconfigured: sheddability comes only from
`InferenceObjective.spec.priority < 0`. There is no `sheddable: true` field, and
traffic with no matching objective is non-sheddable. A cluster with no
`InferenceObjective`s cannot shed anything by priority, whatever the bands say.

## Changing router configuration

**The router reads its configuration once, at startup** (`--config-file
/config/<name>.yaml`, no reload or watch). The `/config` volume has no
`subPath`, so an edited ConfigMap *does* reach the pod within about a minute,
but nothing re-reads it until the process restarts.

**Restarting the router is a brief outage, not a rolling update.** On a stock
deployment:

- `replicas: 1`
- `strategy: Recreate` — the old pod is terminated *before* the new one starts
- the pod carries both the Envoy proxy and the EPP, and the model Service
  points at it, so it is the data plane and not a sidecar

There is no overlap and no PodDisruptionBudget. In-flight requests are dropped
and new ones refused until the readiness probe passes, typically 10-30 seconds.
**Change router configuration while the fleet is idle**; during a benchmark or
production window it corrupts the run or drops traffic.

```bash
# Patch the config, restart the router, and wait for it
kubectl -n <ns> patch cm <model>-router-epp --type merge --patch-file patch.json
kubectl -n <ns> rollout restart deploy/<model>-router-epp
kubectl -n <ns> rollout status  deploy/<model>-router-epp --timeout=180s
```

Then confirm what the router loaded, not what the ConfigMap says. Defaults and
plugins are resolved at load, and only the log shows the result:

```bash
# Print the prefill profile the router loaded
kubectl -n <ns> logs deploy/<model>-router-epp -c epp \
  | grep -o 'prefill:{Filters.*Scorers: \[[^]]*\]'
```

Expect the weights you set, as floats:

```
prefill:{Filters: [prefill-filter/prefill-filter], Scorers: [prefix-cache-scorer: 3.000000, queue-scorer: 2.000000, ...]
```

Routers before v1.0.0 print the filter as `prefill-filter/by-label`.

## Reading the router's gate

The router's admission gate decides when a request waits in the EPP rather
than reaching an engine. That gate is the saturation detectors each EPP runs,
together with the EPP's request TTL. The TTFT model prices flow control on
the gate the router is configured with, on every answer, in the controller
and in the capacity planner. Nothing turns it on.

**What is read.** For the EPP that dispatches (the prefill EPP behind a
coordinator, else the one EPP), the detectors on the prefill stage:

| Detector | Priced as |
| --- | --- |
| `utilization-detector` | the waiting queue per prefill pod over `queueDepthThreshold`; `kvCacheUtilThreshold` on the decode side |
| `concurrency-detector` | the requests in flight per prefill pod over `maxConcurrency` (`requests`, `hybrid`), their prompt tokens over `maxTokenConcurrency` (`tokens`, `hybrid`) |
| `max-saturation-detector` | held when any child is: of two detectors of one type the lower threshold, and of a utilization and a concurrency detector the one that fills first |

Each EPP's `defaultRequestTTL` is read and shown, not priced yet. A
concurrency detector on the decode stage is shown, and priced only with the
experimental `--gate-forms` (below). `headroom` is the endpoint filter's
burst allowance, not the gate, and is not priced.

**In the controller**, each cycle reads, in every namespace whose TTFT it
prices:

- **The router's series:** which EPPs serve the model, in which role, at
  which build, and with which detectors. From v1.1.0 these include a
  concurrency detector's capacity.
- **The router's configuration**, through the Kubernetes API: the
  InferencePool, its endpoint picker Service, the newest Pod behind it, and
  that Pod's `--config-text` or the ConfigMap key its `--config-file` is
  mounted from. Behind a coordinator it also reads the coordinator's
  Deployment and its `--config`. Each pool is read once every five minutes.

The controller's existing permissions cover every one of these reads. A
configuration in a Secret is not read: there is no secrets verb, by design.
A learner recording always carries the gate the controller read, so a
replay prices what the controller priced.

**In the capacity planner and its panel**, the gate comes from the
recording, then from the files you give with `--router-config`, to the CLI
or to `serve`. The planner never reads the cluster for it. It is repeatable:

```bash
# One EPP serving every phase
capacity-planner ... --router-config epp-config.yaml
# A coordinator in front of role EPPs
capacity-planner ... --router-config role=prefill:prefill-epp.yaml \
  --router-config role=decode:decode-epp.yaml \
  --router-config coordinator=coordinator.yaml
# No file: only what the recording read, every value named
capacity-planner ... --router-config recorded
```

Each file is the `EndpointPickerConfig` as deployed, or the ConfigMap that
holds it as `kubectl get configmap -o yaml` writes it. These flags, read only
with `--router-config`, override single values:

| Flag | Overrides |
| --- | --- |
| `--gate-threshold` | `queueDepthThreshold` of the prefill stage's utilization detector |
| `--gate-kv-threshold` | its `kvCacheUtilThreshold`, from 0 to 1 |
| `--prefill-epp-ttl` | the prefill EPP's, or the one EPP's, `defaultRequestTTL` |
| `--gate-form` | the decode stage's form, for `--gate-forms` |
| `--gate-forms` | experimental, unvalidated: price the decode stage by the form named |

**Each value comes from the first source that has it**:

1. the router's series (the controller, or a recording it made);
2. its configuration in the cluster (the controller, or a recording it made);
3. the files and flags you give;
4. the router code's default for its version.

The panel's Inputs drawer and the planner's assumed lines name the source of
every value: `metric`, `cluster`, `provided` or `default`. A default always
says why it was used, for example `read forbidden: get configmaps x in ns y`.
A refused read, a missing object and an unreadable configuration are reported
separately, never as "no gate". Flow control priced at the defaults with
nothing read is flagged `FlowControlThresholdsAssumed` in the planner's
answer.

**Which configurations read outside the validated region.** The planner's
validation runs priced the router's defaults. `--router-config` and its
override flags put a figure outside only when they change a value flow
control is priced on: a utilization threshold or a concurrency cap of the
prefill stage, compared with what the answer reads without them. A file at
the defaults, `--router-config recorded`, and a TTL alone change no verdict.
`--gate-form` and `--gate-forms` always read outside. The CLI and the panel's
server apply the same rule.

**A key you leave unset takes the router's own default for that key.** That
is still a read value, labelled as the router's default. The request TTL is
the one default that depends on the version. From v0.10.0 the router applies
`defaultRequestTTL` 60s. Before v0.10.0 it applies none, and only the
request's context ends the wait. Set the TTL explicitly if you rely on it.

**Experimental: the decode stage's form.** `--gate-forms` (planner) and the
`slo-gate-form-*` replay switches (controller replay only) price the decode
stage by the detector it runs: a utilization detector, a concurrency cap, or
behind a coordinator a hold on the decode side. They are off by default and
not validated: no recording that carries a gate has been scored against
them. Developer detail is in
[the plan](../plans/engine/router-config-gate.md).

## See also

- [`metrics.md`](metrics.md) — the full metric surface the scaling manager reads
- [`scaling-policy.md`](scaling-policy.md) — thresholds the queue feeds into
- [`troubleshooting.md`](troubleshooting.md) — symptoms and where to look
