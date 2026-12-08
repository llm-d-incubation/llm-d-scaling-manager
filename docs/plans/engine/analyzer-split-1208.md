# Analyzer split audit (2026-12-08)

Agent plan. Plan only: no code moves in this note. Branch `feat/cl1-c36`, cut from `feat/model-port-cl1`
(`c8490fc49`). Line numbers are at that commit.

## The proposal

- **Saturation** owns knees and gates: capacity, k1/k2, the knee rate, the gate onsets, the learned state behind
  them.
- **SLO** owns latency at a load (forward) and replicas-to-SLO (inverse), for TTFT and TPOT.
- **Throughput** owns demand: the arrival rate and its forecast over the actuation horizon.
- SLO and throughput **use** saturation's results (capacity, knees, learned state); they do not re-derive them.

Rule for every move below: existing entities only (packages, analyzers, learners, switches, flags). No new
package, analyzer kind, learner type or metric family.

## 1. Today's code against the proposal

### 1.1 Which analyzer sizes

| Fact | Where |
|---|---|
| The SLO analyzer's result is dropped before sizing: it only observes | `internal/engines/steadystate/engine_v2.go:1585-1591` (`eligibleEntries` excludes `domain.SLOAnalyzerName`); comment at `:1524-1527` |
| Saturation sizes when the policy lists it; throughput sizes when enabled | same function; the composite prices each role in the frame that needs more replicas, `steadystate/composite.go:50-57` |
| A TPOT target sizes decode **only through saturation**, and only with the SLO analyzer listed | `saturation/k2_itl_bound.go:218` `sloTPOTTarget` (0 unless `cfg.SLO.TPOT` set and `SLOAnalyzerListed()`) |
| ... via the k2 bound at the objective, `k2-batch-held-at-itl-target`, **on** in the constructor | `saturation/analyzer.go:1073`; applied at `saturation/analyze.go:960` through `c.tpotMeanTarget(...)` |
| ... via the planner fill, `decode-at-planner-fill`, off in the constructor, on in the replay | `saturation/decode_planner_fill.go:349`; `learnreplay/state.go:977` |
| The percentile objective becomes a mean target on the analytic tail, `slo-tpot-analytic-tail`, off in both constructors, on in the replay | `saturation/tpot_analytic_tail.go:26,33`; `slo/tpot_analytic_tail.go:30,38`; `learnreplay/state.go:978,992` |
| A TTFT target sizes nothing. `slo-ttft-sizes-prefill` (off) computes a prefill count, which is then dropped with the rest of the SLO result | `slo/ttft_prefill_ask.go:40` |

So the last report's claim holds: the SLO analyzer only observes, and the TPOT target sizes decode through
saturation.

### 1.2 Which model code each analyzer calls

| Analyzer | Calls (shared packages) | Does not call |
|---|---|---|
| saturation | knee: `whatif.KneeRate` (`decode_planner_fill.go:453,459`), `whatif.FleetKneeOf` (`resource_knees.go:390,409`), k1/k2 (`replica_capacity.go:657,666`); TPOT to fill: `whatif.RateForTPOT` in `plannerFill` (`decode_planner_fill.go:441-448`), `whatif.NewAnalyticTail`/`MeanFor` (`tpot_analytic_tail.go:50,55`); mu: `whatif.DeriveMuAtCap` (`moe_busiest_rank.go:127`), `whatif.CapacityTokens`; line: own `itl.NewTracker` (`analyzer.go:984`); prefill: builds `prefill.Estimate` and stashes it (`prefill_observe.go:388,399`) | any TTFT or gate pricing; `SLOAtReplicas` |
| slo | TTFT: `whatif.RateForTTFT`, `TTFTAt`, `TTFTMeets` (`ttft.go:527-540`), `AnswerRefusedLatency` (`ttft_prefill_ask.go:119`), the gate inside whatif (`ttft_gate.go:88-147`); TPOT: `whatif.PriceTPOT` (`analyzer.go:880`), `ReachableFill`/`ReplicaTokenRate`/`RealisedFill` (`:906-916`), `Decode.MeanTPOT` (`tpot_mean.go:125`), `NewAnalyticTail` (`tpot_analytic_tail.go:48`); line: own `itl.NewTracker` (`analyzer.go:439`); prefill: **reads saturation's** estimate through `PrefillEstimates` (`slo/prefill_estimates.go:31`) | `KneeRate`, `RateForTPOT`, `SLOAtReplicas`, `GateOnset` |
| throughput | itl only: own `itl.NewTracker` (`analyzer.go:197`), supply at the fixed `itl.DefaultKSat` 0.85 (`analyzer.go:608,1020`); demand `ArrivalRate x OL` (`analyzer.go:735`) plus queue drain | whatif, prefill; any saturation result |

### 1.3 Planner against controller

- The planner's replay (`learnreplay/replay.go:122,143,157`) runs the **same three analyzers**, with
  `PlannerSwitches` on top. Its questions then price on the same whatif functions the analyzers would:
  `RateForTPOT` (`cmd/capacity-planner/rate.go:174`), `KneeRate`, `SLOAtReplicas` (`replicas.go:200`,
  `freeze.go:399,464`), `RateForTTFT`, `TTFTAt`.
- In the controller, `SLOAtReplicas` has no caller, and `KneeRate`/`RateForTPOT` run only inside saturation's
  `plannerFill` (off). So the forward question (latency at a load) is planner-only code today; the controller
  sizes on k2 at the target fill.
- Planner-only implementations (no controller counterpart): `internal/whatifapi/size.go` (the replica search),
  `cmd/capacity-planner/freeze.go`, `decode_fallback.go`, `itl_b.go` (`--assume-itl-b`), `decode_loop_gain.go`,
  `joint.go`, `experimental_*.go`, `always_answer.go`, and the learnreplay state flags `DecodeBurstFill`,
  `AlwaysAnswer`, `ComputedHit`.

## 2. Duplication

| # | Duplicated | Sides | Move (existing entities) |
|---|---|---|---|
| D1 | The ITL line is fitted three times | `saturation/analyzer.go:984`, `slo/analyzer.go:439` (`fitLine`), `throughput/analyzer.go:197`; with per-analyzer copies of `itl_per_token.go`, one-sided pricing, tier hysteresis, `path_counts.go`, output dispersion | Saturation's tracker is the one line; slo and throughput read it through an interface on the saturation analyzer, wired as `PrefillEstimates` already is (`steadystate/engine.go:507`, `learnreplay/replay.go:148`). Units need a check first: slo converts its rows per token (`slo/analyzer.go:847`, `perTokenRows`), yet `slo/tpot_mean.go:41-46` says its line is still fitted from step times on a speculating engine. Settle that before sharing the line |
| D2 | Decode capacity three ways | saturation k1/k2 + planner fill; slo per-replica capacity at the TPOT fill (`slo/analyzer.go:906-913`); throughput supply at a fixed 0.85 (`throughput/analyzer.go:998-1027`) | Throughput reads saturation's capacity (k2 and the knee) in place of `DefaultKSat`; slo reads saturation's knee for its forward |
| D3 | Shape / KV per request three ways | `saturation/fleet_shape.go`; slo `shape.New` (`analyzer.go:1415`); throughput `shapeTracker` (`analyzer.go:125`) | One fleet shape, saturation's, read by the others |
| D4 | Batch cap two ways | slo `pricedBatchCap` (`analyzer.go:924`, flags or annotation) against saturation's learned/declared cap (`batch_cap.go`) | slo reads saturation's cap |
| D5 | The analytic TPOT tail twice | `saturation/tpot_analytic_tail.go:33-59`, `slo/tpot_analytic_tail.go:38-56` | One helper in whatif that takes (line, capacity, KVreq, OL, spec) and returns the mean target; both analyzers call it. Small, and it removes the chance of the two sides drifting |
| D6 | Busiest-rank capacity | saturation computes it (`moe_busiest_rank.go`); slo does not (reads `KvUsageForITL`) | slo reads saturation's ratio |
| D7 | Learned k2/mu | slo and throughput read none of saturation's learned state (`slo/forget.go:127`) | not a duplication; it is the gap the proposal closes through D1-D4 |

Not duplicated: prefill mu (V_P, a) is already learned once in saturation and read by slo.

## 3. Freeze-4 components: where each lives, where it belongs

| Component | Today | Home under the proposal | Move |
|---|---|---|---|
| Gate regime as config | `config/slo.go:59` `SLOFlowControlEnabled`, read in `slo/ttft_fleet.go:270`; whatif's gate constants (`ttft_gate.go:85`). No "gate regime" identifier | **saturation** (gates), configured in the policy | Keep the policy key; saturation reads it beside its knees and publishes the onset. The regime also belongs in the learned-state key (B6, `model-port-1208.md` section 5) |
| Prefix hit pinned + pooled prefill | computed hit `whatif.PromptWindow.ComputedHit` (`prompt_spread.go:250`) used by saturation `fleet_shape.go`; pooled minutes `prefill.Cycle.FPooledMinutes` (`prefill.go:232`); V_P in `prefill/capacity.go`, produced in saturation | **saturation** (capacity: V_P at the hit) | Already there; slo keeps reading the estimate |
| Gate hold (`GateRow.Hold`, `GateOnset`) | `whatif/gate_hold.go`; test-only callers | **saturation** (the onset is a knee); slo reads the onset for its TTFT forward | Wiring is a model change (port plan section 5, step 2: needs a switch `ttft-pull-link-capacity` and a scored check). After the rc |
| CB lockstep pod | only the MoE DP lockstep (`capacity.EngineParams.LockstepMoE`, `capacity/model_config.go:302`; saturation `moe_busiest_rank.go`) | **saturation** (busiest-rank capacity) | Extend the busiest-rank ratio; no new type. After the rc |
| Cap gate | absent; nearest the batch-cap switches (`saturation/batch_cap.go`) and `cap-at-*` (`resource_knees.go:52`) | **saturation** (a knee row) | A resource row in `resource_knees.go`. After the rc |
| Burst over the actuation horizon (#229) | absent; nearest the backlog drain horizon (`saturation/throughput_floor.go:772`), `ModelBurstEnds` (`steadystate/utilization_share_actuate.go:1037`), `whatif.Decode.ArrivalCV2` (planner-only) | **throughput** (demand) | Throughput forecasts the peak rate over the horizon; saturation and slo price at it. After the rc |
| C29 in-flight state | `whatif/decode_inflight.go`; test-only callers | **slo** (the next-cycle forward from the measured state) | Port plan step 4: adapter from `ReplicaMetrics.OutputTokensBuckets`. After the rc |
| C36 (decode tail, one mean) | `whatif/decode_tail.go` + the two `tpot_analytic_tail.go` (D5) | model in **whatif**; the forward in **slo**, the inverse (replicas to SLO) in **slo**, sizing through saturation's capacity | This branch: C36's margins, the forward at m = 0, bug fixes (a) and (b). D5 can follow |
| Answer contract | `whatif/answer_contract.go` (test-only); `always_answer.go` behind `slo-always-answer` (slo TTFT, planner) | **slo** (every forward and inverse answer) | PR E in the port plan: wrap the sizer's answer, flag on `scaling-decision` |
| Degraded-pod detector | absent; nearest saturation's slow-pod rule (`saturation/mu_slow_pod.go`) | **saturation** (a pod's capacity) | A per-pod reading beside the slow-pod rule; publish through the existing decision log. After the rc |

## 4. What the split needs, in order

1. **SLO sizes.** Drop the SLO exclusion in `eligibleEntries` only once slo's inverse reads saturation's capacity
   (D2) and its line (D1); until then the TPOT target keeps sizing through saturation (`k2ITLBoundAt`), which is
   correct and tested. Moving it is a controller behaviour change: a switch, off, on in the replay.
2. **One line (D1)** and **one shape (D3)**: the biggest removal of code, and the precondition for (1). Learner goldens
   move only where slo's or throughput's line differed from saturation's; each move gets explained.
3. **Throughput reads saturation's capacity (D2)** and owns the burst over the horizon (#229).
4. **D5** (one analytic-tail helper): mechanical.

## 5. Before the rc (Dec 11 12:00Z) and after

| Item | When | Why |
|---|---|---|
| C36 margins, forward at m = 0, bug fixes (a) and (b) | **before** (this branch, PR H) | small, switch-scoped or bug fixes, goldens from the reference |
| D5 one tail helper | before, if PR H is green by Dec 9 18:00Z | about 1 h, no answer moves |
| Answer contract on the sizer + flag on `scaling-decision` (PR E) | before, if a second agent takes it Dec 9 | already planned |
| D1 one line, D3 one shape, D4, D6 | **after** | each moves learner goldens; needs two review rounds and a replay |
| D2 throughput on saturation's capacity, #229 burst horizon | after | controller behaviour change: switch, replay, live run |
| SLO sizes (drop the exclusion) | after D1-D2 | depends on them |
| Gate hold wiring, cap gate, CB lockstep, C29 adapter, degraded-pod detector | after | model changes needing scored checks |

## Entities added

None. This note proposes moves between existing analyzers and reuses the existing estimate-sharing interface
pattern (`PrefillEstimates`) for D1-D4.
