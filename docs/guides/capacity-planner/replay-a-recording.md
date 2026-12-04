# Capacity planner: replay a recorded day

This page is part of the [capacity planner guide](README.md).

The capacity panel (`/panel`) runs in **live mode** by default: serve the
planner on your Prometheus, and the panel shows the controller's published
figures beside the planner's, for the window that ends now
([Point it at your own fleet](README.md#point-it-at-your-own-fleet)).

**Replay mode** is the option for a day you recorded. `serve --replay`
plays the recording back as if it were live: the same panel and the same
planner, with a cursor you can play, pause and drag. Use it to show a day
to someone without access to the cluster, or to look at a day again later.

## Before you start

- [ ] The planner of the release you run, v0.14.0 or later, at
  `bin/capacity-planner` ([Get the planner](README.md#get-the-planner)), or
  its container image.
- [ ] A recording of the day: one `.jsonl.gz` file. Below it is called
  `my-day.jsonl.gz`.
- [ ] `curl` and `jq`, to check the server is ready.

## 1. Get a recording

Record a day of your fleet with [Record a window](../record-for-capacity-planner/):
`capture` reads the window from Prometheus and `generate` turns it into the
recording, `run.jsonl.gz`. Take 24 hours. Rename it to something you will
recognise, such as `my-day.jsonl.gz`.

A replay plays **one model with one fleet**: one decode variant, and at most
one prefill variant. Record with each Pod's role. Where the recording holds
more, step 2 names the fleet to play.
[Record a day for the replay](../record-for-capacity-planner/#record-a-day-for-the-replay)
lists what else the recording needs.

If someone else recorded the day, ask them for the file `generate` wrote,
not the capture beside it.

A recording captured while the scaling manager ran carries the controller's
own figures (what it asked for and what it planned). The panel then draws
those figures. A recording without them gets a replayed controller instead
([step 4](#4-read-the-controller)).

## 2. Start the server on the recording

Put the recording in a directory of its own:

<!-- guide:replay.dir start -->
```bash
# One directory that holds the recording, outside any repository. my-day.jsonl.gz is the recording generate
# wrote (run.jsonl.gz, renamed); the capture (run.capture.jsonl.gz) is not a recording.
mkdir -p recordings
cp my-day.jsonl.gz recordings/
```
<!-- guide:replay.dir end -->

Serve it in replay mode. `--ttft-target` and `--tpot-target` set the SLO the
panel opens at, so nobody has to type one:

<!-- guide:replay.serve start -->
```bash
# Play it back. The targets are what the panel starts from where the recording's scaling policy sets no SLO, and
# so what the replayed controller first runs at: TTFT as 8s@p90 (p90 when no statistic is given), TPOT as 50ms
# (the mean) or 60ms@p90. Six snapshots of a 24-hour day fit in 8Gi; more snapshots need more. It listens on 127.0.0.1:8080
# until Ctrl-C.
bin/capacity-planner serve --recordings ./recordings --replay my-day.jsonl.gz \
  --ttft-target 8s@p90 --tpot-target 50ms \
  --replay-snapshots 6 --inputs-cache-size 8Gi
```
<!-- guide:replay.serve end -->

The same with the release image:

<!-- guide:replay.image start -->
```bash
# Or with the release image, the recording mounted read-only. --user runs it as you, so it can read a 0600
# recording. -p 127.0.0.1:... keeps the port off your network.
export V=<release, v0.14.0 or later>
docker run --rm --user "$(id -u):$(id -g)" -p 127.0.0.1:8080:8080 -v "$PWD/recordings:/recordings:ro" \
  ghcr.io/llm-d-incubation/llm-d-scaling-manager/capacity-planner:${V} \
  serve --listen 0.0.0.0:8080 --listen-all-in-container --recordings /recordings --replay my-day.jsonl.gz \
  --ttft-target 8s@p90 --tpot-target 50ms --replay-snapshots 6 --inputs-cache-size 8Gi
```
<!-- guide:replay.image end -->

**A recording of more than one model or variant.** Name the fleet to play
with `--replay-model my-model`, and, where the model has several,
`--replay-decode-variant my-model-decode` and
`--replay-prefill-variant my-model-prefill`. The model is named as the
recording names it, without its namespace. Without them the server reports
`failed`, and `detail` lists what the recording holds and the flag to add.

Start it well before you need it. Wait until it is ready:

<!-- guide:replay.ready start -->
```bash
# The server reads the recording once, at every snapshot, when it starts: about 2 minutes for a 24-hour day on a
# 22-CPU machine, longer on a laptop. Wait for status ready. Status failed means the recording cannot be played,
# and detail says why.
curl -s http://127.0.0.1:8080/v1/replay | jq '{status, detail, readSeconds, totalCycles, resolved}'
```
<!-- guide:replay.ready end -->

## 3. Open the panel

<!-- guide:replay.open start -->
```bash
# The capacity panel. If neither command opens a browser, paste the address into one.
xdg-open http://127.0.0.1:8080/panel || open http://127.0.0.1:8080/panel
```
<!-- guide:replay.open end -->

A bar at the top reads `REPLAY: my-day.jsonl.gz` and the cursor's time. It
starts paused, one Live window into the day.

- **1×, 10×, 60×** play the day at that speed. **Pause** stops it. Drag
  the slider to jump to any time.
- **Live tab**: the window ending at the cursor (6 hours by default): the
  traffic, TTFT and TPOT measured against what the planner predicts, and
  the replicas per role, with the controller's Needed and Planned beside the
  planner's figure at the SLO.
- **What if tab**: pause, then move the rate, the prompt and output
  lengths or the prefix hit. Each plan is priced against the planner as it
  stood at the cursor.

The figures stand at a snapshot: the bar names it ("showing the planner as
of 10:40"). Moving to a new snapshot is a lookup, not a new replay.

To move the cursor without the page:

<!-- guide:replay.seek start -->
```bash
# Optional. Move the cursor without the page, here to cycle 2000 at 60 recorded seconds a second.
curl -s http://127.0.0.1:8080/v1/replay -H 'Content-Type: application/json' -d '{"seekCycle": 2000, "speed": 60}' |
  jq '{cycle, totalCycles, at, figuresCycle}'
```
<!-- guide:replay.seek end -->

## 4. Read the controller

Each controller line on the replica charts names its source:

| Label | Where it comes from |
| --- | --- |
| `controller (recorded)` | the controller's own figures, in the recording |
| `controller (replayed, no quota/inventory)` | the recording has none: the planner runs the controller's decision chain over the recording as the cursor moves |

The replayed controller runs in two sets. Pick one above the charts:

- **controller as shipped** (the default): the controller's own defaults.
- **controller with the planner's recipe**: the planner's switches, set on
  the controller.

The page remembers your pick in the browser. The two sets often draw the
same line.

The replayed controller runs at the SLO on the page. Change the SLO and it
is replayed again at the new one, from the first cycle to the cursor: the
replica charts say "re-pricing at the new SLO" until it gets there. The
note under the charts names the SLO it was replayed at, and the target of
the recording's policy it replaced, if any. Needed moves only where the
target binds, and Planned only where the variant's `maxReplicaCount` leaves
it room.

## What the replay leaves out

The replayed controller is not the controller in your cluster:

- **No quota and no node inventory.** No utilization share, no GPU or quota
  shortfall: Needed is what the analyzers ask for with no quota ceiling.
- **No router source**, and the default variant cost. The SLO analyzer is
  served the router latencies the recording holds instead.
- **Passive mode only where the recording says so.** A model the recorded
  controller published as passive is replayed passive. A recording without
  the controller's figures replays every model as active.
- **ScaledObject bounds only where the recording has them.** The floor and
  ceiling come from the HPA that KEDA made, as kube-state-metrics showed it.
  Without one (no KEDA, or no kube-state-metrics) the variant has none, and
  the note under the replica charts says at how many cycles it ran so.
- **It moves nothing.** Running is always what the fleet ran.
- **It starts with nothing learned.** The first cycles, while it learns the
  ITL line, are a warm-up, shaded grey on the replica charts.

- **A TTFT target does not move prefill.** The SLO analyzer only observes,
  in the replay as in your cluster, so nothing it asks for sizes prefill. A
  TPOT target moves decode.

## Stop

Ctrl-C in the server's window.

## More

- [The capacity panel](page-and-commands.md#the-capacity-panel): every line
  and preset.
- [Replay a recording as if it were live](page-and-commands.md#replay-a-recording-as-if-it-were-live):
  snapshots, fits and the cursor in detail.
- [Replay mode in the API](api.md#replay-mode): `/v1/replay` and the
  replayed controller's fields.
