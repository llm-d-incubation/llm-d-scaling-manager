# The router gate, read from the router

Status: stage 1 built (reader, recording, provided files, panel lines). The
prefill stage's gate (utilization thresholds, concurrency caps, a
max-saturation detector's stricter child) is priced always, in the controller
and the planner: reading it is a bug fix, not a switch. Stage 2 (the gate
forms) and stage 3 (role-aware TTFT sizing) are built behind replay switches,
all off. Neither is scored yet: no committed recording carries a gate. The
decode-EPP queue feed (form b2) is not on this base: it needs the decode-EPP
queue model.

## The problem

The TTFT model prices the router's admission gate (the saturation detector the
EPP runs before dispatch) and its queue. Until stage 1 it held the gate's
parameters as fixed assumptions. Every one of them is configurable in the
router, and deployments differ: one EPP with the default utilization detector,
or a coordinator in front of a prefill EPP and a decode EPP, each with its own
detectors per stage and its own request TTL.

So the gate is read, never assumed. The only figures the code holds are the
router code's own defaults for a key its configuration omits, at the pinned
release (`deploy/install-epp.sh`, `LLM_D_ROUTER_VERSION`), each carried with
source `default` and flagged.

## Source order

Per parameter: **metric, then cluster, then provided, then default.** An
answer is never refused for want of a gate parameter.

- **metric**: the router's own series. The EPPs that serve the model
  (`llm_d_epp_flow_control_queue_size` by job), role EPPs and a serving
  coordinator (as `router_layout.go` reads them), builds (`llm_d_epp_info`,
  `llm_d_coordinator_info`), detector names per stage
  (`llm_d_epp_flow_control_detector_saturation`), and from v1.1.0 a
  concurrency detector's capacity (`llm_d_epp_flow_control_detector_capacity`,
  summed over the endpoints it evaluates, so cap = capacity / endpoints).
  No series carries a TTL or a utilization threshold.
- **cluster**: the EndpointPickerConfig read through the Kubernetes API.
- **provided**: `--router-config` files and the single-parameter flags, on
  the planner CLI and `serve`.
- **default**: the router code's default, source `default`, with the read
  that failed in its note.

A read that the API refuses is `forbidden`. An object the chain names that
does not exist is `notfound`. A configuration the API cannot give (in a
Secret, baked into the image, not parsed) is `unreadable`. These are three
separate states, each naming the request where the read stopped, and each
falls through to provided and then default. A forbidden read is never
treated as an absent gate.

## Reading the configuration from the cluster

The read follows this chain:

1. Start from each InferencePool (v1, else v1alpha2) that serves the model.
   The pool gives the role (selector `llm-d.ai/role`) and the endpoint picker
   Service.
2. From the Service selector, take the newest Pod.
3. In that Pod's EPP container, read `--config-text` inline. Otherwise read
   `--config-file`, from the ConfigMap key mounted at its path (plain,
   `items`, `subPath`, or projected).
4. Behind a coordinator, list the Deployments and take the one running the
   coordinator image. Read its `--config` the same way.

The verbs are get inferencepools, get services, list pods, get configmaps and
list deployments. The controller already holds all of them (see RBAC below),
and nothing reads a Secret.

## The router code's defaults (llm-d-router v1.0.0)

Paths are under `pkg/epp/framework/plugins/flowcontrol/saturationdetector/`
unless named.

| key | plugin / section | default | file:line |
|---|---|---|---|
| `queueDepthThreshold` | utilization-detector | 5 | `utilization/config.go:31` |
| `kvCacheUtilThreshold` | utilization-detector | 0.8 | `utilization/config.go:33` |
| `metricsStalenessThreshold` | utilization-detector | 200ms | `utilization/config.go:36` |
| `headroom` | utilization-detector | 0 | `utilization/config.go:38` |
| `inFlightLoadProducerName` | utilization-detector, concurrency-detector | the default producer | - |
| `maxConcurrency` | concurrency-detector | 100 | `concurrency/config.go:106` |
| `headroom` | concurrency-detector | 0 | `concurrency/config.go:108` |
| `concurrencyMode` | concurrency-detector | requests | `concurrency/config.go:110` |
| `maxTokenConcurrency` | concurrency-detector | 1000000 | `concurrency/config.go:112` |
| `failOpen` | concurrency-detector | true | `concurrency/config.go:114` |
| `defaultRequestTTL` | flowControl | 60s from v0.10.0; **none** at v0.9.0 and before (zero: only the request's context ends the wait) | `pkg/epp/flowcontrol/controller/config.go:34` (v1.0.0; `:33` v0.10.0, `:35` v1.1.0); v0.9.0 `:37-38` |
| `noEndpointRequestTTL` | flowControl (from v0.11.0) | 60s; defaultRequestTTL where only that is set | `controller/config.go:39`, `:134-140` |
| `maxRequests` | flowControl priority band | 5000 | `pkg/epp/flowcontrol/registry/config.go:53` |
| `maxBytes` | flowControl priority band | 1000000000 | `registry/config.go:48` |
| detector when flowControl names none | loader | utilization-detector | `pkg/epp/config/loader/defaults.go:290-297` |

The TTL default follows the version that was read: the series' `build_ref`,
else the image tag. An unset TTL is resolved against that version
(`domain.RouterDefaultTTLSeconds`). With no version read, the default is the
pinned release's, and its source is `default`. The decode queue never takes a
default TTL. It prices an unread TTL on the share's safe edge, flagged.

The research model's "TTL 30 s" is not a router default. It is the explicit
`defaultRequestTTL: 30s` of the P/D benchmark scenario
(`hack/benchmark/scenarios/guides/pd-disaggregation.yaml:310`).

The reader parses the TTLs, the detector type per stage, both thresholds,
both caps, headroom, mode and in-flight credit. The parameters it leaves
unread are these:

- the staleness threshold and `failOpen`, which change no onset;
- the band limits, which bound a queue's length and not its wait;
- a priority band's own TTL and a concurrency detector's `endpointOverrides`,
  which are both named in the gate's notes.

A prefill stage gated on the decode router's in-flight count (form b1 below)
has **no upstream configuration key** through v1.1.0. The reader reports its
producer as `named producer not in this config` and does not price it.

## The gate model, selected per layout

The form is chosen from the detector type and feed per stage, not from the
version string. The version only sets the default of an unread parameter, and
whether `detector_capacity` can exist (v1.1.0 or later).

| form | when | onset / hold | parameters |
|---|---|---|---|
| (a) score gate with credit | one EPP (with or without the P/D sidecar); a utilization detector whose in-flight producer resolves | today's `GateOnset`: `lam (mbar + Z) = n D` | n = queueDepthThreshold, KV threshold |
| (a') score gate, waiting only | a utilization detector whose producer does not resolve | the stage holds at `Lq = n` waiting per pod | n |
| (a'') concurrency cap | a concurrency detector in requests mode on the decode stage | onset `lam* = cap D / (T_P + Z + T_dec)` | cap, headroom |
| (b1) prefill hold on decode full | a prefill EPP with a decode-stage concurrency detector fed by the decode router | the prefill holds when `lam (Z + T_dec) / D >= cap` | cap per decode endpoint |
| (b2) decode-EPP queue | a coordinator with role EPPs; flow control on in the decode EPP | `whatif.DecodeQueue`, `C = cap N_d`, patience = TTL | the decode EPP's cap and TTL |
| (b3) prefill hold on decode KV | a prefill EPP with a decode-stage utilization detector | holds only at KV >= kvCacheUtilThreshold | KV threshold |
| unknown | nothing read | (a) at the defaults, flagged, banded by the span of (a) and (a'') | defaults |

## Stages

### Stage 1 (built)

- `domain.RouterGate` with `Param[T]` and its source, read every cycle in a
  namespace whose TTFT is priced, and recorded in every learner recording.
- `config.ParseEPPConfig` and `config.ParseCoordinatorConfig`.
- `collector.CollectRouterGate` (metrics first, then the cluster).
- Planner `--router-config` with the single-parameter flags; a file may be
  the ConfigMap as exported. The planner never reads the cluster for it.
- `RouterGate.FlowControlRead` (`router_gate_flow.go`) and
  `slo.GateFlowControl` price the prefill stage on every answer: of each
  parameter the strictest any detector sets, a utilization detector's
  thresholds as the queue onset and a concurrency detector's caps
  (`whatif.FlowControl.PrefillRequestCap`, `PrefillTokenCap`) as an onset of
  their own; the one that fills first binds. Nothing read is the router's
  defaults, flagged `FlowControlThresholdsAssumed`. The request TTL is shown,
  not priced.

### Stage 2: the gate forms (built)

- **Form selection.** `RouterGate.PickForm()` (the name `Form` is the
  `--gate-form` field) reads the decode-stage detector of the EPP that
  dispatches: the one EPP, or the prefill role-EPP behind a coordinator. A
  detector that only carries a default is not a reading. `--gate-form`
  overrides the pick.
- **Where it is priced.** In the TTFT model's flow-control stage
  (`whatif.FlowControl.Decode`, `internal/signals/whatif/ttft_gate_forms.go`),
  on the onset and on the closed share. Nil is today's gate. The research port
  `GateOnset` has no product caller, so the forms were built in the model the
  product prices on, not on it.
- **Counts.** Each form is a count per decode pod, a mean by Little's law. The
  closed share reads the same count at the admission chain's state.

  | form | count | over |
  |---|---|---|
  | (a) | lam/D x prefill sojourn (wait + own time, with the pull) + decode queue | `queueDepthThreshold`; KV over `kvCacheUtilThreshold` |
  | (a') | decode queue (today's score) | the same |
  | (a'') | lam/D x prefill sojourn + decode requests in system | `maxConcurrency` |
  | (b1) | lam/D x pull + decode requests in system | `maxConcurrency`, only when provided |
  | (b2) | none on the prefill EPP: the decode-EPP queue (`slo-ttft-decode-queue`) | |
  | (b3) | KV fill | `kvCacheUtilThreshold` |

  The prefill stage's thresholds come from the prefill-stage detector. Headroom
  is the endpoint filter's burst allowance, not the gate's score, and is not
  priced.
- **Unknown form.** (a) at the router's defaults, flagged `GateFormAssumed`.
  The decode onset is banded with (a'') at the default `maxConcurrency`
  (`whatif.DecodeOnsetBand`, computed on demand so no result's shape changes).
- **Switches.** `slo-gate-form-a`, `-a-prime`, `-a-concurrency`, `-b1` and
  `-b3`, plus the existing `slo-ttft-decode-queue` for (b2). They are off from
  the constructor and replay-only. Each prices only a cycle that carries a gate
  and picks its form; no committed recording carries one, so no golden moves.
  The planner equivalent is `--gate-forms` with `--router-config`.

### Stage 3: role-aware TTFT sizing (built)

`slo-ttft-sizes-decode` sizes each role from its own side of the TTFT target.

- **The split.** TTFT is a prefill part (the prefill queue and compute, the
  pull) plus a decode part (the decode gate in the form stage 2 picks, the
  decode-EPP queue, the decode admission). Each role's count moves only its
  own part. `whatif.SizeRoles` searches the pairs of counts and takes the one
  that meets the target with the fewest GPUs (GPUs per pod from each
  variant's requests). Ties go to the pair nearest the running one. The
  search runs over the same fleet builder that prices every other figure, so
  f, the shares and the gate move with the count. There is no special case
  for any count.
- **Rebalance.** A role is cut below its running count only where the pair
  still meets the target at every corner of its band: the sensitivity
  corners (V_P and f either way), and the gate at the other edge of its band
  where the gate's form is assumed. A cheaper pair that meets only on the
  point figure is reported as held by the band. Decode is never asked under
  its own need (its demand over its per-replica capacity), and an unread
  need never lets it shrink.
- **Controller ordering.** In a rebalance the binding role grows first. The
  role that shrinks is asked at its running count until the grown role's new
  pods are Ready, and only then asked down. This is read from the Ready
  counts every cycle, so the analyzer holds no state for it. The analyzer only
  observes: it moves its per-role demand and target series, as
  `slo-ttft-sizes-prefill` does, and takes that switch's prefill ask where
  both are on. A model with several prefill or decode variants, or with no
  decode line, is not role-sized.
- **Planner.** `replicas-to-slo --ttft-sizes-decode <target>` runs the same
  search at the operating rate. It reports the pair, the binding role, and
  any rebalance with its reason. Decode is held at its recorded count at
  least, because its TPOT count is the row beside it.
- **Not built.** The binding-side share, meaning the windows where the decode
  detector saturates before the prefill one, waits for recordings that carry
  detector saturation.
- **Scoring.** Both switches are off and are scored per model class on
  recordings with a gate. On the lab's family A, 2+2 measured about the same
  as 2+1, so a decode answer is never the cheaper one there. The layout this
  stage is for is the one where decode saturation drives TTFT.

## RBAC

The rendered overlays already grant every verb the read uses. No new verb is
needed, and no secrets verb is added.
