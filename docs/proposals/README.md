# Proposals

Design notes for work that is not built yet, or is built and still moving. A
proposal here is **not** a description of current behaviour — check its status
header before trusting it, and prefer the guides and reference docs for how the
system works today.

## Warm capacity

Read the review first; the implementation design says what was built.

- **[Fast model loading, from first principles](fast-model-loading.md)** —
  **start here.** Restates the problem commercially before technically: the
  competitor is a spare replica, not doing nothing, so the pool has exactly one
  thing to sell — one slot covering many models. Sizes that with a loss model,
  names the assumption that can end the project (spike correlation), and lists
  the measurements to take before any code is written.
- **[Warm pool implementation](fast-model-loading-implementation.md)** — how to
  build it: objects, the supervisor API, how a woken model joins its
  InferencePool, the cache policy, the RBAC increase a readiness gate needs, and
  a three-week breakdown for phase 1.
- **[Warm pool: open questions](warm-pool-open-questions.md)** — the three
  things the pool raises that are bigger than a bug fix: the optimizer cannot
  tell a pool replica from a serving one, the pool's vLLM version belongs to FMA
  rather than to us, and what either costs to change. Also records what HAS been
  decided, so it is not re-litigated.
- **[FMA post-mortem](fma-post-mortem.md)** — Fast Model Actuation was the
  earlier route to the same goal. This records what was tried, the measurements
  that killed it, and the four things in this repo that are still FMA and must
  not be swept up with it — starting with the pool's supervisor, which IS FMA's
  launcher. It replaces eight documents removed on 2026-08-27; they are in git
  history.

- **[Warm pool: configuration surface](warm-pool-configuration.md)** — which
  knobs the pool needs and where they live. The pool is a Deployment and its
  settings are annotations on it; three flags were deleted as facts the cluster
  already states.
- **[Retained pools](warm-pool-retained.md)** — built. Holding several large
  models on one set of GPUs, and the rule deciding which one stays awake: the
  model under more pressure, never a coin-flip between two that both want to
  scale.
- **[Warming an engine that spans Pods](warm-pool-lws.md)** — implemented.
  Multi-node sleep and wake on a LeaderWorkerSet, demonstrated without Ray.
- **[Sleep level 1 or 2](warm-pool-sleep-levels.md)** — measured. The pool
  implements level 1 only; this is the case for that, and what level 2 would
  cost if host RAM ever becomes the binding constraint.
- **[Transferring weights instead of reading them](warm-pool-weight-transfer.md)**
  — investigated, nothing built. What the shipped machinery can and cannot do,
  and which of it is worth building.
- **[Reading the weights into memory while the engine starts](weights-prewarm-on-schedule.md)**
  — proposed. A background reader, started by the engine container's command
  before it execs the engine, reads the pod's weight files into the page cache
  while the engine imports: same container, UID and memory cgroup, no new
  container. Measured 19.9 s to 10.0 s of weight load on a 32B model; estimated
  60-90 s on a GLM-class node with one disk and ~0 with striped NVMe. Reads
  every file, because vLLM does. Off by default.
- **[Keeping replicas off nodes whose weights are not there yet](weights-node-gate.md)**
  — built, not yet run on a cluster. The downloader verifies its files, a
  labeller run by the cluster admin sets and removes `llm-d.ai/<model>-cache=ready`
  from them, and the workload patch adds a preferred node affinity and an init
  container that waits for the copy. Why preferred and not required for
  scaling, and the failure modes.
- **[Workloads that bring their own JIT cache](external-jit-cache.md)** —
  proposed, depends on PR #146. When an external cache manager owns the
  engine's compile caches, an annotation tells `make workload-patch` to leave
  them alone and report what it left, instead of warning "COMPILES FROM
  NOTHING" and patching them away.

## Scaling and actuation

- **[Priority scoping](priority-scoping.md)** — parked. Read before redesigning.
- **[Kueue borrowing, and limiters that compose](kueue-borrowing-and-limiter-composition.md)**
  — built (ev-shindin/llm-scaling-manager#136). ev-shindin/llm-scaling-manager#164 makes every declared limiter
  bound together and a replica fit a node; ev-shindin/llm-scaling-manager#180 counts borrowable cohort
  capacity from lenders Kueue would reclaim for, where Kueue governs the pods
  and a GPU bound is declared. Counting other lenders (PR-C) is an open,
  opt-in follow-up.
- **[One claims ledger](claims-ledger.md)** — proposed. What a replica that is
  ordered but not yet visible holds is kept in six stores today, each with its
  own keys and clocks; the limiter fixes in ev-shindin/llm-scaling-manager#183–ev-shindin/llm-scaling-manager#187 were gaps between them.
  One entry per replica claim, one lifecycle and timeout, persisted, read by
  both engines through one view; Kueue borrowing moves to its own package.
- **[Model Kueue per ClusterQueue](kueue-per-clusterqueue.md)** — proposed.
  Bind each variant to its ClusterQueue through its pod template's
  `kueue.x-k8s.io/queue-name` label and compute every Kueue figure per queue.
  Replaces ev-shindin/llm-scaling-manager#186's per-namespace min and `multi-queue-namespace`, and makes a
  shared queue one budget instead of a ceiling each namespace sees in full.
- **[Utilization-share optimizer](utilization-share-optimizer.md)** — built:
  shadow mode and actuation (stages 1 and 2); the short window for urgent
  transfers (stage 3) is design. Spend the whole quota: every model gets what it
  needs, and the spare is shared as headroom by weight; when the quota cannot hold every
  model's peak at once, capped at one replica per role times its weight by
  default (`maxHeadroomReplicas`), the rest left unassigned. Rebalance by transfer
  when a model leaves a tolerance band, scaling down first and scaling up only
  into GPUs the donor has actually released. Built for P/D models on multi-GPU
  replicas; what stage 2 does not yet do is listed in its §13.
- **[A release the swap can survive](managed-keda-behavior.md)** — measured: a
  ten-replica release takes 420 s under a 300 s stabilization window, so a role
  waiting on GPUs another role has been told to free waits that long. Proposes
  shortening that one field, on the shrinking target only, through the
  `scalingManagerOwnership` opt-in. Also records what the same run does **not** show, and
  the plateau that was wrongly blamed on it.
- **[Passive mode](passive-mode.md)** — built. The controller computes, logs
  and publishes everything and moves no replica count, controller-wide or per
  model. Holds the live count when our trigger is alone; stays inert beside
  KEDA's own triggers so KEDA scales and we observe. Records the audit of what
  compares against the controller's own previous output.
- **[Passive mode without KEDA](passive-without-keda.md)** — implemented. When
  the KEDA CRD is absent the controller registers labelled Deployments and
  LeaderWorkerSets itself, every model is passive, and active is refused with
  a status; the one manifest applies without the `keda.sh` kinds.
- **[Scaling a DisaggregatedSet](disaggregatedset.md)** — built. How the LWS
  project's prefill/decode object scales (independent roles, one `/scale` per
  role through `DisaggregatedSetRoleScaler`), what that means for us, the role
  writer for Static roles (LWS v0.9.0), and the follow-ups: release-gated pods
  as supply, group keys during a rollout.

## Install and release

- **[Install from the release, not from a checkout](install-from-release.md)**
  — proposed. The release attaches rendered, digest-pinned, cosign-signed
  manifests; the operator applies them with `kubectl`, edits one settings
  ConfigMap (passive by default; passive, shadow and active become live
  `kubectl patch` steps), and runs a preflight Job that reports each
  prerequisite as PASS, WARN, FAIL or UNKNOWN. Lists what the install scripts
  do that a static manifest cannot and where each goes. `make
  deploy-scaling-manager` stays a supported second path on the same render,
  names and settings, so an install can move between the two. Records the
  2026-11-10 decisions, the migration, and what ships in v0.11.0.
- **[Install in two commands, from the tools image](two-command-install.md)**
  — proposed. `smt admin-setup` (cluster admin) and `smt install` (namespace
  owner) replace the README's ~20-command block, with the release files baked
  into the tools image. Settles scope, upgrade, air-gapped use, privileges,
  re-runs, preflight results, dry-run and the CI gate.
- **[Install with kubectl and kustomize, without docker](kubernetes-native-install.md)**
  — phase 1 built (#409, v0.13.0); the rest partly built or open. Signed
  files applied as downloaded by two `kubectl`-only scripts; the
  [kubectl install guide](../guides/kubectl-install/) has the commands.
  Records what was built and why, and what each later phase still needs:
  `config/install` and a kustomize tarball, the plan for LeaderWorkerSets and
  DisaggregatedSets, the e2e in CI, and a least-privilege path per namespace.

## Engine and analyzers

- **[Replicas that change P/D role in place](pd-role-switch/)** —
  experimental; needs a patched vLLM that is not shipped. Why a stock llm-d
  deployment cannot re-role a replica (the role label is in an immutable
  selector), a deployment shape that can, and an
  [evaluation plan](pd-role-switch/evaluation.md) for what switchability costs.
- **[Analyzer metric interface](analyzer-metric-interface.md)** — partly
  built: the per-analyzer `(D, P)` contract, the `llmsm_analyzer_*` series and
  an external PromQL analyzer. How analyzers combine was replaced by the
  composite below.
- **[The composite analyzer](composite-analyzer.md)** — built, still moving.
  How listed analyzers combine into the one signal the optimizer reads, the
  decisions behind it, its known limits (ev-shindin/llm-scaling-manager#305, ev-shindin/llm-scaling-manager#226) and the target: each
  analyzer at its own band, and no dependence on saturation's units.
- **[Sizing a backlog](backlog-sizing.md)** — what the shape-swap P/D run
  showed: peaks of 7 and 9 decode replicas against a need of 2, troughs of 1
  that caused the next peak. Three fixes landed (the throughput floor among
  them); the open question is that a queued request is charged as KV held at
  once, when a backlog needs throughput.
- **[What counts as a serving replica](what-counts-as-a-serving-replica.md)** —
  the count scaling manager derives capacity from means "Pods that reported metrics", is
  used as though it meant "Pods taking traffic", and the gap produced three
  symptoms investigated as unrelated bugs.
- **[Count only the replicas the router can reach](pool-selected-supply.md)** —
  built. A Pod its InferencePool does not select takes no router traffic and
  is no longer counted as supply. A variant whose pod template no pool selects
  is held at its replica count, with an Event saying why and how to release
  it. Pools that cannot be read leave supply counted as before.

Traffic shape and the units capacity is priced in — read the per-token economy
last; it is the unit change that makes the other two land.

- **[Traffic shape shifts](shape-shift-treatment.md)** — what a shape change
  does physically, what the analyzer sees late, and the four directions with
  which rows are measured and which are predicted. Derives decode's mu from the
  ITL line so a shift reprices on the cycle it is observed.
- **[Prefill capacity from a fitted TTFT model](prefill-ttft-model.md)** —
  superseded for the model by [what-if capacity](slo-capacity-planner.md). Its
  `TTFT(T) = A*T + B` fit was built and removed (queue wait landed in the
  intercept). Still worth reading for the measurements, and for the floor's
  derived prefill mu, which survives as a consumer of `V_P`.
- **[A per-token economy](per-token-economy.md)** — the reference for every
  component and formula in the saturation analyzer, and the argument for making
  tokens the native unit of demand and capacity on both roles. Both documents
  above convert their result back into requests per second at the boundary;
  this one deletes that conversion, which is what the stale-shape hold, the
  output-length bucket keys and prefill's dropped backlog all depend on.
  Measures the `I`-up direction the shape-shift table lists as unrun.

- **[Structuring the analyzers](analyzer-structure.md)** — the analyzers
  work; reading them is expensive, and that cost is now producing defects.
  Measures what is actually wrong (two grab-bag files of 35 and 43 functions,
  one 155-line pipeline, the same weighted mean written three times, a
  vestigial `_v2`) and what is NOT (function length, and the comment density,
  which is why the system is debuggable and must survive). Six stages, each
  landable alone, none permitted to change a decision.

- **[Every signal as a metric](signals-as-metrics.md)** — the numbers that
  produce a scaling decision exist only as log fields; 41 metrics are published
  and nearly all are outcomes or health. Proposes the names and the label
  vocabulary for the chain in between, with the cardinality arithmetic and the
  reason-label rule it has to obey. Draws the line this repo already argued:
  observability yes, a metric for KEDA to threshold instead of the scaling manager computing
  the target no.

- **[One learner lifecycle for the analyzers](analyzer-learner.md)** —
  proposed. Fourteen learned quantities each admit, fit, forget and log in
  their own way, and the same defects (transients admitted, a first sample
  taken raw, stale values, missing readings read as zero, one reading
  dominating) were fixed in one after another. One lifecycle (admit with a
  reason, fit, predict with an age, validate, refit / forget / hold) and one
  settled-replica tracker; each learner keeps its model and its direction
  policy, so k2 still only falls.

- **[Learned-state sharing by similarity](learned-state-sharing-by-similarity.md)**
  — each variant stores only its own k2, throughput and ITL readings, and a
  variant with none reads the most compatible other variant's: same flags,
  then compatible on what matters, then the formula. Today k2 and saturated
  throughput are pooled across namespaces and engine configurations, and the
  pooled k2 becomes a variant's own, so a donor with a higher one makes it
  order fewer replicas. A borrowed reading may only make a variant more
  conservative, and it expires, because a k2 that is too low never corrects
  itself: nothing saturates, so nothing is measured. Replaces the identity
  digest as the gate for sharing on ev-shindin/llm-scaling-manager#126, after seven measured ways to make
  that digest wrong.
- **[Engine structure](engine-structure.md)** — scope and layering of the
  engine packages: what to split, and which way imports may point.
- **[A role at its ceiling starves every other role](prefill-starved-by-exhausted-role.md)**
  — on a P/D fleet, one role at its `maxReplicas` aborted the scale-up pass for
  both roles; one `break` in the paired allocator.
- **[Sizing against in-flight capacity](sizing-against-in-flight-capacity.md)**
  — count replicas already starting, and when they will serve, before ordering
  more or releasing one.
- **[Learned state across a restart: a snapshot](learned-state-snapshot.md)**
  — a restart forgets every k2, throughput window, ITL baseline and start
  estimate, and a forgotten k2 falls back to a higher capacity, so fewer
  replicas. Stores them in one ConfigMap, each entry with its own clocks so a
  restore never makes a figure younger; leader-only writes, deletion flushes,
  off by default. Supersedes the Prometheus refit in ev-shindin/llm-scaling-manager#116, which cannot
  attribute old readings to a variant now that learned state is per variant.
- **[Learned state: share the evidence, keep the estimates per consumer](shared-evidence-per-consumer-estimates.md)**
  — proposed; nothing built. The snapshot holds the controller's estimates (a k2 biased low on purpose, held lines
  and floor B, lower bounds), and the capacity planner inherits them. Split it into shared evidence (readings,
  clocks, settle flags, tier, engine arguments) and estimates per consumer, sort the 18 `PlannerSwitches` into
  evidence and estimator rows, reuse across variants by partial pooling instead of equality keys, and restore the
  ITL windows at a restart (#520). Staged switches, with recordings and the `v1` snapshot byte-identical.
- **[SLO tiers](slo-tiers.md)** — phase 0 (the analyzer, observing) and step
  2a (the TTFT curve's inputs, observed) built; nothing that changes a replica
  count is. A separate `slo` analyzer prices each variant at the fill where its
  fitted ITL line meets a mean-TPOT target, and judges a TTFT percentile on the
  router's histogram, the one TTFT that includes the flow-control queue.
  Combined later by the composite analyzer: guard mode (max with saturation)
  or sizer mode (saturation explicitly disabled, the per-variant fallback).
  Review findings are folded in.
- **[What-if capacity](slo-capacity-planner.md)** — proposed. Answers two
  questions from a recording, a live Prometheus or the controller: what rate
  a TTFT/TPOT SLO allows, and what SLO a given number of prefill and decode
  replicas holds before it saturates, per token bucket or for the current mix.
  Reuses the ITL line and the TPOT pricing as they are.
- **[What-if capacity: end-to-end TTFT](slo-capacity-planner-ttft.md)** —
  proposed. The TTFT model nothing has today: prefill capacity as a token
  throughput, a per-pod queue with the measured imbalance, the router's
  flow-control queue above the rate where its gate closes, and an optimised
  union bound for the percentile. Shared with the SLO analyzer's TTFT pricing;
  validated by a fixed-replica staircase.
- **[Capacity planner](capacity-planner.md)** — proposed. A
  graphical front end for what-if: prefill and decode replicas, a rate and SLO
  targets on sliders, TTFT and TPOT curves with the point at the chosen rate and
  the rate at the target, and the most the fleet serves with the binding role.
  An HTTP API served by `capacity-planner serve`, a small web page on it that opens on a
  Prometheus window, and Grafana for monitoring only; why v1 prices the
  critical class alone and the current mix as one TTFT line.
- **[Capacity planner: fit in the background, price against a snapshot](capacity-planner-async-fit.md)**
  — proposed; nothing built. Opening a source replays it on every open (1 to 4 s
  on a lab recording, 7 minutes on a production day). Fits each source in the
  background into an immutable snapshot keyed by the source and its fit options,
  published in stages; prices the point before the band; pre-evaluates the knobs
  around the one on screen while idle; and, in cluster, starts from #540's shared
  evidence. The 202 while a fit runs is opt-in, so existing clients are unchanged.
- **[Predicted latency and capacity in the controller](predicted-latency-in-controller.md)**
  — proposed, skeleton built. The capacity planner's latency and capacity
  figures carried into the analyzers that own each quantity, from shared
  model code: per quantity, the signals, the learner (an existing one, or a
  v2 mode of it), the owning analyzer, its series, the switch, and what waits
  for the models' freeze; the parity test and the turn-on rule. Built,
  switched off: the v2 inputs as collector signals, the shared builders, and
  the slo analyzer's coverage series.
- **[A shared knee](shared-knee.md)** — proposed; nothing built. One knee per
  role for the controller and the planner: the lowest of the limits set by
  compute, GPU KV, the KV storage tier, KV transfer bandwidth and the step
  budget. The saturation analyzer learns each one from its own series. The
  controller uses it as a floor under the latency count, and the planner as
  its knee, with the same "bound by". Production days saturate none of them,
  so it names the lab runs that must.
- **[Record for the capacity planner from the controller](controller-recording.md)**
  — proposed. Makes the learner recorder an operator option: a live
  `plannerRecording` settings key over an always-mounted `emptyDir` (a PVC at
  install), runs split into parts read in order (a run whose oldest parts
  rotated out is read cold), a ceiling that keeps the `emptyDir` from
  evicting the Pod, one run per model namespace, `smt recording fetch` over a loopback
  endpoint gated on `pods/log` on the controller and in each namespace,
  the same-tag version rule, what a file holds, and how the cost is measured.
