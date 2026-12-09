Fixes #

C36, adopted 2026-12-08 for decode, replaces C31: one decode mean for the forward and the inverse, C26's analytic tail ratio on it, and new tail margins. Two bugs found while porting it are fixed here too: the planner refused every TPOT at or past the knee, and at a rate no fill carries.

C38 and C39, adopted the same day on top of C36, are ported into the same decode model: a two-regime step (one sequence steps faster than the batched line's intercept) and its pooling over other runs on the same hardware. With nothing pooled they price exactly as C36.

The saturation analyzer now records the windows the pool reads and exports them in its learned state, so PR F's seed carries them; the controller's analyzers and the capacity planner price decode on a seed's windows. With no seed nothing is pooled.

With decode C39 made final, `slo-tpot-analytic-tail` is on in the controller. `decode-at-planner-fill` and `decode-class-prior` stay off there: the controller does not scale down the replicas it starts with, so a count that overshoots at a start is never taken back. The class prior's restart overshoot is fixed here all the same, so it can be judged on its own.

**Merge order:** after PR F (`feat/cl1-f`, the learned-state seed), which this branch is based on.

## Proposed Changes

- :broom: Under the existing `slo-tpot-analytic-tail` switch (no new switch):
  - the tail margins are now m90 0.044 and m95 0.0535 (C31 used 0.0265 and 0.065);
  - the planner's TPOT at a load reads the tail at m = 0 (`AnalyticTail.Centre`), and the inverse keeps m_q;
  - the planner's tail counts running sequences at the decode's own KV per request, so the tail and the forward's fill read the same sequences.
- :bug: Past the knee, and at a rate no fill carries, `SLOAtReplicas` refused the TPOTs along with the rate. The rate is still refused. The mean and percentile TPOT are now answered at the saturation fill, flagged `LatencyAtLeast`, `AnsweredRefusal`, `RefusedSaturated` (`whatif.PastKneeFlags`). The answer contract reads them as infeasible. The prefill-share path answers the same way.
- :bug: The planner report and the API's concurrency read such a figure through `whatif.PastKnee`: a target is never judged met there, and the concurrency stays unbounded.
- :bug: The planner page had no words for the `AnalyticTPOTTail` flag (`TestPageNamesEveryFlag`).
- :sparkles: C38, the two-regime decode step, in the existing line learner and decode model (no new switch; a validated model change):
  - `itl.SingleStepFraction` (pi1, the share of busy steps running one sequence) and `itl.SequenceReadings.SingleStepShare` (a window's own eps, identified only where the window spans both regimes);
  - `whatif.Decode.SingleStepShare`: the step reads B (1 - eps pi1(n)) + A k; the fill at a rate iterates the closed form to its fixed point, the TPOT inversion bisects, and the analytic tail's mean-to-fill map and floor read eps.
- :sparkles: C38's and C39's pooling, on the existing decode class prior: `whatif.PooledStepShare` (the median eps over other runs' windows on the same accelerator, GPU count and model; 0 with fewer than two) and `whatif.PooledDecodePrior` (the class prior's ratio pooled within hardware, else over all hardware, else the class table).
- :sparkles: The pool, wired (no new switch):
  - the saturation analyzer keeps each decode variant's readings by running sequences over the ITL window and, once a window, records a `whatif.PriorWindow` on its hardware (accelerator, GPUs, model): its own eps where the readings identify one, and its line's slope over intercept where the line is a fresh full fit;
  - the windows go out in the learned state (`LearnedState.PriorWindows`, `RestoreReport.PriorWindows`), at most 64, aged by `BucketRetention`, and travel in PR F's seed;
  - only a seed's windows are priced, as the reference prices a run on other runs' windows: `SaturationAnalyzer.StepShare` (eps, `whatif.PooledStepShare`) and `PooledClassPrior` (`whatif.PooledDecodePrior`). The analyzer's own windows, and those its own snapshot restores, are written again and price nothing;
  - eps reaches the saturation analyzer's analytic tail and planner-fill decode, the slo analyzer's analytic tail and decode (`slo.Analyzer.WithStepShares`, from the engine and the replay), and the capacity planner's decode (`learnreplay.VariantState.StepShare`); the pooled class prior reaches the saturation analyzer's and the planner's fallback line (`VariantState.Hardware`, `PriorWindows`, `PriorRun`).
- :broom: The slo analyzer's analytic tail takes the cycle's input rather than its rows, so it reads eps itself.
- :bug: The backtest scored a TPOT answered past the knee against the measured TPOT. It now leaves it unscored, `pastKnee` (`whatifapi.Figure.PastKnee`, a lower bound with no ratio to score), counts the step as answered and adds its measurement to the past-knee band; the self-check counts it as overloaded, and the planner's backtest table prints it so, as before the fix.
- :broom: `TestTTFT_EveryModelFlagIsListedOrOffThePath` lists the `AnalyticTPOTTail` flag off the TTFT path.
- :broom: The learner-golden switch table lists the tests that hold `slo-tpot-analytic-tail` (`TestGoldens_ASwitchNoGoldenMovesIsHeldByItsTests`).
- :warning: `slo-tpot-analytic-tail` (saturation and slo) is on from the constructors, as in the planner. It moves no learner golden: no golden policy states a TPOT percentile. `LLMSM_ANALYZER_SWITCHES` turns it off. `TestDecodeC39Readers_OnFromTheConstructor` and the slo `TestTPOTAnalyticTail_SwitchOnFromConstructor` hold the defaults, and both fail on the parent's constructors.
- :bug: A decode variant priced at the planner's fill has `K2Source` `planner-fill`, which the learned-state export's vocabulary did not hold, so `learnreplay.Export` of a recording the fill priced wrote nothing. The word is in the vocabulary now.
- :bug: The decode class prior no longer orders below what the variant measures. A controller restarted just before a load step priced decode at the prior's mu band (1.711 for the `unknown` class) on the cycle the step saturated its replicas, and ordered 31-44 replicas for a need of 17. A figure on the prior is now floored at the variant's own reading (`DerivedMu.FloorAtMeasured`), at the role's first read at the batch cap in the floor's term (`classPriorAtFirstRead`), and in the drain price. The restart probe now peaks at 24-26 (ceiling 26.5), and at 27 at a 463 s start, where it ends at need and the run with the prior off ends over the bound (`TestClosedLoopProbe_AClassPriorRestartBeforeALoadStepStaysUnderTheCeiling`, which fails without the fix). The prior stays off in the controller.
- Parity: `TestC36Parity` compares Go with the C36 reference on 4 fleets, within 1e-6 relative:
  - 40 forward figures, 8 of them past the knee;
  - the floor and the knee;
  - 8 inverse rates, with the mean at each.

  On the parent commit the same test fails 25 checks.
- Parity: `TestC38C39Parity` compares Go with the C38/C39 reference (`jf_c39.py`) within 1e-6 relative:
  - pi1 at 11 batches; eps on 10 synthetic windows (5 identified), pooled per window (6 nonzero, 1 falling back to all hardware), and the pooled prior ratio;
  - 6 fleets: C36's four at eps 0.056, an H100 one-pod low-load fleet at the pooled eps, and an H200 fleet at eps 0: 66 forward figures (12 past the knee), the floors, knees and 12 inverse rates with the mean at each.

  On the parent's pricing (the new fields and functions present, no price reading eps) it fails 106 checks: 56 floors, 24 forward TPOTs, 24 means and 2 inverse rates, all in the five fleets with eps; the eps-0 fleet passes.
- Wiring tests, each failing with its reader's call zeroed: a seed's windows reach the saturation tail (`TestStepSharePool_WindowsToSeedToPricedTPOT`), the planner-fill decode (`TestStepSharePool_PlannerFillPricesTheEps`) and the class prior (`TestStepSharePool_ClassPriorPooled`); the slo analyzer's tail and decode (`TestStepShare_ReachesTheTailAndTheDecode`); the planner's decode and fallback prior (`TestStepShare_ReachesThePlannersDecode`, `TestStepShare_ThePlannersFallbackPriorIsPooled`); and end to end, a `capacity-planner seed` document pools a controller's class prior when read as a seed and not when read as its own snapshot (`TestStepShare_SeedCarriesTheWindowsTheControllerPools`).
- :bug: eps was counted twice where a line's readings sit near one sequence: the line was fitted without eps and priced as B (1 - eps pi1(n)) + A n, so its B blended the batched and the single-sequence intercepts and the price cut the step again (TPOT 0.4-3.6% low). As the reference does (`jf_c39.py` `negpost`), each line is now fitted with eps: a fitted line keeps its least-squares moments (`itl.StepMoments`) and every pricing site solves the eps-aware fit at its eps (`StepMoments.LineAt`); at eps 0, or with no moments, it is the line to the bit. No switch (a bug fix):
  - the line by sequences keeps each group's mean pi1 (`SequenceLine.LineAt`, `DeflatedAt`), read by the planner's sequence axis;
  - the tracker records each band reading's sequences (`Observation.Sequences`, `Admission.Drafts`, `Admission.PerTokenRows`), and a full fit keeps its moments (`Reading.StepMoments`, `Refitted.StepMoments`); the saturation tail and planner-fill, the slo tail and TTFT decode, and the planner's decode read the refitted line;
  - no learned-state field changes: a restored line is pinned and never had moments, so an old snapshot prices as before.
- Golden: `TestStepShareFitGolden` checks the five cases of `goport/eps_fit_doublecount.py` against the reference fit at 1e-6 relative. With the parent's pricing it fails 3 of them (TPOT -1.5%, -3.6% and -0.44% at one sequence). Wiring tests for the tracker, the saturation and the slo sites each fail with their refit removed.

## goldens:

- `at-replicas-staircase.golden` - TPOT at 100% of the knee answered at saturation, was refused; flags gain the three past-knee flags
- `at-replicas-staircase.json.golden` - same, in JSON
- `at-replicas-decode-only.golden` - same
- `at-replicas-shapes.golden` - same
- `at-replicas-experimental-ttft.golden` - same
- `lower-bound-knee-at-replicas.golden` - same
- `never-queued-at-replicas.golden` - same
- `replicas-to-slo-no-histogram-analytic.golden` - TPOT p90 down from 3.60 to 3.51 ms, the forward read at m = 0

C38/C39, the eps refit and the backtest fix move no planner golden: eps is 0 wherever nothing was pooled, which is every golden, and no backtest golden holds a TPOT past the knee.

Three learner goldens gain rows, and no existing row changes:

- `learnreplay/testdata/goldens/acceptance/learned-state.csv` - +2: each export gains a `PriorWindows` row
- `learnreplay/testdata/goldens/engine/learned-state.csv` - +2: same
- `learnreplay/testdata/goldens/mu-paths/learned-state.csv` - +9: same

Each window in them carries a line's ratio only (no recording identifies an eps), from the run's own windows, which price nothing.

### Replay summary

No learner decision moves: the analytic-tail switch, now on in the controller, reads only a TPOT objective at a percentile, which no golden policy states; the class prior's fix acts only with the prior on, which it is not in the controller; and no golden recording starts from a seed, so nothing is pooled. The learned-state exports gain the windows above. Each planner golden above moves in its 100%-of-knee row only, and that row is still marked SAT with an unbounded concurrency. `replicas-to-slo-no-histogram-analytic` moves because the forward now reads the tail without the margin.

### Pre-review Checklist

- [ ] **E2E tests** for any new behavior (none: the planner and what-if, the analytic tail now on in the controller, and a class-prior fix behind a switch off by default; covered by unit, closed-loop probe and golden tests; no live GPU run)
- [x] **Docs** updated under `docs/` for any user-facing impact
- [ ] **Proposal** under `docs/proposals/` for any new enhancement or change to existing behavior (not needed: a model update under an existing switch, plus bug fixes)

**Release Note**

```release-note
The capacity planner now prices TPOT past the decode knee at saturation, a lower bound flagged LatencyAtLeast and RefusedSaturated, instead of refusing it, and its backtest scores such a figure as overloaded. Under slo-tpot-analytic-tail, the TPOT tail margins are 0.044 (p90) and 0.0535 (p95), and the TPOT the planner predicts at a load reads the tail without the margin. A learned-state seed now carries the earlier run's decode windows, and a decode variant on the same hardware prices its single-sequence step and its starting latency line on them. The controller now has slo-tpot-analytic-tail on by default: a TPOT objective stated at a percentile is sized at the mean that meets it on the analytic tail, not as a mean of its target. Set slo-tpot-analytic-tail=false in LLMSM_ANALYZER_SWITCHES to turn it off.
```


**Docs**

- docs/reference/configuration-advanced.md (the `slo-tpot-analytic-tail` row, and why the planner fill and the class prior stay off)
- docs/reference/scaling-policy.md (TPOT at a percentile)
- docs/reference/install-options.md (starting from a seed: the decode windows)
