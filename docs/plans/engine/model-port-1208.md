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
| 4 | C29 measured in-flight state (`dt26/c29/c29.py` `admitted`, `r_model`, `surv_law`) | `whatif.InflightState`, `whatif.InflightTail`, `whatif.SurvivorLaw` in `decode_inflight.go`; inputs already collected: `domain.ReplicaMetrics.RunningRequests`, `.TokensInUse`, `.OutputTokensBuckets` | model change (next-cycle forecast only) |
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

## Entities added

| Entity | Why no existing one carries it |
|---|---|
| `whatif.AnalyticTail`, `TPOTRatio.Analytic`, flag `AnalyticTPOTTail` | `TPOTRatio` holds learned numbers only; the analytic R_q is a function of fill, so it rides on `TPOTRatio.At` rather than a new pricing path |
| `whatif.SpecDecode` | no whatif type carried k and acceptance together |
| `whatif.GateRow`, `GateOnset` | the existing gate stage (`ttft_gate.go`) prices the wait past the onset, not the hold or the onset itself |
| `whatif.ContractAnswer`, `ContractFlag`, `Contract`, `ContractTriggers` | the existing flags qualify a rate; nothing gave a count with one of the four contract flags |
| `whatif.InflightState`, `InflightRequest`, `DecodeStepLaw`, `InflightTail`, `SurvivorLaw` | no measured-state forecast existed; `DecodeStepLaw` is the per-sequence step law the C29 reference states (the existing `itl.Model` is per fill) |
| `EngineParams.LongPrefillTokenThreshold`, `MaxNumPartialPrefills`, `PrefillChunking` | the flags were not read at all |
