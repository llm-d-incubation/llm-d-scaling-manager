Fixes #

C36, adopted 2026-12-08 for decode, replaces C31: one decode mean for the forward and the inverse, C26's analytic tail ratio on it, and new tail margins. Two bugs found while porting it are fixed here too: the planner refused every TPOT at or past the knee, and at a rate no fill carries.

C38 and C39, adopted the same day on top of C36, are ported into the same decode model: a two-regime step (one sequence steps faster than the batched line's intercept) and its pooling over other runs on the same hardware. With nothing pooled they price exactly as C36.

**Merge order:** after PR F (`feat/cl1-f`, the learned-state seed). This PR adds the pool's rows and functions; the seed that carries them to the controller and the planner is PR F's, and wiring them in is the next PR.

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
- :bug: The backtest scored a TPOT answered past the knee against the measured TPOT. It now leaves it unscored, `pastKnee` (`whatifapi.Figure.PastKnee`, a lower bound with no ratio to score), counts the step as answered and adds its measurement to the past-knee band; the self-check counts it as overloaded, and the planner's backtest table prints it so, as before the fix.
- :broom: `TestTTFT_EveryModelFlagIsListedOrOffThePath` lists the `AnalyticTPOTTail` flag off the TTFT path.
- :broom: The learner-golden switch table lists the tests that hold `slo-tpot-analytic-tail` (`TestGoldens_ASwitchNoGoldenMovesIsHeldByItsTests`).
- Parity: `TestC36Parity` compares Go with the C36 reference on 4 fleets, within 1e-6 relative:
  - 40 forward figures, 8 of them past the knee;
  - the floor and the knee;
  - 8 inverse rates, with the mean at each.

  On the parent commit the same test fails 25 checks.
- Parity: `TestC38C39Parity` compares Go with the C38/C39 reference (`jf_c39.py`) within 1e-6 relative:
  - pi1 at 11 batches; eps on 10 synthetic windows (5 identified), pooled per window (6 nonzero, 1 falling back to all hardware), and the pooled prior ratio;
  - 6 fleets: C36's four at eps 0.056, an H100 one-pod low-load fleet at the pooled eps, and an H200 fleet at eps 0: 66 forward figures (12 past the knee), the floors, knees and 12 inverse rates with the mean at each.

  On the parent's pricing (the new fields and functions present, no price reading eps) it fails 106 checks: 56 floors, 24 forward TPOTs, 24 means and 2 inverse rates, all in the five fleets with eps; the eps-0 fleet passes.

## goldens:

- `at-replicas-staircase.golden` - TPOT at 100% of the knee answered at saturation, was refused; flags gain the three past-knee flags
- `at-replicas-staircase.json.golden` - same, in JSON
- `at-replicas-decode-only.golden` - same
- `at-replicas-shapes.golden` - same
- `at-replicas-experimental-ttft.golden` - same
- `lower-bound-knee-at-replicas.golden` - same
- `never-queued-at-replicas.golden` - same
- `replicas-to-slo-no-histogram-analytic.golden` - TPOT p90 down from 3.60 to 3.51 ms, the forward read at m = 0

C38/C39 and the backtest fix move no golden: eps is 0 wherever nothing was pooled, which is every golden, and no backtest golden holds a TPOT past the knee.

### Replay summary

No learner golden moves: the switch is off in the controller, and no golden policy states a TPOT percentile. Each planner golden above moves in its 100%-of-knee row only, and that row is still marked SAT with an unbounded concurrency. `replicas-to-slo-no-histogram-analytic` moves because the forward now reads the tail without the margin.

### Pre-review Checklist

- [ ] **E2E tests** for any new behavior (none: planner and what-if only; covered by unit and golden tests)
- [x] **Docs** updated under `docs/` for any user-facing impact
- [ ] **Proposal** under `docs/proposals/` for any new enhancement or change to existing behavior (not needed: a model update under an existing switch, plus bug fixes)

**Release Note**

```release-note
The capacity planner now prices TPOT past the decode knee at saturation, a lower bound flagged LatencyAtLeast and RefusedSaturated, instead of refusing it, and its backtest scores such a figure as overloaded. Under slo-tpot-analytic-tail, the TPOT tail margins are 0.044 (p90) and 0.0535 (p95), and the TPOT the planner predicts at a load reads the tail without the margin.
```


**Docs**

- docs/reference/configuration-advanced.md (the `slo-tpot-analytic-tail` row)
