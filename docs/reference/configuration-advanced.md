# Advanced settings

Settings with a calibrated default. Leave each one at its default unless the
last column describes your case. Where each place is, and when a change applies:
[configuration reference](configuration.md#where-settings-live). The settings
most installs need are on that page.

## Controller

Manager ConfigMap keys can also be set as environment variables of the same
name on the controller Deployment. All of these need a restart.
`GLOBAL_OPT_INTERVAL`, the `PROMETHEUS_METRICS_CACHE_*` keys, the
`LEARNED_STATE_*` keys, `KEDA_HPA_REPAIR`, `DSET_ROLE_WRITER`, `LLMSM_POOL_SELECTED_SUPPLY` and `LLMSM_ANALYZER_SWITCHES` can also be set, under the same names, in the
[settings ConfigMap](configuration.md#the-settings-configmap), which wins.

| Name | Where set | Default | Change it when |
| --- | --- | --- | --- |
| `GLOBAL_OPT_INTERVAL` | Manager ConfigMap | `15s` (at least `1s`, else `15s`) | a very large fleet needs a slower decision cycle |
| `PROMETHEUS_TOKEN_PATH` | Environment | the controller's ServiceAccount token | your Prometheus wants another bearer token file |
| `PROMETHEUS_BEARER_TOKEN` | Environment | empty | avoid it: it puts a secret in plain configuration. Use a token file |
| `PROMETHEUS_ALLOW_HTTP`; setting `prometheusAllowHTTP` | Environment or settings | `false` | your Prometheus serves plain HTTP only. `PROMETHEUS_TOKEN_PATH` must then be unset: the controller sends no token over HTTP (`smt install --allow-http` does both). The token path has no setting; an environment variable beats `config.yaml`, and a setting beats both. An empty variable counts as unset, so `config.yaml` must not set a token either |
| `PROMETHEUS_CLIENT_CERT_PATH`, `PROMETHEUS_CLIENT_KEY_PATH` | Environment | empty | your Prometheus requires a client certificate |
| `PROMETHEUS_SERVER_NAME`; setting `prometheusServerName` | Environment or settings | empty | Prometheus' certificate names a different host than its URL |
| `PROMETHEUS_QUERY_NAMESPACE` | Environment | empty (no parameter) | your Prometheus endpoint is a tenancy endpoint (Thanos Querier's tenancy port, `prom-label-proxy`) that answers only queries naming one namespace. Every query then carries `namespace=<value>`, on the URL and in its POST form, and sees only that namespace's series: set it to the namespace the controller watches, and give its ServiceAccount `view` there |
| `PROMETHEUS_METRICS_CACHE_TTL`, `_CLEANUP_INTERVAL`, `_FETCH_INTERVAL` | Manager ConfigMap | `30s`, `1m`, `30s` | your scrape interval is longer than 30 s |
| `PROMETHEUS_METRICS_CACHE_FRESH_THRESHOLD`, `_STALE_THRESHOLD`, `_UNAVAILABLE_THRESHOLD` | Manager ConfigMap | `1m`, `2m`, `5m` | the same |
| `LLMSM_POOL_SELECTED_SUPPLY` | Environment or settings (same name), read at start | `true` | you need the counting from before v0.12.0: every replica of a variant counts as supply, and nothing is held, whether or not an InferencePool selects it. Off, a canary served outside the pool autoscales again ([what it does](../concepts/steady-state-engine.md#3-the-scaling-signal)) |
| `LLMSM_ANALYZER_SWITCHES` | Environment or settings (same name), read at start | empty | you run a passive controller to compare its figures with the capacity planner's, and need the planner's analyzer switches on ([below](#analyzer-switches)) |
| `LLMSM_STICKY_SCALE_DOWN` | Environment | `true` | you are comparing behaviour: off, a model idling near the boundary flips N and N-1 |
| `LLMSM_LIMITED_MODE` | Environment | `false` | the controller may not read Nodes |
| `SCALE_FROM_ZERO_ENGINE_MAX_CONCURRENCY` | Environment | `10` | many models wake from zero at once |
| `LEARNED_STATE_EPISODE_GAP`, `LEARNED_STATE_VARIANT_TIMEOUT`, `LEARNED_STATE_BUCKET_RETENTION` | Environment | `24h`, `24h`, `168h` | you test learned-state expiry in a short run ([details](install-options.md#advanced)) |
| `KEDA_HPA_REPAIR` | Installer variable; also read from the environment or settings | `false` | your KEDA is 2.19 or older and cannot be upgraded: the controller then repairs HPAs KEDA left on the CPU default. Set it through the installer, which also grants the HPA access ([details](keda.md#the-controller-repair-keda_hpa_repair)) |
| `DSET_ROLE_WRITER` | Installer variable; also read from the environment or settings | `false` | a DisaggregatedSet role cannot use a role scaler (Static mode, or LWS before v0.10.0): the controller then writes `spec.roles[].spec.replicas` of sets annotated `scaling-manager.llmd.ai/role-writer`. Set it through the install, which also grants `patch` on `disaggregatedsets`: `DSET_ROLE_WRITER=true make deploy-scaling-manager`, or `--dset-role-writer` on `smt admin-setup` and `smt install`. Set in settings alone, the writer has no grant and scales nothing ([details](disaggregatedset.md)) |
| `CONTROLLER_INSTANCE` | Environment | empty | several controllers share a cluster. Each then manages only ScaledObjects labelled `scaling-manager.llmd.ai/controller-instance=<value>`, labels its metrics with it, and cleans up only its own transfer marks |
| `POOL_GROUP` | Environment | `inference.networking.k8s.io` | your InferencePools use another API group |
| `--v`; installer `LLMSM_VERBOSITY` | Flag | `2` | debugging: `3` adds per-replica capacity lines, `4` is debug |
| `LOG_LEVEL`; installer `LLMSM_LOG_LEVEL` | Environment | `info` in the manifest, the level `--v=2` logs at | you want the level by name: `error`, `warn`, `info`, `debug` (`--v=4`) or `trace` (`--v=5`). `warn` and `error` are the same: only errors are logged. An explicit `--v` or `--zap-log-level` beats it; an unknown name is logged and ignored. A re-install without `LLMSM_LOG_LEVEL` puts back `info` |
| `--zap-log-level` and the other `--zap-*` flags | Flag | controller-runtime's | you need another log encoder |
| `--metrics-bind-address`, `--metrics-secure`, `--metrics-cert-path` and its name and key | Flag | `:8443` in the manifest, HTTPS, an in-memory certificate | your metrics scrape needs another port or certificate |
| `--health-probe-bind-address` | Flag | `:8081` | the port is taken |
| `--leader-elect`, `--leader-election-lease-duration`, `--leader-election-renew-deadline`, `--leader-election-retry-period`; env `LEADER_ELECTION_ID` | Flag | on in the manifest; `60s`, `50s`, `10s`; `72dd1cf1.llm-d.ai` | you run more than one replica and need faster failover ([high availability](install-options.md#high-availability)) |
| `--rest-client-timeout` | Flag | `60s` | a slow API server times out |
| `--external-scaler-bind-address` | Flag | `:9090` | the port is taken |
| `--external-scaler-client-san` | Flag | any identity the client CA signed | you want to accept only named KEDA identities |

### Analyzer switches

Some analyzer changes ship turned off in the controller until a live run
validates them, and the capacity planner runs with a different set of them.
`LLMSM_ANALYZER_SWITCHES` sets named switches in the controller at start, so
a passive controller can run with the planner's switches and its figures can
be compared with the planner's.

- **Value**: entries separated by commas or spaces. An entry is a switch name,
  which turns it on, or `name=true` or `name=false`, with no spaces around
  `=`: a space there refuses the whole list. For example
  `slo-v2-nl-line,slo-v2-kv-hold,saturation-itl-baseline-from-floor=false`.
  A switch no entry names keeps its default. Empty (the default) changes
  nothing.
- **Names**: any switch of the saturation or slo analyzer. The planner's set
  is `learnreplay.PlannerSwitches` in
  `internal/engines/analyzers/learnreplay/state.go`. The controller logs the
  switches it set at start, and lists every accepted name when it refuses one.
- **Refused entries**: an unknown name, a value other than `true` or `false`
  (lowercase),
  or a name listed both on and off. The controller logs each one as an error
  at start and counts them on `llmsm_config_rejected_entries`, under the
  settings ConfigMap's name (`scaling-manager-settings` unless
  `SETTINGS_CONFIG_MAP_NAME` changes it), whether the value came from that
  ConfigMap or from the environment. The other entries still apply. An entry
  is checked only at start: a bad entry added to the ConfigMap while the
  controller runs is refused at the next restart.
- **Check it**: `llmsm_config_info` carries the switches set in its
  `analyzer_switches` label, sorted, a switch set off as `name=false`.
- **Recordings**: a learner recording does not say which switches were set.
  The capacity planner replays it with its own switches, whatever the
  controller ran with.
- **Restart** the controller after a change. The switches are set once, when
  it starts.

#### Switches added in v0.14.0

Each switch new in this release, and where it is on. *Controller* is the
analyzer's constructor, what a released controller runs with while
`LLMSM_ANALYZER_SWITCHES` is empty. *Capacity planner* is
`learnreplay.PlannerSwitches`, what the planner replays a recording with;
*not listed* means the planner leaves it at the constructor's value. The
values were read from code, not typed: the constructors' `SwitchValues()`
and `PlannerSwitches()` at the release commit. One of them was on in the
controller by default at v0.14.0: `slo-class-table`. Four more are on in
the controller from v0.14.1, where they only change a figure the controller
publishes, not a replica count; the *Controller* column says so.

| Switch | Analyzer | Controller | Capacity planner | What it does on |
| --- | --- | --- | --- | --- |
| `decode-at-planner-fill` | saturation | off | on | A live decode replica is priced at the fill the planner prices decode at, not at k2, once it has gone `plannerRules.recentSaturation` without a saturation reading. k2 is still computed and stored. |
| `decode-fallback-line` | saturation | off | on | Where the decode line has no full fit (`NoLine`, `PinnedDefaultB`), the planner prices decode on a line through the floor read below the band with the slope of its readings, and gives every decode figure on it a calibrated band (flag `DecodeFallbackLine`). Provisional. The controller does not read it. |
| `decode-class-prior` | saturation | off | on | A cold start's decode, with no ITL line of its own and none to borrow, is priced from its first cycle on its model class's prior: a line through its latest readings with the slope over intercept its class holds (the decode engine's MoE class). The controller prices it at the band's safe end (mu divided by the prior's band factor), so the warm-up asks for more replicas, not fewer. It never prices a replica past the most sequences a replica of the variant ran in any one cycle, times the class's edge band (the narrowest of the class prior's band and the class's fallback band), the edge the planner's figures on the prior and the fallback line are held to. The planner uses the same prior where even the fallback line cannot price decode (flag `DecodeClassPrior`). Provisional. Stays off in the controller until its warm-up is fixed: a controller restarted just before a load step, with no snapshot, prices decode at the band's safe end and overshoots its need by more than half. |
| `decode-class-prior-stacked` | saturation | off | off | With `decode-class-prior`, the planner also uses the class prior where the decode window has enough readings but they sit at one fill (spread under 0.05), so the fallback line finds no slope. Such readings say nothing for or against a slope. Where no reading has a fill, the prior runs through the floor read below the band. The fallback words say the readings stack. Planner-only (flag `--decode-class-prior-stacked`). Unscored. |
| `prefill-law-short-gate` | saturation | off | off | The TTFT fallback's law is read from 10 timed minutes instead of 30, flagged `FallbackLawShort`, its band factor raised to the power sqrt(30 / minutes). Minutes of one prompt size are read too, as the line through the origin and their mean, flagged `FallbackSinglePrompt`: the capacity at that prompt is what they measured, and a is the pod's overhead alone, a lower bound. Without the switch they are read the same way at the 30-minute gate where the key has no earlier law, and priced as `SinglePromptBound` says. The service line and a from the engine's timing keep their 30-minute gate. Planner-only (flag `--prefill-law-short-gate`). Unscored. |
| `decode-fallback-band-class` | saturation | off | on | A figure on the decode fallback line carries the band calibrated for its decode engine's MoE class, else the pooled one, marked wide where the class had fewer than 5 recording clusters. Off, it carries the single band. The controller does not read it. |
| `floor-trust-on-shrinking-queue` | saturation | off | on | While a role's queue shrinks, its arrival rate is trusted in full, so the floor does not lag a drop. |
| `itl-aggregated-prefill-share` | saturation | off | off | Takes an aggregated pod's prefill share out of the running-sequence ITL line. Does nothing without `itl-sequence-axis`. |
| `itl-band-conformal` | saturation | off | on | The planner widens a TPOT's ITL band by the quantile of held-out error calibrated for the decode engine's MoE class (held-out coverage 0.79 on `moe-ep`, 0.80 on `unknown`, against 0.80). The controller prices no ITL band from it. |
| `itl-band-intercept` | saturation | off | on | The planner's bootstrap bands include the error of a pinned ITL line's intercept. The controller prices no band from it. |
| `itl-line-row-weighted` | saturation | off | off | Weights each reading of the ITL line by its replica's token rate. Failed its check; leave it off. |
| `itl-sequence-axis` | saturation | off | off | Fits the decode ITL line by running sequences where the KV fill cannot carry it. Missed its check; leave it off. |
| `queue-drain-fluid-after-start` | saturation | off | on | Prices a queue's drain from when the ordered capacity lands, not from the order. |
| `rolewise-scale-down` | saturation | off | on | While one P/D role grows, a role that asked for no replica sheds part of its spare in the same cycle (`plannerRules.shedFraction`). The optimizer reads it, so a learner replay cannot validate it. |
| `saturation-itl-floor-caps-learned-b` | saturation | off | not listed (off) | Drops a learned ITL intercept above the floor read this cycle. Needs `saturation-itl-baseline-from-floor`. Failed its check; leave it off. |
| `share-split-capped-backlog` | saturation | off | not listed (off) | The utilization share splits a short budget with each engine queue capped. The planner runs no share split. |
| `start-keeps-admitted-starts` | saturation | off | on | Keeps a role's recent replica starts, so the day plan's lead reads their 90th percentile. |
| `step-budget-prompt-reading` | saturation | off | on | The step-budget class also reads prompts longer than the budget. Reported only. |
| `slo-class-table` | slo | **on** | on | The v2 latency models are chosen by the planner's per-class table. On in the controller after its controller check passed (10 figures, no count moved). |
| `slo-latency-estimates` | slo | off | on | Publishes the calibrated band `llmsm_slo_predicted_band_seconds` beside the v2 figures. |
| `slo-online-latency` | slo | off | on | The online learner publishes a TTFT and a TPOT every cycle (`learner="online"`). |
| `slo-tpot-below-band` | slo | **on** (v0.14.1; reports only) | on | The TPOT mean below the ITL band is read the way the planner reads it. |
| `slo-v2-coordinator-parts` | slo | off | off | Fits each step of the TTFT behind an llm-d coordinator as its own part of the v2nl-line recipe. Needs `slo-v2-nl-line`. Not validated. |
| `slo-v2-empty-gate-abstains` | slo | **on** (v0.14.1; reports only) | on | A v2 fit whose held-out folds scored no step does not pass its gate. |
| `slo-v2-fit-p90-closure` | slo | off | off | Closes the v2 fit window's own p90 gap and floors its constant. Not validated. |
| `slo-v2-held-out-fold-spread` | slo | **on** (v0.14.1; reports only) | on | The v2 held-out folds are priced at a spread fitted inside each fold. |
| `slo-v2-kv-hold` | slo | off | on | A mode of the v2nl-line TTFT recipe. Needs `slo-v2-nl-line`. |
| `slo-v2-kv-wait-mean` | slo | off | off | Fits the v2 KV-deferral wait to the engines' measured queue-time mean. Not validated. |
| `slo-v2-measured-shape` | slo | off | off | Draws the v2 non-queue shape from its measured parts. Not validated. |
| `slo-v2-nl-line` | slo | off | on | Fits the planner's v2nl-line TTFT recipe. |
| `slo-v2-per-request-slope` | slo | off | off | Moves each request's v2 non-queue part with its own prompt. Not validated. |
| `slo-v2-remainder-spread` | slo | off | on | A mode of the v2nl-line TTFT recipe. Needs `slo-v2-nl-line`. |
| `slo-v2-slowest-pod` | slo | off | off | Reads the v2 TTFT p90 and p95 at the slowest pod. Not validated. |
| `slo-v2-structural` | slo | off | off | Prices the v2 TTFT from its structural parts. Not validated. |
| `slo-v2-structural-level` | slo | off | off | Moves the v2 TTFT's mean onto the structural level. The planner's backtests turn it on by default; its fleet pricing and the replay do not. |
| `slo-v2-window-evidence` | slo | off | not listed (off) | Keeps each model's v2 window in a ConfigMap across a restart, with `LEARNED_STATE_SNAPSHOT` on. No planner side. |
| `spec-accepted-at-most-k` | slo | **on** (v0.14.1; reports only) | on | Withholds speculative-decoding rows whose accepted drafts per step read above `num_speculative_tokens`. |

#### Switches added in v0.14.1

The columns mean what they do in the v0.14.0 table above: *Controller* is
the analyzer's constructor and *Capacity planner* is
`learnreplay.PlannerSwitches`, read from code at the release commit. On in
the controller by default: `k2-derived-window-median`, `cap-at-memory` and
the two step-budget switches, which move counts, and the fixes at the end of
the table, which only change figures. *Provisional* means on by default on its
pre-registered evidence, and turned back off if a held-out day shows it
worse. The shared knee's other switches are off in both until a scored check
backs them.

| Switch | Analyzer | Controller | Capacity planner | What it does on |
| --- | --- | --- | --- | --- |
| `k2-derived-window-median` | saturation | **on (provisional)** | off | Prices every replica of a variant alike: its derived k2 (P3) is the lower of two medians of the variant's readings (all its replicas pooled, the cycles before this one), over the last 10 minutes and over the last minute, outliers past 3 scaled MADs dropped. A reading under every one of the last minute's, and past their outlier guard, is a fall and is priced at once: for a minute each replica is priced at most at its own reading; a fall into readings the variant already held is priced about three cycles later; a rise reaches the price after about half the window. Through v0.14.1 each replica was priced at the lower of its own reading and the median, and a variant with about half its replicas reading low flipped price whenever one more crossed over. The median alone, replayed as shipped over five production P/D days, moved no fold the wrong way and cut decode's ask reversals by 33%; the lower-of rule keeps that damping on rises only. Listed off in the planner: with the planner's recipe it missed the reversal bar. Turn it off with `k2-derived-window-median=false`. |
| `decode-fill-mean-kv` | saturation | off | off | Charges decode its mean KV where the planner's fill prices it. Failed its check; leave it off. |
| `decode-demand-at-running` | saturation | off | off | Charges a decode replica its running sequences at their mean context (prompt plus half the output), where that is less than its busiest rank's one-minute peak scaled by its ranks. On a data-parallel decode fleet running two sequences a rank, the busiest rank holds far more than its share, and the peak charged a replica three times what its sequences hold. Replayed on a recorded hour of a P/D fleet at a 11 ms TPOT target, it moved decode from 5 to 19 replicas (11 running) to 1 to 4, under the planner's 4 to 5: where the variant has no ITL line, nothing bounds the count at the TPOT target, and the peak's excess had stood in for that bound. Leave it off. |
| `itl-line-mean-fill-se-gate` | saturation | off | on | Reads a decode group whose engines step in lockstep (a MoE engine over data-parallel ranks) as one reading at its minute-mean fill, and a group of independent engines (a dense model) engine by engine; takes the full line when the slope's standard error is under 5% of it (not when the fill spreads 0.30), from 30 minutes of readings, with the band's floor at 0.05 where the policy states none. Moves every decode line. Provisional. With it on, the self-check on the Qwen3-32B staircase's warm-up reads inconsistent on TTFT (3 of 7 steps within 20%). The controller does not read it yet (issue #169). |
| `slo-ttft-fallback-band` | slo | off | on | Where the TTFT model refuses for want of V_P (`NoPrefillCapacity`, the served peak of Pods that never queued for compute included) or of a (`NoFixedLatency`), or past a knee priced from a lower bound of V_P (`PastLowerBoundKnee`), prices the TTFT anyway with V_P and a from the prefill engines' own request timing, flagged `TTFTFallback` and the refusal it stands in for, with a band of 1.57x either way; a rate is sized on the band's upper side. Provisional: the band was calibrated on one P/D fleet, where the figure read low and held-out days fell short. In the controller it also needs `prefill-a-engine-timing`. Provisional; reads low (0.71-0.80 of measured on DEV); the band under-covers. Where `slo-ttft-prefill-v3` prices, v3 answers and the fallback does not stand in. A rate whose band's upper side meets no rate, but whose figure meets the target, is answered at that figure, flagged `FallbackSafeSideUnmet`, with a band from 0 to it. The law's pod overhead is counted once. A law whose free intercept is below 0 is held at 0, flagged `FallbackInterceptClamped`; a law that refused is named in `-o json` (`fallbackLaw`). |
| `slo-ttft-fallback-below-floor` | slo | off | off | With `slo-ttft-fallback-band`, the fallback also stands in for `TargetBelowFloor` where V_P is a lower bound (a peak under a queue, the served peak): a lower bound of V_P prices the floor high, so that floor is no measurement. Flagged `FallbackForTargetBelowFloor`. Planner flag `--ttft-fallback-below-floor`. Unscored. |
| `slo-always-answer` | slo | off | off | A rate the model refuses is answered at its band's safe edge, so a sizer asks for more replicas, never fewer: 0 where the target is below the floor at that count (flag `SLOBelowFloor`, band up to the role's at-least rate), else the role's at-least rate (its knee from V_P or the served peak, or the prefill answer for the fleet) over 1.57, its band down to that over 1.57 again (flag `AtLeastFromKnee`), else 0 (flag `NothingKnown`). A latency the model refuses at a rate is answered above the latency it prices at a lower rate, times 1.57 (flag `LatencyAtLeast`), or, past capacity or with nothing known, at 10^6 s (flag `LatencyUnbounded`), which misses every target. A size, a day-plan bucket or the report's needed fleet with no count within the bound meeting the targets answers the largest count searched (flag `SLOUnmetAtMax`; the need is above it). Every such answer carries `AnsweredRefusal` and the refusal's reason as `Refused<Reason>`. An input error and a percentile of the token gap still refuse. In the controller it answers the slo analyzer's TTFT asks (with `slo-ttft-sizes-prefill` or `slo-online-latency` on) where no count meets the target, at the largest count searched; the composite takes the larger of that and saturation's need, so it never asks fewer replicas. Planner flag `--always-answer` (also on `serve`, `day-plan` and `backtest`). Off: on held-out days it under-provisioned more often than without it. |
| `slo-v2-share-load-curve` | slo | off | on | v2 reads the busiest prefill rank's share over the mean against the load per rank on its fit window, and prices the share profile at the load asked, held inside the loads the window read. Provisional: it passed a pre-registered cross-validation on production recordings of one P/D fleet at one pod count. The planner's `backtest --rank-mixture-share-load-curve=false` turns it off there. The controller does not read it yet (issue #169). |
| `cap-at-memory` | saturation | **on** | on | Caps a replica's saturated completion rate at the rate where a pod's memory (the engine's, or a request-path pod's) reaches its limit less 5%, fitted from the working set against the pod's request rate. Stated and exact: past the limit the pod is killed. Needs cAdvisor and kube-state-metrics; without them nothing moves. |
| `cap-at-cpu` | saturation | off | off | Caps the same rate where a pod's CPU reaches the onset of throttling. Off in both: the CPU row reports, and a row that shows an onset is flagged `OnsetUnvalidated`, because the onset detector read a CPU onset that was not there on the lab curves. `bound_by="cpu"` still names it. |
| `cap-at-kv-transfer` | saturation | off | off | Caps the same rate at the KV transfer row's knee, with `planner-kv-transfer`. Off in both: the onset detector missed the transfer's saturation on the lab curves, so no cap rests on it yet. |
| `planner-kv-at-saturation` | saturation | off | off | Holds the planner's decode knee to the KV a replica held where a queue stood (the controller's measured k2, which the controller already floors on). Off in the planner too until a scored check: it moves planner decode counts on any fleet that has saturated before. |
| `planner-kv-transfer` | saturation | off | off | Learns each variant's KV transfer (bytes a token, the link's onset, and a capacity that only rises) where its arguments name a connector or an offload, and reads it as a resource row. Off in both until a scored check; lab networks differ from production ones. |
| `planner-kv-tier` | slo | off | off | Lowers the prefill knee by the CPU KV tier's hit at the rate priced, where the tier's hit was read falling with its store rate; a lower bound elsewhere. Off in both: its scored check could not run (the lab pair was aggregated and exported no residency histograms). |
| `mu-at-step-budget`, `slo-cap-at-step-budget` | saturation, slo | **on** (was off) | **on** (was off) | Holds the derived mu and the slo batch to the batch the step budget runs: budget / ((1 + k) + d + P (1 + a) / O), with k the drafts a step, d 1 for a draft model, P the computed prompt and O the output a request, and a the accepted drafts a step the engine reads live (an unread acceptance reads 0, the higher cap). On a lab staircase it read three budgeted arms within 2%, and a held-out arm, predicted before its data, at +2.9% (43.6 running against 42.4); ceil(budget / (1 + k)) read 17% to 50% high. Moves nothing on an engine whose budget holds its batch cap. |
| `slo-ttft-stream-split` | slo | off | on | Requests sent with no stream leave the TTFT, which is the streamed requests' alone, and their end-to-end time is priced beside it (`TTFT.NonStreamed`) from the non-streamed share and output length, read off the EPPs' `streaming="false"` TTFT series, else a coordinator's client TTFT. Judged only against an end-to-end target (`--e2e`, `slo.e2e`). Sizing on that target stays off: its score failed. On a fleet with no non-streamed series the streamed TTFT is unchanged (byte-identical on 10 of 10 fold outputs). |
| `slo-ttft-prefill-queue-tail` | slo | off | off | Prices the prefill side from the measured prompt sizes, the long prompts' slots and the slot wait as a mixture. Failed three pre-registered scores; leave it off. It no longer gates the router's rest (`RouterRestLearned`), which is learned with the switch on or off. |
| `kv-resident-own-context` | saturation | off | on | On a speculating decode (`num_speculative_tokens` > 0), the planner scales the resident KV reading by its own rows' context, not the window's: a factor read across shapes no engine holds is not priced into every step. Held-out check passed. The controller prices each cycle's reading on its own rows and does nothing with it. |
| `step-budget-decode-reading` | saturation | off | on | The planner's step-budget class reads a decode pool by the tokens its steps scheduled (requests a step times 1 + k, plus the computed prompt), so a decode pool no longer reads unknown. Report only; the controller does not read it. |
| `slo-ttft-prefill-v3` | slo | off | off | The prefill side's v3 parts: a request's whole prompt prices its front and the rest's prompt-linear steps together, the decode pod's TTFT is priced in its measured shape, and the engine queue is one law on the occupancy (without the front) and the load path's busy share. Needs `slo-ttft-prefill-queue-tail`; the planner's `--prefill-v3` turns it on there. Opt-in: it failed its DEV score once its prefill-time input was present. |
| `slo-ttft-chunked-tail-ps` | slo | off | off | Prices the prompts past the prefill step budget as processor sharing and the body as first come. Failed its score; leave it off. |
| `slo-v2-agg-chunked` | slo | off | off | Fits the aggregated TTFT in its chunked-prefill step form. Failed its score; an aggregated TTFT is reported unsupported instead. |
| `saturation-decode-owes-router-backlog` | saturation | off | not listed (off) | On a P/D fleet, charges decode its share of the router queue at the rate prefill hands it on. Not validated; off until a P/D run checks it. |
| `slo-ttft-hop-unqueued` | slo | **on** (v0.14.1; reports only) (was off) | on | The router hop counts only from windows whose prefill pods held no queue, so queue time is not read as hop. |
| `prefill-a-low-load-per-rank`, `prefill-a-low-load-by-rate`, `prefill-a-median-overhead` | saturation | **on** (v0.14.1; reports only) (was off) | on | The fixed latency `a` of the prefill TTFT: the low-load test per engine rank, by the cluster's service time rather than the minute's own, and the median overhead rather than the least. Each fixes an estimator bias. `a` feeds only the TTFT, which the controller publishes. |

#### Switches added after v0.14.1

`slo-tpot-analytic-tail` is on in the controller after v0.14.1. To turn it
off, set `slo-tpot-analytic-tail=false` in `LLMSM_ANALYZER_SWITCHES`.
`slo-sizes` is on in the controller and the planner: a model whose policy
lists the slo analyzer is now sized on its SLO targets too. To keep the slo
analyzer observing only, set `slo-sizes=false`.
`decode-at-planner-fill` and `decode-class-prior` stay off in the
controller: the controller does not scale down the replicas it starts
with, so a count that overshoots at a start is never taken back.

| Switch | Analyzer | Controller | Capacity planner | What it does on |
| --- | --- | --- | --- | --- |
| `slo-tpot-analytic-tail` | saturation and slo (one entry sets both) | **on** | on in the replay; the CLI's `--tpot-analytic-tail` is off by default | A TPOT objective stated at a percentile (`slo.tpot.percentile`) is sized at the mean TPOT that meets it on the decode's analytic tail: R_q from the line, the fill, and on a speculating engine k and the measured acceptance, with a calibrated margin (0.044 at p90, 0.0535 at p95). The saturation analyzer's k2 bound at the objective and the planner's fill read that mean. The planner's TPOT at a load (`replicas-to-slo`) reads the same tail without the margin, so a replica answer is the root of that forecast. Off, a percentile objective is sized as a mean of its target, which is lenient. With `--tpot-analytic-tail` the planner prices a TPOT percentile on the same tail (flag `AnalyticTPOTTail`), so it answers where no TPOT histogram was recorded. |
| `slo-sizes` | slo | **on** | on | The slo analyzer sizes the model beside saturation, where the model's policy lists it under `analyzers:` with SLO targets. The composite takes the larger need for each variant, so it never asks fewer replicas than saturation: a decode variant at its TPOT target (its token rate at the target per replica), a prefill variant at the least pod count the TTFT model prices under the target (as `slo-ttft-sizes-prefill`). `sizedBy` and `llmsm_composite_contributor` then name `slo` where it set the count. It only raises a count another listed analyzer reads that cycle: where none has a reading, the model holds as before, and the slo analyzer never sizes it alone. A variant it cannot price is sized by saturation alone, and so is a prefill variant whose target no count up to 4 times its ready pods meets: a tighter target is therefore not always more replicas. Off, the analyzer only observes, as before. |
| `k2-derived-median-alone` | saturation | off | not listed (off) | With `k2-derived-window-median`, prices the derived k2 at the window's median alone, so a minute of low readings no longer lowers the price at once. On a P/D hour at steady load it cut decode's suggestion reversals from 18.9 to 13.2 an hour. A real fall in capacity reaches the price about five minutes later. Not validated; leave it off. |

Experimental, for shadow runs: run the controller with `passive: "true"` until
the switches have been validated. A switch can change the replica counts the
controller suggests, and an active controller writes them; the controller
logs a warning when switches are set and it is not passive by default.

### Warm-pool flags

Fleet defaults. A pool's trigger keys of the same name override them per pool.

| Name | Default | Change it when |
| --- | --- | --- |
| `--warm-pool-sleep-min-size` | `1` | the pool should keep more free Pods in reserve |
| `--warm-pool-max-hold`, `--warm-pool-min-hold` | `2m`, `0` | your replicas take longer than two minutes to start |
| `--warm-pool-memory-bytes` | `0`: the container's limit | the pool Pod's host memory budget differs from its limit |
| `--warm-pool-gpu-memory-utilization` | `0.90` | the warm copies must leave more GPU memory free |
| `--warm-pool-preload-top` | `2` | more of the busiest models should be preloaded |

## Scaling policy

Live. Any entry unless it says `default`.

| Name | Default | Change it when |
| --- | --- | --- |
| `kvCacheThreshold` | `0.80` | your engine's usable KV share differs; it compounds with `scaleUpThreshold` |
| `queueLengthThreshold` | `5` | your models queue more or less before they are saturated |
| `analyzers[].score`, `analyzers[].scaleUpThreshold`, `analyzers[].scaleDownBoundary`, `analyzers[].parameters` | score `1.0`; thresholds from the entry | one analyzer needs its own band ([analyzers](scaling-policy.md#configuring-analyzers)) |
| `analyzerDefinitions` (`default`) | none | you want an analyzer from your own PromQL ([external analyzers](scaling-policy.md#external-analyzers-analyzerdefinitions)) |
| `slo.flowControl` | unset: inferred from the router's flow-control series | a scrape gap makes the gate look off; declare `enabled` or `disabled` |
| `disableShapeChangeHold` | `false` | a shape-change hold is never wanted for this model |
| `enableLearnedStateReuse` | `false` | similar variants should share a latency line and capacity ([details](scaling-policy.md#enablelearnedstatereuse)) |
| `disableK2Borrow` | `false` | a variant must not borrow a sibling's measured capacity ([details](scaling-policy.md#disablek2borrow)) |
| `enablePrefillThroughputBound` | `false` | prefill should be priced on a lower bound ([details](scaling-policy.md#enableprefillthroughputbound)) |
| `enableBatchCapLearning` | `false` | the engine's batch cap cannot be read and you want it learned |
| `enableRescale` (`default`) | `false` | models should be rescaled by `priority` under contention |
| `analyzerTuning.*` (26 keys) | calibrated | a measurement says a learner's gate is wrong for your fleet ([advanced tuning](scaling-policy.md#advanced-tuning-analyzertuning-and-loadimbalance)) |
| `loadImbalance.*` | `idleKvUsage 0.30`, the rest `2m` | the same |

### Limiter: Kueue

On the quota entry's `kueue:` block ([timings](install-options.md#kueue-borrowing-timings)).

| Name | Default | Change it when |
| --- | --- | --- |
| `resources` | every vendor GPU resource | some GPU resources should not count |
| `refreshInterval` | `30s` | Kueue quotas change often |
| `placementTimeout`, `borrowCooldown`, `lenderDebounce` | `5m`, `10m`, `60s` | borrowed replicas take longer to place, or lenders wait too often |
| `borrowNamespaces` | all | you pilot borrowing on a few namespaces |
| `assumeTestedVersion` | `false` | Kueue's version cannot be read from its image tag |
| `releaseToNonReclaimingLenders` | `false`, experimental | lenders Kueue does not reclaim for should lend too |

### Utilization share

Under `optimizer.utilizationShare` on the `default` entry ([optimizer](scaling-policy.md#optimizer-cluster-default-only-live)).

| Name | Default | Change it when |
| --- | --- | --- |
| `tolerance` | `0.15` | small imbalances should, or should not, move GPUs |
| `weightClasses` | `best-effort` 0.5, `standard` 1, `important` 2, `critical` 4 | you want other classes or weights |
| `stabilization.consecutiveCyclesBeforeMove` | `2` | moves should wait longer for confirmation |
| `stabilization.waitBeforeReverseMove`, `stabilization.flappingWindow` | `auto` | load reverses on a known period |
| `stabilization.swingReversals` | `3` (2 to 20) | the same |
| `stabilization.returnSpareWhenLoadAtMost` | `0.6` | spare should be returned sooner or later |
| `stabilization.skipWaitsWhen.enabled`, `.receiverLoadAtLeast`, `.donorLoadAtMost` | `true`, `0.9`, `0.6` | a hard imbalance should, or should not, skip the waits |

## Trigger

| Name | Default | Change it when |
| --- | --- | --- |
| `warmPoolSleepMinSize`, `warmPoolMaxHold`, `warmPoolMinHold` | the flags' defaults | one pool needs its own reserve or lend times |
| `warmPoolPreloadTop`, `warmPoolGPUMemoryUtilization` | the flags' defaults | the same |
| `warmPoolSwitchSpareThreshold`, `warmPoolMinSwitchInterval` | `0`, `10m` | a retained pool switches models too often |

## Labels and annotations

| Name | On | Change it when |
| --- | --- | --- |
| `scaling-manager.llmd.ai/exclude=true` (annotation) | Namespace | the controller should ignore this namespace's local scaling-policy ConfigMap |
| `scaling-manager.llmd.ai/controller-instance` (label) | ScaledObject | several controllers share a cluster (with `CONTROLLER_INSTANCE`) |

## Installer

Every installer variable, including KEDA, Prometheus stack, image, TLS
provider, NetworkPolicy, HPA behaviour on generated ScaledObjects and workload
preparation: [installer options](install-options.md).
