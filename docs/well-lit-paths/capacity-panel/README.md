# See the controller and the planner on one page

The capacity panel is a page of the capacity planner, at `/panel`. Per role,
it draws the replicas that ran, what the controller planned and what it
needed, beside what the planner says the SLO needs; and the measured TTFT
and TPOT beside both their predictions. You see at a glance whether the
fleet is short, and whether the controller and the planner agree.

**Live is the default:** the planner reads your Prometheus, and the panel
shows the window that ends now. **Replay of a recorded day is the option:**
the same page, played back from one recording file, for someone with no
access to the cluster.

**Maturity:** **Experimental**. New in v0.14.0; the page and its readings
may still change.

## When to take it

- You run the controller passive and want to see what it would do, against
  the SLO, before you make a model active
  ([passive mode](../../guides/try-in-passive-mode/), with or
  [without KEDA](../passive-without-keda/)).
- A model misses its SLO, and you want to know whether it was short of
  replicas, and of which role.
- You want to show a recorded day to someone outside the cluster (replay).

## When not to take it

- You need alerts. The panel only reads, and nobody is paged from it: use
  the [alerts and dashboards](../../reference/monitoring.md).
- You need the controller's own figures and your Prometheus does not keep
  them (the controller does not run on that cluster). The panel then runs the
  controller over the window itself, labelled
  `controller (replayed, no quota/inventory)`: no quota, no node inventory,
  and it starts with nothing learned. Where that replay cannot run, the panel
  draws the planner's figure, labelled so, and says why.

## Start here: live

You need a Prometheus that holds the model servers' series. With the
controller installed (passive is fine) and its series kept, the panel draws
the controller's own figures. Without them, it replays the controller over
the window ([the controller, replayed live](../../guides/capacity-planner/page-and-commands.md#the-controller-replayed-on-a-live-window)).

1. [Get the planner](../../guides/capacity-planner/README.md#get-the-planner)
   of the release your controller runs, or
   [run it in a cluster](../../guides/capacity-planner/in-cluster.md) for a team.
2. Check your Prometheus keeps
   [what the planner reads](../../guides/capacity-planner/metrics.md#what-your-prometheus-must-keep)
   and [the controller's figures](../../guides/capacity-planner/metrics.md#the-controllers-figures).
3. [Serve it on your Prometheus](../../guides/capacity-planner/README.md#point-it-at-your-own-fleet).
4. Open `/panel`, and read it with
   [The capacity panel](../../guides/capacity-planner/page-and-commands.md#the-capacity-panel).

Reach your metrics only through Grafana, from a laptop? Follow
[Run the capacity panel on a laptop through Grafana](../../guides/capacity-planner/grafana-laptop.md).

## The option: replay a recorded day

1. [Record a day](../../guides/record-for-capacity-planner/) of the fleet.
   A recording made while the controller ran carries its figures.
2. [Serve the recording with `--replay`](../../guides/capacity-planner/page-and-commands.md#replay-a-recording-as-if-it-were-live),
   and open `/panel`. A recording without the controller's figures gets a
   replayed controller, labelled `controller (replayed, no quota/inventory)`.

## What it costs

- One planner process. It changes nothing in the cluster.
- One range query per controller series, on top of the planner's own reads.
- On a Prometheus without the controller's series, one controller replay
  per window, switch set and SLO: about half a second of CPU for an hour of
  cycles, and the window's recording kept in memory (the last two windows).
  Prometheus is not read again for it.
- Replay holds each snapshot of the day in memory: size
  `--inputs-cache-size` for `--replay-snapshots` of them.
- Use the planner of the same release as the controller: it replays with
  the controller's own learners.

## How it is tested

- Unit tests of the page and its API, in `internal/whatifapi`
  (`page_test.go` among them).
- Not covered in CI: the panel against a live cluster, with or without KEDA.
  The controller's figures are matched to a variant by its HPA where KEDA
  scales it, and by the workload's name without KEDA
  ([how](../../guides/capacity-planner/metrics.md#the-controllers-figures)).
