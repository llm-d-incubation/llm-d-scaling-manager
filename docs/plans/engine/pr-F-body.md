Refs #540, #551, #587, #169

A closed-loop run should not start cold. A new controller relearns capacity,
throughput and the latency line from nothing, and until the fleet saturates
again it orders fewer replicas than it should. This PR lets it start from a
**seed**: learned state fitted from an earlier run, read once, read-only,
through the existing learned-state snapshot path. It also puts the load the
decision was made at on the `scaling-decision` line, so a run can be scored
from the log alone.

## Proposed Changes

- :gift: **`LEARNED_STATE_SEED`** names a ConfigMap in the controller's
  namespace. The controller reads it once, on its first cycle, after its own
  snapshot, and never writes to it. It works with `LEARNED_STATE_SNAPSHOT` on
  or off. The seed is the snapshot's own document, so it goes through
  `RestoreLearnedState`, marked `LearnedState.Seed`. Online learning goes on
  from what it installs. The log line names the seed's SHA-256 (`seedDigest`),
  so a run says which seed it started from.
- :gift: **Keyed by the engine-configuration fingerprint.** Per variant, a
  seed is installed only when the variant runs the whole configuration it was
  fitted under, read completely (`EngineParams.Fingerprint`, `Complete`). This
  is the key from the `feat/engine-config-identity` work (cb8e989cb), already
  in this tree in its later form, used here as it is. Under any other
  configuration, the same arguments on a new image included, nothing is
  installed. Not even a lower-only figure: a seed is a fit of some other run.
  The analyzer logs `learned-state seed ignored`, and
  `llmsm_learned_state_restores_total` counts it under a new `outcome`,
  `seed-ignored`. A variant whose own snapshot entries were restored keeps
  them (`seedSkipped`).
- :gift: **A seed carries fitted figures only.** Lower bounds, previous
  figures, forget marks, windows put aside for a rollback and the Pods a start
  estimate counted are left out (`seedable`). Seed entries still pending are
  never exported as the controller's own memory, so a restart reads them from
  the seed again, as a seed.
- :gift: **`capacity-planner seed`** writes a seed ConfigMap from a learner
  recording. It replays the recording through the controller's analyzers
  (`learnreplay.LearnedStateFrom`), at the switches the controller runs
  (`--switches`, as `LLMSM_ANALYZER_SWITCHES`), not the planner's. It writes
  the analyzer's own `ExportLearnedState` in the snapshot's document
  (`steadystate.LearnedStateSeedConfigMap`). A seed over the document bound is
  refused, never trimmed. A snapshot ConfigMap copied from another controller
  also works as a seed.
- :gift: **`scaling-decision` carries the load**: `rate` (the router's
  request rate, req/s), `meanPromptTokens` and `meanOutputTokens` (the mix,
  request-weighted, as the saturation analyzer reads it: no warm-pool bridges
  in the prompt mean, no prefill in the output mean) and `degradedPods`. No
  detector counts degraded Pods yet, so `degradedPods` is always `"unknown"`,
  never a `0` that would read as "none". The contract flag on the same line is
  PR E's, not this PR's.

Entities added (user rule: extend existing entities): one config key, fields
on `LearnedState`, `RestoreReport`, `RestoredVariant` and
`ModelScalingRequest`, one `outcome` label value, one CLI subcommand. No new
package, learner, analyzer or metric family. Why each, in
`docs/plans/engine/model-port-1208.md`, "Entities added".

Not done here: the B6 physics key (engine version, speculative config, P/D
topology, router regime). The seed uses the fingerprint as it is; when B6
widens the key, the seed follows it, since it is the same key.

Seed clocks age like the snapshot's: a seed made long before the run loses
entries past their horizons (`aged` on the log line). Make it shortly before.

## How it was checked

On an LF clone under WSL, GOMAXPROCS=2, GOMEMLIMIT=4GiB:

- `make learner-goldens-check`: 23 fixtures replayed, 58136 golden rows
  compared, no change. (The first run moved six `learned-state.csv` goldens
  with a `Seed` row; the new fields now carry `learnrec:"omitzero"`, and none
  moves.)
- saturation: the seed specs, 10 of 489 ran, 10 passed; the whole package
  passes.
- steadystate, with envtest: 239 of 241 specs passed (2 skipped, as before);
  754 Go tests passed, 0 failed.
- config, metrics, allocation: pass. capacity-planner, targeted (seed, help,
  usage): 5 passed.
- Negative controls, each rule broken in turn, seed specs only: no key gate,
  7 of 10 fail; no own-entries rule, 1 fails; pending seed exported, 1 fails;
  no fitted-only filter, 1 fails.
- gofmt, `make build` and the pinned golangci-lint on the committed tree.

## goldens:

none

### Pre-review Checklist

- [ ] **E2E tests** for any new behavior. Unit and envtest-free tests only:
  restore, key mismatch (arguments, image, unread configuration), own
  entries kept, fitted figures only, not exported while pending, no-seed
  identity, the engine's read path (once, after the snapshot, read-only,
  Forbidden retried, absent and other-version not), the CLI end to end on the
  `mu-paths` golden. The kind e2e for CL1 is PR G.
- [x] **Docs** updated under `docs/` for any user-facing impact
- [ ] **Proposal** under `docs/proposals/` for any new enhancement or change to
  existing behavior. Covered by `docs/plans/engine/model-port-1208.md`,
  sections 5 and 6.

**Release Note**

```release-note
The controller can start from learned state fitted on an earlier run: set
LEARNED_STATE_SEED to a ConfigMap in its namespace, made with
`capacity-planner seed`. A variant takes the seed only when it runs the engine
configuration the seed was fitted under. The scaling-decision log line now
carries the request rate, the mean prompt and output tokens, and degradedPods
("unknown" until a detector exists).
```

**Docs**

- `docs/reference/install-options.md` (Starting from a seed)
- `docs/reference/configuration.md` (`LEARNED_STATE_SEED`)
- `docs/reference/prometheus.md` (`seed-ignored` outcome)
- `docs/reference/cycle-log.md` (`scaling-decision` fields)
