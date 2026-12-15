# The v2 fit window across a controller restart

**Status:** proposed. The storage half is built and merged (#584), behind
`slo-v2-window-evidence`, off from the controller's constructor. This note is the plan for
the rest: the planner side, the gaps #584 leaves, and when to turn it on.
Tracked under #169 (convergence piece 3) and #540 (step 1, the evidence row).

## The problem

The slo analyzer's v2 TTFT and TPOT models fit on a window of up to 12 hours
(`slo.ModelWindow` is 13 h). A restart empties it. For the next 12 hours the
controller fits on less than the planner does when it replays the same
recording, so the two give different figures, and the TTFT spread is not
calibrated at all until the window is 12 h long again.

## What is kept

One record per closed 5-minute step, `whatif.FitStep`, plus the cycles of the
step still open (about 20 to 40 cycles). A step holds what the fits read of
it: the step's `MixtureStep` at its anchor (its last cycle), its
`TPOTDistStep`, and its share of the window-wide sums (computed, prompt and
output histograms, rates, group CV²). These are readings, not fits: the first
refit after a restore fits them again.

Moments or a sample of steps are not enough. The draws read whole histograms,
and a sample changes the 12 h spread calibration. Each reading is kept as a
float64: a float32 halved the bytes but moved one TTFT slope by 7 %.

## Size

Measured with the codec #584 uses (`whatif.EncodeFitWindow`: packed,
gzipped, base64).

| model | window | as cycles | as steps |
|---|---|---|---|
| large P/D, synthetic (8 prefill ranks, 4 decode groups, 15 s cycles) | 12 h, 2,880 cycles | 4.2 to 4.6 MiB encoded; 11.9 to 13.0 MiB in memory (13 h) | **334 to 366 KiB** (143 steps + 40 open cycles) |
| Qwen3-32B warm-up recording (15 s cycles), measured | 2.4 h, 580 cycles | 275 KiB | 29 KiB (30 steps) |
| the same, extrapolated by cycle and by step | 12 h, 2,880 cycles | about 1.3 MiB | about 141 KiB |

The two ranges are with and without the router's processing histogram.
Steps do not grow with the cycle rate: a step is one record however many
cycles it has. Per 12 h window, the steps are about 9 times smaller than the
cycles on the 32B model and 13 times on the large P/D model.

Against the budgets:

- **One model's window as cycles does not fit any ConfigMap.** 4.2 MiB is
  four times the 1 MiB a ConfigMap can hold.
- **The fleet's windows as steps do not fit the shared evidence document.**
  16 models (`slo.ModelMaxWindows`) at up to 366 KiB is about 5.7 MiB, eight
  times #540's 700 KiB document. One large window alone takes half of it.
- **One window as steps fits one ConfigMap with room.** #584's bound is
  900 KiB a document; the largest window measured is 366 KiB.

So the window is kept as steps, and in its own ConfigMap per model, not in
the shared document.

## Where it is stored

#584's store, unchanged: 16 named slots,
`scaling-manager-model-window-v1-<i>`, one model each, written only by the
leader, at most one pass a minute, when a step is cut and at least every
15 minutes. In #540's evidence table this is the v2 window row; it gets no
key in the shared document, only a pointer to the slots. No new store and no
new Role beyond #584's.

## Aging

A window ages on its last use, as all learned state does. `Seen` is the last
cycle that observed the model, not the time the document was written. A
restore leaves out a window whose `Seen` is older than `ModelWindow` or the
state timeout. Steps whose anchor is older than `ModelWindow` are dropped on
restore and on every trim, whatever `Seen` says.

## A partial window

The restore brings back whatever the window held: one hour or twelve. The
refit fits what is there, with the same gates as a window that never
restarted. Under 12 h the TTFT spread stays uncalibrated, as it would have.

A restart loses at most one step of cycles: those since the last write
(about 5 minutes), plus the downtime itself. The steps after the restart
start a new bucket; no step is filled in or guessed.

## How the controller and the planner stay equal

Today the planner fits the recording's cycles (`whatif.FitMixtureWindow`,
`whatif.FitTPOTWindow`, through `whatifapi`). With the switch on, the
controller fits steps (`FitMixtureWindowSteps`, `FitTPOTWindowSteps`). Both
are the same fit to the last bits, but not bit for bit, and
`TestV2Parity_*` compares the two exactly.

So the planner moves too: its main view and its learnreplay replay cut the
recording into steps (`whatif.FitStepsOf`) and fit them with the same two
functions. The controller and the planner then run one code path on one form
of evidence, and the parity tests stay exact. A restarted controller
restores the window it held, so it fits what the planner fits on the same
recording, except for the cycles lost at the restart.

Measured equivalence of the two forms, which is what moving the planner
costs:

| test | refits | fitted parameters, max relative difference | TTFT priced, max relative difference |
|---|---|---|---|
| synthetic 13 h large P/D, spread calibrated (`TestModelWindowEvidence_FitsAsTheCyclesFit`) | 1 | 6.1e-15 | 6.1e-15 (3 rates) |
| every committed golden and the q32 warm-up, refit at every cycle, `v2` recipe | 4,999 | 6.8e-16 | 2.8e-10 (478 prices) |
| the same, the planner's recipe (`v2nl-line`) | 4,999 | 6.8e-16 | 5.6e-11 (470 prices) |

On all 9,998 refits the two forms had the same shape and passed or failed the
same gates. Two limits. Only the q32 warm-up reaches the fits: on every other
golden both forms abstain, for the same reason, before fitting. And no
committed recording reaches 12 h, so no TTFT fit prices on its own there. The
prices in the table are of the fitted model with its identifiability verdict
set aside, at half, one and one and a half times the highest step rate (mean,
p90, p95).

## The switch

`slo-v2-window-evidence`, as #584 has it:

- **Controller:** off from the constructor. Off, the window is cycles and the
  store makes no API call.
- **Planner:** on. It is added to `learnreplay.PlannerSwitches`, and the
  planner's main view fits steps by default, with a flag to fit cycles for a
  comparison. #584 left the planner out because a recording is never cut by a
  restart; it is added for the parity tests, not for the restart.

The controller turns it on by an explicit flip, after the test plan below
passes.

## Test plan

1. **Equivalence** (held by tests in #584): the restart sweep on the
   recordings, the synthetic window, and the codec round trip.
2. **Parity, exact:** `TestV2Parity_*` with the planner on steps and the
   controller's switch on. Negative control: the controller on steps, the
   planner on cycles, and the exact comparison must fail.
3. **Goldens:** the planner's goldens move by no more than the measured
   tolerance (`ASwitchNoGoldenMovesIsHeldByItsTests`).
4. **Restart on a cluster:** a shadow run of at least 13 hours on one P/D
   model, with the controller restarted once after hour 12. Pass: the first
   refit after the restart matches the planner on the same window, and the
   TTFT spread stays calibrated through the restart. Negative control: the
   same restart with the switch off loses the calibration.
5. **Forget:** a forgotten model's window does not come back from a restart
   (see the gaps below).

## Gaps in #584 to close first

- **A forget, then a crash.** A forgotten model's slot is deleted at the next
  sweep, up to 15 minutes later. A crash in between restores the window. The
  restore should drop a window older than the model's forget tombstone in the
  `v1` document.
- **The deletion flush.** `ForgetLearnedState` does not empty the v2 windows.

## Order of work

1. Merge #584 (switch off). Done.
2. The planner side and the two gaps, in one PR, the controller switch still
   off.
3. The shadow run with a restart, then the flip.

## Entities added

| entity | why no existing one carries it |
|---|---|
| none | The store, the switch, `whatif.FitStep` and the codec are #584's. This note adds a planner flag for fitting cycles, as the planner's other v2 options have one. |
