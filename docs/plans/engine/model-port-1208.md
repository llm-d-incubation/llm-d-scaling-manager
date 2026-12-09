# Model port for the closed-loop run (CL1)

Agent plan and running handoff. Started 2026-12-08. Branch `feat/model-port-cl1`, cut from
`llm-d-scaling-manager` main `c2387b44` (v0.14.1 docs pin). No push, no PR.

The research model's stable components are ported into the shared model package
(`internal/signals/whatif`) and the engine-argument parser (`internal/signals/capacity`), so the
controller and the capacity planner read the same code. No new package. Every component has a Go
parity test against golden values the Python reference produced on fixed, synthetic inputs
(`internal/signals/whatif/testdata/model_port_golden.json`, generator
`hack/model-port/golden.py`).

## 1. Component map

| # | Research component (reference) | Go home (existing entity) | Kind |
|---|---|---|---|
| 1 | Gate hold with KV-pull contention, P20d (`p20/p20_hold.py` `r6p_Z`; MODEL-SPEC G2-G3, D1) | `whatif.GateRow.Hold`, `whatif.GateOnset` in `gate_hold.go`; KVB from `capacity.ModelConfig.KVBytesPerToken` (exists, covers MLA); `tau`, `R`, `C` from the transfer row `whatif.KVTransfer` | bug fix (spec says "no switch") |
| 2 | Steady decode tail C26 / C30 with C31's replica-sized margin (`dt31/mod/jf_c31.py` `r8_ratio`, `c30_t1`, `c30_floor`) | `whatif.AnalyticTail`, consulted by `TPOTRatio.At` in `decode_tail.go`, so the existing `Decode.fillForTPOT` search solves `T = SLO / (R_q exp(m_q))` | model change: switch `slo-tpot-analytic-tail` |
| 3 | Never refuse past the ladder (C28) and the answer contract (MODEL-SPEC C1-C2) | `whatif.ContractAnswer`, `whatif.Contract` in `answer_contract.go`; existing flags (`ExtrapolatedFill`, `SLOUnmetAtMax`, `DecodeClassPrior`, `AssumedTPOTRatio`, ...) map onto the four contract flags (`ContractFlagOf`) | answer shape |
| 4 | C29 measured in-flight state (`dt26/c29/c29.py` `admitted`, `r_model`, `surv_law`) | `SLOPolicy.TPOTPercentile`, `slo.tpot.percentile` accepted | the TPOT objective had no percentile; reused the TTFT one's `SLOObjective.Percentile` field |
| switch `slo-tpot-analytic-tail` (saturation + slo, one name) | model change: gated per the repo rule |
| `PROMETHEUS_QUERY_NAMESPACE`, `namespaceRoundTripper` | no setting scoped queries to a tenancy endpoint |
| `VariantState.SpecAccepted`, planner `--tpot-analytic-tail` | the replay state did not keep the measured acceptance |
| `whatif.InflightState`, `whatif.InflightTail`, `whatif.SurvivorLaw` in `decode_inflight.go`; inputs already collected: `domain.ReplicaMetrics.RunningRequests`, `.TokensInUse`, `.OutputTokensBuckets` | model change (next-cycle forecast only) |
| 5 | Speculative decode (MTP k) tail, R8-T (`dtt/mod/jf_f3f_spec.py` `_r8_accept_components`, `r8_ratio`) | same `AnalyticTail` with `SpecTokens` (k, from `EngineParams.SpeculativeConfig`, existing) and `Accepted` (from `slo` `spec_accepted.go`, existing) | model change, same switch |
| 6 | Chunked-prefill config (issue #672): `B`, `L`, `K`, TP, DP from the engine args | `capacity.EngineParams` in `deployment_parser.go`: new `LongPrefillTokenThreshold`, `MaxNumPartialPrefills`; `EngineParams.PrefillChunking()` gives `B`, `L`, `K`, `m = min(K, ceil(B/L))` and the regime | bug fix (the parser dropped the flags) |

**Not ported (still moving): extension points only.**

- Prefill sojourn `mbar(lam)` (P1-P4, P20b/e/f packing, the lockstep pod P5): `GateOnset` takes it as a
  function argument, so P20e/P20f plug in without touching the gate.
- L1 (learning hierarchy): `AnalyticTail` takes the step-law constants (`A`, `B` of the ITL line) as
  inputs; the margin `m_q` is a field, so a learned margin replaces the constant.

## 2. Parity tests

The fixture's generator (`release-tools/sweep1127/review-1209/goport/golden.py`, outside the repo: it reads the
research modules) pulls each reference function out by AST, unchanged, and runs it on synthetic inputs. No recording,
client or cluster data.

| Component | Test (`internal/signals/whatif/model_port_test.go`) | Cases | Tolerance | Result |
|---|---|---|---|---|
| constants, quadrature | `TestModelPortConstantsMatchReference` | v0, seta, decay, C31 margins, 96 nodes | exact | pass |
| R_q, steady and speculative (2, 5) | `TestTailRatioParity` | 34 | 1e-9 rel | pass |
| T1, C30/C31 fixed point (2) | `TestAnalyticTailMeanForParity` | 12 | 1e-6 rel | 11 match; 1 is a reference defect (below) |
| fill search with the analytic ratio | same test | 12 | 1e-9 vs `MeanFor` | pass |
| hold `Z` (1) | `TestGateHoldParity` | 8 (contention, link load >= 1, C unidentified, C < R, KVB default, no rate) | 1e-12 rel | pass |
| onset `X*` (1) | `TestGateOnsetParity` | 5 | 1e-12 rel | pass |
| C29 admitted rate and R_90 / R_95 (4) | `TestInflightTailParity` | 4 (5-260 requests, with and without survivors, seq cap) | 1e-12 / 1e-9 rel | pass |
| survivor law (4) | `TestSurvivorLawParity` | 2 + empty | 1e-12 rel | pass |
| contract (3) | `TestContractParity`, `TestContractPrecedenceAndTriggers` | 5 + 2 | exact | pass (from the spec text: no reference module exists) |
| chunked prefill (6) | `internal/signals/capacity/prefill_chunking_test.go` | 5 + 1 | exact | pending run |

Whole `internal/signals/whatif` package with the port: 855 passed, 0 failed, 0 skipped (WSL, GOMAXPROCS 4).

**Reference defect found (C30 `c30_t1`).** The fixed-point iteration `T = SLO / (R_q(T) e^m)` can cycle between two
values near the floor (fewer than one running sequence, where `max(Nbar, 1)` bends R_q) and stop after 40 rounds on a
mean whose percentile misses the SLO: case 6 (a 0.014, s 6e-5, p95, SLO 15 ms) alternates 13.981 / 14.056 ms and
returns 14.056 ms, whose p95 is 15.08 ms. The Go `MeanFor` and the fill search take the root (14.024 ms, p95 exactly
15 ms). This is the safe side and only moves answers whose SLO sits at the floor. To be reported to the decode owner.

## 3. CL1 deployment (investigation; nothing deployed)

The CL1 kit owner's needs are in `release-tools/sweep1127/review-1209/gpuplan/cl1-needs.md`. The answers below are
also in `gpuplan/cl1-answers.md`, which the kit owner reads.

### CL1 needs

- Digest-pinned image, not on docker.io.
- Namespace-only objects (ServiceAccount, Role, RoleBinding, ConfigMap, Deployment, Service). No CRDs, no Node
  reads; the accelerator comes from config. One manifest with the literal `CL1_NAMESPACE`.
- Scale only Deployments labelled `cl1.lab/elastic=true` (decode 0..2, prefill 0..1), while counting all pool pods
  (kit, elastic, degraded) as capacity. Direct `spec.replicas` patch, no HPA or KEDA.
- Metrics source: the Thanos tenancy port (9092, `namespace=`) with the pod's own token, or a direct scrape.
- The fit loaded from a ConfigMap that can be hashed; SLOs TPOT p95 30 ms, TTFT p95 2 s.
- One decision-log line per cycle.
- Due by Dec 11 12:00Z (CL1's latest start Dec 11 20:00Z).

### Answers

| # | Need | Answer |
|---|---|---|
| 1 | Image | **Yes.** `IMG` defaults to ghcr.io; the builder base is quay.io and the runtime is gcr.io distroless pinned by digest. No docker.io. The digest is given once the image is built from this branch. |
| 2 | Namespace-only | **Config, plus a render script.** `config/overlays/namespace-scoped/*` exists but still carries cluster-scoped RBAC (TokenReviews for metrics auth, `node-reader`, `kueue-reader`, `policy-namespace-reader`). The CL1 render drops those and adds `components/unauthenticated-metrics`. |
| 3 | Scope, Nodes, accelerator | **Config.** `--watch-namespace` (or `WATCH_NAMESPACE`). Leader election is off unless `--leader-elect`. Nodes are read only with a physical GPU-inventory limiter. The accelerator comes from the workload's `nodeSelector` / affinity (`nvidia.com/gpu.product`). There is no config key for it (removed on purpose); a key is a change of about half a day, needed only if the kit pods do not name the GPU product. |
| 4 | Label-selected scaling | **Conflicts with the design.** The controller is a KEDA external scaler: it manages exactly the workloads that have a ScaledObject pointing at it, with min/max from that ScaledObject. It never patches `spec.replicas` (except DisaggregatedSets). Least change: **option 1**, two ScaledObjects on the elastic Deployments (no code; needs KEDA on the cluster and `ScaledObject` allowed by CL1). **Option 2**: a direct Deployment writer behind a settings key and a label selector, modelled on the DisaggregatedSet writer: about 1 day, plus an envtest and a kind e2e. Whether non-managed pool pods count as capacity (`LLMSM_POOL_SELECTED_SUPPLY`) is open: to check on kind. |
| 5 | Metrics | **Small change.** Prometheus only (`PROMETHEUS_BASE_URL`, SA token via `PROMETHEUS_TOKEN_PATH`, HTTPS only). No direct scrape. No `namespace=` parameter today; a settings key that adds it to every query is about 2 h. RBAC: RoleBinding to `view`. |
| 6 | Fit from config | **Open.** The ported parts are closed forms with registered constants in the image, and their switches are set in the settings ConfigMap (`LLMSM_ANALYZER_SWITCHES`), so the hash covers them. The ITL line they read is learned online; there is no load-from-ConfigMap path (`LEARNED_STATE_SNAPSHOT` restores only its own writes). Either warm online (estimate 10-15 min of the run's ramp; to measure on kind) or a read-only seed key for the line and the gate row (about 1 day). |
| 7 | Decision log | **Yes.** INFO `scaling-decision` per model per cycle (`{name, curr, tgt, action, atMax, limitedBy}` per variant) and `analyzer-result`. Rate, mix and degraded pods on the same line is a small change (about 2 h). |
| 8 | Cycle time | `GLOBAL_OPT_INTERVAL`, default 15 s. With KEDA, its `pollingInterval` (default 30 s) and the HPA's stabilisation add to the reaction time. |
| 9 | Timing | The model port is on track. The actuation choice (4) sets the rest. |

Out-of-cluster: supported (`ctrl.GetConfigOrDie`: `--kubeconfig`, `KUBECONFIG`, in-cluster). Controller metrics:
`:8443/metrics` (authenticated), or plain HTTP with `unauthenticated-metrics`.

## 4. Handoff

- **Where.** Branch `feat/model-port-cl1`, cut from llm-d-scaling-manager main `c2387b44`, in the shared repo
  `llmd-autoscaler-priv-new` (worktree `.claude/worktrees/agent-ac929ac3caf63aeef`). WSL clone `~/work-port`
  (refresh with `goport/wcheck.sh`). Helper scripts and the golden generator live in
  `release-tools/sweep1127/review-1209/goport/` (`golden.py`, `wtest.sh <dir> <pkg> [a,b,c]`, `wcheck.sh`,
  `wlint.sh`; logs in `goport/log/`).
- **Commits.** `412dbdec3` whatif port + parity tests; `5619ab5b4` chunk-cap parser (#672); `f8bde6bbf` gofmt;
  then this doc.
- **Verified.** `internal/signals/whatif` 855 passed / 0 failed / 0 skipped; `internal/signals/capacity` 155 / 0 / 0;
  `make build` ok; gofmt clean on the LF clone; golangci-lint (the repo's pinned v2.9.0, built with go1.26) 0 issues
  on both packages, on the committed tree before the gofmt commit (the gofmt commit only re-aligns two test
  structs). The pinned v2.8.0 in `~/go/bin` is built with go1.25 and refuses this repo's go 1.26.
- **Negative control for #672.** On the parent, `--long-prefill-token-threshold` is not in `mappedValueKeys` and falls
  through `applyParam` as an unknown key, so the cap is lost; the new test cannot compile there (no field).
- **Not done (next, in order).**
  1. Wire the analytic tail into the controller: a switch `slo-tpot-analytic-tail` in `slo` (`recording.go`
     `switchFields`, off from the constructor, on in `learnreplay.PlannerSwitches`), and where the SLO analyzer builds
     `TPOTTarget.Ratio`, set `Analytic: &NewAnalyticTail(decode, q, prompt + output/2, output, spec)` with `spec` from
     `EngineParams.SpeculativeTokens()` and the measured accepted-per-step (`slo/spec_accepted.go`). CL1 turns it on
     with `LLMSM_ANALYZER_SWITCHES`.
  2. Wire `GateRow.Hold` into the TTFT gate stage (`whatif/ttft_gate.go`, `KVTransfer` gives tau / R / C;
     `capacity.ModelConfig.KVBytesPerToken` gives KVB). Bug fix, no switch; re-run the TTFT goldens and explain moves.
  3. Contract on the sizer: wrap the replica search's answer with `Contract` (search to `ContractSearchMax`) and
     `ContractTriggers(answer.Flags)`; publish the flag in the `scaling-decision` log line.
  4. C29 adapter: `SurvivorLaw` from `ReplicaMetrics.OutputTokensBuckets` (check whether its `Rate` is cumulative),
     `InflightState{Running, Context: TokensInUse / Running}`; use for the next-cycle forecast only.
  5. CL1 items 4-6 above once the coordinator picks the options (KEDA ScaledObject vs a direct writer; seed key vs
     online warm-up; `namespace=` key). Then build and push the image, render the namespace manifest.
- **Open questions.** Report the C30 fixed-point cycle to the decode owner. Speculative capacity margin (R8-T's
  posterior-spread sigma) is not ported: the Go decode keeps its own margin.

## 5. Session 2 (2026-12-08, afternoon): steps 1-7 of the coordinator's brief

Coordinator decisions: scaling by two KEDA ScaledObjects (no code); add the `namespace=` key; add a read-only
learned-state seed key; put rate, mix and degraded pods on `scaling-decision`; build the image locally only.

| Step | State | Where |
|---|---|---|
| 1. Analyzer switch `slo-tpot-analytic-tail` | **done** | see below |
| 2. `GateRow.Hold` into `ttft_gate.go` | **not done: the premise does not hold in Go** | see below |
| 3. Contract on the sizer, flag on `scaling-decision` | not started; widened by the coordinator (ALWAYS ANSWER, below) | |
| 4. C29 input from `OutputTokensBuckets` | not started | |
| 5. `namespace=` key | **done** (`PROMETHEUS_QUERY_NAMESPACE`) | `internal/prometheus/prometheus_transport.go` |
| 5. seed key, log fields | **done** (PR F, `docs/plans/engine/pr-F-body.md`) | `LEARNED_STATE_SEED`, `learned_state_store.go`; `scaling-decision` fields; `capacity-planner seed` |
| 6. CL1 render script | not started | |
| 7. kind e2e (two ScaledObjects, no cluster-scoped objects; pool-selected supply) | not started | |

**Step 1, as built.** Finding first: the SLO analyzer only observes (`steadystate.eligibleEntries` drops it), so a TPOT
objective sizes replicas only through the saturation analyzer: the k2 bound at the objective
(`k2-batch-held-at-itl-target`, on) and the planner fill (`decode-at-planner-fill`, off in the controller). So the
switch is one name in both packages (`saturation.SwitchTPOTAnalyticTail`, `slo.SwitchTPOTAnalyticTail`, a test holds
them equal; one `LLMSM_ANALYZER_SWITCHES` entry sets both), off from both constructors, on in `PlannerSwitches`.

- Config: `slo.tpot.percentile` (50-99) is now accepted (was a validation error); `SLOPolicy.TPOTPercentile()`, 0 for
  the mean. With a percentile the SLO analyzer judges the objective at that percentile of the router's TPOT
  histogram (statistic `p95`), as TTFT.
- Controller: with the switch on and a percentile set, each decode replica is sized at
  `AnalyticTail.MeanFor(target)` (line A/B, the replica's KV capacity over the busiest-rank ratio, the fleet's KVreq and
  output, k from `EngineParams.SpeculativeTokens`, accepted from `ReplicaMetrics.SpecAcceptedPerStep`). Test: the
  mean-target fill equals the fill `RateForTPOT` finds with `TPOTRatio.Analytic` at the percentile (1e-6), so the
  controller and planner size alike. The SLO analyzer's observed price reads the same mean.
- Planner: `--tpot-analytic-tail` (default off, see below); `--assume-tpot-ratio` still wins.
  `VariantState.SpecAccepted` added (the step-budget mix's measured acceptance). With the flag on (it is off by default now, so
  no golden moves on the branch), the moves, all explained by the switch, were: `at-replicas-{staircase,staircase.json,over,decode-only,shapes}`: TPOT p90 was "TPOT bucket too wide"
  (host-bound coarse bucket), now priced (e.g. 3.93/4.69 ms, 7.55/8.89 ms), flag `CoarseTPOTBucket` replaced by
  `AnalyticTPOTTail`. New golden `replicas-to-slo-no-histogram-analytic` (answers where the recording has no TPOT
  histogram); the refusal goldens/exit-code cases pass `--tpot-analytic-tail=false` and the analytic ones `--tpot-analytic-tail`. Not wired: `whatifapi`
  (API/serve figures through `ModelRatio`) and `freeze.go`'s own replicas query.
- Docs: `configuration-advanced.md` (switch row, `PROMETHEUS_QUERY_NAMESPACE` row), `scaling-policy.md`,
  `latency-definitions.md`, `prometheus.md` (statistic label).

**Step 2, not done, why.** The research bug was a flat pull that dropped the link capacity C. Go has no flat pull: the
PS pull stage (`ttft_ps.go` `psStages`) charges contention at the lone-pull rate (`lam/D * I * xfer`, i.e. C = R),
the conservative extreme. Swapping in `GateRow.Hold` (C >= R) lowers the pull wait wherever C is identified: a model
change, not a bug fix, so it needs a switch and a scored check. The onset `GateOnset` is the router v1.0.0 credit
model, while Go's decode onset is the v0.11 queue-score model (`decodeScoreTail`); v1.0.0 is handled by
`RouterWaitInPrefill`. Neither path sizes in the controller today (`slo-ttft-sizes-prefill` off), so CL1 is not
affected. Proposed: a switch `ttft-pull-link-capacity` reading C from `KVTransfer.Full` in `psStages`, scored on the
TTFT goldens.

**ALWAYS ANSWER (coordinator, user rule, 2026-12-08).** Every Go path returns a number plus a flag: the replica
sizer, the forward / what-if latency, and the planner; `Contract` wraps all of them, not only the sizer.
Non-convergence falls back to bisection, then the bracket's safe end. Add a test that sweeps loads to well past
saturation and asserts no refusal and no NaN on any path. Not started. Where to start: `whatif` already has
`AlwaysAnswer` / `AnsweredRefusal` (slo `SwitchAlwaysAnswer`, planner-only) and `ContractTriggers` maps
`AnsweredRefusal` to extrapolated; the controller sizer abstains (`ReasonNoData`, `SLOSourceInfeasible`) and the
saturation path refuses into k1/k2 (`fillRefusal`). `MeanFor` already bisects; `GateOnset` returns `lamMax` (safe
end) with no root.

**B6 (dataset-kind audit, `release-tools/sweep1127/review-1209/model/meth/AUDIT-KINDS.md`; keys in
`model/learn/KEYS-from-meth.md`): first post-CL1 item, not small.** The k2/mu learned-state keys
(`saturation/keys.go:45-103`) lack engine version, prefix caching, speculative config, DP/EP, chunk cap, connector
and router gate regime; the compatible-variant max clamp has no completeness gate; the accelerator memo can pool H100
with H200. Proposed physics key: model, GPU, TP/DP/EP per role, engine version family, speculative config, P/D
topology + connector, router gate regime; config inputs (budget B, chunk cap, max_num_seqs, caching) read per
question. **Reuse, do not rewrite:** the user's local branch `feat/engine-config-identity` (main checkout, head
`f1237b891` "learned-state reuse is opt-in") already has an engine-configuration fingerprint and the key around it
(`cb8e989cb`), a shared fitted line (`8cd3fcd65`), a reuse opt-out switch (`6b42b17d6`, `f1237b891`), and a reverted
`Complete()` gate (`a5f06137a`, reverted in `4e6291573`). Start by diffing that branch's key against the physics key
above. The seed key (step 5) must use the same key; so it waits on B6, or is keyed with the fingerprint from that
branch if it lands first.

**Entity audit against the user rule (2026-12-08: everything inside the existing learners and analyzers; no new
packages, components, learner types, analyzer kinds or metric families).** This session added no package, learner,
analyzer or metric family. Its additions sit on existing entities: the switch goes through the analyzer-switch
mechanism (`switchFields`, `PlannerSwitches`); the TPOT percentile reuses `SLOObjective.Percentile`; `SpecAccepted`
is a field of the existing `VariantState`; the planner flag uses the existing flag set; `namespaceRoundTripper` is a
transport wrapper beside the existing `bearerTokenRoundTripper`, behind one environment key. **Not yet folded (next
session):** the first session's whatif types (`AnalyticTail`, `SpecDecode`, `GateRow`, `ContractAnswer` /
`ContractFlag`, `InflightState` / `InflightTail` / `SurvivorLaw` / `DecodeStepLaw`) are new types in the existing
model package. Proposed folds: `AnalyticTail` into `TPOTRatio` (it already rides on `TPOTRatio.Analytic`; make the
fields `TPOTRatio`'s and drop the type), `SpecDecode` into `StepBudgetMix` (already carries `Accepted`, add k);
`GateRow` into `KVTransfer` (tau, R, C are its fields); the contract flags into `Flag` / `Basis` (the existing answer
and flag fields); the C29 types into the existing decode learner's state. Each fold is a rename with the parity tests
as the guard; the table below then shrinks to the residue.

**Verified this session** (WSL, GOMAXPROCS 4, on the Windows worktree): config 339/339 specs; prometheus 7 passed;
slo targeted (TPOTAnalyticTail, Judge, Switch) 39 passed; saturation targeted (TPOTAnalyticTail, PlannerSwitches,
K2BatchAtITLTarget, DecodeAtPlannerFill) 39 passed; learnreplay switch-row tests 3 passed. The learnreplay `Switch`
regex as a whole runs past 10 min (heavy goldens): use the narrow regex. On the LF clone at `add330294`: gofmt clean, `make build` ok, the repo-pinned golangci-lint 0 issues over signals, config, prometheus, engines/analyzers and cmd; planner targeted (StaircaseQ32, Envelope, Golden, ExitCodes, AtReplicasGolden) 14 passed / 0 failed. On the CRLF Windows worktree the four `TestStaircaseQ32_*` fail on a spec-file hash (line endings), not on code. The full planner suite with the CLI flag off has not completed a run yet (one was in flight at handoff, log `goport/log/planner-off-162018.log`; it predates the `envelope.go` fix).

**Next, in order:** (1) PR E: always-answer contract on every path + the saturation sweep test; (2) PR F: seed state through the existing snapshot/restore path, keyed as B6 will key it; rate, mix, contract flag on `scaling-decision`; (3) PR G: `hack/` CL1 render (namespace-only, `unauthenticated-metrics`, two ScaledObjects, `PROMETHEUS_QUERY_NAMESPACE`, switches) + kind e2e (`make test-e2e-*`), which also settles whether kit/degraded pods count as supply; (4) PR bodies as files (template, issues above), no push; (5) fold the first session's whatif types per the entity audit.

**Planner CLI default, corrected.** With the CLI's percentile figures on the analytic tail by default, the full planner
suite moved beyond the goldens: `TestBacktestGolden` (q32-split), `TestBacktestAPIParity` (the API path is not wired),
`TestEngineTPOT_*`, and `TestStaircaseQ32_TheErrorsAreFrozen` and its siblings (frozen scores). So the replay's
analyzers run the switch on (`PlannerSwitches`), but the CLI flag `--tpot-analytic-tail` defaults **off** until the
`whatifapi` path is wired and a scored check passes; the analytic goldens pass the flag explicitly.

## 6. Release path: CL1 runs v0.15.0-rc1 (coordinator, 2026-12-08)

The CL1 controller is a release of llm-d-scaling-manager, `v0.15.0-rc1`, built by the repo's CI from main and pushed
to the standard registry; not a side image. Path: PRs from `feat/model-port-cl1`, then a batch merge branch, then the
rc tag. Two review rounds per PR, the PR template, switches off in the controller where the rule requires. No new
issues: reference #169 (planner fixes into the controller), #540 (shared evidence, closed), #440 (predicted
TTFT/TPOT), #229 (burst horizon), #551 (closed-loop replay), #587 (mix as input), #672 (chunk parser). PR bodies are
prepared as files and not pushed until the coordinator confirms.

| PR | Content | Issues |
|---|---|---|
| A | whatif model port + parity tests (`412dbdec3`, `f8bde6bbf`) | #169, #440 |
| B | chunk-cap parser (`5619ab5b4`) | #672 |
| C | `slo-tpot-analytic-tail` + TPOT percentile objective (this session) | #169, #440 |
| D | `PROMETHEUS_QUERY_NAMESPACE` (this session) | (none; tenancy port) |
| E (to do) | always-answer contract on every path + sweep test | #169 |
| F (to do) | seed key on the snapshot/restore path; log fields | #540, #551, #587 |
| G (to do) | CL1 render script (`hack/`) + kind e2e with two ScaledObjects | #551 |

**Does it fit Dec 11 12:00Z? Not with everything.** Working back: rc tag needs the batch merge green on CI (about 2 h
of CI plus a cluster run) by Dec 11 ~08:00Z; two review rounds per PR need about half a day each; so PRs must be open
by Dec 10 ~08:00Z. A-D are written (C, D need their PR bodies and reviews). E (all paths, sweep test) is about 1 day,
F (seed key) about 1 day, G about half a day, and B6 (key identity) is post-CL1. A-D + G fit; E and F do not both fit
unless worked in parallel by two agents from Dec 9 morning. Smallest viable rc: A-D + G, with the line warming online
(10-15 min estimate, unmeasured) and the contract flag absent from the log.

## 7. C36 in Go (branch `feat/cl1-c36`, PR H)

C36 (adopted 2026-12-08) replaces C31: one decode mean for the forward and the inverse, C26's analytic ratio on
it, and the margins m90 0.044 / m95 0.0535. Reference `dt36/mod/jf_c36.py`; analyzer split audit in
`analyzer-split-1208.md`.

**Go equivalents of the reference's mean terms.** The reference's capped window law (`dmodel.Window.tpot`, phi = s =
rho = 1, c = 0) is the `whatif.Decode` law: `Line.B` = a, `Line.A` = b x capacity, `HeldBefore` = delta x p, the slots =
min(max_num_seqs, KV / KVreq). So Go already prices one mean: the planner's inverse (`RateForTPOT`,
`fillForTPOTRead`) is the root of its forward (`SLOAtReplicas`), and the controller's sizer (`MeanFor`) and its
predicted ITL both read the raw line. The R29-1 fitted delta is `Decode.HeldBefore` (planner-only,
`decode-residence-pull`; one `Decode` for forward and inverse); MRES10's measured/fitted split has no Go counterpart.
X30's shape-transfer prior is the line by KV fill (per-token cost in KV units) plus `DecodeClassPrior`.

**Changes, under `slo-tpot-analytic-tail` (no new switch: every move is inside its scope).**
- Margins 0.044 / 0.0535 (`TailMarginP90/P95`).
- The forward reads the tail at m = 0 (`AnalyticTail.Centre`): the planner's `replicas-to-slo` (and the API's TPOT at a
  rate); the inverse (`slo-to-rate`, the controller's mean target) keeps m_q.
- The planner's tail counts running sequences at the Decode's own KV a request (`pv.decode.KVPerRequest`, the
  measured resident KV), not the shape's, so R_q reads the sequences the forward's fill holds.

**Bug fixes (a) and (b), no switch.** `SLOAtReplicas` refused a rate at or past the knee, and one no fill carries
(the closed form's denominator at or under 0: the reference's non-converging fixed point), and with it the TPOTs.
Now the rate stays refused, and the mean and percentile TPOT are answered at the saturation fill (the batch held at
the slots, or at a resource knee's fill), flagged `LatencyAtLeast`, `AnsweredRefusal`, `RefusedSaturated`
(`PastKneeFlags`); `ContractTriggers` reads `RefusedSaturated` as infeasible. `whatif.PastKnee` says a figure is past
the knee; the planner's report (`tpotMeets`, the SAT mark) and the API's concurrency read it, so a target is never
judged met there. The prefill-share path answers the same way.

**Goldens from the reference** (`goport/golden_c36.py` -> `internal/signals/whatif/testdata/c36_golden.json`,
`TestC36Parity`): 4 fleets (1 pod from low load to past the knee, 3 pods batch-cap bound, 2 pods with a pre-decode
residence, 8 pods long prompt), 40 forward figures (8 past the knee), floor, knee, 8 inverse rates and the mean at
each: all within 1e-6 relative. **Negative control** on the parent (`c8d714f30`, the two helpers shimmed so it
compiles): 25 failures (the margins, 6 of 8 inverse rates, all 8 past-knee forwards refused).

**Goldens moved (all fix (a), the 100%-of-knee row):** `at-replicas-{staircase,staircase.json,decode-only,shapes,
experimental-ttft}`, `lower-bound-knee-at-replicas`, `never-queued-at-replicas`: the TPOT at the knee was "saturated",
now the saturation TPOT with the three flags; the mark stays SAT and "in system" stays unbounded.
`replicas-to-slo-no-histogram-analytic`: TPOT p90 3.60 -> 3.51 ms, the forward at m = 0. No learner golden moves (the
switch is off in the controller and no golden policy states a TPOT percentile).

**C38 + C39 (coordinator decision, later 2026-12-08; commits `4eb6783a7`, `4e1940c04`).** Reference
`dmean/mod/jf_c39.py` (= C38 + C39), preregs `dmean-prereg-c38.md` / `-c39.md`, scores `dmean-results.md` §5-6.
- **Step law, in the existing line and decode model.** `itl.SingleStepFraction` is pi1(n);
  `itl.SequenceReadings.SingleStepShare` is a window's own eps (OLS of the ITL on (1, -pi1, n) over the line by
  sequences' readings, the reference's identification gates). `whatif.Decode.SingleStepShare` is the eps priced:
  `itlAt` subtracts B eps pi1(n) at the fill's sequences, `fillAtReplicaRate` iterates its closed form to the
  reference's fixed point (`fillAtStepShare`), the TPOT inversion bisects, and `AnalyticTail` carries eps for
  `MeanFor`'s mean-to-fill map and `Floor` (the share u stays on the batched B, as `_r8_u` reads it).
- **Pooling, on the existing class prior.** `whatif.PooledStepShare`: the median eps over other runs' identified
  windows with the same `HardwareKey` (accelerator, GPUs, model), 0 with fewer than 2. `whatif.PooledDecodePrior`:
  the class prior's Ratio pooled over same-key windows from other runs, else the all-hardware pool, else the class
  table (C39's hierarchy). Go has no eta priors, so C39 lands on the one prior Go has, the Ratio. The reference keys
  by bandwidth and FLOPs; Go by the accelerator name (two names of one part pool apart).
- **No switch, no regression.** eps 0 and no windows is C36 to the bit (`TestSingleStepShareZeroIsTheLine`,
  `TestC36Parity` unchanged). Nothing outside `whatif` sets eps or reads the pool yet (see §8).
- **Parity** (`goport/golden_c38c39.py` -> `testdata/c38c39_golden.json`, `TestC38C39Parity`): 11 pi1 values;
  10 synthetic windows (5 identified, 6 pooled to a nonzero eps, 1 falling back to all hardware); 6 fleets (C36's
  four at eps 0.056, an H100 1-pod low-load fleet at the pooled eps 0.0537, an H200 fleet at eps 0): 66 forward
  figures (12 past the knee), 12 floors, knees, inverse rates and means, all within 1e-6 relative.
- **Negative control** (`goport/wneg38.sh`: parent `844ea8e5f` + the commit's API, with `batch_term.go` and
  `decode_tail.go` back to the parent and the two routing lines in `closed.go` removed, so no price reads eps):
  `TestC38C39Parity` FAILS with 106 errors (56 floors, 24 forward TPOTs, 24 means, 2 inverse rates) across the five
  eps cases; the H200 eps-0 case and `TestC36Parity` pass, as they should.
- **Backtest follow-up** (`4e1940c04`, reworked in `a2bb80884`): `whatifapi.Figure.PastKnee` (whatif.PastKnee on the
  wire). The backtest never scores a TPOT answered past the knee against a measurement: it is unscored
  `pastKnee` (`UnscoredPastKnee`, a lower bound), counts as answered, and its measurement joins the past-knee band;
  the planner's backtest table prints it "overloaded". The first version counted it as a Saturated refusal, which
  with always answer on is every answered Saturated refusal: `TestAlwaysAnswer_BacktestRefusesNoStep` failed (4
  steps left refused) and now passes. The self-check counts such a step as overloaded (`9e67f14ef`;
  `TestSelfCheckReplaysTheStatedITLB` failed without it on the LF full planner run). No golden moves.
- **slo test** (`56774cadb`): `TestTTFT_EveryModelFlagIsListedOrOffThePath` failed since PR A added the
  `AnalyticTPOTTail` flag (seen on this branch's full slo run); the flag is now listed off the TTFT path.

## Entities added

| Entity | Why no existing one carries it |
|---|---|
| `whatif.AnalyticTail`, `TPOTRatio.Analytic`, flag `AnalyticTPOTTail` | `TPOTRatio` holds learned numbers only; the analytic R_q is a function of fill, so it rides on `TPOTRatio.At` rather than a new pricing path |
| `whatif.SpecDecode` | no whatif type carried k and acceptance together |
| `whatif.GateRow`, `GateOnset` | the existing gate stage (`ttft_gate.go`) prices the wait past the onset, not the hold or the onset itself |
| `whatif.ContractAnswer`, `ContractFlag`, `Contract`, `ContractTriggers` | the existing flags qualify a rate; nothing gave a count with one of the four contract flags |
| `whatif.InflightState`, `InflightRequest`, `DecodeStepLaw`, `InflightTail`, `SurvivorLaw` | no measured-state forecast existed; `DecodeStepLaw` is the per-sequence step law the C29 reference states (the existing `itl.Model` is per fill) |
| `EngineParams.LongPrefillTokenThreshold`, `MaxNumPartialPrefills`, `PrefillChunking` | the flags were not read at all |
| PR F: config key `LEARNED_STATE_SEED` | a seed is a second document from another run; the snapshot key is a switch for the controller's own memory and names no ConfigMap |
| PR F: `LearnedState.Seed`, `RestoreReport.SeedSkipped`, `RestoredVariant.Seed`, outcome `seed-ignored` | fields and a label value on the existing snapshot path; the seed is restored by `RestoreLearnedState`, keyed by the existing `Config` fingerprint, so a replay of a recording reads the mark from the document |
| PR F: `ModelScalingRequest.ArrivalRate`, `MeanPromptTokens`, `MeanOutputTokens` | the `scaling-decision` line is built from the requests; the load was read for the analyzers and not carried past them |
| PR F: `capacity-planner seed`, `learnreplay.LearnedStateFrom`, `steadystate.LearnedStateSeedConfigMap` | a subcommand of the existing CLI over the existing replay and the controller's own export (`ExportLearnedState`) and document; no other command writes learned state |
| `whatif.AnalyticTail.Centre`, `PastKneeFlags`, `PastKnee` (C36, PR H) | the tail had no m = 0 reading, and no flag set or predicate said a figure stands in for a Saturated refusal; the flags themselves are existing ones |
| `itl.SingleStepFraction`, `SequenceReadings.SingleStepShare`, `whatif.Decode.SingleStepShare`, `AnalyticTail.SingleStepShare` (C38) | fields and methods on the existing line learner, decode model and tail: the step's intercept had no single-sequence regime |
| `whatif.HardwareKey`, `PriorWindow`, `PooledStepShare`, `PooledDecodePrior` (C38, C39) | the class prior was keyed by MoE class only and had no per-window input; these are its pool's key and rows, beside `DecodePrior` |
| `whatifapi.Figure.PastKnee` | the wire figure had no past-knee predicate; it is `whatif.PastKnee`'s |
| `saturation.PriorWindowSnapshot`, `LearnedState.PriorWindows`, `RestoreReport.PriorWindows` (wiring) | the learned state carried per-variant figures only; a decode window is keyed by hardware and run, so it rides on the existing snapshot and seed as one more field |
| `SaturationAnalyzer.StepShare`, `PooledClassPrior`, `HardwareKey`, `SeededWindows` (wiring) | readers on the analyzer that records the windows; the slo analyzer and the planner read them rather than keep a pool of their own |
| `slo.StepShares`, `Analyzer.WithStepShares` (wiring) | the slo analyzer read no saturation figure but the prefill estimates; it takes eps the same way (`WithPrefillEstimates`) |
| `learnreplay.VariantState.StepShare`, `Hardware`, `PriorWindows`, `PriorRun` (wiring) | fields on the planner's existing per-variant state, filled from the replay's saturation analyzer |

## 8. Handoff (C38 + C39 session, 2026-12-08)

Branch `feat/cl1-c36` in worktree `agent-ac929ac3caf63aeef`: `844ea8e5f` (C36) -> `4eb6783a7` (C38 + C39 in whatif)
-> `4e1940c04` (backtest past-knee) -> `f4785cca4` (docs) -> `56774cadb` (slo flag list) -> `ff8580254` (lint) ->
`a2bb80884` (backtest rework) -> `9e67f14ef` (self-check) -> this docs commit. Not pushed.

**Verified** (WSL, GOMAXPROCS 4; logs in `goport/log/`):
- LF clone at `a2bb80884`: gofmt 0 files, `make build` ok, repo-pinned golangci-lint 2.9.0 0 issues (itl, whatif,
  whatifapi, cmd/capacity-planner), `make learner-goldens-check` rc 0; whatifapi 444 passed; planner 624 passed, 1
  failed (`TestSelfCheckReplaysTheStatedITLB`, fixed in `9e67f14ef`); C36/C38 parity and tail tests 124 passed.
- Windows worktree: whatif 877 + itl 157 specs (at `4eb6783a7`'s code); saturation 479 specs + slo, slo 283 passed
  after `56774cadb`; at `9e67f14ef`'s code the self-check, backtest and always-answer tests 116 passed.
- Negative control as in §7 (106 failures on the parent's pricing).

**Did not run:** the full planner suite after `9e67f14ef` (only its self-check/backtest/always-answer tests; the
change is one count), lint after `9e67f14ef`, the saturation suite after the C38 commit on LF (it ran on the
worktree), the learnreplay suite, envtest and e2e.

**Not done (next, in order).**
1. **Wire the pool.** Nothing sets `Decode.SingleStepShare` or calls `PooledStepShare` / `PooledDecodePrior` yet.
   The windows (`[]whatif.PriorWindow`) belong in the saturation analyzer's learned state, exported by
   `ExportLearnedState` and installed through PR F's seed (`feat/cl1-f`, `7ab1279f4`; not an ancestor of this
   branch, so PR F merges first). Per variant: fit `SequenceReadings.SingleStepShare` and the line's Ratio when the
   line is learned, keyed `HardwareKey{AcceleratorName, GpuCount, ModelID}` (the capacity record's fields) and the
   run (the seed's fingerprint or recording name); price with `PooledStepShare(seedWindows, key, ownRun)` and,
   under `decode-class-prior`, `PooledDecodePrior`. The planner reads the same through `capacity-planner seed`.
2. Online with no seed the result is eps 0 and the class table: C36. Keep it that way (the zero test guards it).
3. The controller's analytic tails (`saturation/tpot_analytic_tail.go:50`, `slo/tpot_analytic_tail.go:48`) build
   their `Decode` from the line alone; once eps is wired they must set `SingleStepShare` on it (the planner's goes
   through `pv.decode` and copies it).

Next command: `git log --oneline 844ea8e5f..HEAD` in the worktree, then step 1 on top of `feat/cl1-f`.

## 9. Handoff (C38 + C39 wiring, 2026-12-08/09)

Branch `feat/cl1-c36`, rebased onto `feat/cl1-f` (`fd947e5cd`): `a3faed460` (docs, §8) -> `4660c6c3e` (wiring) ->
`2e76da6e8` (wiring tests) -> `0b89d552a` (suite fixes) -> `f7722c865` (lint) -> this docs commit. Not pushed.

**What is wired.** The saturation analyzer records a decode variant's window once per ITL window
(`saturation/step_share_pool.go`), exports its own windows in `LearnedState.PriorWindows` (at most 64, aged by
`BucketRetention`), and prices only a seed's: `StepShare` (eps) and `PooledClassPrior` (C39). eps reaches the
saturation tail and planner-fill decode, the slo tail and decode (`WithStepShares`), and the planner's decode
(`VariantState.StepShare`); the pooled prior reaches the saturation class prior and the planner's fallback line.
With no seed nothing moves (C36 to the bit). In the controller every reader is behind a switch that is off
(`slo-tpot-analytic-tail`, `decode-at-planner-fill`, `decode-class-prior`); the planner runs them on.

**Fixed after the full suites** (`0b89d552a`): the export renamed a window's run (`run@<time>`) and the replay named
it again from its clock, so `TestReplay_TheSLOForgetIsApplied` / `...ThroughputForgetIsApplied` failed; a window's run
is now `PriorWindowSnapshot.RunStart` (a time, kept by the export). Also the coverage buckets, slo's forget
classification (`stepShares`), the three `switchBase` learned-state digests, and `message_words.txt` (stale before the
wiring: PR F's and C36's words).

**Design: the analyzer's own windows never price.** The reference (`dmean/mod/jf_c39.py`, `c38_eps` and `_cp_run`)
pools leave-one-RUN-out: for window `fk` it takes windows `k` with the same key and `FITS[k][2] != FITS[fk][2]`, and
a run holds several windows (`fits.tsv`: e.g. `C1-Wfull`, `C1-Wlight`, `C1-Wpre`). So windows of one run never price
each other, even on the same hardware. A live controller is one run, so its several decode variants on one hardware
not pooling among themselves is the reference's behaviour, and Go matches it. Two differences, not changed:
- The reference gives client windows (built outside `run_lab.window`) eps 0 and no class prior; Go prices a live
  controller on a seed's windows, the lab windows' rule applied to production.
- The reference applies eps in the fit too (`negpost`: `a (1 - eps pi1) + c B + b K`, so `a` is the batched
  intercept); Go fits the ITL line without eps and subtracts `B eps pi1(n)` when pricing. Where a window's readings
  sit near one sequence, Go's B is the blended intercept, not the batched one. Open: measure on a window that spans
  both regimes before deciding. (Measured and fixed in §10: TPOT read 0.4-3.6 % low; Go now fits eps too.)

**Verified** (WSL LF clone `~/work-cl1-wire2`, GOMAXPROCS 4, GOMEMLIMIT 6GiB, logs `~/wire2-logs`, `~/wire2-logs2`):
- Negative controls, each a one-line mutation of the wiring: StepShare pooling nothing, PooledClassPrior pooling
  nothing, the seed restore installing nothing, slo reading eps 0, the planner decode dropping StepShare, the planner
  fallback prior unpooled, the planner-fill decode dropping eps, the export carrying no windows: each fails its test
  (`~/wire2-neg.log`, `~/wire2-neg2.log`). `TestFigurePastKneeIsNeverScored` at `844ea8e5f` does not build (no
  `PastKnee`); with a shim giving the parent's behaviour it fails 2 checks, and passes at HEAD.
- At `2e76da6e8`: saturation 489 specs + 1041 tests ok; whatif 78 specs + 735 ok; itl 157 specs + 142 ok; whatifapi
  444 ok; planner 630 ok; `make build` ok; `make learner-goldens-check` rc 0 (23 fixtures, 58149 rows); slo 1 and
  learnreplay 5 failures, fixed in `0b89d552a`.
- At `0b89d552a`: saturation 489 specs + 1041 ok; slo 113 specs + 284 ok; learnreplay 342 ok, 1 skip
  (`TestOnlineLatency_ReplayCoverage`, no `LLMSM_ONLINE_REPLAY`, as before); golangci-lint 2.9.0: 2 issues, fixed in
  `f7722c865`.
- Also at `0b89d552a`: planner 630 ok; `make build` ok (its `go fmt` reformatted `classify.go`, the issue
  `f7722c865` fixes); `make learner-goldens-check` rc 0 (23 fixtures, 58149 rows).
- At `f7722c865`: gofmt lists 0 of 2909 files; golangci-lint 2.9.0 `run ./...` 0 issues; the step-share and
  export-classification tests pass.
- Not re-run after `0b89d552a`: whatif, itl, whatifapi (no file in them changed since their green run at
  `2e76da6e8`).

**Did not run:** envtest, e2e, a live GPU run (the cluster runner ran only the Go suites, CPU only).

Next command: review, then merge after PR F.


## 10. eps fitted with the line (2026-12-09)

Branch `feat/cl1-c36`: `d56779cc4` (step 1, the line by sequences) -> `5e1097878` (step 2, the line by fill and every
pricing site) -> this docs commit. Not pushed. Closes §9's open difference ("Go fits the ITL line without eps").

**The bug.** Go fitted each ITL line without eps and priced B (1 - eps pi1(n)) + A n. Where a line's readings sit
near one sequence, its fitted B is the blend of the batched and the single-sequence intercepts, and the price cut the
step a second time: TPOT read 0.4-3.6 % low, the unsafe side (`review-1209/goport/eps_fit_doublecount.py`). The
reference (`jf_c39.py` `negpost`) fits a (1 - eps pi1(n)) + c n with eps known, so a is the batched intercept.

**The fix (no switch).** eps is pooled over other runs and known only where a line is priced, so a fitted line keeps
the moments its least squares read, `itl.StepMoments` (sums of w, w p, w p^2, w x, w x p, w x^2, w y, w y p, w x y; p
a point's pi1, x its axis, y its ITL), and `StepMoments.LineAt(line, eps)` solves the eps-aware least squares
exactly. At eps 0, with no moments, or where the refit is singular or not a valid line, it is the line itself, to the
bit.
- Line by sequences: each doubling group keeps its readings' mean pi1; `SequenceLine.StepMoments` /
  `DeflatedStepMoments`, read by `LineAt` / `DeflatedAt`. The planner's sequence axis prices them.
- Line by fill: the tracker records each band reading's sequences (`Observation.Sequences`, `itl.RowSequences` at
  `Admission.Drafts`; a row read per accepted token, `Admission.PerTokenRows`, is not divided by its drafts again).
  A full fit (`TierOLS`) keeps `Reading.StepMoments` and `Refitted.StepMoments` (`itl.FitMoments`); a pinned, held,
  borrowed, prior or above-band line keeps none, and is priced as before.
- Pricing sites: saturation tail and planner-fill (`cycle.stepShareLine`, `cycle.itlStepMoments`), slo tail and
  slo TTFT decode (`slo.stepShareLine` on `itl.Reading`), planner decode (`pricedVariant.stepShareLine`, from
  `learnreplay.VariantState.StepMoments`, kept by `VariantState.refit`), planner sequence axis.
- Learned state: no snapshot or seed field changes. A restored line is a held slope and a learned B, a pinned line,
  which never had moments; only a live full fit has them. So an old snapshot restores and prices exactly as before,
  and absent moments are the zero `StepMoments` (`IsZero`).

**Verified** (WSL LF clone `~/work-eps`, GOMAXPROCS 4, GOMEMLIMIT 6GiB, `-p=2`, logs `~/eps-logs`):
- `TestStepShareFitGolden`: the script's five cases against the reference fit's prices at 1e-6 relative (B, A and
  the TPOT at each n). Negative control, `LineAt` returning the line (the pricing at `de8d40ec4`): fails 3 of 5 cases,
  the script's numbers to the digit: S both-regimes B -1.543e-02, TPOT -1.508e-02 at n 1; F C/KVreq 6.67 B
  -4.676e-02, TPOT -3.580e-02 at n 1; F C/KVreq 20 B -4.826e-03, TPOT -4.378e-03 at n 1. S batched-only and F 200
  pass either way (no reading near one sequence). The test does not build at `de8d40ec4` itself (no `LineAt`).
- `TestStepShareFitThroughTheTracker` (the tracker's Reading and Refit, per-token rows), `TestStepShareFitZeroIsTheLine`,
  `TestStepShareLine_FullFitIsFittedAtTheShare` (saturation), `TestStepShare_TheLineIsFittedAtTheShare` (slo).
  Negative controls, one-line mutations: saturation `stepShareLine` returning the line fails 3 assertions; slo's
  fails 2 (tail 0.025423 against 0.026541, decode B 0.013536 against 0.0142); the tracker reading no sequences fails
  ("moments kept false"); per-token rows divided by drafts again fails all three fill cases.
- Suites at the step-2 tree: itl 157 specs + 145 ok (142 + 3 new); whatif 78 specs + 735 ok; saturation 489 specs +
  1042 ok (1041 + 1); slo 113 specs + 285 ok (284 + 1); learnreplay 342 ok, 1 skip (`TestOnlineLatency_ReplayCoverage`,
  as before); whatifapi 444 ok; TestC36Parity, TestC38C39Parity and TestSingleStepShareZeroIsTheLine pass.
- cmd/capacity-planner 630 ok (no planner golden moved); gofmt lists 0 of 2910 files; `make build` ok (its `go fmt`
  changed nothing); golangci-lint 2.9.0 `run ./...` 0 issues; `make learner-goldens-check` rc 0, 23 fixtures
  replayed, 58149 golden rows compared, no golden moved (eps is 0 in every fixture: nothing is pooled without a
  seed). The committed tree `5e1097878` is the tested tree (empty diff in the clone).

**Did not run:** envtest, e2e, the cluster. Not done: the planner sequence axis and planner decode have no wiring
test of their own with a nonzero eps (covered by `LineAt`'s tests and the shared `StepMoments`).

## 11. The eps window counted a speculating row's tokens twice (2026-12-09)

Branch `feat/cl1-c36`: `165ee773d` (the fix, no switch) -> this docs commit. Not pushed.

**The bug (confirmed).** The saturation analyzer's decode window (`step_share_pool.go` `sequenceReadingOf`) reads
the ITL line's rows (`itlRows`), which under `SwitchITLPerToken` (on by default) are already per accepted token, and
divided their sequences (`itl.RowSequences` at the drafts) and their ITL by 1 + accepted a second time. On an MTP
window accepting 1.5 drafts a step every reading sat at 1/2.5 of both: n 1 read 0.4, n 20 read 8, ITL 0.0097 read
0.00388. The readings near one sequence fell under one and no reading reached the batched threshold, so the window
identified no eps and recorded nothing. With the switch off (rows in step time) it was right. SGLang rows, per token
as read, had the same fault wherever a counter was read beside them (a fixture case; the collector reads the
counter on vLLM only).

**The fix.** The window reads rows by the admission the ITL line read them by, the mechanism of `5e1097878`:
`noteStepShareWindow` takes the cycle's `itl.Admission`, `sequenceReadingOf` counts sequences with
`itl.Admission.RowSequences` (the tracker's `rowSequences`, exported) and divides the ITL only for a row read per
step (`PerTokenRows` false).

**learnreplay (refuted).** The planner's sequence axis (`noteSequences`) and line rows read the recording's rows as
the engine reported them, never converted by `itlRows`, so a vLLM step-time row is divided once: right.
`TestNoteSequences_SpeculatingRowsAreCountedOnce` pins it (eps 0.05 identified from an MTP window). No change.

**Verified** (WSL LF clone `~/work-d1209`, GOMAXPROCS 4, GOMEMLIMIT 6GiB, `-p=2`, logs `~/d1209-logs`; the clone
is reset to `165ee773d`, empty diff):
- `TestStepSharePool_SpeculatingRowsAreCountedOnce`: vLLM MTP with the switch off and on, SGLang with it off and on;
  each row's sequences and ITL per token, and the window's eps 0.05. Negative control at `d28b07535` (the same check
  on its signature): the switch-off case passes, the switch-on case fails (sequences 0.4 against 1, ITL 0.00388
  against 0.0097, no window recorded). Mutation on the fixed tree (`sequenceReadingOf` reading `itl.RowSequences` at
  the drafts again): fails 3 of 4 cases, everything but vLLM switch off.
- Suites: itl 157 specs + 145 ok; saturation 489 specs + 1043 ok (1042 + 1); slo 113 specs + 285 ok; learnreplay
  343 ok (342 + 1), 1 skip (`TestOnlineLatency_ReplayCoverage`, as before); cmd/capacity-planner 630 ok. No failure.
- gofmt lists 0 of 2911 files; `make build` rc 0, tree unchanged; golangci-lint 2.9.0 `run ./...` 0 issues;
  `make learner-goldens-check` rc 0, 23 fixtures replayed, 58149 golden rows compared, no golden moved (no fixture
  speculates).

**Did not run:** envtest, e2e, the cluster, whatif and whatifapi (not touched). Not done: no test drives the
window through `Analyze`; the test builds the admission as `analyze.go` does.

## 12. The analytic tail on; the class prior floored at what is measured (2026-12-09)

Branch `feat/cl1-c36`: `cfcf01826` -> `5b8754413` (the export vocabulary), `93a607c48` (the tail on), `cb462ea7b` (the class prior floored at what is measured), and the docs commit adding this section. Not pushed.

**Switches.** `slo-tpot-analytic-tail` (saturation and slo) is on from the constructors, as in the planner's
replay; it moves no learner golden, since no golden policy states a TPOT percentile. `decode-at-planner-fill` and
`decode-class-prior` stay off in the controller (user decision, 2026-12-09): the controller starts from a stable
window in which it does not scale its current replicas down, so a count that overshoots at the start is never
taken back.

**What the planner fill did on, and why it stays off.** On from the constructor it moved 48 learner goldens in 9
fixtures, every one toward more decode replicas (no replica proxy fell, `NeedsScaleUp` only false to true). The
sizing round trip's ratchet failed: the controller's decode count moved one replica over the smallest count that
meets the target on more buckets (ols-sweep over 1 -> 4, ols-sweep-slo-restart 0 -> 3, ttft-staircase-b-on
6 -> 9; the measured crossing's over 0 -> 3, 0 -> 4, 2 -> 5), with no under share growing. That is the overshoot
the user ruled out. With it off the goldens and the ratchet are unchanged.

**Tests.** `TestDecodeC39Readers_OnFromTheConstructor` (saturation) holds the tail on and the fill and the prior
off; the slo `TestTPOTAnalyticTail_SwitchOnFromConstructor` holds the tail on. Both fail on `cfcf01826`'s
constructors. `TestTPOTAnalyticTail_SizesAtTheMeanThatMeetsThePercentile` and the slo `TestTPOTAnalyticTail_MeanTarget`
pin the tail off in their off arms; `TestPlannerSwitches_OffFromTheConstructor` no longer lists it. The golden
switch table names the tests that hold the tail.

**The export's vocabulary.** With the fill on, a decode variant's `K2Source` reads `planner-fill`, which the
learned-state export's vocabulary did not hold, so `learnreplay.Export` of a recording the fill priced wrote
nothing (`TestEngine_TheLiveWorkloadWinsOverTheFlags` failed with the fill on). The word is added (a bug fix, no
switch); the fill is on in the planner and may be turned on in a controller.

**The class prior's restart overshoot.** The probe's engine states no MoE, so its class is `unknown`: ratio
2.8006, mu band factor 1.711. Its true line is B 0.119, A 0.6. A controller restarted with no snapshot has no line
and none to borrow, so the prior prices decode from its first cycle, anchored at the latest readings: at fill 0.594
(before the step) the prior line is A 0.500, B 0.1785, ITL 0.518 at the pricing fill 0.68 against a true 0.527; at
0.95 (saturated) A 0.527, B 0.188, ITL 0.547. The line is within 4 %; the division by 1.711 prices mu at 0.56 to
0.59 of the truth, 29 to 30 replicas for a need of 17 before any queue term. Nothing measured stopped it: on the
cycle the step saturates the replicas the restarted process has no reading of its own, `useDerived` takes the
derived figure while the own reading has fewer than 2 samples, and the drain price's growing region took the
minimum of the floor's mu and the first read.

**The fix** (no switch; the prior stays off). A figure on the class prior never orders below a measured rate of the
variant's own:
- `classPriorMu` marks its figure `whatif.DerivedMu.FloorAtMeasured`, and `pricedDerivedRate` prices it at the
  higher of the figure and the variant's own reading, however thin;
- the floor's term reads such a figure raised to the role's first read at the batch cap, haircut as before two
  readings (`classPriorAtFirstRead`, `capacity.ReplicaCapacity.SaturatedThroughputClassPrior`);
- the drain price's growing region takes the higher of the floor's mu and the haircut first read for such a role,
  not the lower.

Peaks of the restart before the step (need 17, ceiling 1.5 need + 1 = 26.5), prior on, in
`TestClosedLoopProbe_AClassPriorRestartBeforeALoadStepStaysUnderTheCeiling`:

| Start | Prior off | Prior on, before the fix (negative control) | Prior on, fixed |
| --- | --- | --- | --- |
| default | 30 | 44 | 26 (15 s under need, off 0 s) |
| 15 s | 23 | 31 | 24 |
| 90 s | 23 | 41 | 25 |
| 463 s | 24 (final 23, over the bound) | 38 | 27 (final 17) |

At 463 s the fixed run peaks one replica over the ceiling, and ends at need where the run with the prior off ends
over the bound; the test asserts the ceiling below `learnertest.ColdStart`, and at 463 s a final no higher than
the prior off and a peak at most one over the ceiling. The first two fix steps alone (the reading floor and the
drain) moved only the default start (44 -> 31): the order is placed on the step's first cycle, by the floor's term.

**With the fix, the prior on from the constructor** (diag tree only, never committed; cluster runner, `go test -v`
of saturation): 12 failures, 8 top-level. Two are the default's own tests (`TestPlannerSwitches_OffFromTheConstructor`,
`TestDecodeC39Readers_OnFromTheConstructor`). Four state the prior-off behaviour and would
need pinning (`TestClosedLoopProbe(AtStarts)_AControllerRestartBeforeALoadStepSettlesAtNeed`'s negative controls,
`TestQueueDrain_StartProbesOnAndOff`'s controls, `TestITLAdaptiveBandFloor_ALowFillFleetLearnsItsLine`,
`TestServiceRateSignal_NoLineButSamples`, which reads a derived figure where there is no line). Two are real: the
restart probe at the 463 s start peaks 27 against 24 without the restart, and `TestLearnerProperties`
`liveness/floor/closed-loop-restart-before-step-start-15s` (direct routing) peaks 28 over the ceiling 26.5
("a new failure. Fix the learner"). So the prior stays off; the fix narrows its overshoot but does not clear it.

**Verified** on the committed tree (the three code commits; the diff from `cfcf01826` is byte-identical to the
tree checked). On a WSL LF clone (`~/work-sw1209b`, GOMAXPROCS 4, GOMEMLIMIT 6GiB): gofmt 0 of 2911 files, `make
build` rc 0 with no file changed by it, golangci-lint 2.9.0 0 issues, `make learner-goldens-check` rc 0 (no golden
moved). The suites on the cluster runner (`go test -v`, run `sw1209b-c1-suites`):

| Package | Specs | Tests passed | Skipped | Failed |
| --- | --- | --- | --- | --- |
| internal/signals/itl | 157 of 157 | 145 | 0 | 0 |
| internal/signals/whatif | 78 of 78 | 735 | 0 | 0 |
| internal/signals/capacity | 109 of 109 | 155 | 0 | 0 |
| analyzers/saturation | 489 of 489 | 1045 | 0 | 0 |
| analyzers/slo | 113 of 113 | 285 | 0 | 0 |
| internal/whatifapi | - | 444 | 0 | 0 |
| analyzers/learnreplay | - | 343 | 1 (`TestOnlineLatency_ReplayCoverage`, as before) | 0 |
| cmd/capacity-planner | - | 630 | 0 | 0 |

`TestGoldens_TheSwitchRuns` and `TestEngine_TheLiveWorkloadWinsOverTheFlags` pass; the sizing round trip's ratchet
passes unchanged. The fixed restart probe's peaks in that run: 26, 24, 25 and 27, as in the table above. Negative
control: the same test on the tree before the fix fails all four starts (44, 31, 41, 38).

**Did not run:** envtest, e2e, a live GPU run (the cluster runner ran only the Go suites, CPU only).
