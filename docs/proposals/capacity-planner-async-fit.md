# Capacity planner: fit in the background, price against a snapshot

**Status:** proposal, 2026-11-28. Nothing here is built. It extends
[the capacity planner](capacity-planner.md) and reads the evidence that
[shared evidence](shared-evidence-per-consumer-estimates.md) (#540) proposes to store.

**Audience:** contributors to `cmd/capacity-planner` (`serve.go`, `serve_inputs.go`, `serve_price.go`) and
`internal/whatifapi`. How the server is built today is in
[Capacity planner serve: internals](../developer-guide/capacity-planner-serve.md).

## The problem, from the page

Someone opens the planner and starts moving knobs. Today every step they take waits on work the server could
have done before they asked:

- **Opening a source replays it, every time.** `POST /v1/inputs` reads the recording, replays it, reads its
  series and fits the experimental models before it answers, and it does so again when the same source is
  opened a second time (`handleInputs` resolves before it looks anything up). On a lab recording that is 1 to
  4 s; with the v2 models at the guide's lab setting (`--experimental-ttft=v2 --experimental-tpot=v2` with a
  2 h fit window), 3 to 5 s; on a 24-hour production recording with the v2 models at the in-cluster setting,
  7 minutes. The in-cluster setting was measured on the production recording only.
- **The first move on a new fleet prices everything.** A new replica count, an assumption, or a first plan on a
  processor-sharing fleet prices 65 curve points and the limits at five corners of V_P and f before anything is
  drawn. That is 40 to 220 ms on most lab fleets, and 3 to 24 s on the fleets where processor sharing prices
  TTFT.
- **The page's own background questions compete with the user.** After the first plan the page asks for the
  report and two growth sizes (`startExecutive`). On the processor-sharing goldens one growth size took 6 to
  57 s, holding a plan slot.

The measurements are below. The user's ask is that the page always works with a fitted model, that fitting
runs elsewhere and updates it, and that what can be priced ahead of time is.

## Measured

Origin/main `d1e1e34e`, `capacity-planner serve` run in process with its real flags and handler, driven over
HTTP in the order the page sends its requests (`planner.js`: `start`, `loadInputs`, `plan`, `startExecutive`,
then the knobs, then size mode), one request at a time. One 22-core machine, one recording at a time, with
nothing else of the measurement running; other work on the machine held the load average at 9.5 to 14.3, so
at least 5 cores were idle beside the planner, whose pricing runs on one. Wall and CPU time agreed within 15%.
Recordings: the goldens' worked fleets (`ols-sweep` model-02, `throughput-sweep`), six lab recordings from two
GPU runs (P/D and aggregated arms), and one 24-hour production recording. Each request carries a CPU profile.
The harness and its rows are kept outside the repository.

Milliseconds, wall. "Lab" is the lab recordings that priced. "W2p" is the lab fleet whose `a` and ITL B the page
user must assume, and on which processor sharing prices TTFT. "PS" is the goldens' worked fleets with V_P
assumed. "Prod" is the production recording with the v2 models; its knobs were measured only in an earlier run
at load average 70, so they are process CPU from that run.

| Interaction | Lab, default | W2p, default | PS goldens | Lab, v2 (2 h fit window) | Prod, v2 |
| --- | --- | --- | --- | --- | --- |
| `GET /v1/sources` | 1-7 | 1-3 | 1-3 | 1-3 | 1-5 |
| `POST /v1/inputs`, first open | 1,030-3,030 | 3,710 | 375-650 | 3,220-3,920 | 416,000 |
| `POST /v1/inputs`, same source again | 1,010-2,960 | 3,630 | 310-460 | 3,030-4,100 | as first open |
| first `POST /v1/plan` | 8-84 | 4,770 (a and B assumed) | 5,090-6,270 (V_P assumed) | 39-74 | 2,070 |
| rate drag, each move | 4-11 | 80-224 | 42-128 | 6-13 | 150-300 (CPU) |
| target change | 9-94 | 101-134 | 1,790-3,060 | 10-60 | 870-1,120 (CPU) |
| replica-count change | 41-217 | 4,120-11,860 | 2,760-24,290 | 33-151 | 4,940-5,620 (CPU) |
| assumption change (V_P) | 34-154 | | 3,450-4,390 | 34-50 | 190-230 (CPU) |
| `POST /v1/size` | 13-178 | 373-427 | 670-25,930 | 12-192 | 1,340-1,460 (CPU) |
| page's growth sizes, each | 12-191 | 399-464 | 6,080-57,120 | 15-146 | 1,290-1,380 (CPU) |
| same scenario again (cache) | 1-3 | 1 | 2 | 1-2 | 1 |

Where the time goes, from the profiles (shares of the stage's CPU; they overlap):

- **Opening a source.** Decoding the recording is about half of it. `learnrec.Unmarshal` is 30 to 38% of the
  inputs CPU, and that includes the `json.Valid` it calls on what it decodes (`learnrec/decode.go`).
  `encoding/json.Valid` is 21 to 26% in all, and part of it sits outside `Unmarshal`: the reader validates each
  line a second time in `canonicalEnvelope` (`learnrec/read.go`). The profiles were not split by caller, so the
  decode share is at least `Unmarshal`'s 30 to 38% and at most the two added, 51 to 64%; the sum counts the
  nested part twice, so it is an upper bound, not the share. Validating each line once is a cheap win of its
  own, in phase C. The file is decoded once per pass, and there are four passes by default (the check, the
  model's resolve, the replay, the series) and six with the v2 models (their own series passes, 11 to 18%
  each). The analyzers' own replay work is 10 to 19%. On the production recording:
  decode 38%, replay 34%, `json.Valid` 26%, the v2 TPOT series 18%, the v2 TTFT fit 16% (69 s, of which its
  held-out folds 2%), the v2 TTFT series 11%, the series 10%, the check 3%, the self-check under 1%. The
  planner's own figures need about 47% of it; the rest is the v2 models' passes and fits.
- **Pricing a fleet.** On every fleet that prices TTFT, 96 to 98% of a new fleet's CPU is the processor-sharing
  tail (`whatif.tailQuantile`, of which the incomplete gamma functions are 63 to 66%). The curves are 55 to 96%
  of it and the limits' `RateForTTFT` bisection the rest. The five corners of V_P and f (`pricedFleet.corners`)
  are 50 to 77% of it, so the point alone would cost a half to a quarter of a new fleet. A target change
  prices the limits alone (96 to 97% `priceLimits`). A size is its search (46 to 62%) and the plan at its answer
  (38 to 54%).
- **The ITL bands.** `whatif.BootstrapLines` is up to a third of a lab rate drag's few milliseconds and under 10%
  anywhere else.
- **The switches on in `PlannerSwitches`.** Replay with them all on and all off took the same time within the
  noise on three recordings, two runs each (on 5.6 and 7.5 s against off 5.6 and 6.0 s; 5.2 and 6.1 against 4.5
  and 6.8 s; 5.6 and 5.8 against 5.6 and 5.7 s).
- **#526's held-out fold spread** (not on main; its planner-side files applied to main). On the lab recordings
  it changes nothing: the v2 TTFT model abstains before its folds run. On the production recording it takes the
  TTFT fit from 69 s to 153 s CPU (2.2x), its held-out scoring from 9 s to 88 s (10x): about +19% of that open,
  all of it on the request path today.

So the costs are of two kinds. Fitting is minutes on a real window and does not depend on the knobs. Pricing
is milliseconds to tens of seconds per fleet, depends on the knobs, and is a single core's work today.

## The design

Four parts, in the order they pay:

1. a **fitted-model snapshot** per source, built in the background and swapped in atomically;
2. **request-path pricing against the snapshot only**, the point first and the band after;
3. **pre-evaluation while idle** around the knobs on screen, which the size search reuses;
4. **in cluster, a warm start** from the controller's shared evidence (#540).

### 1. A fitted-model snapshot per source

The snapshot is what an `inputsEntry` holds today (`internal/whatifapi/server.go`): the inputs document, the
replayed state's pricer, the series, the mixture and decode series, the engine flags, and the fitted v2 TTFT
and TPOT models. It is already immutable and keyed by content (`inputsId`). What changes is who builds it and
when.

- **Keyed by the source and the request's fit options.** A source is a recording name or a Prometheus
  namespace with its window. A fit also depends on options each request may set: `handleInputs` takes the
  self-check, the TTFT and TPOT models, the TPOT minimum fit steps and the main TTFT options from the request
  (`server.go`), and `inputsId` is the content id of what they resolve to. So a snapshot's key is (source,
  model, fit options). Only the server-default options are fitted ahead of time. A request with other options
  is a key of its own: it takes the 202 path below for that key, and that key's snapshot counts against the
  same memory bound and ages out the same way.
- **When a fit runs.** A key is fitted when it is first opened. Once fitted, a recording's default key is
  refitted when the recording changes (size, modification time or file identity, as
  `recordingSource.unchanged` reads them), and an upload is fitted as it lands. With `--fit-at-start` the
  fitter also builds the default key's snapshot at server start for each recording in `--recordings` (in the
  order of the listing, newest first), under the start-up guard in Memory and CPU. Phase D ships
  `--fit-at-start` off; it is turned on by default only after a release with it measured in cluster. Which
  Prometheus sources refit on their own is bounded (see Memory and CPU). Every kind of background work has an
  off value (see "Flags"), so an operator can return to today's behaviour, with the lookup, without a
  rollback.
- **A recording still being written.** A file that grows changes size every cycle, so "rewritten" cannot
  mean "cancel and restart": a 7-minute fit would never finish. A fit reads the prefix that existed when it
  started (the size it read at start) and publishes it with its `to`. A change during a fit does not cancel
  it; it schedules one refit, debounced to `--refit-interval`, after the running fit ends. Only a file
  replaced (its identity changed) or truncated below the prefix cancels a running fit.
- **Staged.** A snapshot is published in stages, each a new version:
  1. **replayed:** the state, the series and the inputs document, enough for every planner figure (1 to 4 s
     lab; about half of the production recording's 7-minute open);
  2. **models:** the v2 TTFT and TPOT fits added (the rest);
  3. **checked:** the self-check added.
  A plan priced on stage 1 says the experimental models are still fitting; it does not price them as
  abstained. A later stage shares its predecessor's replayed state, series and pricer by pointer, and adds
  only what it fitted; nothing is copied. The planner's own caches (curves, limits, plans for the v1 models)
  carry over from one stage to the next of the same fit, since the v1 inputs do not change between stages and
  their keys hold the `inputsId`, which does not change either (below). A cache entry that reads a v2 model
  does not carry over: the stage enters the plan cache's key and the curves' key as one more field, set only
  when the entry was priced with a v2 TTFT or TPOT model, so those entries miss on the next stage and the v1
  entries hit.
- **Versioned.** A snapshot's id is the `inputsId` it would have today, plus its stage. The `inputsId` is the
  same for every stage of one fit, because it is the content id of the resolved source and the request's
  options (`server.go`), not of the fitted results; the stage tells the stages apart. Each carries
  `fittedAt`, the window it read (`from`, `to`, the last cycle) and the planner version. The source's
  *latest* is a pointer swapped atomically when a newer snapshot is complete; a snapshot is never edited.
- **One decode.** The fitter reads the file once, gunzipping and decoding each line once, and hands each
  event to every consumer (the check's hash, the model's resolve, the replay, the series, the v2 series) in one
  pass. Decoding is about half of an open today (see Measured: 30 to 64%, the profiles do not split it
  finer), done four to six times; decoding once instead of four times saves three quarters of it, so this
  alone should cut the replayed stage by a quarter to a half on the lab recordings. The memory rule stays: one
  line held at a time, never the file.
- **Yield points inside the read.** After phase C a stage is one pass, about 3.5 minutes on the production
  day, so a pass boundary is no place to yield. The single read checks the scheduler every 1,000 events or
  every 100 ms of the read, whichever comes first, and that is where a background fit pauses for a person's
  work (see Memory and CPU). Before phase C the passes are separate and the same check runs inside each.
- **Opening is a lookup, behind the same namespace check.** `POST /v1/inputs` looks the key up first. With a
  snapshot it answers from it in milliseconds (subject to the stage rule below); a second open never
  replays. Today the namespace check for a Prometheus source runs inside the resolve (`serve_price.go`,
  `src.namespaceAllowed`, wired in `serve.go`), and a lookup skips the resolve. So with `--auth=kubernetes`
  the SubjectAccessReview on the source's namespace runs on every lookup, every poll of a fit and every stage
  0 answer, before a snapshot or an error is answered. A background fit runs with the server's credentials
  and no request user; what it fits is only ever answered to a user who passes that check.

### What the API returns while the first fit runs

- **The 202 is opt-in.** Scripts and remote clients call `POST /v1/inputs` today and expect the inputs
  document in a 200. That stays the default. A client opts in with `Prefer: respond-async` (RFC 7240); the
  page sends it. The answer then says `Preference-Applied: respond-async`, so a client can tell.
- **Without the opt-in, a request waits for the stage that completes it.** Today's document carries the fitted
  models (`doc.TTFTModel`, `doc.TPOTModel`) and the self-check (`doc.SelfCheck`), and a stage-1 snapshot has
  neither. So a blocking request is answered only from the stage its options complete: stage 3 with the
  self-check on, stage 2 with it off and a v2 model asked for, stage 1 with neither. On an earlier stage it
  waits, as it does today, and gets 200 with today's bytes or the error; it never gets a partial 200. It
  still benefits: it joins the fit already running and gets the person-first priority below. If its key is
  dropped while it waits (see Cancellation), it gets the error that dropped it.
- **With the opt-in,** `POST /v1/inputs` on a key with no snapshot yet starts its fit (or joins it) and
  answers **202 Accepted** with `{"state": "fitting", "fitId": ..., "stage": "replay", "startedAt": ...,
  "expectedSeconds": ...}` and a `Location: /v1/fits/<fitId>` to poll. A poller never re-POSTs the body.
  - `GET /v1/fits/<fitId>` answers 200 with the same `state: fitting` body while the fit runs (200, not 202:
    it reads the same to the page and to proxies), 200 with the inputs document, exactly as the POST would
    answer it, once a stage is published, and the fit's error, with its status, once it failed.
  - A `fitId` is 128 random bits, so it cannot be guessed, and a poll runs the same namespace check as an
    open: a user denied the namespace gets 403 on the poll of a fit someone else started.
  - `expectedSeconds` is the last fit's time for this key, or the file's size times the server's measured
    rate; it is absent when neither is known. `Retry-After` on a 202 or a `fitting` poll is
    `expectedSeconds` less the time already spent, between 1 and 30 s, else 2 s. The page polls on it, shows
    the stage and the seconds, and keeps its cancel button.
  - Phase D's release note lists the new header, the 202, `GET /v1/fits/<fitId>`, `GET /v1/fits` and the
    new flags. The inputs document itself does not change, so `SchemaVersion` does not move.
- With the opt-in and a snapshot at any stage, it answers 200 with the snapshot and its `stage`, `fittedAt`
  and age. A newer fit in progress is named (`refitting: true`), so the page can say so.
- `POST /v1/plan` with an `inputsId` that names an older snapshot of the same key still prices against that
  snapshot while it is held (see Memory and CPU for how many are), and its answer says a newer one exists
  (`newerInputsId`). The page re-prices the knobs on screen against the newer one and says the model moved;
  Compare can pin the old answer as A.
- **Consistency.** A plan, a size and a report always name the snapshot they priced (`inputsId`, `stage`,
  `fittedAt`). A response is never priced on one snapshot and labelled with another, and a plan mixes no two:
  the snapshot is read once, at the start, by pointer.
- **A failed fit is kept.** A fit that fails publishes no snapshot.
  - On a key with a snapshot (a refit failed), an open answers the previous snapshot with 200 and names the
    failure in the body (`refitFailed`, with its error and time). The error alone answers only a key with no
    snapshot.
  - The failure is kept per key, with its error, until the source changes (or the key ages out): a poller of
    that fit, and a later open of a key with no snapshot, get the error, as a blocking open does today, rather
    than starting the fit again.
  - An automatic refit of a failed key backs off, doubling from `--refit-interval` up to a day; a change to
    the source clears the failure and the backoff. So a broken 7-minute recording is fitted once per change,
    not once per `Retry-After`.
  - A refusal for memory is not a failure of the source and is not kept that way: it is the server's
    condition. It is answered 503 with `Retry-After`, kept only until an eviction makes room, and a person's
    later open retries it; an automatic refit refused for memory backs off as above.

### 2. Request-path pricing against the snapshot, the point first

Nothing on the request path fits or replays. Pricing is what is left, and most of it is the corners.

- **The point first.** A plan with `detail: "point"` prices the curves and the limits at the point estimate
  of V_P and f alone, and returns the curves, the limits and the steps with the span marked `pending`. The page
  draws it, then asks again without `detail` for the span, and draws the band when it comes. The corners are
  50 to 77% of a new fleet's cost, so the first answer comes two to four times sooner. A size probes with
  no span already (`sizeOn: point`), so it is unchanged.
- **A target from the curve first.** A target change reprices the limits by bisection. The cached curve
  already holds TTFT at 65 rates, so the page can be answered at once with the rate interpolated off the
  curve, marked provisional, and the bisection's answer replaces it. Point B stays the bisection's.
- **The corners in parallel.** The five corners and the 65 curve points are independent prices, run one after
  another today. The plan slots (`MaxPlans`) are one per plan. A plan that runs alone may spread its corners
  and points over idle CPU slots: on the 22-core lab machine, five corners over five cores is the band at
  the point's cost. In the shipped pod it is not: the StatefulSet requests one CPU and sets no CPU limit, and
  today `MaxPlans` defaults to `runtime.GOMAXPROCS(0)` (`server.go`), which is then the node's core count.
  So phase D sizes the CPU slots from the pod, not the node: the container's CPU limit, else its CPU request,
  passed in by the downward API (`resourceFieldRef`) as `--cpus` and rounded up, with `GOMAXPROCS` only when
  neither is given. On the shipped one-CPU pod there is one CPU slot, and a plan does not spread.
- **Precomputed resample lines for the ITL bands.** `BootstrapLines` is computed per price today. The
  snapshot keeps the resampled lines (they depend on the readings, not the knobs), and a band reads them.

### 3. Pre-evaluation while idle

The caches are already keyed by what moves them: curves by the fleet's knobs, limits by the knobs, the targets
and the headroom, plans by scenario. A pre-evaluator fills them before the page asks.

- **What it prices, in order:** the recorded fleet at the page's defaults (the first plan); each role's count
  one up and one down; the TTFT and TPOT targets at the next steps of the slider (the limits only); the
  assumptions a source refuses, at the page's suggested values (V_P 30000 tokens/s, a 9 ms, the B from the
  floor); and, after the first plan, the page's report and the two growth sizes. Each at the point first, then
  the span.
- **Driven by the page.** Each plan the page asks for re-centres the queue on its knobs: a new fleet queues
  its neighbours, and stale entries are dropped. The size search prices its probes through the same limit cache,
  so a size near a fleet already explored finds most of its probes priced.
- **Lower priority than a person.** Pre-evaluation runs on at most `--prefetch-slots` (default half the CPU
  slots of §2, rounded down: 0 on the shipped one-CPU pod, so pre-evaluation is off there until the
  operator gives the pod more CPU). A request from a person that finds no slot cancels the oldest
  pre-evaluation (its context) rather than waiting or answering 503. A pre-evaluation that is cancelled caches
  nothing, as a plan whose client left. `--prefetch-slots=0` turns it off.
- **One scheduler, by priority, not by slot count.** A person's plan spreading its corners (§2), the
  pre-evaluator and the fitter all draw CPU through one scheduler, a priority queue: a person's work is
  always scheduled first, and fits and pre-evaluation run only when no person's work is runnable. It does
  not wait for "every slot taken", which on a pod whose slots outnumber its CPU would never happen.
  Pre-evaluation takes only what is left, up to `--prefetch-slots`, and the fitter below it.
- **Bounded.** The queue is per snapshot and at most 32 fleets. A new fit's snapshot cancels the old
  snapshot's queue and starts the new one's from the knobs last asked. A new stage of the same fit does not:
  its v1 entries carry over (§1, "Staged"), so the queue keeps them and adds only what reads a v2 model.

### 4. In cluster: never fit cold

In cluster the source is a Prometheus window, captured and replayed on each open today. Two things make the
first open warm:

- **The fitter runs from start-up** for the namespaces in `--allowed-namespaces`, on the default live window
  (`--refit-window`, a duration back from now, default 1 h), and keeps refitting it every `--refit-interval`.
  This default window per allowed namespace is exempt from `--fit-idle-expiry`, so a namespace nobody opened
  overnight is still warm in the morning; it is bounded by the namespace count. The first person to open the
  page finds a snapshot. It runs only with `--fit-at-start` and `--refit-interval` above 0.
- **Shared evidence (#540), off by default.** #540 splits what the controller keeps across a restart over two
  ConfigMaps. Both live in the controller's namespace (`learned_state_store.go`: "one ConfigMap in the
  controller's namespace"), not in the workloads' namespaces that `--allowed-namespaces` names, so the
  planner needs that namespace as a new input: `--controller-namespace`, with no default; without it there is
  no stage 0. The planner's start-up stage 0 reads both there:
  - `scaling-manager-learned-evidence`: the ITL readings, the below-band readings, the unsaturated exposure
    and the prefill minutes;
  - `scaling-manager-learned-state` (`v1`): the k2 readings (`K2`, `K2Args`, `K2Stash`) and the start samples
    (`StartCounted`, `StartSamples`), which #540 leaves there, and the forget tombstones (`Forgotten`).

  Stage 0 applies `v1`'s tombstones first, as #540's restore does: it drops a forgotten variant's evidence
  older than the forget, so a forgotten variant is never priced. The evidence store exists only with
  `LEARNED_STATE_SNAPSHOT` on and #540's step 1 switch on, and #540 ships step 1 off in the controller. So by
  default there is no evidence ConfigMap and no stage 0: the planner starts at stage 1, as in a lab. When
  either ConfigMap is absent or Forbidden, stage 0 is skipped and the reason logged once, not taken as empty
  evidence.
- **Filtered to what may be shown.** One document holds every variant the controller manages, across
  namespaces. Stage 0 keeps only the variants in `--allowed-namespaces` and drops the rest before it prices
  anything, and a stage 0 answer runs the caller's namespace check (§1, "Opening is a lookup"), so learned
  state from a namespace the server or the caller may not read never reaches the page.
- **What stage 0 can price.** Neither ConfigMap holds the workload's rates or request shape, so stage 0
  cannot price a plan at the recorded load. It answers "the line and k2 are known, the load is not": the
  capacity at the recorded fleet and the ITL line, with the rate and the token shape left for the person to
  set, as the page does for an assumption a source refuses. Stage 0 is flagged (`FromSharedEvidence`) and is
  replaced by stage 1 when the window's replay completes. The v2 models still need the window's series; they
  arrive with stage 2.
- **Version rule.** #540 step 2 has the planner refit from evidence carried in a recording's restore event; a
  live reader of the ConfigMaps is new, and the controller and the planner can run different image versions.
  For `v1` the rule exists already: `learnedStateVersion` "is part of its data key", and "a document of
  another version is left where it is" (`learned_state_store.go`). Stage 0 reads the data key of the version
  it knows and nothing else; a controller that writes another version leaves no key stage 0 reads, and stage
  0 is skipped, logged. For the evidence document the rule is #540's to set; open question 4 asks #540 to key
  it the same way.
- **RBAC: a new Role in the controller's namespace.** The planner has no Role of its own today:
  `config/capacity-planner/` holds its ServiceAccount and the `capacity-planner-viewer` Role for people.
  Stage 0 needs `get` on the two ConfigMaps by name in the controller's namespace, granted to the planner's
  ServiceAccount from another namespace: a Role and a RoleBinding in a new overlay,
  `config/capacity-planner/learned-state/` (`capacity-planner-learned-state-role.yaml`,
  `capacity-planner-learned-state-rolebinding.yaml`), not in the base, so a lab install grants nothing.

### Memory and CPU

- **Memory.** A snapshot weighs what an inputs entry does today (`Resolved.Bytes`), and every snapshot of
  every key counts against the one bound, `--inputs-cache-size`. Per key there are at most three: the latest,
  the previous one while a plan or a page still holds it, and the one being built. The stages of one fit are
  one snapshot for this count, since a stage shares its predecessor's state by pointer and adds only its own
  fits.
  - **The building one is counted before it starts,** by an estimate: the last fit's `Resolved.Bytes` for this
    key, else the file's size times a bytes-per-file-byte ratio the server measures over the fits it has done
    (a fixed starting ratio, from phase A's benchmark, until it has one). A fit whose estimate does not fit
    after eviction is refused before it reads. That is a memory refusal, which is not kept as a failure (see
    "A failed fit is kept").
  - **A suspended fit keeps its reservation.** A background fit paused for a person's fit (below) holds its
    partial replay, and its estimate stays counted against `--inputs-cache-size` while it waits. Only a
    background fit is ever suspended, and only by a person's fit taking its worker, so at most one fit per
    worker, `--fit-workers` in all, is suspended at once.
  - **Eviction** drops the least recently opened key's previous snapshot first, then whole keys; the default
    window per allowed namespace goes last. A plan holding an evicted snapshot keeps it alive past the bound
    until the plan ends; the bound is what new fits are admitted against, not a hard ceiling on the heap.
  - **The transient peak.** The estimate covers what a fit keeps, not its replay's peak while it runs.
    That peak is bounded as today's resolves are: a fit takes one of the `--max-inputs` slots ("each holds its
    replay's memory while it runs", `serve.go`) for as long as it runs or is suspended, shared with the
    request-path resolves, and `--fit-workers` is at most `--max-inputs`.
  - Recordings in `--recordings` past the bound are fitted on first open, not at start-up.
- **No start-up crash loop.** Today a recording that runs the pod out of memory fails one open, and the pod
  restarts once. A start-up fit of the same recording would kill the pod at every start, a CrashLoopBackOff
  nobody's open caused. So, with `--fit-at-start`:
  - a start-up fit writes a marker naming its key on the recordings volume before it reads, and removes it
    when the fit ends, however it ends short of the process dying;
  - at the next start, a recording whose marker is still there is not start-up fitted: it is fitted only when
    a person opens it, and the server logs that it skipped it and why;
  - only recordings under `--fit-at-start-max-bytes` (default 256Mi of file) are start-up fitted at all.
- **CPU, and a person first.** Fitting runs on `--fit-workers` (default 1) goroutines, at most one fit per key
  at a time. The one scheduler (§3) orders the work: a person's plan, size or report first; then a fit a
  person is waiting on (an open, blocking or 202); then pre-evaluation; then start-up fits and refits. A
  lower class runs only when nothing above it is runnable, whatever the slot count. A fit a person is waiting
  on is put first in the pending queue, and a running background fit pauses at its next yield point (§1,
  every 1,000 events or 100 ms) and resumes when the person's fit is done. So a person's open of another
  source starts within about 100 ms of asking, not behind a lab directory's start-up queue or a 3.5-minute
  pass.
  - Pending fits are a queue, bounded by `--fit-queue` (default 64 keys); past it a new key is answered 503
    with `Retry-After` set to the queue's expected wait (the `expectedSeconds` ahead of it, divided by
    `--fit-workers`), between 5 and 300 s.
  - The production day's open is about 7.5 CPU-minutes on one core (about 9 with #526); at one worker that
    is the refit interval's floor for such a source. The server warns on the first fit whose time exceeds
    `--refit-interval`, naming the key and both times; snapshots are in memory, so there is no last fit to
    compare at start-up.
- **What refits on its own, bounded.** A fit outlives its request (a page leaving does not cancel it: another
  page will want the snapshot), so the work nobody cancels is capped:
  - only the server-default live window per allowed namespace (`--refit-window`) refits every
    `--refit-interval`; a window opened at other offsets, or an absolute window, is fitted once, and refitted
    only when opened again after its snapshot is older than the interval;
  - a key nobody has opened for `--fit-idle-expiry` (default 1 hour) is dropped, with its snapshots and its
    failure, and no longer refits; the default window per allowed namespace is exempt (§4);
  - with `--auth=kubernetes`, a caller may start at most `--fits-per-caller` (default 4) fits of keys not
    held yet per hour, counted over its own window, not over `--refit-interval`; past it, its opens of new
    keys are answered 429 with `Retry-After` set to the seconds until its oldest counted fit leaves the hour.
    The caller is the authenticated user. Under `--auth=none` there is no request user: the listener is
    loopback, and the OpenShift overlay's oauth-proxy and a `kubectl port-forward` both reach it from
    127.0.0.1, so a per-address cap would be one cap for every user of the install. There is no per-caller
    cap under `--auth=none`; the queue bound protects the server. With `--trust-forwarded-user` (off by
    default; only for a server reachable through a proxy alone) the caller is the proxy's `X-Forwarded-User`,
    which oauth-proxy sends with `--pass-user-headers`, and the cap applies per user again.
- **Cancellation.** A fit is cancelled when its source is deleted or replaced (a new file identity), when its
  key is dropped, and at shutdown. A request blocked on a cancelled fit gets the error that cancelled it. A
  growing file is not cancelled (§1).
- **What an operator sees.** The planner logs to stderr today and serves no metrics. Phase D adds:
  - a log line per fit (key, stage, duration, bytes, outcome) and per eviction, refusal and skipped start-up
    fit;
  - the fitter's state per source on `GET /v1/sources` (stage, `fittedAt`, `refitting`, `refitFailed` and its
    backoff), and `GET /v1/fits`, the running, suspended, pending and failed fits, so the page and the
    operator read the same thing; both behind the same namespace check;
  - `GET /metrics`, in the Prometheus format, with the fits by state (pending, running, suspended, failed),
    the fit duration by stage, the last fit's duration per default window against `--refit-interval`, the
    snapshot bytes against `--inputs-cache-size`, and counters of evictions and of refusals by reason. The
    names follow the controller's `llmsm_` prefix (`llmsm_planner_fits`, `llmsm_planner_fit_duration_seconds`,
    and so on) and are listed in phase D's PR.
- **A restart starts cold.** Snapshots live in memory, so every rollout or eviction of the StatefulSet's one
  pod loses them: a production-size window costs minutes before stage 1, and with `--fit-at-start` the
  start-up queue refits every recording on one CPU. Stage 0 helps only with #540's switches on. Phase D's
  PR adds this to the in-cluster guide's upgrade notes, with what the page shows meanwhile (the 202 and its
  `expectedSeconds`). Persisting snapshots across a restart is open question 5.

### Flags

Every new flag of `capacity-planner serve`, as its help text will word it. Each kind of background work has
an off value, and phase D ships with every off value available from its first release.

| Flag | Default | Unit | Off value and what it does |
| --- | --- | --- | --- |
| `--fit-workers` | 1 | goroutines, at most `--max-inputs` | `0`: no background fitter; an open resolves on the request path as today, then is kept and looked up |
| `--fit-at-start` | false in phase D | | `false`: recordings are fitted on first open, not at start |
| `--fit-at-start-max-bytes` | 256Mi | a quantity, of file | `0`: no recording is start-up fitted |
| `--fit-queue` | 64 | keys | none; past it a new key is 503 |
| `--refit-interval` | 10m | a duration | `0`: nothing refits on its own; a changed recording is refitted when next opened |
| `--refit-window` | 1h | a duration back from now | none; only with `--refit-interval` above 0 |
| `--fit-idle-expiry` | 1h | a duration | `0`: keys are not dropped for idleness, only evicted for memory |
| `--fits-per-caller` | 4 | new keys per caller per hour | `0`: no per-caller cap; applies only with a request user (above) |
| `--trust-forwarded-user` | false | | `false`: `X-Forwarded-User` is ignored |
| `--prefetch-slots` | half the CPU slots, rounded down | slots | `0`: no pre-evaluation |
| `--cpus` | the container's CPU limit, else request (downward API), else `GOMAXPROCS` | CPUs, rounded up | none; it sizes the CPU slots and `--prefetch-slots` |
| `--controller-namespace` | none | a namespace | unset: no stage 0 |

`--fit-workers` bounds background fits; `--max-inputs` bounds every resolve and fit that holds replay memory
at once, request-path or background, so a fit takes one of its slots while it runs.

## Expected latency per interaction

From the measurements above, with a snapshot ready and the pre-evaluator caught up. "Cached" is the hit the
measurements show (1 to 3 ms). Where a move falls outside what was pre-evaluated, the second column.

| Interaction | Pre-evaluated | Not pre-evaluated, point first | Today |
| --- | --- | --- | --- |
| Open a source | 10-20 ms (a lookup) | 202 (opt-in) until the first fit: lab 0.5-2 s (one decode), prod about 3.5 minutes to stage 1 | lab 1-4 s, v2 3-5 s, prod 7 min |
| Reopen it | 10-20 ms | 10-20 ms | as the first open |
| First plan | cached | lab 5-40 ms; PS and W2p 1.3-3 s, then the band | lab 8-84 ms; PS 5-6 s; W2p 4.8 s; prod 2 s |
| Rate drag | unchanged: lab 4-11 ms, PS and W2p 40-220 ms | the same | the same |
| Target change | cached at the next slider steps | provisional at once off the curve, exact in lab 10-100 ms, PS 1.8-3 s | lab 9-94 ms, PS 1.8-3.1 s |
| Replica count ±1 | cached | lab 15-110 ms, PS and W2p 1-12 s | lab 41-217 ms, PS 2.8-24 s, W2p 4-12 s |
| Assumption change | cached for the suggested values | lab 10-80 ms, PS 1-2.2 s | lab 34-154 ms, PS 3.5-4.4 s |
| `POST /v1/size` near the fleet | most probes cached | as today, less the probes cached | lab 13-178 ms, W2p 0.4 s, PS 0.7-26 s |
| Page's growth sizes | priced while idle, off the person's slots | the same | lab 12-191 ms, PS 6-57 s, each holding a plan slot |

The PS figures are the slowest the planner prices today; a faster tail price is engine work this does not
change. It changes when the cost is paid and who waits for it.

## Phases

Each phase ships alone and none changes a figure, only when it is priced. The parity and golden tests
(`TestServeParity`, `TestSizeAnswerIsThePlan`, the CLI goldens) must pass unchanged on every one. No phase
changes the API for an existing client either: the 202 is behind `Prefer: respond-async` (phase D), the point
behind `detail: "point"` (phase E), and stage 0 behind #540's switches and `--controller-namespace` (phase
H). The background work ships with its off values (see "Flags") from its first release, and every test of
the scheduler (phases D, E and F) runs with `GOMAXPROCS=1` and `--cpus=1`, the shipped pod.

| Phase | Ships | Tests |
| --- | --- | --- |
| A | Timing: a `Server-Timing` header on every response (resolve passes, fits, curves, limits, corners, search), and `BenchmarkPageSession` in `cmd/capacity-planner` driving the page's request order on the goldens | The header names each stage and its sum is within 5% of the handler's time; the benchmark's counts of curves and limits priced match `TestCaching`'s hooks |
| B | Reopen is a lookup: `POST /v1/inputs` keys a recording by name, size, modification time and file identity before resolving, and answers a source already held without replaying | A second open replays nothing (a pass hook counts 0) and returns the same bytes; a file rewritten in place is resolved again (`TestServeResolvesALargeRecordingWithoutHoldingIt`'s swap) |
| C | One decode: the resolve's passes fed from one read | Every golden's inputs and plans byte-identical; one pass counted per open; memory held to one line, as today's test holds it |
| D | The snapshot and the fitter: keys by source and fit options, on-open and on-change fits for recordings, `--fit-at-start` (off) with its marker and size bound, staged publication, yield points inside the read, the opt-in 202 with `Location`, `GET /v1/fits/<id>` and `GET /v1/fits`, `stage`, `fittedAt`, `newerInputsId`, `refitFailed`, the priority scheduler, CPU slots from `--cpus`, kept failures with backoff, the caps on refits and fits per caller, idle expiry, the fitter's log lines and `GET /metrics`. Release note: the new header, status, endpoints and flags | Without `Prefer`, an open blocks and answers 200 with today's bytes, also when the key's snapshot is at stage 1 or 2 (it waits for the stage its options complete); with it, a source opened during its fit answers 202, its poll answers `fitting` and then the document; a request with non-default fit options gets its own key and does not reuse the default snapshot; with a background fit running on the largest golden under `GOMAXPROCS=1`, a person's open of another source starts within 1 s; at most `--fit-workers` fits are suspended, and each stays counted against the memory bound; with `--auth=kubernetes`, a user denied the namespace gets 403 on the lookup of a held snapshot and on the poll of a fit someone else started; a fit that fails leaves the previous snapshot, a reopen gets it with `refitFailed`, and a poller and a reopen of a key with no snapshot get the error without a second fit; a memory refusal is retried by the next open once an eviction made room; a file appended during its fit publishes the prefix with its `to` and is refitted once, after the debounce, not cancelled; a blocking request on a key that is dropped gets the error; a plan on an older snapshot prices on it and names the newer; a swap during a plan changes nothing in that plan; the memory bound refuses a fit before it reads, by the estimate; a start-up fit whose marker survives a restart is not start-up fitted again; a caller past `--fits-per-caller` gets 429, and under `--auth=none` there is no such cap; an idle key is dropped and stops refitting; each off value (`--fit-workers=0`, `--fit-at-start=false`, `--refit-interval=0`) leaves no background fit running |
| E | The point first (`detail: "point"`), the target off the curve, the corners and points in parallel on idle slots | A point plan equals the full plan's point figures byte for byte; the full plan is unchanged; with one slot a plan does not spread; a provisional target is replaced by the bisection's |
| F | The pre-evaluator: the queue around the knobs, lower priority, cancelled by a person's request | After the first plan, the neighbours' plans are cache hits; a person's request with every slot taken by pre-evaluation is served, not 503; a cancelled pre-evaluation caches nothing; with `--cpus=1` the default `--prefetch-slots` is 0 and nothing is pre-evaluated; `--prefetch-slots=0` runs none |
| G | Live sources: the default window per allowed namespace refits on an interval, other windows fit once, the page re-pricing on a newer snapshot | With a stub Prometheus whose window moves, a newer `inputsId` appears and the page's link carries the one priced; a window opened at another offset is fitted once and does not refit unopened; the default window is not dropped by `--fit-idle-expiry` |
| H | In cluster: fit from start-up, then stage 0 from the shared evidence once #540's step 1 ships | Stage 0 on the goldens' evidence and `v1` prices the line and k2 as the planner's estimators do on the same evidence; a variant tombstoned in `v1` is not priced; with either ConfigMap absent, or Forbidden, there is no stage 0 and the page starts at stage 1; a document at an unknown version is skipped; a variant in a namespace outside `--allowed-namespaces` is never priced, and a caller denied a namespace gets no stage 0 answer for it; without `--controller-namespace` there is no stage 0; the `learned-state` overlay renders a Role and a RoleBinding in the controller's namespace with `get` on the two ConfigMaps by name alone, and the base grants nothing |

## Not in scope

- **A faster processor-sharing tail.** It is the floor of every PS figure here, and engine work
  (`internal/signals/whatif`).
- **Fitting less.** The v2 fits and the replay are what they are; this moves them off the request path.
- **Fitting every option set ahead of time.** Snapshots are per source, model and fit options, as inputs
  are; only the server-default options are fitted before anyone asks (§1).

## Open questions

1. **202 or a stream?** A 202 with `Retry-After` needs no new transport and fits the page's retry rule
   (`retryDelay`). Server-sent events would show the stage as it moves. The proposal takes the 202.
2. **Stage 1 without the v2 models, on a server serving v2:** is a planner figure for a few minutes better
   than none? The proposal says yes, labelled; the alternative is to hold the page at 202 until stage 2.
3. **The refit interval for a Prometheus source.** The default, 10 minutes, is a starting value, not a
   measured one; it should follow the fit's own time and the window's step.
4. **A live reader of #540's evidence document.** For `v1` the version is already in the data key
   (`learned_state_store.go`), so a reader gets the key it knows (§4). #540 defines the evidence document for a
   recording's restore event, read by the same build that wrote it. Stage 0 reads it live, across controller
   and planner versions. The ask to #540: key the evidence document by its format version the same way, so a
   reader of one version never decodes another. Phase H waits for that answer.
5. **Persist snapshots across a restart?** Every rollout starts cold (Memory and CPU). Writing snapshots to
   the recordings volume would make a restart warm, at the cost of a format to version and disk to bound.
   Worth it only if cold restarts are seen to matter once phase D is in use.
