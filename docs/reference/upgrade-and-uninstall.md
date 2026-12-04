# Upgrade and uninstall

How to upgrade the controller safely, what a restart costs, and what an
uninstall removes and leaves behind. `$NS` is the namespace the controller runs
in.

> Part of the [deployment guide](../../deploy/). Day-to-day checks are in
> [After the install](operations.md); symptoms in [Troubleshooting](troubleshooting.md).

Installed with kubectl from the one manifest? Its
[upgrade and rollback](../guides/kubectl-install/README.md#upgrade-and-rollback) and
[uninstall](../guides/kubectl-install/README.md#uninstall) are in its guide.
This page covers the `smt`, release-file and checkout installs.

## Pin the version

An install from a checkout of `main` deploys
`ghcr.io/llm-d-incubation/llm-d-scaling-manager:main`. `:main` is a
**floating** tag, rebuilt on every push to `main`, and the installer pulls it
with `imagePullPolicy: Always`. Any pod restart (a node drain, an eviction, a
leader change) can start different code from what you tested. Do not run
production on it.

Pin a release tag or a digest, and deploy with the manifests from the **same**
release. An image older than the manifests crash-loops on flags it does not
know. Releases are listed on the
[Releases page](https://github.com/llm-d-incubation/llm-d-scaling-manager/releases).
Each release's notes list its image digest. A digest names one build, and a
tag could in principle be re-pushed.

```bash
CONTROLLER_VERSION=v0.14.0-rc2
CONTROLLER_IMAGE=ghcr.io/llm-d-incubation/llm-d-scaling-manager:v0.14.0-rc2
git checkout "$CONTROLLER_VERSION"
make deploy-scaling-manager NAMESPACE=<namespace> IMG="$CONTROLLER_IMAGE"
# out-of-reach shape (the cluster admin runs it): the controller runs in llmsm-<namespace>
NAMESPACE=<namespace> make deploy-scaling-manager LLMSM_NS=llmsm-<namespace> \
  LLMSM_WATCH_NS=<namespace> IMG="$CONTROLLER_IMAGE"
```

`IMG_TAG` sets the tag of the default `IMG`; `IMG` replaces the whole reference.
The pull policy follows the reference: `IfNotPresent` for a digest or a `vX.Y.Z`
tag, `Always` for anything else. `LLMSM_IMAGE_PULL_POLICY` overrides it. Confirm
what runs:

```bash
kubectl get deploy scaling-manager-controller-manager -n "$NS" \
  -o jsonpath='{.spec.template.spec.containers[0].image}{"  "}{.spec.template.spec.containers[0].imagePullPolicy}{"\n"}'
```

Pass every install-time variable you used the first time (`SCOPE`,
`ENVIRONMENT`, `DEPLOY_ALERTING_RULES`, ...) on every upgrade. An upgrade
re-renders the install from them. For example, leaving `DEPLOY_ALERTING_RULES`
at its default `false` deletes the alert rules. The full list is in
[Installer options](install-options.md).

The limiter is the exception. A re-run without `LLMSM_LIMITER` keeps the limiter
the controller's `scaling-manager-scaling-policy-config` already declares; pass `LLMSM_LIMITER`
only to change it. Limiters an admin published in a policy namespace
(`make enable-physical-limiter`) are never touched by `make deploy-scaling-manager`.

## Upgrade

1. **Back up your policy.** The install writes the keys of the `default` entry of
   `scaling-manager-scaling-policy-config` that it renders (the thresholds and
   `analyzers`) and keeps the rest; keep a copy of what you tuned
   ([Changing policy safely](operations.md#changing-policy-safely)).
2. **Check prerequisites** against the new release. It is read-only:
   ```bash
   make check-prereqs NAMESPACE=<namespace>
   # out-of-reach shape: the controller runs in llmsm-<namespace>
   NAMESPACE=<namespace> make check-prereqs LLMSM_NS=llmsm-<namespace> LLMSM_WATCH_NS=<namespace>
   ```
   A new release can need a kind or a permission the old one did not. If it
   reports missing prerequisites, a cluster admin runs, once:
   ```bash
   NAMESPACE=<namespace> make setup-prereqs        # (cluster admin)
   # out-of-reach shape
   NAMESPACE=<namespace> make setup-prereqs LLMSM_NS=llmsm-<namespace> LLMSM_WATCH_NS=<namespace>
   ```
   A missing **optional** prerequisite does not stop the install: the controller
   runs without the feature that needs it, and says so. For this release that
   is not enough when you come from an older build: see
   [Upgrading from before v0.10.0-rc1](#upgrading-from-before-v0100-rc1).
3. **Deploy** the pinned image, as above, in the install's shape.
   - Out-of-reach install: the cluster admin runs the
     `LLMSM_NS=llmsm-<namespace> LLMSM_WATCH_NS=<namespace>` form. The plain
     `make deploy-scaling-manager NAMESPACE=<namespace>` would install a second controller
     in `<namespace>` instead of upgrading the one in `llmsm-<namespace>`.
   - The re-run keeps the declared limiter (see above), every entry but
     `default`, and every key of `default` it does not render, the
     utilization-share `optimizer:` block among them. It writes the keys it
     renders from the release and warns about any you had changed
     ([details](scaling-policy.md#what-re-running-the-installer-does-to-the-default-entry)).
     That is why step 1 backs it up.
4. **Verify**, naming the namespace as you did for the install. Without it, both
   commands look in the default `scaling-manager-system`:
   ```bash
   NAMESPACE=<namespace> make verify-deployment
   NAMESPACE=<namespace> make verify-scaledobjects
   # out-of-reach shape: the controller runs in llmsm-<namespace>
   NAMESPACE=<namespace> LLMSM_NS=llmsm-<namespace> LLMSM_WATCH_NS=<namespace> make verify-deployment
   ```
   If a ScaledObject reads Ready but its HPA carries only `cpu`, KEDA left it
   unwired. Re-wire it (`DRY_RUN=true` only lists them). In the out-of-reach
   shape pass `LLMSM_NS` too; without it the command finds no ScaledObject
   naming that scaler, warns with the namespace they do name, and exits 3:
   ```bash
   NAMESPACE=<namespace> make scaledobjects-rewire
   # out-of-reach shape: the controller runs in llmsm-<namespace>
   NAMESPACE=<namespace> LLMSM_NS=llmsm-<namespace> make scaledobjects-rewire
   ```

### Moving from llm-scaling-manager

This project was renamed when it moved here. Nothing is upgraded across the
rename: the object names, labels, metrics, alerts and environment variables all
changed, and there is no compatibility path. Reinstall.

1. Uninstall every install with a checkout of the **old** repository, while its
   names still match what is on the cluster. This tree looks for the new names
   and would leave the old objects behind:
   ```bash
   make undeploy-wva NAMESPACE=<namespace>
   ```
2. If a cluster had an even older install that was not uninstalled that way,
   delete these two by hand:
   ```bash
   kubectl delete secret wva-controller-manager-token -n <namespace>
   kubectl delete clusterrolebinding wva-prometheus-cluster-monitoring-view-<suffix>
   ```
3. Install from this tree and re-create what you need. Learned state, tuned
   policy, labels on namespaces and ScaledObject addresses are not carried over.

### Upgrading from v0.14.0 to v0.14.1

[Upgrade](#upgrade) as for any release. The settings, the scaling policy,
the alerts and the ScaledObjects carry over.

#### The capacity planner's decode line moves

- **What changed:** the capacity planner reads a P/D decode group whose
  engines step in lockstep (a MoE engine over data-parallel ranks) as one
  reading at its minute-mean KV fill, and a group of independent engines (a
  dense model) engine by engine; it takes the full line once the
  slope's standard error is under 5% of it, from 30 minutes of readings, with
  the band's floor at 0.05 where the policy sets none of its own (switch
  `itl-line-mean-fill-se-gate`, on in the planner, provisional).
- **What you see:** on a decode fleet whose fill stays low, the planner now
  learns its own decode line instead of refusing the default intercept
  (`PinnedDefaultB`). Where the new line is steeper at high fill, the
  planner's TPOT figures at a high fill and its day plan's decode counts go
  up, and its decode knee comes down. On the production days it was scored
  on, no bucket asked for fewer decode replicas than before. Where the new
  line is shallower it goes the other way, but the knee is held at the
  highest fill the line was fitted on (below, "never prices decode emptier
  than it ran"): on the lab
  recordings the tests replay, the decode knee moves from 16% lower to 15%
  higher, and one shape at 1.2x the load seen needs one decode replica fewer
  (1k-token prompts, 1k out: 3, where v0.14.0 said 4), as does the 16k/200
  shape (5 and 6, at the load and at 1.2x, where v0.14.0 said 6 and 7). On
  the Qwen3-32B staircase's warm-up the
  self-check now reads inconsistent on TTFT: 3 of 7 steps within 20%, where
  it wants half (4 of 7 before); TPOT reads 14 of 14 within.
- **It is slower.** The line now reads 30 minutes of readings (1,300 to
  2,600 on a busy P/D fleet, where it read 20 to 40), and every bootstrap
  band resamples them. A day plan of a 24-hour P/D recording took about 3.5
  times as long when the switch was scored (45 minutes, where it took 13).
  In `capacity-planner serve` a day plan stops at `--plan-budget` (5 minutes
  by default, at most 9) and answers 503 `PlanBudgetExceeded`, so one that
  fitted the budget in v0.14.0 may not now.
- **What you do:** nothing for the controller, which does not change: the
  switch is off in it. If a day plan in `serve` now runs out of time, start
  the server with a larger `--plan-budget`, plan a shorter window, or run
  `capacity-planner day-plan`, which has no budget
  ([the plan budget](../guides/capacity-planner/api.md#the-plan-budget)).

#### The capacity planner's v2 TTFT reads the busiest rank at the load

- **What changed:** v2 prices its prefill share profile at the load asked,
  from the busiest rank's share over the mean against the load per rank on
  its fit window (switch `slo-v2-share-load-curve`, on in the planner,
  provisional).
- **What you see:** on a P/D fleet whose router spreads a light load less
  evenly than a heavy one, the planner's v2 TTFT figures read a busy step
  less lopsided and a quiet one more. Where the window's loads span under
  1.5x, or the share does not fall with the load, v2 keeps one profile and
  the assumed line says why.
- **What you do:** nothing. The controller does not change: the switch is
  off in it. `backtest --rank-mixture-share-load-curve=false` prices as
  v0.14.0 did.

#### A replica is priced at the batch its step budget runs

- **What changed:** the switches `mu-at-step-budget` (saturation) and
  `slo-cap-at-step-budget` (slo) are on. A vLLM replica is priced at no more
  sequences than its step token budget runs: budget / ((1 + k) + d + P (1 + a) / O),
  read from its flags, its traffic and its live speculative acceptance.
- **What you see:** nothing on an engine whose budget holds its batch cap, which
  is every engine at the default budget. A wide-EP decode with a small budget
  and speculative decoding, or an aggregated engine whose long prompts take the
  budget, is priced at the smaller batch, and the controller asks more replicas
  for it. The held-out lab check read the batch within 3%.
- **What you do:** nothing. To run as before, set
  `mu-at-step-budget=false,slo-cap-at-step-budget=false` in
  `LLMSM_ANALYZER_SWITCHES` ([advanced configuration](configuration-advanced.md)).

#### The capacity planner prices the prefill TTFT with v3 (provisional)

- **What changed:** the capacity planner's `--prefill-v3` is on by default,
  on every command that takes it and on the planner page's server. The
  switch `slo-ttft-prefill-v3` is on in the planner, with
  `slo-ttft-prefill-queue-tail` on beneath it as its prerequisite (alone,
  the queue tail stays off). It prices each request's whole prompt through
  its front and the router's prompt-linear steps, the decode pod's TTFT in
  its measured shape, and the engine queue as one law on the load and the
  tier share. The controller is unchanged: it keeps both off.
- **What you see:** the planner's TTFT figures and the rates and replica
  counts sized on them move. Each figure priced with v3 is flagged
  `PrefillV3` and says it is provisional: in its estimate's reason, in the
  `basis.provisional` key of `-o json`, and on the planner page. It is
  DEV-validated (pre-registration `56f23e0a`, amendments `1b81e42d` and
  `26176624`, scored 2026-12-04); the sealed confirmation is pending.
  Caveats: the prompt term adds about 0 on two folds; every figure carries
  `QueueRankPrior`, so its band is 1.8x wider; the margins are thin on the
  top-load fold. The sealed scoring confirms it or reverts it before the
  v0.14.1 tag. `--prefill-v3` no longer puts a figure outside the
  validated region.
- **What you do:** nothing. To price as v0.14.0 did, run the planner with
  `--prefill-v3=false` ([advanced configuration](configuration-advanced.md)).

#### The service rate names the resource that sets it

- **What changed:** the controller reads each pod's CPU and memory against
  its limits (cAdvisor and kube-state-metrics, six more queries a namespace a
  cycle), and the request-path pods' (the EPP, the gateway, the coordinator,
  a tokenizer or routing sidecar), as resource rows.
  `llmsm_service_rate_per_replica` gains the label `bound_by`: `compute`, or
  the resource whose knee is under the rate. Memory caps the rate at the
  limit less 5% (`cap-at-memory`, on); CPU and the KV transfer only name
  themselves (`cap-at-cpu`, `cap-at-kv-transfer`, off in the controller and
  the capacity planner). A row that shows a CPU or transfer onset is
  flagged `OnsetUnvalidated`: the onset detector is not validated yet.
- **What you see:** a new label on one series per variant, `compute` on
  every fleet whose pods never neared a limit. An onset never reached never
  counts, so a fleet that never saturated moves no count.
- **What you do:** nothing. A dashboard that selects the series by its other
  labels keeps working. To run as before, set `cap-at-memory=false` in
  `LLMSM_ANALYZER_SWITCHES` ([advanced configuration](configuration-advanced.md)).

#### The planner's latency fixes are on in the controller

- **What changed:** `slo-ttft-hop-unqueued`, `spec-accepted-at-most-k`,
  `slo-tpot-below-band`, `slo-v2-empty-gate-abstains`,
  `slo-v2-held-out-fold-spread` and the three `prefill-a-*` estimator fixes
  were on in the capacity planner only. They are now on in the controller
  too.
- **What you see:** the predicted TTFT and TPOT the controller publishes
  (`llmsm_slo_predicted_ttft_seconds`, `llmsm_slo_predicted_tpot_seconds`)
  read as the capacity planner reads them. No replica count moves: the
  controller sizes nothing on these figures.
- **What you do:** nothing.

#### Decode's derived k2 is smoothed on the way up (provisional)

- **What changed:** the saturation switch `k2-derived-window-median` is now
  on in the controller. A replica's derived k2 (P3) is the lower of this
  cycle's reading and the median of the variant's readings, all its
  replicas pooled, over the last 10 minutes.
- **What you see:** decode's ask moves less from one cycle to the next. A
  fall in capacity reaches the ask at once; a rise reaches it after about 5
  minutes, so the ask stays higher for that long. It is provisional: on its
  pre-registered replay of five production days, not yet on a held-out day.
  That replay scored the median alone; the lower-of rule takes back the
  part of it that lowered the ask while capacity fell. The capacity planner
  is unchanged.
- **What you do:** nothing. To run as v0.14.0 did, set
  `k2-derived-window-median=false` in `LLMSM_ANALYZER_SWITCHES`
  ([advanced configuration](configuration-advanced.md)).

#### The throughput analyzer reads a speculating engine per token

- **What changed:** on vLLM with speculative decoding or MTP, the throughput
  analyzer reads the engine's ITL per generated token, as the saturation and
  slo analyzers already did. vLLM times each engine step, and such a step
  emits 1 + the accepted draft tokens, so v0.14.0's line priced each replica
  that many times too slow. A bug fix, with no switch.
- **What you see:** a policy that runs the throughput analyzer prices each
  speculating decode replica at about (1 + accepted drafts a step) times the
  token rate it did, and asks for fewer decode replicas than v0.14.0 did for
  the same traffic. A speculating replica whose accepted-drafts counter is
  not read offers no ITL reading to the line; it still counts toward the
  shape and the supply. Engines that do not speculate do not change.
- **What you do:** nothing; no switch restores v0.14.0's figures. No learner
  recording in the tests runs a speculating engine yet, so the move has no
  replay of its own: check the decode ask on such a fleet after the upgrade.
  A reading is refused only where its accepted drafts a step exceed the
  speculative tokens the engine runs, so a counter that counts proposed
  drafts in place of accepted ones is not caught.

#### The capacity planner never prices decode emptier than it ran

- **What changed:** two bug fixes in the capacity planner, with no switch.
  The decode line is not read past the highest KV fill among the readings
  it was fitted on: a replica's slots stop at the sequences that fill
  holds, and the decode knee's bound reads `fit top`. And at an observed
  load, on the fleet that ran, the decode KV fill at the load judged is no
  lower than the mean fill the fleet measured there (flag
  `MeasuredFillAbovePriced`), and saturated where that mean is at the
  band's top.
- **What you see:** a decode knee at or below the one before, where the
  line's readings stopped short of the band's top or the batch cap: on the
  0.6B staircases the knee's error against the measured knee went from
  +14.4% and +15.3% to -4.9% and -2.3%, and on the `ols-sweep` worked
  example the knee is 12.97 r/s at fill 0.572 (14.34 r/s at the batch cap's
  0.732 before). The day plan of the 24-hour P/D recording needs 35.75
  decode replica-hours (35.00 in v0.14.0). The controller does not change:
  it never floors its count on a limit it has not seen saturate.
- **What you do:** nothing. To learn a higher knee, record a window in which
  decode runs nearer its band's top.

#### The capacity planner refuses a decode rank that cannot hold one context

- **What changed:** where the model config reads full attention or MLA,
  the planner refuses a decode whose engine rank holds less KV than one
  request at `--max-model-len` (`KVBelowContext`); vLLM does not start
  such an engine. The controller logs it once per change as
  `kv-below-context` and prices as before.
- **What you see:** a recording of a simulator, or one whose context
  window or KV capacity was read wrong, answers `KVBelowContext` for
  decode where v0.14.0 priced it. A model with sliding-window or hybrid
  layers, and one with no model config read, is not judged.
- **What you do:** check the `--max-model-len` the engine arguments state
  against the KV cache the engine reports
  ([troubleshooting](../guides/capacity-planner/troubleshooting.md)).

### Upgrading from v0.13.1 to v0.14.0

[Upgrade](#upgrade) as for any release. The settings, the scaling policy,
the alerts and the ScaledObjects carry over, and `make workload-patch` need
not be run again. Read the items marked **Action required** first.

#### Action required

- **A new permission: `list` on `horizontalpodautoscalers`.** The
  controller's ClusterRole and its namespaced Role gain it. The controller
  uses it only with the `keda` setting `absent`, to refuse a labelled
  workload that a ScaledObject also scales; without it, that path registers
  nothing new in the namespace. `make check-prereqs` does not report a new
  rule in a role that exists, so where a cluster admin set up the
  prerequisites (`make setup-prereqs` or `smt admin-setup`), they run it
  again once, before the upgrade. An install made with cluster rights
  (`make deploy-scaling-manager` as a cluster admin) and the one-manifest
  install (`scaling-manager-admin.sh upgrade`) apply it themselves.
- **The one-manifest install: the ClusterTriggerAuthentication moved** from
  `scaling-manager.yaml` to `scaling-manager-keda.yaml`, so the main manifest
  holds no KEDA object and applies on a cluster without KEDA.
  `scaling-manager-admin.sh upgrade` applies both files, so it needs nothing
  more. If you apply the files with `kubectl` yourself, apply
  `scaling-manager-keda.yaml` too, in KEDA's namespace, and delete with it
  when you uninstall: `kubectl delete -f scaling-manager.yaml` alone now
  leaves the ClusterTriggerAuthentication behind. `make deploy-scaling-manager`
  and `smt` installs are unchanged.
- **Capacity-planner JSON.** A TTFT priced from a V_P known only as a lower
  bound is no longer called an upper bound. If you read the planner's JSON
  or text output:
  - `figure.upperBound` (TTFT, `e2eMeanSum`, concurrency) and
    `selfCheck.*.upperBound` are deprecated and never set: read the
    `VPLowerBound` flag.
  - `fromConcurrency.lowerBound` and `maxAtSLO.lowerBound` are no longer set
    for these TTFTs; a knee's `lowerBound` is unchanged.
  - The backtest's unscored key `upperBound` is now `vpLowerBound`, with
    `summary.*.vpLowerBound` counting them, and `selfCheck.*.vpLowerBound`
    and `vpLowerBoundUnder` beside it. A new self-check rule,
    `ttft-vp-lower-bound-under`, fails the TTFT where more than half of 6
    or more such figures read under the measured one.
  - The text marks change: "at most, over target" is now "over target, V_P a
    lower bound", the at-replicas mark `UB` is now `LV`, and "<=" and "at
    most" are gone.
- **Recordings move forward only.** A learner recording or a capture made
  with v0.14.0 can hold series an older planner does not know: the router's
  per-endpoint series, the model config and GPU memory, and the optional
  engine and router histograms. A v0.13.1 `capacity-planner` refuses such a
  recording with an unknown-field error. Read it with the v0.14.0 planner,
  which reads every older recording.

#### The controller sizes some fleets differently

These fixes are on by default, with no switch to turn them off.

- **Prefill on fleets with a KV offload tier or a KV connector.** Prefill's
  service rate now counts the share of each prompt the prefill engines
  actually computed, not the GPU prefix-cache hit alone. Such fleets were
  ordered up to about four times the prefill replicas they needed, so expect
  fewer. The learned prefill service rate is learned again after the
  upgrade.
- **Aggregated variants on the same fleets** correct their service rate for
  prefill at that computed share too. It read high there, and for replicas
  that report no prompt length, so such a variant can now ask for more
  replicas.
- **vLLM data-parallel replicas with no rank count** in their metrics are
  priced at the ranks their flags run, not at one rank.
- **Namespaces with a TTFT target** read the engines' mean queue and prefill
  time every cycle: 2 more Prometheus queries a namespace, 3 where vLLM and
  SGLang are mixed. The prefill busy-share bound now subtracts the measured
  queue time, as it already did while a learner recording ran, so prefill
  sizes in those namespaces can move.
- **The scale-down hold refuses a figure that is not a number.** A NaN or
  infinite demand, capacity or threshold no longer holds a lower published
  replica count; the fresh target stands.

#### Also new, nothing to do

- **Passive mode without KEDA.** A cluster with no KEDA can now run the
  controller passive, with the workloads registered by label, and the `keda`
  setting (`LLMSM_KEDA`) forces that path where KEDA is installed
  ([Watch your models without KEDA](../well-lit-paths/passive-without-keda/)).
- **The capacity panel** (`/panel`) draws the controller's replicas and
  predicted latency beside the planner's, live by default
  ([See the controller and the planner on one page](../well-lit-paths/capacity-panel/)).
  It matches a KEDA-scaled variant to the controller's figures through
  kube-state-metrics' `kube_horizontalpodautoscaler_info`.
- **Analyzer switches at start.** `LLMSM_ANALYZER_SWITCHES` sets named
  analyzer switches when the controller starts, for shadow runs that compare
  the controller with the planner. Empty by default; every switch new in
  this release is off in the controller
  ([analyzer switches](configuration-advanced.md#switches-added-in-v0140)).
- **New series and labels, empty unless a switch is on.**
  `llmsm_slo_predicted_band_seconds` is new.
  `llmsm_slo_predicted_ttft_seconds` and `llmsm_slo_predicted_tpot_seconds`
  gain the labels `model`, `source` and `provisional`, and
  `llmsm_config_info` gains `analyzer_switches`
  ([SLO analyzer v2 latency models](prometheus.md#slo-analyzer-v2-latency-models)).
  A query that groups by every label sees the new ones.
- **A new optional Role**, `model-window-role` and its RoleBinding, lets the
  controller keep each model's v2 latency window in a ConfigMap across a
  restart. Nothing uses it while its switch (`slo-v2-window-evidence`) is
  off, as it ships, and `make check-prereqs` reports it as optional.
- **Recording options, off by default**: `--learner-recording-timings` and
  `--learner-recording-router-detail` on the controller,
  `--record-engine-detail` and `--record-router-detail` on the capture.

#### Capacity planner answers can move

- **P/D fleets are priced with the model their class earns.** The planner
  picks its TTFT and TPOT percentile models from a per-class table. A P/D
  fleet fitted on 12 hours or more is priced with TTFT v2 and TPOT v2, one on
  a shorter window with TTFT v2nl-line, both marked provisional. Every other
  class is priced as before. `--experimental-ttft=off` and
  `--experimental-tpot=off` give the classic models back
  ([which model prices](../guides/capacity-planner/accuracy.md#which-model-prices-by-the-fleets-class)).
- **Every latency figure has an estimate.** Where the model refuses a TTFT
  or TPOT, the answer gives an estimate, its source and a band. The planner's
  own figures and sizes do not change. Backtest requests take
  `"estimates": false` to leave them out.
- **Bands are wider**: the bootstrap bands now include the ITL line's
  intercept error.
- **The v2 held-out score** is now truly out of sample, so it can read lower.
- **The day plan's lead** waits on the 90th percentile of the role's starts
  plus the controller's interval, so a plan holds replicas longer ahead of a
  rise. `--lead` is unchanged.

#### From a v0.14.0 pre-release

A v0.14.0 pre-release controller run with `slo-v2-window-evidence` on wrote
its v2 windows in an older format. The release reads such a window as
unreadable and starts it again, as with no ConfigMap. Nothing to do.

### Upgrading from v0.13.0 to v0.13.1

[Upgrade](#upgrade) as for any release. An existing install is unchanged: the
controller's RBAC, settings and alerts are the same as in v0.13.0, and
`make workload-patch` need not be run again.

- **P/D verdicts and sizes can move.** On a P/D fleet whose prefill pods serve
  part of the prompt from cache, v0.13.0's report priced the cached tokens as
  computed at the load's shape, its default, and read the prefill knee low by
  the cache hit. v0.13.1 nets the prompt by the prefill pods' own hit, so the
  prefill knee rises, and a fleet v0.13.0 called UNDER-PROVISIONED, or sized
  larger, can read as it serves. Aggregated fleets and a stated shape are
  unchanged. On v0.13.0, `--shape measured` gives the right knee. A day plan's
  buckets and a backtest's steps net the prompt the same way, so their sizes,
  verdicts and figures move too.
- **Recordings move forward only.** A learner recording or a capture made with
  v0.13.1 keeps the router's request-processing histogram whenever the router
  exports it, and a v0.13.0 `capacity-planner` refuses it with an unknown-field
  error. Read it with the v0.13.1 planner, which reads every older recording.
- **Backtests and the experimental models.** A backtest step is priced at its
  own output spread; no flag gives the v0.13.0 figure back. With
  `--experimental-ttft=v2`, the rank mixture prices with stratified service
  moments by default; `--rank-mixture-stratified=false` prices the v0.13.0 way.
- **More of the default model's answers move.** None has an opt-out.
  - *Decode at light load.* The ITL floor is read at the number of sequences a
    replica runs, so the TPOT mean, the decode knee, the admission wait and the
    rate at a TPOT target move at light load. A TPOT target under v0.13.0's
    floor is now answered instead of refused, flagged `ExtrapolatedBelowFloor`.
  - *Long prompts.* The prompt spread is bounded by the engine's
    `--max-model-len`, and the prefill imbalance is learned from pooled
    minutes, so on a long-prompt fleet the rate at a TTFT target and the prefill
    knee rise, often by a large factor. The controller's shadow TTFT uses the
    same spread bound.
  - *A lower-bound prefill knee* is floored only at work the pods held steady for
    5 minutes, so it can read a little lower, flagged `ServedWorkUnsteady`.
  - *Backtests* read the measured TPOT p90 and p95 from the router's and the
    decode engines' histograms together, so TPOT scores and verdicts move.
- **The in-cluster planner requests 1 CPU** (was 100m), and a request that
  computes may run for 30 minutes. Behind an OpenShift Route or oauth-proxy,
  raise their timeouts to `31m` as the in-cluster guide shows, or a day-long
  recording's load is cut.
- **The page** keeps the SLO targets, the safety margin, the request shape and
  the assumed terms above the tabs, shared by every view. A saved link keeps
  its values as assumptions.
- **Two series gain a `learner` label.** For passive models, and for every
  model while the utilization share plans in shadow, the slo analyzer now
  also prices TTFT and TPOT with the capacity planner's v2 models
  ([SLO analyzer v2 latency models](prometheus.md#slo-analyzer-v2-latency-models)).
  `llmsm_slo_predicted_ttft_seconds` carries `learner="slo"` on the figure
  v0.13.0 published and `learner="ttft-mixture"` on the v2 model's.
  `llmsm_replicas_suggested` carries an empty `learner` on the analyzers'
  own ask and `learner="ttft-mixture"` on the v2 model's would-be prefill
  ask. A query that sums or joins either series without the label now
  matches both: `sum by (variant_name) (llmsm_replicas_suggested)` counts a
  passive model's prefill twice. Filter on `learner="slo"` and `learner=""`
  for the v0.13.0 figures.
- **The controller keeps up to 16 v2 windows**, about 15 MiB each for a large
  P/D model, inside its 512 MiB memory limit.

### Upgrading from v0.12.4 to v0.13.0

[Upgrade](#upgrade) as for any release. An existing install is unchanged: `smt`,
the existing release files and `make deploy-scaling-manager` install as in
v0.12.4, the controller's RBAC, settings and alerts are the same, and
`make workload-patch` need not be run again.

- **A new install, opt-in.** The release also carries the kubectl install from
  one manifest (`scaling-manager.yaml` and its companions, applied by
  `scaling-manager-admin.sh` and `scaling-manager-owner.sh`). Its behaviour is
  behind flags only that manifest sets. To move an existing install to it, see
  [Install with kubectl, from one manifest](../guides/kubectl-install/).
- **New controller metrics.** `llmsm_replicas_suggested`,
  `llmsm_replicas_provided`, `llmsm_replicas_short`, `llmsm_replicas_borrowed`
  and `llmsm_quota_remaining_after_suggested_gpus` appear with no change to
  scaling. The `ResourceConstrained` Event states both numbers.
- **Capacity planner verdicts and sizes can move.** Each has a flag that gives
  the v0.12.4 figure back:
  - `at-replicas` and `day-plan` judge and size at the p95 of the arrival rate
    less its one-minute counting noise: `--load-statistic p95` or
    `--size-for p95` for the old figure;
  - the report judges at the traffic's own shape: `--shape measured` for the
    old answer;
  - an OVER-PROVISIONED verdict keeps decode at its error bound, and a shape
    priced more than 20% lighter than the load reads NOT JUDGED.
- **The page checks its accuracy only when asked** ("Check accuracy on this
  recording"); it no longer runs the check after each load.
- **The experimental models stay off by default.** A planner served with
  `--experimental-ttft=v2 --experimental-tpot=v2` now also prices the page's
  main view, its sizes and the growth row with them
  ([the experimental models](../guides/capacity-planner/page-and-commands.md)).
- **Recordings.** `capture` collects more optional series. Record with v0.13.0
  tools for this planner.

### Upgrading from v0.12.3 to v0.12.4

[Upgrade](#upgrade) as for any release. Nothing in the controller changes: its
RBAC, settings and alerts are as in v0.12.3, and `make workload-patch` need not
be run again. The changes are in the capacity planner and the recording tools:

- **Two experimental models, off by default.** `capacity-planner backtest`
  takes `--experimental-ttft=v2` and `--experimental-tpot=v2`. Without the
  flags every answer is byte for byte as in v0.12.3. With them, every figure the
  models price is flagged and reads OUTSIDE VALIDATED REGION
  ([the experimental models](../guides/capacity-planner/page-and-commands.md)).
- **`capacity-planner serve` takes the same flags**, so a planner served to
  people (for example in a cluster) uses the models for every backtest without
  anyone switching them on. Add them to the StatefulSet's `args`
  ([run it in a cluster](../guides/capacity-planner/in-cluster.md)).
- **Recordings.** `capture` also saves the speculative-decoding acceptance per
  draft position. A recording made with v0.12.4 tools loads in a v0.12.4
  planner; record with v0.12.4 tools for this planner.
- **Hiding names.** The export accepts recordings made with v0.12.3's capture,
  which it refused before.

### Upgrading from v0.12.2 to v0.12.3

[Upgrade](#upgrade) as for any release, then read each part below that
applies to you. The controller's RBAC and the alerts are unchanged, and
`make workload-patch` need not be run again.

#### Decode replica counts can move

Three changes reprice decode capacity, with no change in load. No setting
turns them off.

- **KV above the context.** A decode request is priced at the KV it is
  measured to hold, even where that is more than its prompt and output. A
  model that keeps extra KV per request, such as one with a sparse-attention
  indexer or a speculative draft model, may get more decode replicas. A
  request is never priced at less KV than v0.12.2 priced it from the same
  reading. SGLang is unchanged. Look for `residentKVBound=above-context` on
  the `derived-mu` log line at `--v=3`.
- **The ITL intercept from the low-load floor.** Where a variant's replicas
  never spread far enough in KV fill for a full ITL fit (the usual case on a
  P/D decode fleet), the intercept B is read from the latency they showed at
  low load, instead of a 6 ms default. Where that B is above 6 ms, decode
  capacity per replica usually goes up and the fleet may ask for fewer decode
  replicas; below 6 ms, more. At `--v=2` the `itl-fit` line shows
  `pinnedAtFloor`, `floor` and `floorK`, and
  [`llmsm_itl_line_intercept`](prometheus.md#llmsm_itl_line_intercept) the B.
- **The floor's B is held.** It is kept after its readings are 30 minutes
  old, up to 7 days, until a newer low-load stretch or a full fit replaces it,
  readings under it end it, or a rollout, a change of request shape or of the
  engine arguments does. With `LEARNED_STATE_SNAPSHOT` on it is kept across a
  restart. At `--v=2` the `itl-fit` line shows `floorBHeld` and `floorBAge`.

With `slo.tpot` set and the `slo` analyzer listed, the TPOT bound on decode
packing now applies to these variants too; before, it reported
`default-intercept` and bounded nothing. To hold a count, set
`minReplicaCount` on the decode ScaledObject. Before and after the upgrade,
compare decode replicas and TPOT:

```promql
max by (exported_namespace, variant_name) (llmsm_desired_replicas)
max by (exported_namespace, model_name) (llmsm_slo_observed_seconds{objective="tpot"})
```

#### DisaggregatedSet roles on LeaderWorkerSet v0.10.0

LeaderWorkerSet v0.10.0 writes no status on a DisaggregatedSet. The scaling
manager read such a set as rolling out for ever, so no utilization-share
transfer could take GPUs from its roles. It now reads each role's groups from
its child LeaderWorkerSets. The preflight's `lws.disaggregatedset` check now
also warns when the LeaderWorkerSet controller is older than v0.10.0 behind
newer CRDs ([preflight](preflight.md)). Nothing to do.

#### A re-run of `smt admin-setup` adds an EPP ServiceMonitor

Where nothing scrapes the EPP yet, on a cluster with the Prometheus Operator,
`smt admin-setup` and `smt install --scope cluster` add ServiceMonitor
`scaling-manager-epp-metrics`, and the ServiceAccount, token Secret and
`/metrics` ClusterRoleBinding it scrapes as, as `make setup-prereqs` does.
`--no-epp-monitor` skips it. A re-run without `--modelserver-port` keeps the
PodMonitor's live port ([tools install](tools-install.md)).

#### Capacity planner

- **On router v0.11.0, turn the router's wait off.** `--router-wait-in-prefill`
  is now on by default (the API's `assume.routerWait` defaults to
  `inPrefill`). On router v0.11.0 pass `--router-wait-in-prefill=false`
  (`assume.routerWait: none`): there the gate collapses on its TTL and the
  default's TTFT reads short
  ([accuracy](../guides/capacity-planner/accuracy.md)).
- **Record with v0.12.3 tools.** `capacity-planner capture` and the record
  guide's export now collect the cache-tier, offloading and KV-transfer
  series ([metrics](../guides/capacity-planner/metrics.md#cache-tiers-offloading-and-kv-transfer)).
  A recording made with older tools lacks them. Read recordings with the
  v0.12.3 planner: one that carries the held B above does not load in an
  older planner.
- **New exit codes and verdicts.** `at-replicas` and `day-plan` exit 4 when
  a verdict rests on figures the self-check found inconsistent (exit 3 still
  takes precedence). A verdict on a knee the window does not support, or past
  a prefill knee that is only a lower bound, is NOT JUDGED, not
  UNDER-PROVISIONED. A script that reads the verdict should expect both.

#### A TPOT target that bounds nothing is now visible

v0.12.2 started bounding decode packing at a `slo.tpot` target
([below](#decode-replicas-are-packed-fuller-and-a-tpot-target-bounds-it)),
but said whether it applied only in a `--v=3` log line. Now, per decode
variant of a model whose policy sets `slo.tpot` and lists `slo`:

- `llmsm_decode_packing_bound{bound, reason}` says whether the target held
  the variant's k2 (`bound="itl"`) or not, and why not;
- `llmsm_decode_packing_k2_tokens{k2="unbounded|bounded"}` gives k2 before
  and after the bound;
- a `DecodePackingBoundInert` Warning event is recorded on the ScaledObject
  once the target has bounded nothing for 15 minutes, once per episode (and
  once more after a controller restart, if it is still inert).

Nothing sizes differently. Find the variants a target does not bound:

```promql
llmsm_decode_packing_bound{bound="none", reason!="k2-under-bound"}
```

What each reason means: [the metrics](prometheus.md#llmsm_decode_packing_bound).

### Upgrading from v0.12.1 to v0.12.2

[Upgrade](#upgrade) as for any release, then work through each part below
that applies to you.

#### Re-apply the alerts

v0.12.2 adds the `LLMSMReplicasNotArriving` alert (a variant whose replicas
never arrive). If you install the alerts, they are not updated unless you
re-apply them:

- a `make deploy-scaling-manager` install: re-run it with
  `DEPLOY_ALERTING_RULES=true`, as every upgrade must
  ([Installing the alerts](prometheus.md#installing-the-alerts));
- alerts applied by hand: apply the rule from the release again,
  `kubectl apply -n "$NS" -f config/components/prometheus-alerts/prometheusrule.yaml`
  from a checkout of the release.

Check that it loaded: `kubectl get prometheusrule -n "$NS" controller-manager-alerts -o yaml | grep LLMSMReplicasNotArriving`.

#### Re-run workload-patch for the drain grace period

`make workload-patch` now sizes `terminationGracePeriodSeconds` from the
preStop sleep plus the engine's `--shutdown-timeout` plus 15 s. Before, it set
120 s whatever the engine waited, so an engine with a long
`--shutdown-timeout` was killed while it still drained. For each model
server:

1. Run `make workload-patch NAMESPACE=<ns>`.
2. A workload that already has a preStop hook is only reported, never
   rewritten. That includes every workload an earlier `workload-patch`
   patched, since that patch added the hook. Raise its
   `terminationGracePeriodSeconds` by hand, in your chart values, to the
   figure the report gives.
3. A workload without a preStop hook gets the longer grace period in the
   patch file the command writes. Apply it as you applied the first one,
   with your next planned rollout: it restarts every replica.

What it reads: [Sizing the grace period](workload-preparation.md#sizing-the-grace-period).

#### Decode replicas are packed fuller, and a TPOT target bounds it

On a P/D model, v0.12.2 no longer reads decode capacity 10-18x low when
`--max-num-batched-tokens` is small and prompts are long. Expect **fewer
decode replicas** where the fleet had headroom, and a higher per-token
latency: on a live check, TPOT p90 went from 12 ms to 15-16 ms at one decode
replica fewer. No setting turns this off. A k2 learned before the upgrade
keeps pricing until it ages out, so the change can arrive hours after the
upgrade.

To bound it, any of:

1. **Set a TPOT target.** Set `slo.tpot` and list the `slo` analyzer
   ([how a TPOT target bounds decode packing](scaling-policy.md#how-a-tpot-target-bounds-decode-packing)).
   Saturation then holds each decode replica at the KV fill where its own
   ITL line reaches the target. It applies only on a line the variant
   measured: on many P/D decode variants it does not apply yet, because the
   line rests on the default intercept. `slo.tpot` is a mean over requests;
   a percentile target cannot be written there
   ([what each component measures](latency-definitions.md)). On v0.12.2 the
   only way to see whether it applied is the `k2-itl-bound` line at
   `--v=3`; from the next release, `llmsm_decode_packing_bound`.
2. **Lower the decode's `--max-num-seqs`.** It caps the batch whatever the
   target.
3. **Hold replicas** with `minReplicaCount` on the decode ScaledObject.

Before and after the upgrade, compare decode replicas and TPOT:

```promql
max by (exported_namespace, variant_name) (llmsm_desired_replicas)
max by (exported_namespace, model_name) (llmsm_slo_observed_seconds{objective="tpot"})
```

#### Engine caches another component owns

`make workload-patch` now reads the pod-template annotation
`scaling-manager.llmd.ai/engine-cache-owner`. A workload without it gets the
same patch as before; the report may add a line suggesting the annotation.

If another component owns the engine's compile caches (a cache-manager
sidecar):

1. Add `scaling-manager.llmd.ai/engine-cache-owner: external` to the pod
   template, with your next planned rollout: it restarts every replica.
2. Run `make workload-patch NAMESPACE=<ns>`. If an earlier run's
   `engine-cache` volume or `/engine-cache` variables are still in the pod
   spec, the report flags a conflict and says how to revert it.

What it changes: [An external cache manager](workload-preparation.md#an-external-cache-manager).

### Upgrading from v0.12.0 to v0.12.1

#### FlashInfer kernels now reach the engine cache

Before v0.12.1, `make workload-patch` and the warm pool set
`FLASHINFER_WORKSPACE_DIR`. FlashInfer does not read that variable; it reads
`FLASHINFER_WORKSPACE_BASE`. So no engine cache held FlashInfer kernels, and
every start built them again under `$HOME` in the container. Nodes prepared
with `make engine-cache` need nothing. For each model server:

1. Run `make workload-patch NAMESPACE=<ns>`. A workload that still sets the
   old variable is reported as `BUILDS ITS FLASHINFER KERNELS AGAIN`. The file
   sets `FLASHINFER_WORKSPACE_BASE` under the same path, keyed by image, and
   carries the guard. This change is never applied for you.
2. In your chart values, set `FLASHINFER_WORKSPACE_BASE` to the value in the
   file and remove `FLASHINFER_WORKSPACE_DIR`.
3. If your container command carries the engine-cache guard, replace the
   whole guard with the one in the file. On a LeaderWorkerSet, do it in the
   leader and the worker command. Do not only rename the variable in the old
   loop: the new guard also checks the whole FlashInfer tree, and gives a
   second user on the node its own copy of each cache. The old one does
   neither.
4. Roll the workload out. The first start of each engine configuration on
   each node fills the tree. With a seed, run `make engine-cache-publish` once
   after that.
5. Run `make workload-patch NAMESPACE=<ns>` again. Silence for the workload is
   the all-clear.

Warm pools get the new variable and the guard when you apply them again.
Their FlashInfer kernels then live on the pool's shared claim, beside the
torch.compile and Triton caches. That is the trade the warm pool manifest
already names: compiled code on a volume every pool engine can write.

What this opens up, and what to do when two users run engines on one node:
[FlashInfer kernels](workload-preparation.md#flashinfer-kernels).

#### Seeded nodes and non-root engines

`make engine-cache-publish` now works when non-root engines wrote to the node
cache, and a node seeded from v0.12.1 restores its directories as `1777`, so a
non-root engine can add to them. A node seeded before v0.12.1 keeps `755`
directories, owned by root, until you wipe and reseed it: see "reseed the
node" in
[Engine caches on the node's disk](workload-preparation.md#engine-caches-on-the-nodes-disk).

### Upgrading from v0.11.2 to v0.12.0

#### The warm-pool launcher moves to v0.8.0

Single-Pod warm pools now run FMA launcher v0.8.0; v0.11.2 ran v0.6.4. With
v0.8.0, evicting a model stops every process of its engine, so its GPU memory
is freed, and the launcher keeps answering health checks while it evicts. (If
the engine's API server has already died, a `DELETE` still leaves its other
processes behind, as before.)

- **Existing pools stay on v0.6.4.** The controller does not update a pool's
  Deployment. A pool picks up v0.8.0 only when you change its image.
- **Do it in a quiet window.** The pool Deployment uses `strategy: Recreate`,
  so the update restarts every pool Pod at once and drops every warm engine.
  The pool is cold until the new Pods have pulled the image and loaded their
  models again.

To update one pool in place, with no need to remember its `create` flags:

```bash
IMAGE=ghcr.io/llm-d-incubation/llm-d-fast-model-actuation/launcher:v0.8.0@sha256:9c9d03f0d485be9b0529a1623813ebfea24066156233ee13f4177c96bcbbf656
kubectl -n <namespace> set image deployment/llmsm-warm-pool-<pool> inference-server=$IMAGE
kubectl -n <namespace> rollout status deployment/llmsm-warm-pool-<pool>
# check: prints the v0.8.0 reference
kubectl -n <namespace> get deployment llmsm-warm-pool-<pool> \
  -o jsonpath='{.spec.template.spec.containers[?(@.name=="inference-server")].image}'
```

Or run `deploy/warmpool.sh create` again with the pool's flags, or re-apply
the `config/warmpool/` overlay. If you passed `--launcher-image` for a
single-Pod pool, drop it, or the pool keeps that image.

To shorten the cold window, hold the image on the GPU nodes first:
`make prepull IMAGES=$IMAGE NAMESPACE=<namespace>`
([holding the image on the nodes](workload-preparation.md#holding-the-image-on-the-nodes)).

- **Staying on v0.6.4 is safe.** The controller talks to both the same way.
- **Group pools do not change.** They keep the v0.6.4-based headless image
  given with `--launcher-image` ([pools of groups](../guides/warm-pool/groups.md#a-group-needs-a-patched-supervisor-image)).

#### The weights labeller

Only if you keep model weights on the nodes' disks (`smt weights apply`).

- `smt install --scope cluster` now runs the weights labeller. It labels each
  GPU node whose copy of the weights verifies. It patches nodes; its grants
  are in the [security model](security-model.md#grants-made-after-install).
  The install applies it only when a `--model-namespace` has a weights
  DaemonSet. Otherwise it prints how to add it later. To leave it out, pass
  `--no-weights-labeller`.
- Run `smt weights apply` again for each model, with the same flags. Before
  v0.12.0 the downloader's readiness probe checked only that the marker file
  exists. The labeller does not trust those downloaders: it skips each one
  and says so in its log. The new downloader keeps a whole copy already on
  the node; it downloads again only a copy that is not whole.
- Then run `smt workload-patch -n <namespace>`. It writes the node affinity and
  the `wait-for-weights` init container into each model server that reads
  node-local weights ([Gate replicas on the
  weights](workload-preparation.md#gate-replicas-on-the-weights)).
- To check the labeller:

  ```bash
  kubectl get configmap weights-labeller-status -n scaling-manager-weights-labeller -o yaml
  ```

#### Learned state after the vLLM-version change

The scaling manager now reads which vLLM release each variant runs, and fills
the flags an engine leaves unset with that release's defaults (see
[vLLM versions](vllm-versions.md)).

**Most variants keep their learned state.** A variant whose resolved values did
not change restores as its own: one that passes the sizing flags, and an
unknown image on an H100 or H200, for example.

**These variants relearn**, each because a flag it leaves unset now resolves
to a different value:

- any engine on an A100 or on a GPU below 70 GiB without
  `--max-num-batched-tokens`: 8192 becomes 2048. This includes private,
  unknown and simulator images, since the rule is the same in every vLLM
  release. This one also changes its estimate;
- a `vllm-openai` tag v0.28 or later on a GPU of 160 GiB or more without
  `--max-num-batched-tokens`: 8192 becomes 16384;
- a wide-EP engine (expert parallel, DP above 1, `--all2all-backend`
  `deepep_low_latency` or `nixl_ep`) without `--max-num-batched-tokens`: 256;
- a `vllm-openai` tag v0.20 or later without `--gpu-memory-utilization`
  (0.9 becomes 0.92), and a v0.34 tag without it (1.0) or without
  `--block-size` (64).

What you see for those:

- **On the first restart, the restore logs "the variant's engine arguments,
  or the vLLM defaults they resolve to, changed".** Their arguments did not
  change on the cluster.
- **They may run more replicas than before for up to about six and a half
  hours.** The old k2 is kept as a lower-only previous figure (`P2-prior` in
  the k2-decision log). Where it is below what the new arguments derive, the
  variant is priced at the old figure: held 30 minutes, then relaxed over 6
  hours of serving, or replaced once the variant saturates twice under the new
  arguments. That is the safe direction, but it costs replicas.
- **Their latency, SLO and throughput windows start again**, and their
  `llmsm_engine_config` series get new label values.
- **Nothing to do.** To keep a figure from changing, pass the flag on the
  engine with the value you want.

#### Supply counts only replicas an InferencePool selects

The router sends traffic only to Pods its InferencePool selects. From v0.12.0
the scaling manager counts only those Pods as supply. In a model that a pool
selects:

- a Pod no pool selects (a relabelled replica) is no longer counted;
- a variant no pool selects, by its pod template or its running Pods, is
  **held**: it is not counted, and nothing scales it, up or down, including
  scale-to-zero, scale from zero, utilization-share plans and Kueue lender
  releases. It keeps the replica count it had. A model whose routed variant
  is parked at zero is still routed, so the parked variant is the one that
  wakes.

**A canary or role served outside the pool stops autoscaling.** If you route
traffic to a variant some other way (an HTTPRoute to a plain Service), it is
now held at its replica count.

Before you upgrade, check that every variant you want scaled is selected by a
pool. List the pools' selectors, in the API group your pools use:

```bash
# inference.networking.k8s.io (v1): the selector is under matchLabels
kubectl get inferencepools.inference.networking.k8s.io -n <namespace> \
  -o custom-columns=NAME:.metadata.name,SELECTOR:.spec.selector.matchLabels
# inference.networking.x-k8s.io (v1alpha2): the selector is a flat map
kubectl get inferencepools.inference.networking.x-k8s.io -n <namespace> \
  -o custom-columns=NAME:.metadata.name,SELECTOR:.spec.selector
```

Compare them with each workload's pod template labels:

```bash
kubectl get deployments -n <namespace> \
  -o custom-columns=NAME:.metadata.name,LABELS:.spec.template.metadata.labels
# only if LeaderWorkerSet is installed
kubectl get leaderworkersets -n <namespace> \
  -o custom-columns=NAME:.metadata.name,LABELS:.spec.leaderWorkerTemplate.leaderTemplate.metadata.labels
```

A Pod relabelled after it started can differ from its template. List the
running Pods' labels with `kubectl get pods -n <namespace> --show-labels`.

After the upgrade, a held variant has a `HeldNotInInferencePool` Warning
Event, and `llmsm_unrouted_replicas` is non-zero for it.

To release a held variant, add labels to its pod template that a pool
selects, or create a pool that selects it.

To keep the counting from before v0.12.0 for every model, set
`LLMSM_POOL_SELECTED_SUPPLY=false` on the controller, or
`LLMSM_POOL_SELECTED_SUPPLY: "false"` in the settings ConfigMap, and restart
the controller ([configuration](configuration-advanced.md)).

### Upgrading from v0.11.1 to v0.11.2

The `whatif` command is now `capacity-planner`. Nothing on the cluster changes.

- Build it with `make capacity-planner` and run `bin/capacity-planner`. The
  subcommands and flags are the same. `go build ./cmd/whatif` and
  `go run ./cmd/whatif` are now `./cmd/capacity-planner`.
- `make whatif` and `bin/whatif` still work through v0.12. whatif will be
  removed in v0.13.0, so update your scripts now.
- Errors and warnings on stderr now start with `capacity-planner:`, also when
  you run `bin/whatif`. `bin/whatif` also prints one deprecation line on
  stderr first. Keep stderr out of JSON output: do not use `2>&1` when you
  parse `-o json`.
- The TTFT staircase reads `STAIRCASE_CAPACITY_PLANNER`. It still reads the
  old `STAIRCASE_WHATIF` until v0.13.0.
- The developer pages moved: `whatif-capture.md` is now
  [capacity-planner-capture.md](../developer-guide/capacity-planner-capture.md)
  and `whatif-serve.md` is now
  [capacity-planner-serve.md](../developer-guide/capacity-planner-serve.md).
- `capacity-planner serve` still authorizes on the URL path `/whatif/`, so
  RBAC written for an earlier release keeps working.
- The API's `whatifSchema` JSON field keeps its name too.
- The serve guide's example token audience is now `capacity-planner`, not
  `whatif`. If your clients mint tokens for `whatif`, keep
  `--token-audiences whatif`, or list both
  (`--token-audiences whatif,capacity-planner`), until they mint the new one.
- The serve guide's example RBAC is now named `capacity-planner` and
  `capacity-planner-reader`. To move to it, apply the new example first. Then
  delete the old `whatif-planner` ClusterRole and ClusterRoleBinding, and the
  `whatif-planner-reader` Role and RoleBinding in each namespace. Or keep the
  old objects: the rules are the same.

#### The llm-d router moves to v1.0.0

v0.11.2 installs the llm-d router (the EPP) at v1.0.0; v0.11.1 and earlier
installed v0.9.0. Upgrading the scaling manager does not touch a router that
is already running.

- **A router installed by v0.11.1 or earlier needs nothing.** The scaling
  manager reads the router's queue under both the old and the new metric
  names.
- **To upgrade the router, follow the order in
  [Migrating to v1.0.0](router-configuration.md#migrating-to-v100):**
  dashboards and alerts, InferenceObjectives, removed plugins and the image,
  and only then the `EndpointPickerConfig` apiVersion.
- **Your own dashboards and alerts on the old metric names go empty on
  v1.0.0.** Routers before v1.0.0 already export the new names, so move them
  first; the [old-to-new table](router-configuration.md#metric-names-old-to-new)
  lists each name and its label changes.
- **InferenceObjectives in `inference.networking.x-k8s.io` are ignored by
  v1.0.0**, without an error, and their requests run at priority 0. Recreate
  them in `llm-d.ai`; the CRD is not installed by `install-epp.sh`. See
  [InferenceObjectives](router-configuration.md#inferenceobjectives).
- **P/D: move the routing sidecar and the modelservice chart together.**
  Sidecar v1.0.0 needs chart v0.4.16; see
  [P/D routing sidecar](router-configuration.md#pd-routing-sidecar).
- **Re-running `deploy/install-epp.sh` moves the router to v1.0.0.** Its
  values are `llm-d.ai/v1`, and it refuses an `LLM_D_ROUTER_VERSION` below
  v1.0.0. `helm upgrade` from the v0.9.0 chart works in place: both charts
  select the EPP pods by the same labels. The Deployment is `Recreate`, so the
  router is down for the restart.
- **Re-import the bundled dashboard** (`deploy/grafana/operational-dashboard.json`).
  The old copy still works; the new one no longer draws each replica twice in
  the per-replica router queue panel on a router that exports both names.

To keep or go back to an older router:

- **Re-install v0.9.0** from a v0.11.1 checkout, whose values are
  `llm-d.ai/v1alpha1`:
  ```bash
  # From a v0.11.1 checkout of this repository
  LLM_D_ROUTER_VERSION=v0.9.0 NAMESPACE=<ns> ./deploy/install-epp.sh
  ```
- **Roll back** an upgrade `install-epp.sh` made. Its Helm release is
  `optimized-baseline`; the rollback restores the old chart and its config
  together:
  ```bash
  helm history optimized-baseline -n <ns>
  helm rollback optimized-baseline <revision> -n <ns>
  ```
- **Verify** which config the router loaded:
  ```bash
  # The apiVersion the router parsed; a load failure names it too
  kubectl -n <ns> logs deploy/optimized-baseline-epp -c epp \
    | grep -o -E '"apiVersion":"[^"]*"|no kind "EndpointPickerConfig"[^"]*' | head -3
  ```

### Upgrading from v0.11.0 to v0.11.1

Follow [Upgrade](#upgrade) above: back up the policy, check out `v0.11.1`, and
re-run the `make deploy-scaling-manager` command you installed v0.11.0 with, or
apply the v0.11.1 release files. Nothing to change first. What to expect:

1. **P/D prefill may run more replicas at the same load.** Prefill now has a
   floor from the requests each replica completes, and a prefill with no
   measured throughput counts prompts held in the router as demand. Rolling
   back to v0.11.0 is safe: it keeps the extra prefill windows v0.11.1 learns,
   without the part only v0.11.1 reads, until they age out.
2. **Upgrading from v0.11.0 drops no policy keys.** v0.11.1 records which
   `default` keys of the scaling policy it renders. From the next upgrade on,
   `make deploy-scaling-manager` drops a recorded key a release stops
   rendering, with a warning naming it. Keys you added are kept.
3. **KEDA HPA repair is opt-in** (`KEDA_HPA_REPAIR=true` on
   `make deploy-scaling-manager`, off by default), and needs the extra grant
   in [KEDA](keda.md#the-controller-repair-keda_hpa_repair). The release
   files have no switch for it; installed from them, turn it on by hand
   ([KEDA](keda.md#installed-from-the-release-files)).

### Upgrading from v0.11.0-rc1 to v0.11.0

Follow [Upgrade](#upgrade) above: back up the policy, check out `v0.11.0`, and
re-run the `make deploy-scaling-manager` command you installed rc1 with. What
changes for an rc1 install:

1. **Settings have a new home.** v0.11.0 reads the
   [settings ConfigMap](configuration.md#the-settings-configmap),
   `scaling-manager-settings`. It is optional, and the upgrade does not create
   it. Until you create it, the controller reads
   `scaling-manager-manager-config` as before. That ConfigMap is read for one
   release only (v0.11.x), so move your settings over before the next one.
   `settingsSource` in `scaling-manager-controller-status` says `settings`
   once the old ConfigMap no longer changes anything.
2. **Scale-to-zero is off by default, but only on a first install.** rc1's
   installer turned it on. An upgrade keeps the value the running controller
   has, so an rc1 install keeps scale-to-zero on. Pass
   `ENABLE_SCALE_TO_ZERO=false` to turn it off, and `ENABLE_SCALE_TO_ZERO=true`
   on a new install that wants it. Either way a model parks only when its
   ScaledObject's `minReplicaCount` is `0`.
3. **A re-install keeps more.**
   - The re-run keeps the utilization-share `optimizer:` block of the policy's
     `default` entry. rc1 removed it, so you no longer re-run
     `make utilization-share-shadow` and `-activate` after an upgrade
     ([details](scaling-policy.md#what-re-running-the-installer-does-to-the-default-entry)).
   - An uninstall keeps the scaler's CA, Secret
     `scaling-manager-external-scaler-ca`, so a reinstall in the same
     namespace keeps working with KEDA and needs no KEDA restart
     ([what it leaves](#what-it-leaves)).
4. **Release files are new.** v0.11.0 is the first release with
   [rendered manifests](install-methods.md#the-release-files) attached. rc1
   had none, so an install from them is a new install: follow the
   [install guide](../guides/install-in-namespace/). To upgrade an rc1
   install, use `make deploy-scaling-manager` as above.

### Upgrading from v0.10.2 to v0.11.0-rc1

v0.11.0-rc1 is the first release after the move, so there is no in-place
upgrade from v0.10.2: reinstall as in
[Moving from llm-scaling-manager](#moving-from-llm-scaling-manager). What
behaves differently from v0.10.2 once it runs:

An ordinary aggregated deployment (a variant with no `llm-d.ai/role` label) now reports an inter-token-latency line and the service rate it derives: `llmsm_itl_line_slope` and `llmsm_service_rate_per_replica{source="derived-report-only"}` appear for it. Once the line accounts for the request shape and has matched the replicas' generated tokens for 3 cycles, the variant is sized from it (`source="derived-aggregated"`), never above a measured rate of its own. A vLLM aggregated variant needs `vllm:num_requests_running` scraped for that; an SGLang one stays reported only. The learned-state document gains `itlLineShapes`; an older controller ignores it. An aggregated line restored from a document written before this release has no shape, so it prices nothing, reported or sized, until the variant fits it again under load.

The ScaledObject's `replicaStartSeconds` is now used. A variant with no start measured yet is sized at that figure: the throughput floor projects its backlog over it, and utilization-share pacing reads it in place of 5 minutes. Until three of a variant's pods have started, the published start estimate blends the seed (or the 70 s default) with the measured starts. Sizing reads the larger of that blend and the measurement, so the controller may order more replicas during a variant's first starts, and never fewer.

With the learned-state snapshot on, a controller restart that is back within 2 minutes of the snapshot's last write no longer makes a replica wait again when its Ready time has not moved, so its readings count from the first cycle. After such a restart the fleet can be sized differently from earlier releases. For up to a minute and a half: higher where no k2 was on record, since the wait held the high k1 figure, and lower where a stored k2 is out of date, by as much as it is wrong, ending where earlier releases land a minute later. And an ITL line, with the throughput floor priced from it, can appear up to `steadyFor` (2 minutes by default) sooner. Every replica still waits after a longer gap, and with the snapshot off nothing changes. A replica that restarted with a new Ready time waits, and so does every warm-pool Pod; the check cannot see an engine restart too fast to move the Ready condition, or a rollout under the same Pod name with no new Ready time, and load that returned during the restart is missed. The way off is the snapshot: there is no separate setting. The snapshot gains two fields, `startCounted` and `settle`; a rollback to v0.10.0, v0.10.1 or v0.10.2 reads the document and ignores them.

`llmsm_replica_start_seconds_estimate` changes its `source` label. `default` is the 70 s default, which earlier releases labelled `seed`. `seed` is now only a ScaledObject's `replicaStartSeconds`. `blended` is new: a variant with one or two pods measured, whose value lies between the seed (or default) and the measurement; earlier releases labelled it `measured`. Update any query or alert on `source="seed"` or `source="measured"`. A seed that a variant's measured starts put outside half to twice the seed logs `A variant's replicaStartSeconds is contradicted by its measured starts`: correct it, since it holds the estimate until three pods have started, across restarts. Utilization-share pacing uses a seed in place of its 5 minute default, so a seed under 5 minutes paces moves faster than before; `llmsm_utilization_share_effective_seconds` names it `source="scaledobject"`. The learned-state document gains `startSamples` and `startAdmittedAt`; an older controller ignores them, and an estimate restored from an older document is treated as fully measured. It also gains `itlBaselineAdmittedAt`, when each ITL intercept was last fitted; an older controller ignores it, and an intercept restored from an older document is of unknown age, as before. No metric changes.

### Upgrading from v0.10.1 to v0.10.2

Follow [Upgrade](#upgrade) above: back up the policy first, check out
`v0.10.2`, and re-run the same `make deploy-scaling-manager` command. No cluster-admin
step is needed. Three changes can show after the upgrade:

1. **A variant that sets `--max-num-active-seqs` below `--max-num-seqs` can
   run more replicas.** vLLM runs at most the active cap at once; v0.10.1
   priced a replica at `--max-num-seqs` and so ordered too few replicas for
   it. The `slo-variant` and `derived-mu` log lines gain a `maxNumActiveSeqs`
   field.
2. **Utilization share can fund a second whole-node receiver.** v0.10.1 took
   a promised GPU off the freest node instead of the node it is on, so a node
   free enough for an 8-GPU pod could look one GPU short.
3. **The install can pick a different Prometheus.** It now takes the first
   Prometheus resource that scrapes the model namespace, not the first one
   listed, and warns when none is known to. An install that passes
   `PROMETHEUS_URL` is unchanged.

If you set up the utilization-share optimizer, re-run its steps after
`make deploy-scaling-manager`, as for v0.10.1 below. The full list is in the
[v0.10.2 release notes](https://github.com/ev-shindin/llm-scaling-manager/releases/tag/v0.10.2).

### Upgrading from v0.10.0 to v0.10.1

Follow [Upgrade](#upgrade) above: back up the policy first, check out
`v0.10.1`, and re-run the same `make deploy-scaling-manager` command. Also:

1. **Let the EPPs authenticate `/metrics`, once (cluster admin).** If an EPP
   answers 500 to `/metrics` ([why](troubleshooting.md#epp-metrics-returns-500)),
   `make deploy-scaling-manager` alone does not fix it. A cluster admin runs
   `make epp-metrics-auth` (or re-runs `make setup-prereqs`, which now includes
   it; `LLMSM_EPP_METRICS_AUTH=false` skips it) with the same variables as the
   install. `make verify-deployment` names the EPPs that need it. The EPP
   caches review results, so the 500 can last up to about 5 minutes after the
   grant; restarting the EPP pod clears it at once.
2. **Upgrade KEDA older than 2.21 to 2.21, before `make deploy-scaling-manager` if you
   can.** On KEDA before 2.20 a controller restart, such as the upgrade's own
   rollout, or an outage can leave ScaledObjects unwired
   ([Unwired HPA before KEDA 2.20](keda.md#unwired-hpa-before-keda-220)); if
   KEDA is upgraded after the deploy, run `make scaledobjects-rewire` once it
   is. KEDA 2.20 carries CVE-2026-77524, fixed in 2.21.0. The installer now
   warns about both.
3. **Log parsers.** The `itl-window` log line's `maxNumSeqs` field is now
   `batchCap`: `max_num_seqs`, lowered by `--max-num-active-seqs` when the
   engine sets it. Only that line changed: the saturation and SLO analyzers'
   capacity lines still log `maxNumSeqs`.
4. **Utilization-share optimizer.** If you set it up, re-run its steps after
   `make deploy-scaling-manager`: the install drops the optimizer block. Cluster-wide:
   [steps 15 and 16](../guides/utilization-share-cluster-wide/README.md#step-15-turn-on-shadow);
   namespaced:
   [steps 15 and 17](../guides/utilization-share-namespaced/README.md#step-15-turn-on-shadow).

The full list is in the
[v0.10.1 release notes](https://github.com/ev-shindin/llm-scaling-manager/releases/tag/v0.10.1).

### Upgrading from v0.10.0-rc4 to v0.10.0

Follow [Upgrade](#upgrade) above: back up the policy first, because the re-run
re-applies `scaling-manager-scaling-policy-config`. `make setup-prereqs` is not needed:
v0.10.0 adds no grant to rc4. From rc4 also:

1. **Rename reserved quota entries first.** A `quota` entry named
   `gpu-limiter`, `node-fit`, `pd-pair-borrows-whole` or
   `lender-cannot-reclaim` is now an error, not a warning: the `default` policy
   entry holding it is rejected and a controller starting on it does not start.
   `make deploy-scaling-manager` checks before it applies anything. How to find and rename
   them: [below](#other-changes-that-need-an-action).
2. **Check out `v0.10.0` and re-run the same `make deploy-scaling-manager` command, adding
   what changed.** `LLMSM_REPLICAS=<count>` if you scaled the controller by
   hand: a re-install now sets it to `LLMSM_REPLICAS` (default 1).
   `LLMSM_VERBOSITY=3` if you read the per-replica log lines or use
   `hack/benchmark/dump_k2_decisions.py`. If you set up the utilization-share
   optimizer, re-run its steps afterwards: the install drops the optimizer
   block.
3. **GitOps.** A re-wire (`make scaledobjects-rewire`, and the one
   `make scaledobjects-apply` now runs after applying) sets the trigger key
   `scalingManagerRewire` on a ScaledObject KEDA left unwired. A GitOps tool shows it as
   drift; leave it, or add it to the source. The scaler ignores the key.
4. **Alerts.** An alert on `llmsm_model_scaling_blocked` reasons may want the new
   `donor-changing`.

The full list is in the
[v0.10.0 release notes](https://github.com/ev-shindin/llm-scaling-manager/releases/tag/v0.10.0).

### Upgrading from before v0.10.0-rc1

This release adds two cluster-scoped grants (`scaling-manager-policy-namespace-reader-*`,
`scaling-manager-kueue-reader-*`), a third made only where a policy counts Kueue borrowing
(`scaling-manager-kueue-borrow-reader-*`), and a namespaced Role (`scaling-manager-controller-status-role`, for
the status ConfigMap). It also moves the external-scaler NetworkPolicy into the
admin phase. `make check-prereqs` reports all three grants as **optional**, so a
tenant's upgrade goes ahead without them and the controller runs without what
they enable. Do this, in order:

1. **A cluster admin re-runs `make setup-prereqs` first**, for every
   namespace-scoped install, with the variables that install used, before the
   namespace owner runs `make deploy-scaling-manager`:
   ```bash
   NAMESPACE=<namespace> make setup-prereqs        # (cluster admin)
   # out-of-reach shape
   NAMESPACE=<namespace> make setup-prereqs LLMSM_NS=llmsm-<namespace> LLMSM_WATCH_NS=<namespace>
   ```
   Also pass:
   - `KEDA_NAMESPACE=<namespace KEDA runs in>`, unless the installer can find
     KEDA itself. If it cannot, **no** NetworkPolicy is applied and `:9090` is
     open to every Pod ([the scaler NetworkPolicy](#the-external-scaler-networkpolicy)).
   - `PROMETHEUS_SA=<namespace>/<serviceaccount>` (or the `PROMETHEUS_URL` the
     install first used). Without one, the re-run keeps the existing
     `metrics-reader` binding unchanged and warns which account it names
     ([Prometheus](prometheus.md)).

   Before this step, save the controller's `Effective scaling policy` log
   lines, to compare after the upgrade
   ([Policy that starts to apply](#policy-that-starts-to-apply)).
2. **Policy may move.** After its next restart, a controller that manages its
   own namespace can read Namespaces, so it finds a published cluster policy:
   the namespace its `scaling-manager.llmd.ai/policy-namespace` label names, else
   `scaling-manager-policy` if it exists. Its limiters and optimizer selection then come
   from there, and the `limiters:` in its own `scaling-manager-scaling-policy-config`
   **stop applying**. Thresholds, tiers and per-model entries still come from
   its own ConfigMap.
3. **`make enable-physical-limiter` and `make disable-limiter` restart
   every namespace-scoped controller whose policy lives outside the namespace it
   manages**, on every run. That is a self-managed controller reading
   `scaling-manager-policy` (or its labelled namespace), or an out-of-reach one reading its
   own ConfigMap in `llmsm-<namespace>`. Such a controller caches only the
   namespace it manages and reads other ConfigMaps once, at startup. The plan
   the command prints marks them `WILL BE RESTARTED`. Run it when a restart is
   acceptable ([what a restart costs](#after-every-upgrade-or-restart)).
4. **What now fails closed**:
   - A Kueue ClusterQueue with a `namespaceSelector` grants a namespace its
     quota only when the selector admits it (no selector admits nothing, `{}`
     admits every namespace). If the controller cannot read the namespace's
     labels, that queue's grant is withheld, so the namespace is bounded at
     nothing by it.
   - With a Kueue quota source configured, `make deploy-scaling-manager` (the controller-only
     phase) **refuses** when the controller cannot `get` its managed Namespace,
     and names the `make setup-prereqs` run that fixes it. When it cannot tell
     (you may not impersonate the controller, or cannot read whether a Kueue
     source is configured), it **warns** with the same fix and goes ahead.
   - A NetworkPolicy that admits a namespace KEDA does not run in drops every
     KEDA call: every ScaledObject naming this scaler goes not-Ready and nothing
     scales, while the controller reports healthy.
5. **Check**:
   - `llmsm_policy_namespace_unverified` is `0`. `1` means the controller could
     not read its Namespace and runs on its own ConfigMap
     (alert `LLMSMPolicyNamespaceUnverified`).
   - `NAMESPACE=<namespace> make verify-deployment` (add
     `LLMSM_NS=llmsm-<namespace> LLMSM_WATCH_NS=<namespace>` for the out-of-reach
     shape) prints no NetworkPolicy warning: not "wrong KEDA namespace", not
     "port open". "Not checked" means you may not read NetworkPolicies there;
     run it as someone who can.
   - The [`scaling-manager-controller-status` ConfigMap](operations.md#what-the-controller-is-running-with)
     names the policy namespace, limiter and acceptance the controller runs with:
     ```bash
     kubectl get cm scaling-manager-controller-status -n "$NS" \
       -o jsonpath='{.data.policyNamespace} {.data.limiter} {.data.policyAccepted}{"\n"}'
     ```
     It prints, for example, `scaling-manager-policy inventory+quota/gpu-inventory,tenant-quota true`:
     the limiter types joined by `+`, then the name of every entry
     ([what changed in this format](#limiters-and-kueue-borrowing)).

#### Limiters and Kueue borrowing

> **ACTION REQUIRED before upgrade.** A Kueue-backed namespace quota starts
> counting cohort borrowing **without a config change**. Borrowing is
> experimental but on by default. Before the upgrade:
>
> 1. **(cluster admin) Re-run `make setup-prereqs`** for every
>    namespace-scoped install ([step 1 above](#upgrading-from-before-v0100-rc1)).
>    It adds a Role in the Kueue namespace to read the
>    `kueue-controller-manager` Deployment and its leader Lease and, only
>    where a limiter policy of the install counts borrowing, the cluster-wide
>    Workload read (ClusterRole `scaling-manager-kueue-borrow-reader-role-<hash>`).
>    Where Kueue runs elsewhere than `kueue-system`, add
>    `KUEUE_NAMESPACE=<kueue-ns>`, or set `kueue.controllerNamespace` on the
>    entry, which a re-run then uses. Without that Role, borrowing stops with
>    `kueue-controller-down`; without the Workload read, with
>    `lenders-unreadable`. The Workload read reaches every tenant's Workloads,
>    pod templates included ([security model](security-model.md#kueue-borrowing)),
>    so it is revoked when no policy counts borrowing: on a re-run with
>    `LLMSM_QUOTA_KUEUE_BORROW=false`, on `make disable-limiter
>    LLMSM_LIMITER_TYPE=quota`, and on uninstall.
>
>    **A cluster-scoped install** re-applies its manifests instead; its
>    manager ClusterRole gains every read borrowing needs, Workloads in every
>    namespace included, whether or not borrowing is counted:
>    ```bash
>    make setup-prereqs SCOPE=cluster LLMSM_NS=<controller namespace>   # (cluster admin)
>    ```
> 2. **Check the node read** for every policy that declares `gpu-inventory`
>    beside `quota` (below).
> 3. **Choose, per Kueue-backed entry**:
>    - **borrow everywhere**: nothing to do, where the conditions hold;
>    - **pilot**: set `borrowNamespaces` on the entry to the namespaces that
>      may borrow ([how](../guides/kueue-borrowing/#pilot-on-a-few-namespaces));
>    - **opt out**: set `countBorrowable: false` on the entry
>      (`LLMSM_QUOTA_KUEUE_BORROW=false` on the install), which keeps the
>      Kueue cap at nominal exactly as before.
> 4. **Give borrowing a GPU bound** where you borrow: a `gpu-inventory` entry,
>    or a GPU `ResourceQuota` whose `hard` is **at most nominal plus
>    `borrowingLimit`**. The installer adds neither; without one borrowing is
>    withheld as `no-gpu-bound`.
> 5. **After the upgrade**, check that borrowing is counted where you want it,
>    and read the reason where it is not:
>    ```promql
>    llmsm_quota_limit_gpus{tier="borrowable"} > 0
>    sum by (reason) (llmsm_quota_borrow_withheld)
>    ```
>    A missing permission shows as the reason of the read it blocks, never as
>    "nothing to borrow": `lenders-unreadable` (Workloads),
>    `not-kueue-managed` (a GPU pod's owner), `resourcequota-unreadable`,
>    `hierarchy-unknown` (Cohorts), `kueue-controller-down` (the Role in the
>    Kueue namespace). [What each reason means](troubleshooting.md#borrowing-is-withheld).
>
> The capacity of lenders that do **not** reclaim
> (`reclaimWithinCohort: Never`, or `LowerPriority` that does not outrank the
> borrowers) is not counted by default (`lender-cannot-reclaim`). Counting it,
> and handing it back when they wait, is an opt-in, experimental setting:
> `kueue.releaseToNonReclaimingLenders: true`
> ([how it works](quota-limiter.md#lenders-kueue-does-not-reclaim-for)). Nothing
> changes until you set it. Set, it adds `released-to-lender` on
> `llmsm_model_scaling_blocked`, cause `lender-waiting` on
> `llmsm_borrow_releases_total` and the `BorrowedCapacityReleased` Event, and
> the gauges `llmsm_kueue_borrow_release_latency_seconds{cohort}` (which
> `LLMSMKueueLenderWaitingPastCooldown` adds to its threshold, in that cohort
> only), `llmsm_kueue_lender_release_blocked` and
> `llmsm_kueue_borrow_ledger_unread`, and the Warning Event
> `LenderReleaseBlocked`. The release ledger in `scaling-manager-controller-status` gains
> a `version` field; a controller older than this release ignores the fields
> it does not know, so a rollback hands nothing back but keeps the cooldowns.
>
> **Before turning it off or rolling back**, lower each borrowing model's
> `maxReplicaCount` to what its guaranteed figure holds: capacity borrowed
> from a `Never` lender stays borrowed (Kueue never reclaims it), the lender
> waits, and the alert pages at the cooldown alone. A release in flight keeps
> its targets for up to twice its latency. Raise `maxReplicaCount` again
> afterwards.

**Before you upgrade**, list the limiter types every policy declares, and
every Kueue-backed entry with its borrowing settings. A cluster admin runs
this; a namespace owner runs the inner commands for their own namespace:

```bash
for ns in $(kubectl get cm -A --field-selector metadata.name=scaling-manager-scaling-policy-config \
    -o jsonpath='{range .items[*]}{.metadata.namespace}{" "}{end}'); do
  printf '%s: ' "$ns"
  kubectl get cm scaling-manager-scaling-policy-config -n "$ns" -o jsonpath='{.data.default}' \
    | yq -r '[.limiters[]?.type] | join(",")'
  # Kueue entries: null countBorrowable means the default, true;
  # null borrowNamespaces means every governed namespace.
  kubectl get cm scaling-manager-scaling-policy-config -n "$ns" -o jsonpath='{.data.default}' \
    | yq -o=json -I=0 '.limiters[]? | select(.kueue.enabled == true) | {"name": .name, "countBorrowable": .kueue.countBorrowable, "borrowNamespaces": .kueue.borrowNamespaces}'
done
```

For each line that lists `gpu-inventory` (or `inventory`, the same limiter)
**and** `quota`:

- **Check that the controller reading it can list nodes**:
  ```bash
  kubectl auth can-i list nodes --as=system:serviceaccount:<controller-namespace>:scaling-manager-controller-manager
  ```
  `no` is typical for a namespace-scoped install. The controller stays Ready
  after the upgrade, skips the physical limiter and keeps bounding by the quota,
  as it did before; it logs `Cluster policy declares gpu-inventory beside quota
  limiters, but this controller may not list nodes` and sets
  `llmsm_constraint_provider_skipped{provider="gpu-limiter",reason="node_read_denied"}`
  to 1. To have both bound, a cluster admin runs `make setup-prereqs` for that
  install (or `make enable-physical-limiter`); to keep the quota alone, drop the
  `gpu-inventory` entry. A policy that lists `gpu-inventory` **alone** still
  takes a controller without node read NotReady, as before.
- **Check that every entry lists every GPU type its models use.** A type one
  entry does not list is now denied even when another entry lists it, so a
  model can lose a type it scaled on before. Print the entries and compare their
  types with the `accelerator` the controller logs for each model:
  ```bash
  kubectl get cm scaling-manager-scaling-policy-config -n <ns> -o jsonpath='{.data.default}' | yq '.limiters'
  ```
  The physical limiter lists the GPUs the nodes advertise
  (`llmsm_available_gpus`).

What changes without a config change:

- **A policy that declares both `gpu-inventory` and `quota` is bounded by
  both.** Before, the quota alone applied and the physical entry was never
  built. This can be tighter where other workloads hold GPUs. For this release
  only, the controller also computes what the quota alone would have decided, at
  most once every 10 cycles, and logs `Upgrade note (transitional)` naming the
  variants that differ. That note is removed in the next release.
- **A type one limiter entry denies stays denied** when another entry lists
  it. Before, entries listing different types allowed the union (bug fix).
- **Budgets follow the GPU family and product names.** A family key such as
  `H100` bounds the sum of its products (`NVIDIA-H100-80GB-HBM3`, ...), so two
  models, or the two roles of one P/D model, spelled differently can no longer
  order the same GPUs twice. An allowlist that names only products denies the
  products it does not name; one that names the family too admits them up to
  the family's figure. A workload that names the bare family is bounded by the
  family's total (bug fix).
- **A P/D pair commits only what fits together.** Before, a budget of 8 with
  two 8-GPU roles ordered 16. A P/D wake, and two wakes in one tick, fit the
  family's figure together too (bug fix).
- **With the physical limiter, a replica must fit one node.** Free GPUs split
  across nodes in holes smaller than a replica no longer count: 16 free as
  4+4+8 order one 8-GPU replica, not two, and a P/D model grows only when both
  roles find a node. Scale-from-zero and the warm pool check the same way; a
  Pending pod nominated for a node now holds it. See
  [A replica must fit one node](gpu-limiter.md#a-replica-must-fit-one-node).
- **The warm pool's headroom is published after the optimizer's pass**, net
  of the replicas the pass ordered. Before, it was the figure from before the
  pass, so a pool could grow into GPUs just ordered for a model.
- **A namespace-scope quota bounds only the namespaces it governs**: those it
  lists, and with a `default` key every other namespace it does not exclude.
  A namespace it excludes is no longer bounded by the sum of the other tenants' caps: it is
  bounded by the cluster bounds (the physical limiter or a cluster-scope quota),
  and unbounded when there are none.
- **A namespace allowance that is unlimited (`-1`) for every type now scales**
  when nothing else bounds the cluster. It never did.
- **A namespace that lists a GPU family now gets GPUs when the cluster quota
  lists only products of it** (bug fix). A namespace at `{H100: -1}` under a
  cluster quota of `{NVIDIA-H100-80GB-HBM3: 8, NVIDIA-H100-PCIE-80GB: 8}` was
  often held at 0, and its warm pool always was. It now gets up to 8 of each
  product, in every cycle. Its warm pool reads each product at that product's
  figure. Clusters whose cluster quota lists the family itself, or that have
  no cluster quota, are not affected.
- **A family is bounded by what fits under every cluster quota, product by
  product** (bug fix). This gives fewer GPUs to one setup only: two or more
  `scope: cluster` quotas that list products of one family in different
  numbers. `{NVIDIA-H100-80GB-HBM3: 16, NVIDIA-H100-PCIE-80GB: 8}` beside
  `{NVIDIA-H100-80GB-HBM3: 8, NVIDIA-H100-PCIE-80GB: 16}` allowed 24 H100s; only
  16 fit under both, and 16 is the bound now. A workload that names the bare
  family, in a namespace that lists only products of it, likewise gets only
  what the cluster allows on those products: `{NVIDIA-H100-SXM5-80GB: -1}`
  under a cluster quota with no SXM5 now gets 0, where it could get the
  cluster's other H100s.
- **A namespace that lists a family and denies one of its products gets the
  family only through its other products** (bug fix). This gives fewer GPUs
  to one setup only: a workload that names the bare family, such as `H100`,
  in a namespace like `{H100: -1, NVIDIA-H100-SXM5-80GB: 0}`, under a cluster
  quota that lists only products. With `{NVIDIA-H100-80GB-HBM3: 8,
  NVIDIA-H100-SXM5-80GB: 24}` it could get 32 H100s, and a wake from zero
  passed on them. It now gets 8, the HBM3 GPUs.
- **`LimitedBy` names the cluster quotas when only their joint bound holds.**
  With two quotas that list products of one family in different numbers, a
  decision held at what fits under both used to name the physical limiter
  first and the quotas beside it. It now names the quotas. The
  `llmsm_decisions_limited_total` metric and the `ResourceConstrained` event
  carry the new name. No GPU figure changes.
- **Two utilization-share namespace groups on one GPU type split the free
  cluster GPUs** rather than each counting all of them.
- **A limiter that cannot be consulted in a cycle is skipped; the others still
  bound.** Before, one missing input lifted every limiter. A skip sets
  `llmsm_constraint_provider_skipped` and is logged when it starts and ends.
- **Scale-from-zero debits each wake against its fallback snapshot**, so wakes
  during a limiter outage cannot all pass on the same free GPUs. A wake with no
  check at all counts in `llmsm_scale_from_zero_wake_unchecked_total`.
- **A Kueue-bounded namespace quota counts cohort borrowing**, on by default,
  where it is safe, and only capacity Kueue would take back for its lender
  (`lender-cannot-reclaim` otherwise). Kueue takes borrowed replicas back for
  that lender, and the scaling manager lowers a borrowed replica that did not
  place within `placementTimeout`. While a declared `gpu-inventory` limiter
  is skipped (no node read, say), no new borrowing starts. See the box above
  and [the guide](../guides/kueue-borrowing/). Borrowing state is kept in
  `scaling-manager-controller-status`, so it survives a restart.
- **vLLM's prefix-cache hit rate is read** (bug fix). The query used the
  counter names without the `_total` suffix vLLM exposes, so the hit rate was
  always 0. With prefix caching on, a cached part of the prompt is no longer
  charged: the KV each request needs, the router's queued demand and
  prefill's work are all discounted by the hit rate, so a workload with shared
  prefixes can get fewer replicas than before. A prefill variant's learned
  throughput is keyed on the prompt net of cache hits, so it may start a new
  window once. SGLang is not affected.
- **A vLLM pod running several data-parallel ranks behind one API server now
  gets its real capacity, so fewer replicas are ordered for it.** Before, each
  per-pod figure took the busiest rank: its cache use, its latency and its
  queue stood for the whole pod, and `--max-num-seqs` capped the whole pod at
  one rank's batch. A pod of eight ranks could be ordered up to about eight
  times the replicas it needs. Now its use is the mean over its ranks, its
  queue is the sum, its latencies are traffic-weighted means, and its batch cap
  is the ranks times `--max-num-seqs`. A pod with one rank (DP=1) is priced as
  before. A pod with one API server per rank changes too: its ranks are
  counted, so its batch cap and its derived capacity are the ranks times one
  engine's, and its ITL is weighted by the tokens each rank generated
  (bug fix). See
  [Data-parallel pods](../developer-guide/signal-dataflow.md#data-parallel-pods).
- **A hot rank is judged on its own.** Whether a pod is saturated is read from
  its busiest rank: a queue on one rank at `queueLengthThreshold`, and that
  rank's cache at `kvCacheThreshold`. Eight ranks with one request waiting
  each are not saturated, though their queues add up to eight. A pod with one
  full rank keeps its own capacity: the other pods' spare can still be given
  back, but not that pod's. The rest of the role is not held, and no replica
  is ordered for it. Once kept, the pod is kept until that rank drops 5 points
  below `kvCacheThreshold`, so a rank hovering at the threshold does not
  switch it on and off every cycle. On a P/D model this applies to decode, and
  to prefill while decode is not saturated.
- **Learned capacity saved before the upgrade.** With the learned-state
  snapshot turned on (`LEARNED_STATE_SNAPSHOT`, off by default), the k2
  figures it carries across the upgrade were measured the old way, from the
  busiest rank. For a data-parallel pod they can be off until new readings
  replace them or they age out. To drop them for one variant, see
  [Reset one variant's learned state](troubleshooting.md#reset-one-variants-learned-state).
  With the snapshot off, nothing carries over.

New reads, for borrowing: `cohorts` and `workloads` (Kueue; `workloads`
cluster-wide, watched through an informer), the `kueue-controller-manager`
Deployment and its leader Lease in the Kueue namespace, and in the managed
namespace `resourcequotas`, `events`, and the owners of GPU pods
(`replicasets`, `statefulsets`, `jobs`, `leaderworkersets`). A cluster-scoped
install gets them from the install itself, Workloads in every namespace
included. **A namespace-scoped install needs a cluster admin to re-run
`make setup-prereqs`** (step 1 above), which grants the cluster-wide Workload
read only while a policy of the install counts borrowing. Until then borrowing is withheld or
frozen, with the reasons the box lists, and the nominal cap applies.

**Rolling back past this release**: first turn borrowing off
(`countBorrowable: false`, or `LLMSM_QUOTA_KUEUE_BORROW=false`), and wait for
models to drop back under nominal. Turning it off evicts nothing: a lowered
cap only stops growth, and models move back as they scale down (lower a
model's `maxReplicaCount` to hurry it). Check that none is still past it: no
entry may show `used` above `guaranteed`.

```bash
kubectl get configmap scaling-manager-controller-status -n "$NS" -o jsonpath='{.data.limiterBudgets}' \
  | jq -c '(.entries | length), (.entries[] | select(.guaranteed >= 0 and .used > .guaranteed) | {namespace, accelerator, guaranteed, used})'
```

The first line is the number of entries; it must be above 0, or the check
read nothing. No line after it means every namespace is back within nominal.
If the utilization-share
optimizer is on, also set `shadow: true` and wait one cycle before the
downgrade, so it removes its marks from the pods
([why](troubleshooting.md#transfer-marks-left-on-pods-after-a-downgrade)).
Then install the older release. It
ignores the `borrowReleaseLedger` and `limiterBudgets` keys in
`scaling-manager-controller-status`. The RBAC borrowing added stays behind; it grants
reads only. Remove it by re-applying the older release's roles, or leave it.

What you read changes:

- **`scaling-manager-controller-status` `.data.limiter`** was `<mode>/<names>`, and a policy
  declaring both kinds read `quota/<quota names>`. It is now the limiter types
  joined by `+`, then every entry's name: `inventory+quota/gpu,tenant-quota`. An
  unnamed physical entry is named after its type:
  `inventory+quota/gpu-inventory,tenant-quota`. The guides' `jsonpath` recipes
  print this form.
- **Log keys.** `GPU limiter constructed` and `GPU limiter (re)built from config`
  carry `limiterTypes` (was `type`), in the same `+` form; `Loaded cluster
  policy from the policy namespace` carries `limiterTypes` (was `limiterMode`).
  A query on the old keys finds nothing.
- **A second physical entry** logs `Ignoring physical (gpu-inventory) limiters
  entries after the first` (was `WARNING: limiters declares more than one
  physical (gpu-inventory) entry`).
- **New metrics**: `llmsm_constraint_provider_skipped` and
  `llmsm_scale_from_zero_wake_unchecked_total` ([Prometheus](prometheus.md)),
  and for Kueue: the borrowing series ([Prometheus](prometheus.md#kueue-borrowing-metrics)),
  `llmsm_kueue_borrowed_gpus`, `llmsm_kueue_controller_version_known`,
  `llmsm_kueue_borrow_cooldown_seconds` and `llmsm_kueue_never_read`, with the
  alerts `LLMSMKueueNeverRead`, `LLMSMKueueVersionUnknown`, `LLMSMKueueBorrowDrift`
  and the others in [Kueue borrowing alerts](troubleshooting.md#kueue-borrowing-alerts).
- **`scaling-decision`** lines carry `borrowed`, the GPUs a model holds past
  its guaranteed figure.

**Rolling back** to an older controller reads a policy that declares both kinds
as quota-only again: the physical limiter stops bounding, and that release only
warns about it (`notEnforced`).

Installer:

- `LLMSM_LIMITER` takes a list: `LLMSM_LIMITER=gpu-inventory,quota`. Left unset, it
  keeps the live policy's limiters, and the prerequisite check now asks for node
  read against those: it warns, with the remedy, when a kept `gpu-inventory`
  entry has none.
- `make enable-physical-limiter` keeps a limiter of the other kind already in
  the policy.
- `make disable-limiter` (new; `make disable-physical-limiter` is the same
  target under its older name) removes the kind
  `LLMSM_LIMITER_TYPE` names: `gpu-inventory` (the default), `quota`, or `all`.
  Exit codes are in [Uninstall](#policy-namespace-and-limiter-leftovers-cluster-admin).
- `LLMSM_QUOTA_KUEUE_BORROW=false`, beside `LLMSM_QUOTA_KUEUE=true`, keeps the
  Kueue cap at nominal (`countBorrowable: false`).
- A re-run of the install, or of `make enable-physical-limiter`, keeps the
  quota entry's whole `kueue:` block (`borrowNamespaces`,
  `assumeTestedVersion`, the timings), and rewrites only what its variables
  set.
- With `LLMSM_QUOTA_KUEUE=true` the installer adds no `gpu-inventory` entry.
  Name it yourself (`LLMSM_LIMITER=gpu-inventory,quota`) to give borrowing its
  GPU bound.

#### Other changes that need an action

- **A namespace-scoped controller ignores `utilizationShare.physicalGroups`.**
  Only a cluster-scoped controller plans physical groups. Under a quota the
  setting changed nothing before and changes nothing now. Under `gpu-inventory`
  alone, a namespace-scoped controller now plans no group: it logs a warning
  and sets `utilizationShareNote` in `scaling-manager-controller-status`. The optimizer
  mode is unchanged. Check every tenant controller that reads a shared policy:
  ```bash
  kubectl get cm scaling-manager-controller-status -n "$NS" -o jsonpath='{.data.utilizationShareNote}{"\n"}'
  ```
  If it prints a note, give the namespace a quota, or remove `physicalGroups`
  from the shared policy.
- **OpenShift: a cluster admin runs `make setup-prereqs`.** The ServiceMonitor
  now scrapes as `scaling-manager-metrics-scraper`. Only the admin phase applies that.
  `make deploy-scaling-manager INSTALL_PHASE=scaling-manager` alone keeps scraping with the old token.
  ```bash
  NAMESPACE=<namespace> make setup-prereqs ENVIRONMENT=openshift   # (cluster admin)
  # out-of-reach shape: the controller runs in llmsm-<namespace>
  NAMESPACE=<namespace> make setup-prereqs ENVIRONMENT=openshift LLMSM_NS=llmsm-<namespace> LLMSM_WATCH_NS=<namespace>
  # cluster scope
  make setup-prereqs ENVIRONMENT=openshift SCOPE=cluster LLMSM_NS=<controller namespace>
  ```
- **The install stops when KEDA is absent**, before it creates anything. It
  prints the command that installs KEDA
  (`KEDA_HELM_INSTALL=true NAMESPACE=<namespace> make setup-prereqs`). The
  controller-only phase (`INSTALL_PHASE=scaling-manager`) never installs KEDA, so there it
  always stops.
- **kube-prometheus-stack is pinned** (`KUBE_PROMETHEUS_STACK_CHART_VERSION`,
  default `92.7.0`). A newer release already installed is kept, with a
  warning. Set the variable to install that exact version, including an older
  one.
- **KEDA's chart is now 2.21.0** (`KEDA_CHART_VERSION`, was `2.19.0`). KEDA up
  to 2.20.2 has CVE-2026-77524 (GHSA-637c-6jxx-4rwm): a TriggerAuthentication
  can make the KEDA operator send its own ServiceAccount token to an address
  its author controls. A new install with `KEDA_HELM_INSTALL=true` gets 2.21.0.
  A re-run does **not** upgrade a KEDA that is already running: it finds KEDA
  Ready and skips Helm. Upgrade it yourself, with the flags the installer uses:
  ```bash
  helm upgrade keda kedacore/keda --version 2.21.0 -n keda-system \
    --set prometheus.metricServer.enabled=true --set prometheus.operator.enabled=true \
    --wait --timeout=5m
  ```
  Existing ScaledObjects and the scaler's mutual TLS keep working across it;
  KEDA's client certificate lives in a Secret the chart does not own. Before
  upgrading a KEDA that also serves other tenants, read
  [KEDA's 2.21 migration notes](https://keda.sh/docs/2.21/migration/): Vault
  Kubernetes authentication and `boundServiceAccountToken` triggers now need an
  explicit token audience. This project uses neither.
- **`llmsm_learned_state_restores_total` has new `outcome` values.** `installed`
  and `rejected` are gone; the label is now `whole`, `args`, `prior`,
  `incomplete` or `differs`
  ([the metric](prometheus.md#llmsm_learned_state_restores_total)). `installed`
  is `whole` plus `args`; `rejected` is `prior`, `incomplete` and `differs`.
  Rewrite queries and alerts:
  ```promql
  # was: llmsm_learned_state_restores_total{outcome="installed"}
  sum without (outcome) (llmsm_learned_state_restores_total{outcome=~"whole|args"})
  # was: llmsm_learned_state_restores_total{outcome="rejected"}
  sum without (outcome) (llmsm_learned_state_restores_total{outcome=~"prior|incomplete|differs"})
  ```
- **Rename a quota entry named `gpu-limiter`, `node-fit`,
  `pd-pair-borrows-whole` or `lender-cannot-reclaim`, before upgrading.**
  These names are reserved for what a held-back decision is reported under
  when no quota entry held it ([reserved names](quota-limiter.md#reserved-names)).
  This release rejects a `quota` entry with one: the `default` entry holding
  it is rejected (`policyAccepted: "false"`, and `policyError` says
  `quota entry name "<name>" is reserved`), and a controller starting on it
  refuses to start: `kubectl logs` of the new pod says
  `quota entry name "<name>" is reserved ... rename the entry`, and the
  rollout stalls with the old pod still serving. `make deploy-scaling-manager` checks
  first and stops before applying anything, with the same message, when the
  policy it keeps (`LLMSM_LIMITER` unset) or the one in `scaling-manager-policy` has such an
  entry. It cannot check a policy it is not allowed to read, such as
  `scaling-manager-policy` from a namespace-scoped install, or a policy namespace other
  than `scaling-manager-policy`. v0.10.0-rc1 to rc4 only warned (the log line
  `WARNING: Quota limiter entry has a reserved name` and the `limiterWarnings`
  status key); an rc install showing either has such an entry. Read the
  policy itself rather than the status: the controller's own
  `scaling-manager-scaling-policy-config`, and the one in `scaling-manager-policy` if that namespace
  governs the install. Each line prints how many entry names it read before
  the reserved ones, so a policy that was not read is not taken for a pass:
  ```bash
  for ns in <controller namespace> scaling-manager-policy; do
    if ! entry=$(kubectl get configmap scaling-manager-scaling-policy-config -n "$ns" -o jsonpath='{.data.default}'); then
      echo "$ns: not read"; continue
    fi
    names=$(printf '%s\n' "$entry" | grep -E '^[[:space:]-]*name:' | sed -E 's/.*name:[[:space:]]*"?([^"[:space:]]*)"?.*/\1/')
    reserved=$(printf '%s\n' "$names" | grep -xE 'gpu-limiter|node-fit|pd-pair-borrows-whole|lender-cannot-reclaim')
    echo "$ns: $(printf '%s' "$names" | grep -c .) entry names read, $(printf '%s' "$reserved" | grep -c .) reserved"
    printf '%s\n' "$reserved"
  done
  ```
  `scaling-manager-policy: not read` is expected when no policy namespace exists. Only a
  `quota` entry needs renaming; a `gpu-inventory` entry may keep any name.
  Renaming an entry renames its `limiter_name` series and the name in its
  Events: update any alert or query that selects it.
- **A parked model refused a wake has new reasons on
  `llmsm_model_scaling_blocked`.** `wake-no-capacity` when no serving set fits
  the GPU budget or the nodes, and `wake-nominal-lent-out` when the
  ClusterQueue lent its nominal to a peer it cannot reclaim from. A parked
  model used to show `nominal-lent-out` for the second;
  `nominal-lent-out` now marks only a capped serving model. Point any selector
  on `reason="nominal-lent-out"` meant for parked models at
  `reason="wake-nominal-lent-out"`
  ([reasons](prometheus.md#llmsm_model_scaling_blocked)).
- **Before rolling the controller back to an earlier release, remove the
  `llm-d.ai/forget-learned-state` annotation** from every scale target that
  carries it. The earlier release rewrites the learned-state snapshot without
  the record of which value was acted on, so upgrading again with the
  annotation still in place forgets the variant a second time
  ([reset one variant](troubleshooting.md#reset-one-variants-learned-state)):
  ```bash
  kubectl annotate deployment <name> -n <namespace> llm-d.ai/forget-learned-state-
  ```

#### Prometheus TLS verification is on by default

Earlier releases skipped TLS verification for every Prometheus. This release
verifies the certificate of any `https://` Prometheus, except the one the
installer deploys itself, which has no CA to verify with.

A re-run keeps what the controller runs with now:

- **A CA path, same Prometheus.** `PROMETHEUS_CA_CERT_PATH` is kept, and so is
  the verification setting it had. If verification was off, it stays off, and
  the installer warns that the CA path is unused. A volume and mount you added
  with `kubectl patch` survive re-runs. With GitOps, keep them in your overlay.
- **A CA path, different `PROMETHEUS_URL`.** The CA path is dropped, because
  the new Prometheus may use another CA. The installer warns, and prints the
  re-run that keeps it.
- **Verification off, no CA, same Prometheus.** It stays off, and the
  installer warns
  `TLS verification for <url> stays OFF, as it was before this upgrade`.
  Turning it on with no CA would stop the controller connecting.
- **Verification off, but a different `PROMETHEUS_URL`.** The new Prometheus
  is verified, and the installer says so. Pass
  `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY=true` to keep it off.

An explicit `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY` or `PROMETHEUS_CA_CERT_PATH`
always wins.

To turn verification on, do one of these:

- Mount the CA that signed the Prometheus certificate, and re-run with
  `PROMETHEUS_CA_CERT_PATH=<file>` ([TLS configuration](prometheus.md#tls-configuration)).
- Re-run with `PROMETHEUS_TLS_INSECURE_SKIP_VERIFY=false`, if a public CA signed
  the certificate.

When a Prometheus setting changes, the installer restarts the controller. The
controller reads these settings only when it starts.

If the installer cannot read the controller's current config, it stops before
changing anything, and asks you to re-run with
`PROMETHEUS_TLS_INSECURE_SKIP_VERIFY=true` or `=false`. It does not stop when
you pass `PROMETHEUS_CA_CERT_PATH`, or for the Prometheus it deploys itself.

The re-run commands the installer prints carry `PROMETHEUS_URL`, `IMG`,
`DEPLOY_PROMETHEUS=false` and `ENVIRONMENT` when you set them. Add every other
variable you installed with.

#### Patch on pods moves to Role `scaling-manager-pod-writer`

The controller's ClusterRole no longer lets it patch pods. Each namespace that
needs it gets Role `scaling-manager-pod-writer` instead. Only warm pools and the
utilization-share optimizer patch pods. A namespace-scoped controller keeps
`patch` in its own Role, so nothing changes for it.

For a cluster-scoped controller, the upgrade grants `scaling-manager-pod-writer` before it
removes the old grant. It does so in each namespace that holds:

- a warm pool that calls this controller,
- a pod with a utilization-share transfer mark, of a model that calls this
  controller, or
- any model that calls this controller, when the utilization-share optimizer
  is active (not shadow). The installer of this release keeps the
  `optimizer:` block
  ([what a re-run does to the default entry](scaling-policy.md#what-re-running-the-installer-does-to-the-default-entry)).
  Releases up to v0.11.0-rc1 removed it; after a re-run of one of those, run
  `make utilization-share-shadow`, then `make utilization-share-activate`.

It prints each namespace it granted in. Then read its warnings:

- **`Could not grant the controller patch on pods in <namespace>`**: that warm
  pool stops lending, or the optimizer cannot clear its marks there. A cluster
  admin runs the command the warning prints.
- **`... are UNKNOWN`**: the installer could not list ScaledObjects or pods
  across the cluster. Re-run the upgrade as a cluster admin, or grant by hand in
  each namespace with a warm pool or an active optimizer, from the repository
  root:
  ```bash
  bash deploy/lib/pod_writer.sh <namespace> <controller namespace> | kubectl apply -f -
  ```
- **`Could not tell whether the utilization-share optimizer is active`**: the
  installer could not read the controller's status or policy. If the optimizer
  is active, run the command above in each namespace the warning lists.
- **`... does not say which controller they call`**: a ScaledObject declares a
  warm pool or a model, but its `scalerAddress` is not
  `scaling-manager-external-scaler.<namespace>...`. If it calls this controller, run the
  command above in its namespace.

A cluster without the ScaledObject kind (`SCALER_BACKEND=none`) has no warm
pools or models to grant for, and the upgrade says nothing.

#### Policy that starts to apply

Before you upgrade, save what the controller resolves today:

```bash
kubectl logs -n "$NS" deploy/scaling-manager-controller-manager | grep 'Effective scaling policy' > before.txt
```

Each line names a model and its `scaleUpThreshold`, `scaleDownBoundary`,
`kvCacheThreshold` and `priority`. It does not show `queueLengthThreshold` or
`analyzers`. A line is logged once per change, not every cycle, so a
controller whose log has rotated may print nothing. If `before.txt` is empty,
keep a copy of your ConfigMaps instead.

Some settings in named tiers and per-model entries were ignored or replaced
before. They now apply. Before you upgrade, read your
`scaling-manager-scaling-policy-config` **and** every namespace-local scaling-policy
ConfigMap, and work through this list.

1. **Fields a tier or per-model entry leaves out.** They now come from the
   layer below (the tier, then `default`), not from built-in values.

   | field the entry leaves out | tier before | per-model before | now |
   | --- | --- | --- | --- |
   | `kvCacheThreshold` | 0.80 | 0.80 | the layer below |
   | `queueLengthThreshold` | 5 | 5 | the layer below |
   | `priority` | 1.0 | 1.0 | the layer below |
   | `scaleUpThreshold`, `scaleDownBoundary` (entry sets `analyzerName: saturation` or `analyzers`) | 0.85, 0.70 | 0.85, 0.70 | the layer below |
   | `analyzers` (entry sets `analyzerName: saturation`) | `[saturation]` | `[saturation]` | the layer below |

   To keep the old behaviour, set the old value in the entry explicitly, for
   example `kvCacheThreshold: 0.80`.

2. **Settings that were ignored in a tier or per-model entry.**

   | field | tier before | per-model before | now |
   | --- | --- | --- | --- |
   | `scaleToZero` | ignored (except the tier `default.defaultPolicy` names) | applied | applied; a model parks only if every tier its variants name allows it, and waits for the longest `retentionPeriod` |
   | `scaleFromZero.requirePrefill` | ignored | ignored | applied; a model waits for prefill if any of its tiers requires it |
   | `shapeChangeHoldSeconds` | ignored | ignored | applied |
   | `disableShapeChangeHold` | ignored | ignored | applied |

   Nothing reports these the first time they take effect. To keep the old
   behaviour, remove the field from the tier (from a per-model entry, only for
   the rows marked ignored there).

   Consequences to check:

   - A tier that enables `scaleToZero` now parks its models after
     `retentionPeriod`, even when `default` disables it. The first request
     after that waits for a cold start. Disable `scaleToZero` on the tier to
     keep them up.
   - A tier that disables `scaleToZero` now keeps its models up, even when
     `default` enables it. `LLMSMModelWillNotScaleToZero` may start firing for
     those models (reason `policy-forbids-zero`). The controller log line
     `Scale-to-zero is disabled by the scaling policy of a tier` lists the
     tiers in `disabledBy`. Enable `scaleToZero` on each, or on the model's
     per-model entry, or accept the alert. If the per-model entry is what
     disables it, the line says so (`disabledByPerModelEntry=true`).
   - A tier or per-model `requirePrefill: true` now applies. A P/D model whose
     prefill cannot be placed stays at zero rather than waking decode alone.

   A variant that names no tier follows the variants of its model that do. If
   only the decode of a P/D model names a tier, the prefill now follows that
   tier too.

3. **`scaleToZero.retentionPeriod` values that cannot be used.** An unusable
   value (not a duration, such as `5 minutes`) used to fall back to 10m. It now
   falls back to the value of the layer below (the tier, then `default`, then
   10m), so the model may wait longer or shorter than before. Values under 30s
   are now unusable too. Fix the value. A skipped value is reported as a
   `ConfigFieldIgnored` event on the ConfigMap, in `llmsm_config_ignored_fields`,
   in the log, and for the `default` entry in the `policyIgnored` key of the
   [`scaling-manager-controller-status` ConfigMap](operations.md#what-the-controller-is-running-with).
   A negative `shapeChangeHoldSeconds` is skipped and reported the same way.
   So are a non-finite number (`.inf`, `-.inf`, `.nan`) in `priority`, the
   thresholds, the scaling band, or an analyzer's `score` or band; a negative
   analyzer `score`; and a `priority` or `score` above 1000000. An entry that
   was rejected before only because of such a value (for example
   `scaleUpThreshold: .inf`) now applies, with that field from the layer below.
   A `priority: .nan` used to act as 1 in the fair share, and under rescale
   gave the model nothing above its floor; it now takes the layer below's
   value, so under rescale such a model can grow and take GPUs from the others
   in its budget.

4. **`terminationGracePeriodSeconds` patches below 40.** The controller now
   takes up to 40s to stop: it finishes the running cycle, then releases its
   lease. Raise the patch to 40, or remove it. A patch left at 10 is no worse
   than before; it only loses the faster failover
   ([details](operations.md#stopping-and-leader-handover)).

5. **Analyzers listed beside or instead of `saturation` now size the model.**
   Before, only saturation sized it and the others were published and ignored.
   Read every `analyzers:` list in every scaling-policy ConfigMap, per-model
   and tier entries included ([details](scaling-policy.md#multi-analyzer-registration)):
   - beside `saturation`, the model is sized to the larger need;
   - without `saturation`, the others size it alone, and a role none of them
     can size holds where it is. A list of `slo` alone holds the model.

   The `Effective scaling policy` line does not show the list, so the check
   below cannot catch this. After the upgrade:
   - a held model reports `llmsm_model_scaling_blocked{reason="no-composite-signal"} == 1`
     or logs `composite holds a role`;
   - a model another analyzer now sizes above saturation shows a composite
     demand above saturation's:
     `llmsm_analyzer_demand{analyzer_name="CompositeSignal"} > on (exported_namespace, model_name, role) llmsm_analyzer_demand{analyzer_name="saturation"}`.

   Dashboards and alerts on `llmsm_analyzer_*` must filter on `analyzer_name`:
   the series gain `analyzer_name="CompositeSignal"`.

After the upgrade, compare the controller's `Effective scaling policy` log
lines with the ones you saved in `before.txt`:

```bash
kubectl logs -n "$NS" deploy/scaling-manager-controller-manager | grep 'Effective scaling policy' > after.txt
diff before.txt after.txt
```

Other changes you may notice:

- **The TTFT SLO alert is `LLMSMModelSLOAttainmentLow`.** `LLMSMModelSLOMissed`
  now covers the TPOT mean only. Move any Alertmanager route or silence that
  matches `LLMSMModelSLOMissed` for TTFT to the new name, or TTFT misses go
  unrouted, or page where they were silenced.
- A scale-from-zero wake records one `ScaledUp` Event. It used to record one
  on every 100ms tick until KEDA scaled the target, so a dashboard that counts
  `ScaledUp` Events will show far fewer.
- A SIGTERM during startup, for example from the startup probe after about 60s
  while Prometheus is unreachable, is now logged as
  `Shutdown requested during startup` and exits 143. Previously the process was
  killed by the signal with no log line; the exit code was 143 as well.
- A scale-from-zero wake claims a utilization-share transfer with the weight of
  the model's tier, as the planner does. It used to use the `default` weight.
- The `gpu-policy` readiness check no longer goes NotReady on a passing error
  when listing nodes, such as a timeout. It is not ready until the API server
  first answers. When it is not ready, its message now reads
  `cannot confirm it may list nodes` (it read `may not list nodes`).
- A P/D model whose idle role's pool is empty may now scale up its other role.
  The idle role used to block it.
- A decode-only model with `requirePrefill: true` now claims utilization-share
  transfers for its decode. It used to claim none.

### External scaler TLS on upgrade

Mutual TLS on the scaler port is now the default. Most installs already have
ScaledObjects, and a plain upgrade leaves those on plaintext and lists them.
To move to TLS, run:

```bash
make deploy-scaling-manager LLMSM_SCALER_TLS=true LLMSM_SCALER_TLS_MIGRATE=true
```

It moves the controller and its ScaledObjects together. The ScaledObjects move
only once the new controller Pods alone serve the scaler: the rollout is done,
the old Pods are gone from the Service, and a new Pod holds the leader lease.
This can take a minute or two. KEDA's calls for each ScaledObject may fail for
a few seconds while it moves.

After the move, the installer checks that KEDA wired each HPA: the HPA carries
the scaler's external metric. KEDA asks for that metric only when a
ScaledObject's spec changes. If that one call fails, the HPA stays on the CPU
default, and the ScaledObject still reads Ready. So when an HPA is not wired,
the installer changes one trigger metadata key, `scalingManagerRewire`, which makes KEDA
ask again. It tries for about three minutes. It never deletes a ScaledObject
and never restarts KEDA. If the HPA is still not wired, the install and
`make verify-deployment` name the ScaledObject and print the command to run.

After a move, KEDA keeps trying the old address, about once a minute or two.
The scaler refuses it and logs `refused a TLS handshake` at a limited rate.
This is expected and harmless: no ScaledObject uses that connection. KEDA
keeps one connection per address and closes none until its operator restarts.
The installer cannot close it without restarting KEDA, so it does not.

**Reinstall in the same namespace.** After `make undeploy-scaling-manager`,
KEDA's operator still holds its connection to the same scaler address, with
the old CA and client certificate, until it restarts. So the uninstall keeps
the scaler's CA, Secret `scaling-manager-external-scaler-ca`, when
ScaledObjects used the TLS address, and the reinstall signs its new
certificates with it: KEDA's old connection keeps working and nothing needs a
restart ([what it leaves](#what-it-leaves)).

When the CA did change anyway (the namespace was deleted, or the CA was
removed by hand), KEDA refuses the new serving certificate and the scaler
refuses KEDA's old client certificate. The HPA stays on `cpu`, the
ScaledObject reads Ready but not Active, and the controller finds no model
(`No active Variants found` every cycle). KEDA logs `certificate signed by
unknown authority` and `got empty metric spec`. The controller logs
`refused a TLS handshake` with `remote error: tls: bad certificate` or
`certificate signed by unknown authority`, from KEDA's Pod IP, about once a
minute; after five minutes of that it sets `scalerUnreachable` in
`scaling-manager-controller-status` and `llmsm_scaler_keda_unreachable` to 1,
and `LLMSMExternalScalerUnreachable` fires. Changing the ScaledObject
(`scalingManagerRewire`) does not help. Only a restart does:

```bash
kubectl rollout restart deployment/keda-operator -n <KEDA namespace>
```

`make verify-deployment`, `make check-prereqs`, and the installer after it
moves ScaledObjects read the controller's log. When they find those refusals
from a KEDA Pod, they name this cause and the restart, and fail: the install
exits non-zero until KEDA's operator is restarted. A tenant or a GitOps
pipeline that cannot restart KEDA sets `LLMSM_ALLOW_STALE_KEDA=true` to get a
warning instead.

- **Split install:** KEDA's side must be in place first. A cluster admin runs
  `make setup-prereqs`; then the tenant runs the command above. A tenant's
  `make deploy-scaling-manager` cannot write KEDA's side, and stays on plaintext until the
  admin has.
- **GitOps:** run the command, then commit the
  [new trigger](install-options.md#external-scaler-mutual-tls) (the TLS address
  and the `authenticationRef`) to git right away. Otherwise GitOps puts the old
  one back and those ScaledObjects stop reaching the scaler.

To stay on plaintext, set `LLMSM_SCALER_TLS=false`. Check the result with
`make verify-deployment`.

### The external-scaler NetworkPolicy

`scaling-manager-external-scaler` admits `:9090` only from KEDA's namespace. The admin phase
(`make setup-prereqs`) writes it, and only when it **knows** where KEDA runs. In
order, it takes:

1. `KEDA_NAMESPACE`, set explicitly;
2. the namespace serving the external-metrics APIService, when that is KEDA's;
3. `KEDA_NAMESPACE`'s default with `KEDA_HELM_INSTALL=true`, when that
   APIService does not exist yet (this install puts KEDA there);
4. the namespace an existing `scaling-manager-external-scaler` policy already admits.

So a re-run with `KEDA_NAMESPACE` corrects a policy that names the wrong
namespace; with nothing to go on, a wrong policy stays wrong. When none answers,
no policy is written, the installer warns that `:9090` is open, and
`make verify-deployment` prints `No NetworkPolicy: scaler port open`.

```bash
KEDA_NAMESPACE=<keda ns> NAMESPACE=<namespace> make setup-prereqs
# out-of-reach shape
KEDA_NAMESPACE=<keda ns> NAMESPACE=<namespace> make setup-prereqs LLMSM_NS=llmsm-<namespace> LLMSM_WATCH_NS=<namespace>
# cluster-scoped install
KEDA_NAMESPACE=<keda ns> make setup-prereqs SCOPE=cluster LLMSM_NS=<controller ns>
```

What the installer leaves alone, and reports as `left as it is, state UNKNOWN`
(with `kubectl get networkpolicy scaling-manager-external-scaler -n <ns> -o yaml` to check
it):

- a policy it cannot read;
- a policy that admits `:9090` from anything other than exactly one namespace;
- any policy, when the controller-only phase (`INSTALL_PHASE=scaling-manager`) runs with
  `LLMSM_SCALER_NETWORKPOLICY=false`. Only the admin phase removes one.

`make check-prereqs` and the controller-only phase list the policy as optional.

- Run `make verify-deployment` with the same `NAMESPACE` (and `LLMSM_NS`,
  `LLMSM_WATCH_NS` for the out-of-reach shape) and read its NetworkPolicy lines. A
  namespace you cannot see KEDA from is reported as not confirmed, not as
  correct, and a policy you cannot read as not checked, not as open.
- Earlier versions of these docs had you apply a policy by hand, named
  `scaling-manager-external-scaler-from-keda`. NetworkPolicies add up, so it still admits
  whatever namespace it names to `:9090`, and the installer neither reads nor
  updates it. Delete it once the shipped one is in place:
  ```bash
  kubectl delete networkpolicy scaling-manager-external-scaler-from-keda -n "$NS" --ignore-not-found
  ```

### Passive mode on upgrade and rollback

`make deploy-scaling-manager` keeps passive mode: the live `LLMSM_PASSIVE` in
`scaling-manager-manager-config`, `passive` on the scaling-policy `default` entry, and
every other entry of that ConfigMap. They are written into what it applies, so
a controller pod that starts during the upgrade starts passive too. Pass
`LLMSM_PASSIVE=true` or `false` to change the controller-wide one; when the
running controller read another value at start, the install restarts it.

**Rolling back to a release without passive mode starts scaling every passive
model at once.** That release ignores `LLMSM_PASSIVE` and logs `passive` as an
unknown key, and acts on its decisions as usual. Before you roll back, stop
KEDA from acting on the models that must not move:

```bash
kubectl annotate scaledobject <name> -n <namespace> autoscaling.keda.sh/paused=true
```

Remove the annotation once you want them scaled.

## After every upgrade or restart

A new controller pod starts with no decision in memory. Until it has one:

- **Until its first cycle completes** (one `GLOBAL_OPT_INTERVAL`, 15 s by
  default, plus leader election), the scaler answers KEDA's `GetMetrics` with
  each target's current replica count. The HPA holds, and KEDA sees no error.
  `llmsm_scaler_undecided_answers_total{reason="no-decision"}` grows meanwhile
  and stops once the first cycle publishes.
- **While no controller pod is serving**, KEDA cannot reach the scaler. The
  generated `fallback` covers that: after more than `failureThreshold` failed
  reads in a row (3, at about one read every 15 s) KEDA holds the current
  count. A short rollout may log a `KEDAScalerFailed` Event or two and never
  reach the fallback. See [before the first
  decision](scaledobject-trigger.md#before-the-first-decision-and-the-fallback).
- **Under the utilization-share optimizer**, every planned model holds what it
  runs for one fill timeout, about three minutes with default timings, and
  shows the blocked reason `quiet-period`. Expect it on every upgrade and leader
  change.
- **On KEDA 2.19 and older, a ScaledObject created or changed during the
  outage, or within about two minutes after it, can stay unwired**: Ready, but
  its HPA carries only `cpu`. It is a KEDA bug fixed in 2.20
  ([details](keda.md#unwired-hpa-before-keda-220)); upgrading KEDA to 2.21
  stops it. On older KEDA run
  `NAMESPACE=<namespace> make scaledobjects-rewire`, adding
  `LLMSM_NS=llmsm-<namespace>` in the out-of-reach shape; without it the command
  finds nothing and exits 0.
- **What it learned is held in memory by default.** Learned capacity and
  throughput are re-learned after every restart or leader change, so a request
  shape it had already priced is sized from occupancy again until it saturates
  once more. `LEARNED_STATE_SNAPSHOT=true` carries it across instead
  ([learned state across a restart](install-options.md#learned-state-across-a-restart)).
  A snapshot written by v0.10.0 or earlier has no ITL slope, so on the first
  restart after upgrading from it each decode variant fits its ITL line, and
  so mu, from fresh readings; from the next restart on the line can come
  back ([on these terms](install-options.md#learned-state-across-a-restart)).

Do not judge an upgrade by the first few minutes of decisions.

## Uninstall

Pass the **same** `ENVIRONMENT`, `SCOPE` and namespace you installed with; the
uninstall renders the same overlay and deletes what it renders.

```bash
make undeploy-scaling-manager NAMESPACE=<namespace>
```

If the controller was installed in a namespace of its own (`LLMSM_NS`), as in the
out-of-reach shape where it runs in `llmsm-<namespace>` and manages `<namespace>`,
pass both, or the uninstall looks for the controller in the wrong place:

```bash
make undeploy-scaling-manager NAMESPACE=<namespace> LLMSM_NS=llmsm-<namespace>
```

### What it removes

| object | note |
| --- | --- |
| the controller Deployment, its ServiceAccounts, Services and ServiceMonitor | |
| `scaling-manager-manager-config` and `scaling-manager-scaling-policy-config` | back up your policy first |
| the install's ClusterRoles and ClusterRoleBindings | suffixed per install, so other installs keep theirs. Cluster-scoped: a namespace owner gets Forbidden on these, and the uninstall says which are left for a cluster admin |
| the controller's Role and RoleBinding in a namespace it managed from outside (`LLMSM_WATCH_NS`) | |
| the EPP `/metrics` authentication ClusterRoleBindings this install made (`llm-d.ai/applied-for=$NS`), and ClusterRole `scaling-manager-epp-metrics-auth` with the last of them | cluster-scoped: a namespace owner cannot read them, and the uninstall prints the cluster admin's `kubectl delete` command |
| RoleBinding `scaling-manager-pod-writer-<suffix>` in every workload namespace, and Role `scaling-manager-pod-writer` where no other controller's binding uses it | made by `deploy/warmpool.sh create`, utilization-share activate, and the upgrade to this release |
| `scaling-manager-utilization-share-history`, `scaling-manager-controller-status` and `scaling-manager-learned-state` | written by the controller, not rendered, so deleted by name. An uninstall and reinstall therefore starts learned state cold; upgrade in place to keep it |
| the weights labeller (namespace `scaling-manager-weights-labeller`, ClusterRoles and bindings `scaling-manager-weights-labeller` and `-reader`, the RoleBinding in each watched namespace) and the node labels it set | only for `SCOPE=cluster`, where `smt install --scope cluster` applies it. Needs cluster rights; what fails is printed with its command (`deploy/weights.sh labeller --delete`, then `deploy/weights.sh label --clear`) |
| the ScaledObjects **this installer created** | KEDA restores each workload to its pre-autoscaling replica count as they go. Keep them with `UNDEPLOY_SCALEDOBJECTS=false` |

### What it leaves

| left behind | why | clean up |
| --- | --- | --- |
| the namespace `$NS` | it may hold your model servers | `kubectl delete namespace "$NS"` only if nothing else lives there |
| ScaledObjects you **adopted** (written by you or GitOps, pointed at this scaler) | not the installer's to delete. Their trigger now calls a scaler that is gone, and **a model parked at zero never wakes**: activation only comes from the scaler | see below |
| Prometheus, KEDA, the EPP | shared; this install may not have created them | `UNDEPLOY_SHARED=true` removes them too, for everything on the cluster |
| KEDA's connection to the scaler's TLS address, with the old client certificate | KEDA keeps it until its operator restarts. It matters only if you install the scaler in the same namespace again | nothing: the uninstall keeps the CA for it (next row) |
| Secret `scaling-manager-external-scaler-ca`, the scaler's CA, annotated `scaling-manager.llmd.ai/kept-for-keda` | kept when ScaledObjects used the TLS address (or could not be listed), or when KEDA's side stays (a controller-only uninstall). KEDA's operator still trusts it, so a reinstall in the same namespace signs its new certificates with it and KEDA keeps reaching the scaler with no restart. Without it the reinstall mints a new CA, KEDA refuses every certificate the new install serves, and nothing scales. So an uninstall and reinstall does not rotate the CA. The uninstall warns, and lists it under "Left in place". With `DELETE_NAMESPACES=true` the CA goes with the namespace: restart KEDA's operator before installing again | (cluster admin) to remove or rotate it, restart KEDA's operator first, `kubectl rollout restart deployment/keda-operator -n <KEDA namespace>`, then `kubectl delete secret scaling-manager-external-scaler-ca -n "$NS"`. An uninstall with `KEDA_RESTART=true` does both |
| the PrometheusRule `controller-manager-alerts` | the uninstall does not render the alerts component | `kubectl delete prometheusrule controller-manager-alerts -n "$NS"` |
| the dashboard ConfigMap `scaling-manager-operation-dashboard` | shared by every install on the cluster | (cluster admin, if it is in a shared monitoring namespace) `kubectl delete configmap scaling-manager-operation-dashboard -n <dashboard-namespace>` |
| cluster policy in the policy namespace (`scaling-manager-policy`, or the one a `scaling-manager.llmd.ai/policy-namespace` label names): the ConfigMap, Role `scaling-manager-policy-reader` and this install's RoleBinding `scaling-manager-policy-reader-<suffix>` | the ConfigMap is written by `make enable-physical-limiter`; the Role and RoleBinding by it and by `make setup-prereqs` (for a controller that manages its own namespace, when the policy namespace exists) | (cluster admin) see below |
| ClusterRoles and bindings from an install older than per-install suffixes | they may be bound by another install | (cluster admin) delete by hand once no install uses them |
| Role `scaling-manager-pod-writer` and RoleBinding `scaling-manager-pod-writer-<suffix>` the uninstall could not read or delete | it may not list RoleBindings across the cluster, or delete them there. It lists each one with its `kubectl delete` command, or says it could not look | (cluster admin) see [Leftover pod-write grants](#leftover-pod-write-grants) |
| Role `scaling-manager-pod-writer` in a namespace another controller also uses | that controller's binding still needs it | nothing; it goes with that controller |
| Role `scaling-manager-pod-writer` and RoleBinding `scaling-manager-pod-writer-<suffix>` everywhere, when the controller Deployment is still there | the delete failed, or its result could not be read. A running controller still needs the grant | remove the Deployment, then run the uninstall again |
| the replicas the DisaggregatedSet role writer last wrote (`DSET_ROLE_WRITER=true`) | they are the set's own spec; a model the writer parked stays at zero. The writer's grant itself is removed | remove the `scaling-manager.llmd.ai/role-writer` annotation and set each Static role's `replicas` back ([Turn it off](disaggregatedset.md#turn-it-off)) |
| utilization-share transfer marks on pods | written while the optimizer acted | [Transfer marks left on pods](troubleshooting.md#transfer-marks-left-on-pods-after-a-downgrade); set `shadow: true` and wait a cycle **before** uninstalling to avoid them |

### Leftover pod-write grants

List the pod-write bindings, and the controller namespace each one is for:

```bash
kubectl get rolebinding -A -l app.kubernetes.io/name=scaling-manager \
  -o 'custom-columns=NAMESPACE:.metadata.namespace,NAME:.metadata.name,ROLE:.roleRef.name,CONTROLLER:.subjects[0].namespace' \
  | grep -E '^NAMESPACE|scaling-manager-pod-writer'
```

For each row whose `CONTROLLER` is the namespace you uninstalled:

```bash
kubectl delete rolebinding <NAME> -n <NAMESPACE>
```

Then delete the Role in that namespace, once no other `scaling-manager-pod-writer-*`
binding is left there:

```bash
kubectl delete role scaling-manager-pod-writer -n <NAMESPACE>
```

### Adopted ScaledObjects

The uninstall lists them. To find them later:

```bash
kubectl get scaledobject -n <ns> \
  -o custom-columns=NAME:.metadata.name,ADDR:.spec.triggers[0].metadata.scalerAddress \
  | grep "scaling-manager-external-scaler.$NS"
```

Then, for each:

- **Another install serves the model**: `make scaledobjects-repoint` rewrites
  `scalerAddress` on objects that name a namespace where no scaler runs.
- **Going back to what scaled it before**: change its trigger, in GitOps if it
  is managed there.
- **No autoscaling any more**: delete it, then set the replica count you want.
  KEDA restores the original count only when the object has
  `advanced.restoreToOriginalReplicaCount: true`; otherwise the workload stays
  where it is, which for a parked model is zero.
  ```bash
  kubectl delete scaledobject <name> -n <ns>
  kubectl scale deployment <name> -n <ns> --replicas=1
  ```

### Policy namespace and limiter leftovers (cluster admin)

The per-install suffix is the first eight hex digits of the SHA-256 of the
controller's namespace (`llmsm-<namespace>` in the out-of-reach shape). The policy
namespace is the `policyNamespace` in the controller's `scaling-manager-controller-status`
ConfigMap, else `scaling-manager-policy`. The uninstall removes that ConfigMap, so read it
first; afterwards, the managed namespace's `scaling-manager.llmd.ai/policy-namespace` label
names it, if it is set:

```bash
POLICY_NS=$(kubectl get cm scaling-manager-controller-status -n "$NS" \
  -o jsonpath='{.data.policyNamespace}' 2>/dev/null)
POLICY_NS="${POLICY_NS:-scaling-manager-policy}"
SUFFIX=$(printf '%s' "$NS" | sha256sum | cut -c1-8)
kubectl delete rolebinding "scaling-manager-policy-reader-$SUFFIX" -n "$POLICY_NS"
kubectl get clusterrole,clusterrolebinding | grep -- "-$SUFFIX"   # anything the uninstall could not remove
```

Only when no scaling-manager install remains on the cluster:

```bash
make disable-limiter LLMSM_LIMITER_TYPE=all   # every limiter, from scaling-manager-policy and every policy ConfigMap a controller reads
kubectl delete namespace "$POLICY_NS"
```

`LLMSM_LIMITER_TYPE=all` removes every limiter, of either kind, and exits 0 also
where none is declared, so it is safe in an uninstall script.

With `LLMSM_LIMITER_TYPE=gpu-inventory` (the default) or `quota` it removes that
kind only and keeps the other. Run on a policy that holds only the other kind,
it removes nothing and exits non-zero, naming the kind that stays: `make` prints
`make: *** [Makefile:<line>: disable-limiter] Error 1` and itself exits
2.

`disable-limiter` leaves the read-only RBAC in place on purpose; the
namespace delete removes it. Like `enable-physical-limiter`, it needs `kubectl`,
`jq` and `yq`. Where no limiter is declared it changes nothing and prints
`No limiter declared in <ns>/scaling-manager-scaling-policy-config; nothing to remove.`,
then warns `Nothing removed`, and exits 0. A
failed edit stops with an error naming the step, and never leaves an emptied
ConfigMap.

If the uninstall ran as a namespace owner and reported Forbidden objects, a
cluster admin re-runs the same `make undeploy-scaling-manager` with the same variables.
